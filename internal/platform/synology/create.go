package synology

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
	"github.com/kukushouhou/DKStore/internal/transport"
	"gopkg.in/yaml.v3"
)

type dsmShareEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"` // 如 "/docker"
	Additional struct {
		RealPath string `json:"real_path"` // 如 "/volume1/docker"
		Perm     struct {
			POSIX int `json:"posix"`
		} `json:"perm"`
	} `json:"additional"`
}

func (c *dsmClient) listSharedFolders(ctx context.Context) ([]dsmShareEntry, error) {
	var data struct {
		Shares []dsmShareEntry `json:"shares"`
	}
	err := c.call(ctx, "SYNO.FileStation.List", "2", "list_share", map[string]string{
		"additional": `["real_path","perm"]`,
	}, &data)
	if err != nil {
		return nil, err
	}
	return data.Shares, nil
}

func (c *dsmClient) listSubDirs(ctx context.Context, sharePath string) ([]dsmShareEntry, error) {
	var data struct {
		Files []struct {
			Name       string `json:"name"`
			Path       string `json:"path"`
			IsDir      bool   `json:"isdir"`
			Additional struct {
				RealPath string `json:"real_path"`
			} `json:"additional"`
		} `json:"files"`
	}
	err := c.call(ctx, "SYNO.FileStation.List", "2", "list", map[string]string{
		"folder_path": jsonParam(sharePath),
		"filetype":    `"dir"`,
		"additional":  `["real_path"]`,
	}, &data)
	if err != nil {
		return nil, err
	}
	out := make([]dsmShareEntry, 0, len(data.Files))
	for _, f := range data.Files {
		if !f.IsDir || strings.HasPrefix(f.Name, ".") || strings.HasPrefix(f.Name, "@") {
			continue
		}
		var item dsmShareEntry
		item.Name = f.Name
		item.Path = f.Path
		item.Additional.RealPath = f.Additional.RealPath
		out = append(out, item)
	}
	return out, nil
}

// resolveDSMRealHostPathWithShares 仅按群晖共享文件夹底层真实路径（RealPath，如 /volume1/docker）解析宿主机挂载路径，
// 避免 Docker Engine Mounts.Source 中的系统路径（如 /etc/...）与同名群晖共享文件夹虚拟路径（/etc）碰撞。
func resolveDSMRealHostPathWithShares(shares []dsmShareEntry, rawHostPath string) (sharePath string, realPath string, ok bool) {
	clean := path.Clean("/" + strings.TrimSpace(strings.ReplaceAll(rawHostPath, "\\", "/")))
	if clean == "/" || clean == "." {
		return "/", "/", true
	}
	for _, sh := range shares {
		sp := path.Clean(strings.TrimSpace(sh.Path))
		rp := path.Clean(strings.TrimSpace(sh.Additional.RealPath))
		if rp != "" && rp != "." && (clean == rp || strings.HasPrefix(clean, rp+"/")) {
			rel := strings.TrimPrefix(clean, rp)
			return path.Join(sp, rel), clean, true
		}
	}
	return "", "", false
}

func resolveDSMSharePathWithShares(shares []dsmShareEntry, rawPath string) (sharePath string, realPath string, ok bool) {
	clean := path.Clean("/" + strings.TrimSpace(strings.ReplaceAll(rawPath, "\\", "/")))
	if clean == "/" || clean == "." {
		return "/", "/", true
	}
	for _, sh := range shares {
		sp := path.Clean(strings.TrimSpace(sh.Path))
		rp := path.Clean(strings.TrimSpace(sh.Additional.RealPath))
		if rp != "" && rp != "." && (clean == rp || strings.HasPrefix(clean, rp+"/")) {
			rel := strings.TrimPrefix(clean, rp)
			return path.Join(sp, rel), clean, true
		}
		if sp != "" && sp != "." && (clean == sp || strings.HasPrefix(clean, sp+"/")) {
			rel := strings.TrimPrefix(clean, sp)
			fullReal := clean
			if rp != "" && rp != "." {
				fullReal = path.Join(rp, rel)
			}
			return clean, fullReal, true
		}
	}
	return "", "", false
}

// resolveDSMSharePath 将 "/volume1/docker/sub" 或 "/docker/sub" 双向解析为 (sharePath="/docker/sub", realPath="/volume1/docker/sub")。
func (c *dsmClient) resolveDSMSharePath(ctx context.Context, rawPath string) (sharePath string, realPath string, ok bool) {
	clean := path.Clean("/" + strings.TrimSpace(strings.ReplaceAll(rawPath, "\\", "/")))
	if clean == "/" || clean == "." {
		return "/", "/", true
	}
	shares, err := c.listSharedFolders(ctx)
	if err != nil {
		return "", "", false
	}
	return resolveDSMSharePathWithShares(shares, rawPath)
}

func (c *dsmClient) createDSMFolder(ctx context.Context, shareParent, name string) error {
	return c.call(ctx, "SYNO.FileStation.CreateFolder", "2", "create", map[string]string{
		"folder_path":  jsonParam(shareParent),
		"name":         jsonParam(name),
		"force_parent": "true",
	}, nil)
}

func (c *dsmClient) listNetworks(ctx context.Context) []string {
	var data struct {
		Networks []struct {
			Name   string `json:"name"`
			Driver string `json:"driver"`
		} `json:"network"`
	}
	if err := c.call(ctx, "SYNO.Docker.Network", "1", "list", nil, &data); err != nil {
		return []string{}
	}
	seen := map[string]bool{"bridge": true, "host": true, "none": true, "null": true, "default": true}
	var out []string
	for _, n := range data.Networks {
		nm := strings.TrimSpace(n.Name)
		if nm == "" || seen[strings.ToLower(nm)] || seen[nm] {
			continue
		}
		seen[nm] = true
		out = append(out, nm)
	}
	sort.Strings(out)
	return out
}

// InspectCreateEnv 查询群晖设备上的自定义网络、命名数据卷、可用账号与常用目录入口。
func (a *Adapter) InspectCreateEnv(ctx context.Context) (*platform.HostCreateEnvInfo, error) {
	if a.dock != nil {
		return a.dock.InspectCreateEnv(ctx)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	out := &platform.HostCreateEnvInfo{
		CustomNetworks: a.dsmCli.listNetworks(ctx),
		Volumes:        a.collectDSMKnownNamedVolumes(ctx),
		Users:          []platform.HostUserItem{},
	}

	if shares, err := a.dsmCli.listSharedFolders(ctx); err == nil {
		for _, sh := range shares {
			if strings.EqualFold(sh.Name, "docker") {
				p := strings.TrimSpace(sh.Additional.RealPath)
				if p == "" {
					p = strings.TrimSpace(sh.Path)
				}
				if p != "" {
					out.SuggestedDirs = append(out.SuggestedDirs, platform.SuggestedComposeDir{
						Kind: "data_parent",
						Path: p,
					})
				}
			}
		}
	}
	return out, nil
}

// CheckHostPorts 检测群晖设备上的端口占用情况（SSH/Local 复用底层 /proc/net；纯 DSM WebAPI 合并全量容器端口与 TCP 并发探测，并按原生项目归属及容器名规则豁免自身正在运行的容器）。
func (a *Adapter) CheckHostPorts(ctx context.Context, candidatePorts []platform.PortBinding, exemptNames []string) (*platform.PortCheckResult, error) {
	if a.dock != nil {
		return a.dock.CheckHostPorts(ctx, candidatePorts, exemptNames)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}

	exemptSet := make(map[string]bool, len(exemptNames)+4)
	for _, n := range exemptNames {
		clean := strings.TrimPrefix(strings.TrimSpace(n), "/")
		if clean != "" {
			exemptSet[strings.ToLower(clean)] = true
		}
	}

	exemptIDSet := make(map[string]bool)
	addExemptCID := func(cid string) {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			return
		}
		exemptIDSet[cid] = true
		if sid := shortID(cid); sid != "-" {
			exemptIDSet[sid] = true
		}
	}
	if len(exemptSet) > 0 {
		if projs, pErr := a.listDSMProjectsCached(ctx); pErr == nil {
			for _, p := range projs {
				pNameLow := strings.ToLower(strings.TrimSpace(p.Name))
				pIDLow := strings.ToLower(strings.TrimSpace(p.ID))
				if (pNameLow != "" && exemptSet[pNameLow]) || (pIDLow != "" && exemptSet[pIDLow]) {
					if pNameLow != "" {
						exemptSet[pNameLow] = true
					}
					if pIDLow != "" {
						exemptSet[pIDLow] = true
					}
					for _, cid := range p.ContainerIDs {
						addExemptCID(cid)
					}
					if len(p.ContainerIDs) == 0 && strings.TrimSpace(p.ID) != "" {
						if det, dErr := a.dsmCli.GetProject(ctx, p.ID); dErr == nil && det != nil {
							for _, cid := range det.ContainerIDs {
								addExemptCID(cid)
							}
							for _, dc := range det.Containers {
								addExemptCID(dc.ID)
								if dn := strings.TrimPrefix(strings.TrimSpace(dc.Name), "/"); dn != "" {
									exemptSet[strings.ToLower(dn)] = true
								}
							}
						}
					}
				}
			}
		}
	}

	otherTCPUsed := make(map[int]bool)
	otherUDPUsed := make(map[int]bool)
	hostProbeTCP := make(map[int]bool)
	runningExemptTCP := make(map[int]bool)
	runningExemptUDP := make(map[int]bool)
	var selfExemptList []string
	seenSelfExempt := make(map[string]bool)

	containers, listErr := a.dsmCli.ListContainers(ctx)
	if listErr != nil {
		return nil, listErr
	}
	a.ensureContainerPortsCached(ctx, containers)
	for _, c := range containers {
		cProj := strings.ToLower(strings.TrimSpace(c.Label("com.docker.compose.project")))
		isExempt := exemptIDSet[c.ID] ||
			exemptIDSet[shortID(c.ID)] ||
			(cProj != "" && exemptSet[cProj]) ||
			docker.MatchesExemptContainerName(c.Name, exemptSet)
		isRunning := c.IsRunning()
		if !isRunning {
			// 仅统计运行中容器实际占用的端口，已停止冷备容器不占宿主机监听端口
			continue
		}

		var allPts []platform.PortBinding
		allPts = append(allPts, extractDSMPortItems(c.Ports)...)
		allPts = append(allPts, extractDSMPortItems(c.PortBindings)...)
		allPts = append(allPts, extractDSMPortItems(c.DockerPorts)...)
		allPts = append(allPts, a.lookupContainerAllPorts(c)...)
		for _, pt := range dedupRawPortBindings(allPts) {
			hp, pErr := strconv.Atoi(strings.TrimSpace(pt.HostPort))
			if pErr != nil || hp <= 0 || hp > 65535 {
				continue
			}
			proto := strings.ToLower(strings.TrimSpace(pt.Protocol))
			if proto == "" {
				proto = "tcp"
			}
			var protos []string
			if proto == "tcp_udp" || proto == "tcp/udp" {
				protos = []string{"tcp", "udp"}
			} else {
				protos = []string{proto}
			}
			for _, pr := range protos {
				if isExempt {
					if isRunning {
						if pr == "udp" {
							runningExemptUDP[hp] = true
						} else {
							runningExemptTCP[hp] = true
						}
						k := fmt.Sprintf("%d/%s", hp, pr)
						if !seenSelfExempt[k] {
							seenSelfExempt[k] = true
							selfExemptList = append(selfExemptList, k)
						}
					}
				} else {
					if pr == "udp" {
						otherUDPUsed[hp] = true
					} else {
						otherTCPUsed[hp] = true
					}
				}
			}
		}
	}

	// 对候选 TCP 端口补充一次快速并发连通探测，捕获宿主机非容器进程（如 DSM 5000/5001/80/443/22）占用
	hostAddr := ""
	rawDSMURL := strings.TrimSpace(a.dsmCli.cfg.URL)
	if rawDSMURL == "" {
		rawDSMURL = strings.TrimSpace(a.dsm.URL)
	}
	if rawDSMURL != "" && !strings.Contains(rawDSMURL, "://") {
		rawDSMURL = "http://" + rawDSMURL
	}
	if u, err := url.Parse(rawDSMURL); err == nil {
		hostAddr = u.Hostname()
	}
	if hostAddr != "" {
		var mu sync.Mutex
		var wg sync.WaitGroup
		probed := make(map[int]bool)
		for _, cp := range candidatePorts {
			hp, err := strconv.Atoi(strings.TrimSpace(cp.HostPort))
			proto := strings.ToLower(strings.TrimSpace(cp.Protocol))
			if err != nil || hp <= 0 || hp > 65535 || proto == "udp" || otherTCPUsed[hp] || runningExemptTCP[hp] || probed[hp] {
				continue
			}
			probed[hp] = true
			wg.Add(1)
			go func(port int) {
				defer wg.Done()
				conn, dErr := net.DialTimeout("tcp", net.JoinHostPort(hostAddr, strconv.Itoa(port)), 350*time.Millisecond)
				if dErr == nil {
					_ = conn.Close()
					mu.Lock()
					hostProbeTCP[port] = true
					mu.Unlock()
				}
			}(hp)
		}
		wg.Wait()
	}

	occupied := make(map[string]bool, len(candidatePorts)*2)
	for _, cp := range candidatePorts {
		hpStr := strings.TrimSpace(cp.HostPort)
		hp, err := strconv.Atoi(hpStr)
		if err != nil || hp <= 0 || hp > 65535 {
			continue
		}
		proto := strings.ToLower(strings.TrimSpace(cp.Protocol))
		if proto == "" {
			proto = "tcp"
		}
		used := false
		if proto == "udp" {
			used = !runningExemptUDP[hp] && otherUDPUsed[hp]
		} else {
			used = !runningExemptTCP[hp] && (otherTCPUsed[hp] || hostProbeTCP[hp])
		}
		occupied[fmt.Sprintf("%d/%s", hp, proto)] = used
		if used {
			occupied[hpStr] = true
		} else if _, exists := occupied[hpStr]; !exists {
			occupied[hpStr] = false
		}
	}

	allTCPSet := make(map[int]bool, len(otherTCPUsed)+len(hostProbeTCP))
	for p := range otherTCPUsed {
		if !runningExemptTCP[p] {
			allTCPSet[p] = true
		}
	}
	for p := range hostProbeTCP {
		if !runningExemptTCP[p] {
			allTCPSet[p] = true
		}
	}
	var allTCP, allUDP []int
	for p := range allTCPSet {
		allTCP = append(allTCP, p)
	}
	for p := range otherUDPUsed {
		if !runningExemptUDP[p] {
			allUDP = append(allUDP, p)
		}
	}
	sort.Ints(allTCP)
	sort.Ints(allUDP)

	return &platform.PortCheckResult{
		Occupied:        occupied,
		AllOccupiedTCP:  allTCP,
		AllOccupiedUDP:  allUDP,
		SelfExemptPorts: selfExemptList,
	}, nil
}

// CheckHostDirs 检查群晖目标机器上的目录或单文件路径是否存在。
func (a *Adapter) CheckHostDirs(ctx context.Context, paths []string) ([]platform.DirCheckItem, error) {
	if a.dock != nil {
		return a.dock.CheckHostDirs(ctx, paths)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	shares, shErr := a.dsmCli.listSharedFolders(ctx)
	if shErr != nil {
		// NOTE: FileStation 共享列表读取失败时降级返回空检查结果，不阻断容器创建。
		return []platform.DirCheckItem{}, nil
	}
	out := make([]platform.DirCheckItem, 0, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		sp, _, ok := resolveDSMSharePathWithShares(shares, p)
		if !ok || sp == "/" {
			// SYNO.FileStation 仅能访问群晖共享文件夹范围，对共享文件夹之外的宿主机系统路径（如 /var/run/docker.sock、/etc/localtime）无探测与建目录权限，不返回误报的 Exists=false。
			continue
		}
		exists, isDir, sErr := a.dsmCli.statDSMPath(ctx, sp)
		if sErr != nil {
			continue
		}
		out = append(out, platform.DirCheckItem{
			Path:   p,
			Exists: exists,
			IsFile: exists && !isDir,
		})
	}
	return out, nil
}

// EnsureHostDir 在群晖目标机器上创建指定目录（含中间父目录）。
func (a *Adapter) EnsureHostDir(ctx context.Context, dirPath string) error {
	if a.dock != nil {
		return a.dock.EnsureHostDir(ctx, dirPath)
	}
	if a.dsmCli == nil {
		return i18n.NewHostError("dsm.not_configured", nil)
	}
	sp, _, ok := a.dsmCli.resolveDSMSharePath(ctx, dirPath)
	if !ok || sp == "/" || strings.Count(strings.Trim(sp, "/"), "/") == 0 {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	parent := path.Dir(sp)
	base := path.Base(sp)
	if base == "" || base == "." || base == "/" {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	return a.dsmCli.createDSMFolder(ctx, parent, base)
}

type dsmDirOccupant struct {
	id               string
	label            string
	running          bool
	isStandalone     bool
	workDir          string
	workDirProtected bool
	mounts           []string
}

type dsmProjectWithDetail struct {
	summary dsmProject
	detail  *dsmProjectDetail
}

type dsmStandaloneWithDetail struct {
	summary dsmContainerListItem
	profile map[string]any
	details dsmContainerDetailed
	hasDet  bool
}

type dsmWorkloadSnapshot struct {
	projects   []dsmProjectWithDetail
	standalone []dsmStandaloneWithDetail
}

// fetchDSMWorkloadSnapshot 并发（上限 6 路）拉取 DSM 所有项目详情及未纳入项目的独立容器详情（非严格模式，仅供只读列表展示回退）。
func (a *Adapter) fetchDSMWorkloadSnapshot(ctx context.Context) dsmWorkloadSnapshot {
	snap, _ := a.fetchDSMWorkloadSnapshotStrict(ctx)
	return snap
}

// fetchDSMWorkloadSnapshotStrict 严格并发拉取 DSM 全部项目与独立容器详情；任一列表或详情接口出错立即返回错误（失败关闭，供破坏性删除与冲突预检使用）。
func (a *Adapter) fetchDSMWorkloadSnapshotStrict(ctx context.Context) (dsmWorkloadSnapshot, error) {
	var snap dsmWorkloadSnapshot
	if a.dsmCli == nil {
		return snap, i18n.NewHostError("dsm.not_configured", nil)
	}
	const maxConcurrency = 6

	handledContainers := make(map[string]bool)
	projs, err := a.dsmCli.ListProjects(ctx)
	if err != nil {
		return snap, err
	}
	if len(projs) > 0 {
		results := make([]dsmProjectWithDetail, len(projs))
		sem := make(chan struct{}, maxConcurrency)
		var wg sync.WaitGroup
		for idx, p := range projs {
			results[idx].summary = p
			wg.Add(1)
			go func(i int, pid string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				// NOTE: 单个群晖异常项目（如错误码 2105）拉取详情失败时必须跳过，仍保留 summary 参与路径保护，
				// 严禁因单个坏项目拖垮整台设备的删除预览、新建目录校验与清理流程。
				if det, gErr := a.dsmCli.GetProject(ctx, pid); gErr == nil {
					results[i].detail = det
				}
			}(idx, p.ID)
		}
		wg.Wait()
		snap.projects = results
		markHandled := func(id, rawName string) {
			if id = strings.TrimSpace(id); id != "" {
				handledContainers["id:"+id] = true
				if sid := shortID(id); sid != "-" {
					handledContainers["id:"+sid] = true
				}
			}
			if cn := strings.TrimPrefix(strings.TrimSpace(rawName), "/"); cn != "" {
				handledContainers["name:"+strings.ToLower(cn)] = true
				if stripped := stripTwelveHexRebuildPrefix(cn); stripped != "" {
					handledContainers["name:"+strings.ToLower(stripped)] = true
				}
			}
		}
		for _, r := range results {
			if r.detail == nil {
				continue
			}
			for _, cid := range r.detail.ContainerIDs {
				markHandled(cid, "")
			}
			for _, c := range r.detail.Containers {
				markHandled(c.ID, c.Name)
			}
		}
	}

	list, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return snap, err
	}
	if len(list) > 0 {
		var pending []dsmContainerListItem
		for _, c := range list {
			cn := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			if cn == "" {
				continue
			}
			if (c.ID != "" && (handledContainers["id:"+c.ID] || handledContainers["id:"+shortID(c.ID)])) ||
				handledContainers["name:"+strings.ToLower(cn)] {
				continue
			}
			if stripped := stripTwelveHexRebuildPrefix(cn); stripped != "" && handledContainers["name:"+strings.ToLower(stripped)] {
				continue
			}
			pending = append(pending, c)
		}
		if len(pending) > 0 {
			results := make([]dsmStandaloneWithDetail, len(pending))
			sem := make(chan struct{}, maxConcurrency)
			var wg sync.WaitGroup
			for idx, c := range pending {
				results[idx].summary = c
				cn := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
				wg.Add(1)
				go func(i int, name string) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					// NOTE: 单个无关独立容器详情读取失败时跳过，不阻断整机快照。
					if prof, det, dErr := a.dsmCli.GetContainerDetails(ctx, name); dErr == nil {
						results[i].profile = prof
						results[i].details = det
						results[i].hasDet = true
					}
				}(idx, cn)
			}
			wg.Wait()
			snap.standalone = results
		}
	}
	return snap, nil
}

func (a *Adapter) collectDSMKnownNamedVolumes(ctx context.Context) []string {
	if a.dsmCli == nil {
		return []string{}
	}
	snap := a.fetchDSMWorkloadSnapshot(ctx)
	seen := make(map[string]bool)
	var out []string
	addVol := func(vn string) {
		vn = strings.TrimSpace(vn)
		if vn == "" || seen[vn] || docker.IsAnonymousVolumeName(vn) {
			return
		}
		seen[vn] = true
		out = append(out, vn)
	}
	for _, pr := range snap.projects {
		det := pr.detail
		if det == nil {
			continue
		}
		for _, c := range det.Containers {
			for _, m := range c.Mounts {
				if strings.EqualFold(strings.TrimSpace(m.Type), "volume") {
					addVol(m.Name)
				}
			}
		}
		if strings.TrimSpace(det.Content) != "" {
			pName := strings.TrimSpace(det.Name)
			if pName == "" {
				pName = strings.TrimSpace(pr.summary.Name)
			}
			declVols, _, _ := docker.ParseComposeDeclaredResources([]byte(det.Content), det.Path, pName, nil)
			for _, dv := range declVols {
				addVol(dv.VolumeName)
			}
		}
	}
	for _, sc := range snap.standalone {
		if !sc.hasDet {
			continue
		}
		for _, m := range sc.details.Mounts {
			if strings.EqualFold(strings.TrimSpace(m.Type), "volume") {
				addVol(m.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (a *Adapter) collectDSMDirOccupants(ctx context.Context, shares []dsmShareEntry) []dsmDirOccupant {
	if a.dsmCli == nil {
		return nil
	}
	return a.collectDSMDirOccupantsFromSnapshot(ctx, shares, a.fetchDSMWorkloadSnapshot(ctx))
}

func (a *Adapter) collectDSMDirOccupantsFromSnapshot(ctx context.Context, shares []dsmShareEntry, snap dsmWorkloadSnapshot) []dsmDirOccupant {
	var out []dsmDirOccupant
	for _, pr := range snap.projects {
		p := pr.summary
		det := pr.detail
		pName := strings.TrimSpace(p.Name)
		running := strings.EqualFold(strings.TrimSpace(p.Status), "RUNNING") ||
			strings.EqualFold(strings.TrimSpace(p.Status), "PARTIALLY_RUNNING")
		_, normWork, workProt, _ := normalizeAndClassifyDSMPath(shares, p.Path)
		var mounts []string
		if det != nil {
			if pName == "" {
				pName = strings.TrimSpace(det.Name)
			}
			if normWork == "" && det.Path != "" {
				_, normWork, workProt, _ = normalizeAndClassifyDSMPath(shares, det.Path)
			}
			for _, c := range det.Containers {
				if c.State.Running || strings.EqualFold(c.State.Status, "running") {
					running = true
				}
				for _, m := range c.Mounts {
					if strings.EqualFold(strings.TrimSpace(m.Type), "bind") || m.Type == "" {
						if _, nm, _, _ := normalizeAndClassifyDSMRealHostPath(shares, m.Source); nm != "" && nm != "/etc/localtime" && nm != "/etc/timezone" {
							mounts = append(mounts, nm)
						}
					}
				}
			}
			if strings.TrimSpace(det.Content) != "" {
				var envMap map[string]string
				if normWork != "" && (strings.Contains(det.Content, "$") || strings.Contains(det.Content, "dkstore-env-source:")) {
					envMap, _, _ = a.inspectDSMProjectEnvFiles(ctx, normWork)
				}
				_, dBinds, _ := docker.ParseComposeDeclaredResources([]byte(det.Content), normWork, pName, envMap)
				for _, db := range dBinds {
					if _, nm, _, _ := normalizeAndClassifyDSMPath(shares, db.HostPath); nm != "" {
						mounts = append(mounts, nm)
					}
				}
			}
		}
		out = append(out, dsmDirOccupant{
			id:               p.ID,
			label:            pName,
			running:          running,
			workDir:          normWork,
			workDirProtected: workProt,
			mounts:           mounts,
		})
	}

	for _, sc := range snap.standalone {
		c := sc.summary
		cn := a.lookupContainerRealName(c)
		if sc.hasDet {
			if detName := strings.TrimPrefix(strings.TrimSpace(sc.details.Name), "/"); detName != "" {
				if stripped := stripComposeRecreateHashPrefix(detName); stripped != "" {
					cn = stripped
				} else {
					cn = detName
				}
			}
		}
		cProj := strings.TrimSpace(c.Label("com.docker.compose.project"))
		if cProj == "" && sc.hasDet {
			cProj = strings.TrimSpace(sc.details.Config.Labels["com.docker.compose.project"])
		}
		label := cProj
		if label == "" {
			label = cn
		}
		running := c.IsRunning()
		_, normWork, workProt, _ := normalizeAndClassifyDSMPath(shares, c.Label("com.docker.compose.project.working_dir"))
		var mounts []string
		if sc.hasDet {
			if normWork == "" {
				_, normWork, workProt, _ = normalizeAndClassifyDSMPath(shares, sc.details.Config.Labels["com.docker.compose.project.working_dir"])
			}
			for _, m := range sc.details.Mounts {
				if strings.EqualFold(strings.TrimSpace(m.Type), "bind") || m.Type == "" {
					if _, nm, _, _ := normalizeAndClassifyDSMRealHostPath(shares, m.Source); nm != "" && nm != "/etc/localtime" && nm != "/etc/timezone" {
						mounts = append(mounts, nm)
					}
				}
			}
			for _, vb := range extractDSMVolumes(sc.profile) {
				if _, nm, _, _ := normalizeAndClassifyDSMPath(shares, vb.HostPath); nm != "" && nm != "/etc/localtime" && nm != "/etc/timezone" {
					mounts = append(mounts, nm)
				}
			}
		}
		out = append(out, dsmDirOccupant{
			label:            label,
			running:          running,
			isStandalone:     cProj == "",
			workDir:          normWork,
			workDirProtected: workProt,
			mounts:           mounts,
		})
	}
	return out
}

func matchDSMDirOccupant(targetRealDir string, occupants []dsmDirOccupant, skipSelf func(oc dsmDirOccupant) bool) (owner string, state string) {
	normDir := platform.NormalizeHostPath(targetRealDir)
	if normDir == "" {
		return "", ""
	}
	var runOwners, stopOwners []string
	seenRun := make(map[string]bool)
	seenStop := make(map[string]bool)
	for _, oc := range occupants {
		if skipSelf != nil && skipSelf(oc) {
			continue
		}
		hit := false
		if oc.workDir != "" && !oc.workDirProtected && platform.IsSubPathOrSame(normDir, oc.workDir) {
			hit = true
		} else if oc.workDir != "" && oc.workDir == normDir {
			hit = true
		}
		if !hit {
			for _, mp := range oc.mounts {
				if platform.PathsOverlap(normDir, mp) {
					hit = true
					break
				}
			}
		}
		if !hit {
			continue
		}
		lbl := strings.TrimSpace(oc.label)
		if lbl == "" {
			lbl = "container"
		}
		if oc.running {
			if !seenRun[lbl] {
				seenRun[lbl] = true
				runOwners = append(runOwners, lbl)
			}
		} else {
			if !seenStop[lbl] {
				seenStop[lbl] = true
				stopOwners = append(stopOwners, lbl)
			}
		}
	}
	if len(runOwners) > 0 {
		return strings.Join(runOwners, ", "), "running"
	}
	if len(stopOwners) > 0 {
		return strings.Join(stopOwners, ", "), "stopped"
	}
	return "", ""
}

func (a *Adapter) listDSMHostDirsViaFileStation(ctx context.Context, dirPath string) (*platform.ComposeHostDirList, error) {
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	clean := path.Clean("/" + strings.TrimSpace(strings.ReplaceAll(dirPath, "\\", "/")))
	shares, err := a.dsmCli.listSharedFolders(ctx)
	if err != nil {
		return nil, err
	}
	// 根目录：按真实存储空间（如 /volume1）分组，或若已在 /volume1 下列出其中共享文件夹
	if clean == "/" || clean == "." {
		volSet := make(map[string]bool)
		var dirs []string
		for _, sh := range shares {
			rp := path.Clean(strings.TrimSpace(sh.Additional.RealPath))
			if strings.HasPrefix(rp, "/volume") {
				parts := strings.Split(strings.TrimPrefix(rp, "/"), "/")
				if len(parts) >= 1 && parts[0] != "" && !volSet[parts[0]] {
					volSet[parts[0]] = true
					dirs = append(dirs, parts[0])
				}
			} else if nm := strings.Trim(sh.Path, "/"); nm != "" && !volSet[nm] {
				volSet[nm] = true
				dirs = append(dirs, nm)
			}
		}
		sort.Strings(dirs)
		return &platform.ComposeHostDirList{
			Path:     "/",
			Dirs:     dirs,
			Writable: false,
		}, nil
	}

	// 若路径是存储空间根（如 /volume1），列出落在该存储空间上的全部共享文件夹；
	// 仅当确实命中了属于该存储空间的共享文件夹（len(dirs) > 0）时提前返回，避免将名为 /volumes 的共享文件夹误判为存储空间根。
	if strings.Count(strings.Trim(clean, "/"), "/") == 0 && strings.HasPrefix(clean, "/volume") {
		var dirs []string
		for _, sh := range shares {
			rp := path.Clean(strings.TrimSpace(sh.Additional.RealPath))
			if path.Dir(rp) == clean {
				dirs = append(dirs, path.Base(rp))
			}
		}
		if len(dirs) > 0 {
			sort.Strings(dirs)
			return &platform.ComposeHostDirList{
				Path:     clean,
				Dirs:     dirs,
				Writable: false,
			}, nil
		}
	}

	sp, rp, ok := resolveDSMSharePathWithShares(shares, clean)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	subs, err := a.dsmCli.listSubDirs(ctx, sp)
	for depth := 0; err != nil && depth < 6 && !isDSMSharedFolderRoot(sp); depth++ {
		var de *DSMError
		if !errors.As(err, &de) || (de.Code != 408 && de.Code != 401) {
			break
		}
		sp = path.Dir(sp)
		rp = path.Dir(rp)
		subs, err = a.dsmCli.listSubDirs(ctx, sp)
	}
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(subs))
	for _, s := range subs {
		dirs = append(dirs, s.Name)
	}
	sort.Strings(dirs)

	var entries []platform.ComposeDirEntry
	if len(dirs) > 0 {
		snap, snapErr := a.fetchDSMWorkloadSnapshotStrict(ctx)
		var occupants []dsmDirOccupant
		if snapErr == nil {
			occupants = a.collectDSMDirOccupantsFromSnapshot(ctx, shares, snap)
		}
		entries = make([]platform.ComposeDirEntry, len(dirs))
		var probeSharePaths []string
		probeIdxByShareDir := make(map[string]int)
		for i, d := range dirs {
			subReal := path.Join(rp, d)
			subShare := path.Join(sp, d)
			owner, st := matchDSMDirOccupant(subReal, occupants, nil)
			prot := isDSMSharedFolderRoot(subShare) || platform.IsProtectedHostPath(subReal)
			// 快照查询失败时失败关闭，禁止将任何目录标记为可删除
			canDel := snapErr == nil && !prot && owner == ""
			entries[i] = platform.ComposeDirEntry{
				Name:       d,
				InUseBy:    owner,
				InUseState: st,
				CanDelete:  canDel,
			}
			if canDel && len(probeIdxByShareDir) < 60 {
				probeIdxByShareDir[subShare] = i
				probeSharePaths = append(probeSharePaths,
					path.Join(subShare, "compose.yaml"),
					path.Join(subShare, "docker-compose.yml"),
					path.Join(subShare, "docker-compose.yaml"),
					path.Join(subShare, "compose.yml"),
					path.Join(subShare, ".env"),
				)
			}
		}
		if len(probeSharePaths) > 0 {
			existing := a.dsmCli.batchStatDSMPaths(ctx, probeSharePaths)
			for p, okEx := range existing {
				if !okEx {
					continue
				}
				parent := path.Dir(p)
				idx, has := probeIdxByShareDir[parent]
				if !has {
					continue
				}
				if path.Base(p) == ".env" {
					entries[idx].HasEnv = true
				} else {
					entries[idx].HasCompose = true
				}
			}
		}
	}

	return &platform.ComposeHostDirList{
		Path:     rp,
		Dirs:     dirs,
		Entries:  entries,
		Writable: true,
	}, nil
}

func (a *Adapter) createDSMHostDirViaFileStation(ctx context.Context, parentDir, name string) (string, error) {
	if a.dsmCli == nil {
		return "", i18n.NewHostError("dsm.not_configured", nil)
	}
	trimmed := strings.TrimSpace(name)
	if !transport.IsSafeDirSegment(trimmed) {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	sp, rp, ok := a.dsmCli.resolveDSMSharePath(ctx, parentDir)
	if !ok || sp == "/" {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	if err := a.dsmCli.createDSMFolder(ctx, sp, trimmed); err != nil {
		return "", err
	}
	return path.Join(rp, trimmed), nil
}

func (a *Adapter) checkDSMComposeSaveDirViaFileStation(
	ctx context.Context,
	appName string,
	project *platform.ProjectInfo,
	dirPath string,
	subFolder string,
) (*platform.ComposeDirCheckResult, error) {
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	cleanBase := path.Clean("/" + strings.TrimSpace(strings.ReplaceAll(dirPath, "\\", "/")))
	sub := strings.TrimSpace(subFolder)
	if sub != "" && !transport.IsSafeDirSegment(sub) {
		return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	targetDir := cleanBase
	if sub != "" && path.Base(cleanBase) != sub {
		targetDir = path.Join(cleanBase, sub)
	}

	shares, err := a.dsmCli.listSharedFolders(ctx)
	if err != nil {
		return nil, err
	}
	sp, rp, ok := resolveDSMSharePathWithShares(shares, targetDir)
	if !ok || sp == "/" {
		return &platform.ComposeDirCheckResult{
			TargetFile: path.Join(targetDir, "compose.yaml"),
			Writable:   false,
			ExistKind:  "none",
		}, nil
	}
	targetFile := path.Join(rp, "compose.yaml")

	effName := strings.TrimSpace(appName)
	if effName == "" && project != nil {
		effName = strings.TrimSpace(project.Name)
	}

	sameActiveProject := false
	snap, snapErr := a.fetchDSMWorkloadSnapshotStrict(ctx)
	if snapErr != nil {
		return nil, snapErr
	}
	occupants := a.collectDSMDirOccupantsFromSnapshot(ctx, shares, snap)
	owner, state := matchDSMDirOccupant(rp, occupants, func(oc dsmDirOccupant) bool {
		if project == nil {
			return false
		}
		if project.MigratingStandalone {
			return effName != "" && oc.isStandalone && strings.EqualFold(oc.label, effName)
		}
		if project.DSMProjectID != "" && oc.id == project.DSMProjectID {
			if oc.workDir == rp {
				sameActiveProject = true
			}
			return true
		}
		if effName != "" && strings.EqualFold(oc.label, effName) {
			if oc.workDir == rp {
				sameActiveProject = true
			}
			return true
		}
		return false
	})
	if owner != "" {
		kind := "other_stopped"
		if state == "running" {
			kind = "other_running"
		}
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   true,
			ExistKind:  kind,
			Owner:      owner,
		}, nil
	}
	if sameActiveProject {
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   true,
			ExistKind:  "same",
			HasCompose: true,
		}, nil
	}

	// 检测目录中是否存在此前已删除应用遗留的 compose.yaml / .env 及对应的孤立命名卷
	candFiles := []string{
		path.Join(sp, "compose.yaml"),
		path.Join(sp, "docker-compose.yml"),
		path.Join(sp, "docker-compose.yaml"),
		path.Join(sp, "compose.yml"),
		path.Join(sp, ".env"),
	}
	statMap := a.dsmCli.batchStatDSMPaths(ctx, candFiles)
	hasEnv := statMap[path.Join(sp, ".env")]
	actualComposeShare := ""
	for _, cf := range candFiles[:4] {
		if statMap[cf] {
			actualComposeShare = cf
			break
		}
	}
	hasCompose := actualComposeShare != ""
	if !hasCompose && !hasEnv {
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   true,
			ExistKind:  "none",
		}, nil
	}

	var envMap map[string]string
	if hasEnv {
		if eb, rErr := a.dsmCli.downloadDSMFile(ctx, path.Join(sp, ".env")); rErr == nil {
			envMap = docker.ParseDotEnv(eb)
		}
	}

	var fileDeclProj string
	var orphanVolumes []platform.DeleteFileItem
	if hasCompose {
		if yb, rErr := a.dsmCli.downloadDSMFile(ctx, actualComposeShare); rErr == nil && len(yb) > 0 {
			var doc struct {
				Name string `yaml:"name"`
			}
			if yaml.Unmarshal(yb, &doc) == nil {
				fileDeclProj = strings.TrimSpace(docker.ExpandEnv(doc.Name, envMap))
			}
			declVols, _, _ := docker.ParseComposeDeclaredResources(yb, rp, fileDeclProj, envMap)
			seenV := make(map[string]bool, len(declVols))
			for _, dv := range declVols {
				if dv.VolumeName == "" || seenV[dv.VolumeName] {
					continue
				}
				seenV[dv.VolumeName] = true
				reason := ""
				if dv.External {
					reason = "external_bind"
				}
				orphanVolumes = append(orphanVolumes, platform.DeleteFileItem{
					ID:            "volume:" + dv.VolumeName,
					Kind:          platform.DeleteFileVolume,
					Path:          dv.VolumeName,
					Target:        dv.Target,
					DefaultSelect: !dv.External,
					Protected:     false,
					Reason:        reason,
				})
			}
		}
	}

	if len(orphanVolumes) > 0 {
		refs := a.collectDSMExternalMountRefsFromSnapshot(ctx, shares, snap, "", "", false, nil)
		docker.ApplyMountReferenceProtection(orphanVolumes, refs)
		docker.SortDeleteFileItems(orphanVolumes)
	}

	existKind := "other_untracked"
	if effName != "" && (strings.EqualFold(fileDeclProj, effName) || strings.EqualFold(path.Base(rp), effName)) {
		existKind = "same"
	}

	return &platform.ComposeDirCheckResult{
		TargetFile:    targetFile,
		Writable:      true,
		ExistKind:     existKind,
		HasCompose:    hasCompose,
		HasEnv:        hasEnv,
		OrphanVolumes: orphanVolumes,
	}, nil
}

// CleanHostResidualDir 在群晖设备上安全清理未被任何项目或容器占用的残留子目录及其关联的孤立命名数据卷。
func (a *Adapter) CleanHostResidualDir(ctx context.Context, dirPath string, volumeNames []string) (*platform.DeleteAppResult, error) {
	if a.dock != nil {
		return a.dock.CleanHostResidualDir(ctx, dirPath, volumeNames)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	shares, err := a.dsmCli.listSharedFolders(ctx)
	if err != nil {
		return nil, err
	}
	sp, normDir, prot, _ := normalizeAndClassifyDSMPath(shares, dirPath)
	if sp == "" || prot || isDSMSharedFolderRoot(sp) {
		return nil, i18n.NewEngineError(i18n.MsgCleanDirProtected)
	}

	snap, snapErr := a.fetchDSMWorkloadSnapshotStrict(ctx)
	if snapErr != nil {
		return nil, snapErr
	}
	occupants := a.collectDSMDirOccupantsFromSnapshot(ctx, shares, snap)
	if owner, _ := matchDSMDirOccupant(normDir, occupants, nil); owner != "" {
		return nil, i18n.NewEngineError(i18n.MsgCleanDirInUse, owner)
	}

	res := &platform.DeleteAppResult{}
	if len(volumeNames) > 0 {
		refs := a.collectDSMExternalMountRefsFromSnapshot(ctx, shares, snap, "", "", false, nil)
		volItems := make([]platform.DeleteFileItem, 0, len(volumeNames))
		seenV := make(map[string]bool, len(volumeNames))
		for _, rawV := range volumeNames {
			vn := strings.TrimSpace(rawV)
			if vn == "" || seenV[vn] {
				continue
			}
			seenV[vn] = true
			volItems = append(volItems, platform.DeleteFileItem{
				ID:            "volume:" + vn,
				Kind:          platform.DeleteFileVolume,
				Path:          vn,
				DefaultSelect: true,
			})
		}
		docker.ApplyMountReferenceProtection(volItems, refs)

		var cleanableVols []platform.DeleteFileItem
		var cleanableVolNames []string
		for _, it := range volItems {
			if it.Protected {
				reason := strings.Join(it.ReferencedBy, ", ")
				res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
					ID:     it.ID,
					Kind:   platform.DeleteFileVolume,
					Path:   it.Path,
					Reason: reason,
				})
				res.Warnings = append(res.Warnings, fmt.Sprintf("volume %s referenced by %s", it.Path, reason))
				continue
			}
			cleanableVols = append(cleanableVols, it)
			cleanableVolNames = append(cleanableVolNames, it.Path)
		}
		if len(cleanableVolNames) > 0 {
			if vErr := a.dsmCli.cleanOrphanVolumes(ctx, sp, cleanableVolNames); vErr != nil {
				reason := biErr(vErr)
				for _, it := range cleanableVols {
					res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
						ID:     it.ID,
						Kind:   platform.DeleteFileVolume,
						Path:   it.Path,
						Reason: reason,
					})
					res.Warnings = append(res.Warnings, fmt.Sprintf("volume %s: %s", it.Path, reason))
				}
			} else {
				res.RemovedFiles += len(cleanableVols)
			}
		}
	}

	if dErr := a.dsmCli.deleteDSMSharePathRecursive(ctx, sp); dErr != nil {
		reason := biErr(dErr)
		res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
			ID:     "project_dir:" + normDir,
			Kind:   platform.DeleteFileProjectDir,
			Path:   normDir,
			Reason: reason,
		})
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %s", normDir, reason))
		return res, nil
	}
	res.RemovedFiles++
	return res, nil
}

// CreateComposeProject 在群晖设备上新建 Compose 项目（SSH/Local 走底层文件原子写入 + Compose 流式创建；纯 DSM WebAPI 走 SYNO.Docker.Project create + build_stream）。
func (a *Adapter) CreateComposeProject(
	ctx context.Context,
	req platform.CreateProjectRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	if a.dock != nil {
		res, err := a.dock.CreateComposeProject(ctx, req, onProgress)
		if err == nil {
			a.invalidateProjectCache()
		}
		return res, err
	}
	if a.dsmCli == nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}
	if _, err := docker.ValidateComposeYAML(req.Content); err != nil {
		return nil, err
	}
	projName := strings.TrimSpace(req.ProjectName)
	if !docker.IsValidCreateEntityName(projName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	rawDir := strings.TrimSpace(req.ComposePath)
	if strings.HasSuffix(strings.ToLower(rawDir), ".yaml") || strings.HasSuffix(strings.ToLower(rawDir), ".yml") {
		rawDir = path.Dir(strings.ReplaceAll(rawDir, "\\", "/"))
	}
	sharePath, realPath, ok := a.dsmCli.resolveDSMSharePath(ctx, rawDir)
	if !ok || sharePath == "/" {
		return nil, i18n.NewEngineError(i18n.MsgCreateMissingPath)
	}

	projs, lErr := a.dsmCli.ListProjects(ctx)
	if lErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(lErr)}
	}
	normProjName := docker.NormalizeComposeProjectPrefix(projName)
	for _, p := range projs {
		if matchesDSMLifecycleProject(strings.TrimSpace(p.Name), projName, normProjName) {
			return nil, i18n.NewEngineError(i18n.MsgCreateNameExists, projName)
		}
	}
	liveContainers, cListErr := a.dsmCli.ListContainers(ctx)
	if cListErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(cListErr)}
	}
	for _, c := range liveContainers {
		if matchesDSMLifecycleProject(strings.TrimSpace(c.Label("com.docker.compose.project")), projName, normProjName) {
			return nil, i18n.NewEngineError(i18n.MsgCreateNameExists, projName)
		}
	}
	chk, cErr := a.checkDSMComposeSaveDirViaFileStation(ctx, "", nil, realPath, "")
	if cErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(cErr)}
	}
	if chk != nil && (chk.ExistKind == "other_running" || (req.CleanResiduals && chk.ExistKind == "other_stopped")) {
		return nil, i18n.NewEngineError(i18n.MsgComposeTargetInUse, chk.Owner)
	}
	// 先验后破：在执行 CleanResiduals 破坏性清理前校验自定义 EnvPath 合法性与群晖共享目录归属
	var precheckShares []dsmShareEntry
	if req.EnvContent != nil && strings.TrimSpace(req.EnvPath) != "" {
		cleanEnv, vErr := transport.ValidateFullWriteFilePath(req.EnvPath)
		if vErr != nil {
			return nil, vErr
		}
		shares, shErr := a.dsmCli.listSharedFolders(ctx)
		if shErr != nil {
			return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(shErr)}
		}
		precheckShares = shares
		sp, _, envOk := resolveDSMSharePathWithShares(shares, cleanEnv)
		if !envOk || sp == "/" || path.Dir(sp) == "/" || path.Dir(sp) == "." {
			return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
	}

	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Creating DSM Container Manager project",
		Percent:    0,
		LogChunk:   fmt.Sprintf("==> Creating DSM Project %s at %s ...\r\n", projName, realPath),
	})

	if req.CleanResiduals {
		emit(platform.PullProgress{
			Phase:      "precheck",
			StatusText: "Cleaning residual files and orphan volumes",
			Percent:    1,
			LogChunk:   "Cleaning residual files and orphan volumes before clean install...\r\n",
		})
		shares := precheckShares
		if len(shares) == 0 {
			var shErr error
			shares, shErr = a.dsmCli.listSharedFolders(ctx)
			if shErr != nil {
				return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(shErr)}
			}
		}
		if len(req.CleanVolumeNames) > 0 {
			refs, refErr := a.collectDSMExternalMountRefsStrict(ctx, shares, "", "", false, nil)
			if refErr != nil {
				return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(refErr)}
			}
			volItems := make([]platform.DeleteFileItem, 0, len(req.CleanVolumeNames))
			seenV := make(map[string]bool, len(req.CleanVolumeNames))
			for _, rawV := range req.CleanVolumeNames {
				vn := strings.TrimSpace(rawV)
				if vn == "" || seenV[vn] {
					continue
				}
				seenV[vn] = true
				volItems = append(volItems, platform.DeleteFileItem{
					ID:            "volume:" + vn,
					Kind:          platform.DeleteFileVolume,
					Path:          vn,
					DefaultSelect: true,
				})
			}
			docker.ApplyMountReferenceProtection(volItems, refs)
			var cleanVols []string
			for _, it := range volItems {
				if !it.Protected {
					cleanVols = append(cleanVols, it.Path)
				}
			}
			if len(cleanVols) > 0 {
				_ = a.dsmCli.cleanOrphanVolumes(ctx, sharePath, cleanVols)
			}
		}
		if !isDSMSharedFolderRoot(sharePath) && !platform.IsProtectedHostPath(realPath) {
			_ = a.dsmCli.deleteDSMSharePathRecursive(ctx, sharePath)
		} else {
			for _, fn := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml", ".env"} {
				fp := path.Join(sharePath, fn)
				if !isDSMSharedFolderRoot(fp) {
					_ = a.dsmCli.deleteDSMSharePathRecursive(ctx, fp)
				}
			}
		}
	}

	// NOTE: 共享文件夹根目录或已存在目录直接跳过 EnsureHostDir，避免 EnsureHostDir 拒绝根目录导致合法新建失败。
	if !isDSMSharedFolderRoot(sharePath) {
		if exists, isDir, _ := a.dsmCli.statDSMPath(ctx, sharePath); !exists || !isDir {
			if err := a.EnsureHostDir(ctx, realPath); err != nil {
				return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
			}
		}
	}
	if req.CleanResiduals {
		var preEnv map[string]string
		if req.EnvContent != nil {
			preEnv = docker.ParseDotEnv([]byte(*req.EnvContent))
		}
		_, declBinds, _ := docker.ParseComposeDeclaredResources([]byte(req.Content), realPath, projName, preEnv)
		for _, db := range declBinds {
			if db.HostPath != "" && db.HostPath != realPath && platform.IsSubPathOrSame(realPath, db.HostPath) {
				_ = a.EnsureHostDir(ctx, db.HostPath)
			}
		}
	}

	// 若保留旧目录且已有 compose.yaml，尽力备份以便创建失败时还原（备份读取失败不硬拦新建，但仅在确认原文件不存在时回滚才删除）
	composeSharePath := path.Join(sharePath, "compose.yaml")
	var origComposeBackup []byte
	hadOrigCompose := false
	origComposeAbsent := req.CleanResiduals
	if !req.CleanResiduals {
		if b, rErr := a.dsmCli.downloadDSMFile(ctx, composeSharePath); rErr == nil {
			origComposeBackup = b
			hadOrigCompose = true
		} else if transport.IsNotExistError(rErr) {
			origComposeAbsent = true
		}
	}
	restoreComposeFile := func(rctx context.Context) {
		if hadOrigCompose {
			_ = a.dsmCli.uploadDSMFile(rctx, sharePath, "compose.yaml", origComposeBackup)
		} else if origComposeAbsent && !isDSMSharedFolderRoot(composeSharePath) {
			_ = a.dsmCli.deleteDSMSharePathRecursive(rctx, composeSharePath)
		}
	}

	envBackup, envErr := a.writeDSMProjectEnvWithBackup(ctx, realPath, req.EnvPath, req.EnvContent)
	if envErr != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(envErr)}
	}
	var envBytes []byte
	if req.EnvContent != nil {
		envBytes = []byte(*req.EnvContent)
	} else {
		_, existingEnvStr := a.resolveDSMProjectEnvFileAndContent(ctx, realPath)
		if existingEnvStr != "" {
			envBytes = []byte(existingEnvStr)
		}
	}
	if len(req.RegistryAuths) > 0 {
		if pErr := a.prePullDSMProjectAuthenticatedImages(ctx, req.Content, envBytes, req.RegistryAuths, onProgress); pErr != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			a.rollbackDSMProjectEnv(rctx, envBackup)
			cancel()
			return nil, pErr
		}
	}

	var crData struct {
		ID string `json:"id"`
	}
	if err := a.dsmCli.call(ctx, "SYNO.Docker.Project", "1", "create", map[string]string{
		"name":                  jsonParam(projName),
		"share_path":            jsonParam(sharePath),
		"content":               jsonParam(req.Content),
		"service_portal_enable": "false",
	}, &crData); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		restoreComposeFile(rctx)
		a.rollbackDSMProjectEnv(rctx, envBackup)
		cancel()
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}

	projectID := strings.TrimSpace(crData.ID)
	if projectID == "" {
		if projs, lErr := a.dsmCli.ListProjects(ctx); lErr == nil {
			for _, p := range projs {
				if strings.EqualFold(strings.TrimSpace(p.Name), projName) {
					projectID = p.ID
					break
				}
			}
		}
	}
	if projectID == "" {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		restoreComposeFile(rctx)
		a.rollbackDSMProjectEnv(rctx, envBackup)
		cancel()
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: "DSM Project created without ID"}
	}

	parser := platform.NewComposeStreamParserWithSizes(req.LayerSizes)
	emit(platform.PullProgress{
		Phase:      "pulling",
		StatusText: "Pulling images and building DSM project",
		Percent:    5,
		LogChunk:   "Starting DSM native Compose build_stream...\r\n",
	})
	if err := a.dsmCli.buildProjectWithStream(ctx, projectID, func(chunk string) {
		emit(parser.Feed(chunk))
	}); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		_ = a.dsmCli.CleanAndDeleteProject(rctx, projectID)
		restoreComposeFile(rctx)
		a.rollbackDSMProjectEnv(rctx, envBackup)
		cancel()
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}
	parser.FlushEmit(emit)

	if !req.StartAfter {
		_ = a.dsmCli.StopProject(ctx, projectID)
	}

	// NOTE: build_stream 已成功，绝不因事后单次 GetProject 元数据同步延迟或 profiles 空容器销毁刚建好的项目。
	a.invalidateProjectCache()
	var firstCID, firstImgID, firstState string
	if det, gErr := a.dsmCli.GetProject(ctx, projectID); gErr == nil && det != nil && len(det.Containers) > 0 {
		firstCID = det.Containers[0].ID
		firstImgID = det.Containers[0].Image
		firstState = strings.TrimSpace(det.Containers[0].State.Status)
		if firstState == "" {
			if det.Containers[0].State.Running {
				firstState = "running"
			} else {
				firstState = "stopped"
			}
		}
	} else if req.StartAfter {
		firstState = "running"
	} else {
		firstState = "stopped"
	}

	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "DSM Compose project created",
		Percent:    100,
		LogChunk:   "DSM Compose project created.\r\n",
	})
	return &platform.UpdateResult{
		NewImageID:     firstImgID,
		NewContainerID: firstCID,
		ContainerState: firstState,
		ComposePath:    path.Join(realPath, "compose.yaml"),
	}, nil
}

// MigrateStandaloneToCompose 将群晖上已有独立单容器原位迁移为 Compose 项目（保留原数据卷与挂载目录，创建失败时自动恢复原单容器）。
func (a *Adapter) MigrateStandaloneToCompose(
	ctx context.Context,
	containerName string,
	req platform.CreateProjectRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	if a.dock != nil {
		res, err := a.dock.MigrateStandaloneToCompose(ctx, containerName, req, onProgress)
		if err == nil {
			a.invalidateProjectCache()
		}
		return res, err
	}
	if a.dsmCli == nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}
	// 1. 在停止和删除原单容器前，先完成全部 YAML、项目名、共享文件夹路径、同名项目冲突、存放目录占用及镜像预拉取校验
	svcImgs, err := docker.ValidateComposeYAML(req.Content)
	if err != nil {
		return nil, err
	}
	projName := strings.TrimSpace(req.ProjectName)
	if !docker.IsValidCreateEntityName(projName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	rawDir := strings.TrimSpace(req.ComposePath)
	if strings.HasSuffix(strings.ToLower(rawDir), ".yaml") || strings.HasSuffix(strings.ToLower(rawDir), ".yml") {
		rawDir = path.Dir(strings.ReplaceAll(rawDir, "\\", "/"))
	}
	shares, shErr := a.dsmCli.listSharedFolders(ctx)
	if shErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(shErr)}
	}
	sharePath, realPath, ok := resolveDSMSharePathWithShares(shares, rawDir)
	if !ok || sharePath == "/" {
		return nil, i18n.NewEngineError(i18n.MsgCreateMissingPath)
	}
	envSharePath := path.Join(sharePath, ".env")
	if strings.TrimSpace(req.EnvPath) != "" {
		cleanEnv, vErr := transport.ValidateFullWriteFilePath(req.EnvPath)
		if vErr != nil {
			return nil, vErr
		}
		sp, _, envOk := resolveDSMSharePathWithShares(shares, cleanEnv)
		if !envOk || sp == "/" || path.Dir(sp) == "/" || path.Dir(sp) == "." {
			return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
		envSharePath = sp
	}
	// 迁移既有单容器时强制禁止整目录清理残留，防止误删原单容器挂载数据
	req.CleanResiduals = false
	req.CleanVolumeNames = nil

	projs, lErr := a.dsmCli.ListProjects(ctx)
	if lErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(lErr)}
	}
	normProjName := docker.NormalizeComposeProjectPrefix(projName)
	for _, p := range projs {
		if matchesDSMLifecycleProject(strings.TrimSpace(p.Name), projName, normProjName) {
			return nil, i18n.NewEngineError(i18n.MsgCreateNameExists, projName)
		}
	}

	origAppName := strings.TrimPrefix(strings.TrimSpace(containerName), "/")
	cName := origAppName
	liveContainers, cListErr := a.dsmCli.ListContainers(ctx)
	if cListErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(cListErr)}
	}
	var matchedContainer *dsmContainerListItem
	matchedExact := false
	for i := range liveContainers {
		c := &liveContainers[i]
		if matchesDSMLifecycleProject(strings.TrimSpace(c.Label("com.docker.compose.project")), projName, normProjName) {
			return nil, i18n.NewEngineError(i18n.MsgCreateNameExists, projName)
		}
		// 兼容 <12hex>_ 重建前缀，优先保留精确名称匹配，避免被后续前缀容器覆盖
		if matchesDSMLifecycleContainerName(c.Name, origAppName) {
			realCN := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			isExact := strings.EqualFold(realCN, origAppName)
			if matchedContainer == nil || (isExact && !matchedExact) {
				matchedContainer = c
				matchedExact = isExact
			}
		}
	}
	if matchedContainer != nil {
		if matchedContainer.IsPackage || matchedContainer.Label("dkstore.self") == "true" {
			return nil, &platform.UpdateError{
				Code:    "vendor_managed_readonly",
				Message: bi("受保护的系统套件或 DKStore 自身容器不允许迁移", "protected vendor-managed or DKStore self container cannot be migrated"),
			}
		}
		if strings.TrimSpace(matchedContainer.Label("com.docker.compose.project")) != "" {
			return nil, &platform.UpdateError{
				Code:    "precheck_failed",
				Message: bi("目标容器已属于 Compose 项目，无需迁移", "target container already belongs to a Compose project"),
			}
		}
		if realCN := strings.TrimPrefix(strings.TrimSpace(matchedContainer.Name), "/"); realCN != "" {
			cName = realCN
		}
	}
	chk, cErr := a.checkDSMComposeSaveDirViaFileStation(ctx, origAppName, &platform.ProjectInfo{Name: origAppName, MigratingStandalone: true}, realPath, "")
	if cErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(cErr)}
	}
	if chk != nil && chk.ExistKind == "other_running" {
		return nil, i18n.NewEngineError(i18n.MsgComposeTargetInUse, chk.Owner)
	}

	origProfile, origDet, err := a.dsmCli.GetContainerDetails(ctx, cName)
	if err != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(err)}
	}
	if origProfile == nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: "empty container profile for " + cName}
	}
	wasRunning := origDet.State.Running
	backupProfile := cloneProfile(origProfile)
	if hasDSMExtraEngineBindMount(origProfile, origDet) {
		var shareSupportedVols []platform.VolumeBinding
		for _, v := range mergeDSMStandaloneVolumes(shares, origProfile, origDet) {
			hp := strings.TrimSpace(v.HostPath)
			if !strings.HasPrefix(hp, "/") {
				continue
			}
			if sp, _, vOk := resolveDSMSharePathWithShares(shares, hp); vOk && sp != "" && sp != "/" {
				shareSupportedVols = append(shareSupportedVols, v)
			}
		}
		if len(shareSupportedVols) > 0 {
			applyDSMVolumesToProfileWithShares(shares, backupProfile, shareSupportedVols)
		}
	}

	// 预先拉取所有已解析的服务镜像，确保网络失败、401/404 等拉取异常不会触碰正在运行的原容器
	var preEnvMap map[string]string
	if req.EnvContent != nil {
		preEnvMap = docker.ParseDotEnv([]byte(*req.EnvContent))
	} else if eb, dErr := a.dsmCli.downloadDSMFile(ctx, envSharePath); dErr == nil {
		preEnvMap = docker.ParseDotEnv(eb)
	}
	localImgs, _ := a.dsmCli.ListImages(ctx)
	seenPull := make(map[string]bool)
	for _, rawTpl := range svcImgs {
		resolved := strings.TrimSpace(docker.ExpandEnv(rawTpl, preEnvMap))
		if resolved == "" || strings.Contains(resolved, "$") || seenPull[resolved] {
			continue
		}
		seenPull[resolved] = true
		repo, tag := splitDSMRepoTag(resolved)
		if len(localImgs) > 0 && findImageID(localImgs, repo, tag) != "" {
			// 本地已有该镜像，跳过预拉取以支持本地构建镜像与离线 NAS 迁移
			continue
		}
		authUser, authPass := decodeRegistryAuth(strings.TrimSpace(req.RegistryAuths[resolved]))
		if authUser != "" {
			regURL, _ := splitDSMRegistryAndRepo(repo)
			a.dsmCli.ensureRegistryRegistered(ctx, regURL)
		}
		if pErr := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); pErr != nil {
			return nil, &platform.UpdateError{
				Code:    "pull_failed",
				Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(pErr)),
			}
		}
	}

	if wasRunning {
		if err := a.dsmCli.StopContainer(ctx, cName); err != nil {
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
		}
	}
	if err := a.dsmCli.DeleteContainer(ctx, cName); err != nil {
		if wasRunning {
			_ = a.dsmCli.StartContainer(ctx, cName)
		}
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}

	// 上方已完成本地镜像命中检查与缺失镜像预拉取，清空 RegistryAuths 防止 CreateComposeProject 在停删原容器后强行二次联网拉取
	req.RegistryAuths = nil
	res, createErr := a.CreateComposeProject(ctx, req, onProgress)
	if createErr != nil {
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dsmDefaultTimeout)
		rErr := a.dsmCli.CreateContainer(restoreCtx, backupProfile, wasRunning)
		cancel()
		var restoreNote string
		if rErr != nil {
			restoreNote = " | " + bi(
				"恢复原容器失败，请在 Container Manager 中手动检查："+i18n.LocalizeErr(i18n.ZhCN, rErr),
				"failed to restore original container, please check in Container Manager: "+i18n.LocalizeErr(i18n.EnUS, rErr),
			)
		} else {
			restoreNote = " | " + bi("已自动恢复原容器", "original container restored")
		}
		var ue *platform.UpdateError
		if errors.As(createErr, &ue) {
			return nil, &platform.UpdateError{Code: ue.Code, Message: ue.Message + restoreNote}
		}
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(createErr) + restoreNote}
	}
	return res, nil
}

func hasAnyDSMHostBindPath(vols []platform.VolumeBinding) bool {
	for _, v := range vols {
		if strings.HasPrefix(strings.TrimSpace(v.HostPath), "/") {
			return true
		}
	}
	return false
}

func applyDSMVolumesToProfileWithShares(shares []dsmShareEntry, prof map[string]any, vols []platform.VolumeBinding) {
	items := make([]map[string]any, 0, len(vols))
	for _, v := range vols {
		hp := strings.TrimSpace(v.HostPath)
		cp := strings.TrimSpace(v.ContainerPath)
		if hp == "" || cp == "" {
			continue
		}
		if len(shares) > 0 && strings.HasPrefix(hp, "/volume") {
			if sp, _, ok := resolveDSMSharePathWithShares(shares, hp); ok && sp != "/" {
				hp = sp
			}
		}
		mode := strings.ToLower(strings.TrimSpace(v.Mode))
		if mode != "ro" {
			mode = "rw"
		}
		items = append(items, map[string]any{
			"host_volume_file": hp,
			"mount_point":      cp,
			"type":             mode,
		})
	}
	prof["volume_bindings"] = items
}

func (a *Adapter) applyDSMVolumesToProfile(ctx context.Context, prof map[string]any, vols []platform.VolumeBinding) {
	items := make([]map[string]any, 0, len(vols))
	for _, v := range vols {
		hp := strings.TrimSpace(v.HostPath)
		cp := strings.TrimSpace(v.ContainerPath)
		if hp == "" || cp == "" {
			continue
		}
		if a.dsmCli != nil && strings.HasPrefix(hp, "/volume") {
			if sp, _, ok := a.dsmCli.resolveDSMSharePath(ctx, hp); ok && sp != "/" {
				hp = sp
			}
		}
		mode := strings.ToLower(strings.TrimSpace(v.Mode))
		if mode != "ro" {
			mode = "rw"
		}
		items = append(items, map[string]any{
			"host_volume_file": hp,
			"mount_point":      cp,
			"type":             mode,
		})
	}
	prof["volume_bindings"] = items
}

func applyDSMRuntimeFieldsToProfile(prof map[string]any, networkMode *string, restartPolicy *string, privileged *bool) {
	if networkMode != nil {
		nm := strings.TrimSpace(*networkMode)
		if nm == "" || nm == "default" {
			nm = "bridge"
		}
		isHost := strings.EqualFold(nm, "host")
		prof["is_host_network"] = isHost
		prof["use_host_network"] = isHost
		prof["network_mode"] = nm
		if isHost {
			prof["network"] = []map[string]any{{"driver": "host", "name": "host"}}
			prof["port_bindings"] = []map[string]any{}
		} else if strings.EqualFold(nm, "none") {
			prof["network"] = []map[string]any{}
			prof["port_bindings"] = []map[string]any{}
		} else {
			drv := "bridge"
			prof["network"] = []map[string]any{{"driver": drv, "name": nm}}
		}
	}
	if restartPolicy != nil {
		rp := strings.TrimSpace(*restartPolicy)
		enable := rp != "" && rp != "no"
		prof["enable_restart_policy"] = enable
	}
	if privileged != nil {
		prof["is_privilege"] = *privileged
	}
}

func dsmStandaloneParamUnsupportedErr() *platform.UpdateError {
	return &platform.UpdateError{
		Code: "dsm_standalone_param_unsupported",
		Message: bi(
			"群晖免 SSH 独立单容器不支持命名数据卷、非共享文件夹系统挂载、硬件直通或自定义运行用户/内核权限等参数，请一键切换为 Compose 项目模式运行",
			"Synology SSH-free standalone containers do not support named volumes, non-shared-folder bind mounts, hardware devices, or custom user/capabilities; please switch to Compose Project mode",
		),
	}
}

func validateDSMStandaloneSupported(
	shares []dsmShareEntry,
	requireShares bool,
	vols []platform.VolumeBinding,
	devs []platform.DeviceBinding,
	user string,
	capAdd []string,
	hostname string,
	extraHosts []string,
	networkMode string,
) error {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(networkMode)), "container:") {
		return dsmStandaloneParamUnsupportedErr()
	}
	if len(devs) > 0 || strings.TrimSpace(user) != "" || len(capAdd) > 0 || strings.TrimSpace(hostname) != "" || len(extraHosts) > 0 {
		return dsmStandaloneParamUnsupportedErr()
	}
	for _, v := range vols {
		hp := strings.TrimSpace(v.HostPath)
		cp := strings.TrimSpace(v.ContainerPath)
		if hp == "" && cp == "" {
			continue
		}
		if !strings.HasPrefix(hp, "/") {
			return dsmStandaloneParamUnsupportedErr()
		}
		if requireShares || len(shares) > 0 {
			if len(shares) == 0 {
				return dsmStandaloneParamUnsupportedErr()
			}
			sp, _, ok := resolveDSMSharePathWithShares(shares, hp)
			if !ok || sp == "" || sp == "/" {
				return dsmStandaloneParamUnsupportedErr()
			}
		}
	}
	return nil
}

// CreateStandaloneContainer 在群晖设备上新建独立单容器（SSH/Local 走 Engine API；纯 DSM WebAPI 走 PullImage + CreateContainer）。
func (a *Adapter) CreateStandaloneContainer(
	ctx context.Context,
	req platform.CreateStandaloneRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	if a.dock != nil {
		return a.dock.CreateStandaloneContainer(ctx, req, onProgress)
	}
	if a.dsmCli == nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}
	cName := strings.TrimPrefix(strings.TrimSpace(req.ContainerName), "/")
	if !docker.IsValidCreateEntityName(cName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	imgRef := strings.TrimSpace(req.ImageRef)
	if imgRef == "" {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing image")
	}
	needShares := hasAnyDSMHostBindPath(req.Volumes)
	var shares []dsmShareEntry
	if needShares {
		var shErr error
		shares, shErr = a.dsmCli.listSharedFolders(ctx)
		if shErr != nil {
			return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(shErr)}
		}
	}
	if err := validateDSMStandaloneSupported(shares, needShares, req.Volumes, req.Devices, req.User, req.CapAdd, req.Hostname, req.ExtraHosts, req.NetworkMode); err != nil {
		return nil, err
	}

	containers, listErr := a.dsmCli.ListContainers(ctx)
	if listErr != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(listErr)}
	}
	for _, c := range containers {
		raw := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if strings.EqualFold(raw, cName) || strings.EqualFold(stripTwelveHexRebuildPrefix(raw), cName) {
			return nil, i18n.NewEngineError(i18n.MsgCreateNameExists, cName)
		}
	}

	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	repo, tag := splitDSMRepoTag(imgRef)
	authUser, authPass := decodeRegistryAuth(req.RegistryAuthB64)

	if err := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); err != nil {
		return nil, &platform.UpdateError{
			Code:    "pull_failed",
			Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(err)),
		}
	}

	emit(platform.PullProgress{
		Phase:      "recreating",
		StatusText: "Creating standalone container via DSM WebAPI",
		Percent:    90,
		LogChunk:   fmt.Sprintf("Creating standalone container %s via DSM WebAPI...\r\n", cName),
	})

	prof := map[string]any{
		"name":  cName,
		"image": imgRef,
	}
	applyDSMEnvToProfile(prof, req.Env)
	applyDSMPortsToProfile(prof, req.Ports)
	a.applyDSMVolumesToProfile(ctx, prof, req.Volumes)
	nm := req.NetworkMode
	rp := req.RestartPolicy
	priv := req.Privileged
	applyDSMRuntimeFieldsToProfile(prof, &nm, &rp, &priv)
	if len(req.Cmd) > 0 {
		prof["cmd"] = joinDSMShellArgs(req.Cmd)
	}

	if err := a.dsmCli.CreateContainer(ctx, prof, req.StartAfter); err != nil {
		if req.StartAfter {
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = a.dsmCli.DeleteContainer(cleanCtx, cName)
			cancel()
		}
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: biErr(err),
		}
	}

	var foundID, foundImgID, foundState string
	if containers, lErr := a.dsmCli.ListContainers(ctx); lErr == nil {
		for _, c := range containers {
			raw := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			if strings.EqualFold(raw, cName) || strings.EqualFold(stripComposeRecreateHashPrefix(raw), cName) {
				foundID = c.ID
				foundImgID = c.ImageID
				foundState = c.State.Status
				break
			}
		}
	}
	if foundState == "" {
		if req.StartAfter {
			foundState = "running"
		} else {
			foundState = "stopped"
		}
	}
	emit(platform.PullProgress{Phase: "done", StatusText: "Container created", Percent: 100})
	return &platform.UpdateResult{
		NewImageID:     foundImgID,
		NewContainerID: foundID,
		ContainerState: foundState,
		HealthStatus:   "none",
	}, nil
}
