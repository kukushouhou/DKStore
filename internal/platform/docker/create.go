package docker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

var validCreateEntityNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

// IsValidCreateEntityName 校验新建容器名称或 Compose 项目名称是否合法。
func IsValidCreateEntityName(name string) bool {
	s := strings.TrimSpace(name)
	return s != "" && len(s) <= 128 && validCreateEntityNameRe.MatchString(s)
}

// InspectCreateEnv 查询目标机器上已有的自定义 Docker 网络、命名数据卷、可用系统账号与目录快捷入口。
func (a *Adapter) InspectCreateEnv(ctx context.Context) (*platform.HostCreateEnvInfo, error) {
	out := &platform.HostCreateEnvInfo{
		CustomNetworks: []string{},
		Volumes:        []string{},
		Users:          []platform.HostUserItem{},
	}

	var nets []struct {
		Name string `json:"Name"`
	}
	if a.getJSON(ctx, "/networks", &nets) == nil {
		seenNet := map[string]bool{"bridge": true, "host": true, "none": true, "null": true, "default": true}
		for _, n := range nets {
			nm := strings.TrimSpace(n.Name)
			if nm == "" || seenNet[strings.ToLower(nm)] || seenNet[nm] {
				continue
			}
			seenNet[nm] = true
			out.CustomNetworks = append(out.CustomNetworks, nm)
		}
		sort.Strings(out.CustomNetworks)
	}

	var vols struct {
		Volumes []struct {
			Name string `json:"Name"`
		} `json:"Volumes"`
	}
	if a.getJSON(ctx, "/volumes", &vols) == nil {
		seenVol := make(map[string]bool)
		for _, v := range vols.Volumes {
			vn := strings.TrimSpace(v.Name)
			if vn == "" || isAnonymousHexVolumeName(vn) || seenVol[vn] {
				continue
			}
			seenVol[vn] = true
			out.Volumes = append(out.Volumes, vn)
		}
		sort.Strings(out.Volumes)
	}

	if passwdBytes, err := a.tr.ReadFile(ctx, "/etc/passwd"); err == nil && len(passwdBytes) > 0 {
		out.Users = parsePasswdUsers(passwdBytes)
	}

	if dirTr, ok := a.tr.(transport.HostDirInspectTransport); ok {
		candidates := []struct {
			kind string
			path string
		}{
			{kind: "data_parent", path: "/volume1/docker"},
			{kind: "data_parent", path: "/volume2/docker"},
			{kind: "data_parent", path: "/vol1/1000/docker"},
			{kind: "opt", path: "/opt"},
		}
		var checkPaths []string
		for _, c := range candidates {
			checkPaths = append(checkPaths, c.path)
		}
		if states, cErr := dirTr.CheckDirectories(ctx, checkPaths); cErr == nil {
			existsMap := make(map[string]bool, len(states))
			for _, st := range states {
				existsMap[st.Path] = st.Exists
			}
			for _, c := range candidates {
				if existsMap[c.path] {
					out.SuggestedDirs = append(out.SuggestedDirs, platform.SuggestedComposeDir{
						Kind: c.kind,
						Path: c.path,
					})
				}
			}
		}
	}

	return out, nil
}

func isNoLoginShell(shell string) bool {
	s := strings.ToLower(strings.TrimSpace(shell))
	return strings.HasSuffix(s, "/nologin") || strings.HasSuffix(s, "/false") || s == "/bin/sync" || s == "/sbin/halt" || s == "/sbin/shutdown"
}

func isSystemAccountName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || lower == "nobody" || lower == "nogroup" || lower == "guest" || lower == "docker" || lower == "http" {
		return true
	}
	for _, p := range []string{"sc-", "syno", "pkg-", "systemd-", "_"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func parsePasswdUsers(b []byte) []platform.HostUserItem {
	var regularUsers []platform.HostUserItem
	var rootUser *platform.HostUserItem
	seen := make(map[string]bool)

	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 7 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		uid, err1 := strconv.Atoi(strings.TrimSpace(parts[2]))
		gid, err2 := strconv.Atoi(strings.TrimSpace(parts[3]))
		shell := strings.TrimSpace(parts[6])
		if err1 != nil || err2 != nil || name == "" || seen[name] {
			continue
		}
		if uid == 0 {
			if name == "root" && rootUser == nil {
				item := platform.HostUserItem{Name: "root", UIDGID: fmt.Sprintf("0:%d", gid)}
				rootUser = &item
				seen[name] = true
			}
			continue
		}
		if uid < 1000 || uid >= 60000 || isSystemAccountName(name) {
			continue
		}
		// 兼容标准 Linux 登录账号及群晖 DSM 面板创建的普通管理员/用户账号（UID >= 1026, GID == 100）
		isSynologyPanelUser := uid >= 1026 && gid == 100
		if isNoLoginShell(shell) && !isSynologyPanelUser {
			continue
		}
		seen[name] = true
		regularUsers = append(regularUsers, platform.HostUserItem{
			Name:   name,
			UIDGID: fmt.Sprintf("%d:%d", uid, gid),
		})
	}
	if rootUser != nil {
		regularUsers = append(regularUsers, *rootUser)
	}
	return regularUsers
}

// MatchesExemptContainerName 判断实际容器名是否归属于当前豁免的容器/项目集合：
// 同时兼容字面容器名、旧版 Compose 重建前缀 `<6~64位小写hex>_<容器名>`（如 `4db1da2f4cf4_comfy-colab-kit`）以及 Compose 默认实例名 `<project>-<service>-<数字>` / `<project>_<service>_<数字>`。
func MatchesExemptContainerName(containerName string, exemptSet map[string]bool) bool {
	if len(exemptSet) == 0 {
		return false
	}
	clean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(containerName), "/"))
	if clean == "" {
		return false
	}
	if exemptSet[clean] {
		return true
	}
	// 1. 兼容旧版 docker-compose 重建留下的 `<短ID>_<容器名>` 前缀
	if idx := strings.IndexByte(clean, '_'); idx >= 6 && idx <= 64 {
		allHex := true
		for i := 0; i < idx; i++ {
			ch := clean[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				allHex = false
				break
			}
		}
		if allHex {
			rest := clean[idx+1:]
			if exemptSet[rest] {
				return true
			}
			clean = rest
		}
	}
	// 2. 兼容 Compose 自动生成的 `<project>-<service>-< replica >` 或 `<project>_<service>_< replica >`
	for _, sep := range []byte{'-', '_'} {
		lastSep := strings.LastIndexByte(clean, sep)
		if lastSep <= 0 || lastSep == len(clean)-1 {
			continue
		}
		rep := clean[lastSep+1:]
		allDigits := true
		for i := 0; i < len(rep); i++ {
			if rep[i] < '0' || rep[i] > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			continue
		}
		prefix := clean[:lastSep]
		for ex := range exemptSet {
			if len(prefix) > len(ex)+1 && strings.HasPrefix(prefix, ex) && prefix[len(ex)] == sep {
				return true
			}
		}
	}
	return false
}

// CheckHostPorts 检测目标机器上的端口占用状态（合并 /proc/net 监听表与全部容器已声明端口，并豁免正在编辑的自身运行容器端口）。
func (a *Adapter) CheckHostPorts(ctx context.Context, candidatePorts []platform.PortBinding, exemptNames []string) (*platform.PortCheckResult, error) {
	exemptSet := make(map[string]bool, len(exemptNames))
	for _, n := range exemptNames {
		clean := strings.TrimPrefix(strings.TrimSpace(n), "/")
		if clean != "" {
			exemptSet[strings.ToLower(clean)] = true
		}
	}

	tcpUsed := make(map[int]bool)
	udpUsed := make(map[int]bool)
	exemptTCP := make(map[int]bool)
	exemptUDP := make(map[int]bool)
	var selfExemptList []string
	seenSelfExempt := make(map[string]bool)

	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
	}
	for _, cs := range list {
		isExempt := false
		if proj := strings.ToLower(strings.TrimSpace(cs.Labels["com.docker.compose.project"])); proj != "" && exemptSet[proj] {
			isExempt = true
		}
		if !isExempt {
			for _, nm := range cs.Names {
				if MatchesExemptContainerName(nm, exemptSet) {
					isExempt = true
					break
				}
			}
		}
		isRunning := cs.State == "" || strings.EqualFold(strings.TrimSpace(cs.State), "running")
		recordPort := func(pubPort int, proto string) {
			if pubPort <= 0 {
				return
			}
			proto = strings.ToLower(strings.TrimSpace(proto))
			if proto == "" {
				proto = "tcp"
			}
			if isExempt {
				if isRunning {
					if proto == "udp" {
						exemptUDP[pubPort] = true
					} else {
						exemptTCP[pubPort] = true
					}
					key := fmt.Sprintf("%d/%s", pubPort, proto)
					if !seenSelfExempt[key] {
						seenSelfExempt[key] = true
						selfExemptList = append(selfExemptList, key)
					}
				}
			} else {
				if proto == "udp" {
					udpUsed[pubPort] = true
				} else {
					tcpUsed[pubPort] = true
				}
			}
		}
		for _, p := range cs.Ports {
			recordPort(p.PublicPort, p.Type)
		}
		// 已停止容器的 /containers/json 不返回 Ports，补充从 inspect HostConfig.PortBindings 提取占用的宿主机端口
		if !isRunning && !isExempt {
			var detail containerInspect
			if a.getJSON(ctx, "/containers/"+url.PathEscape(cs.ID)+"/json", &detail) == nil && detail.HostConfig != nil {
				for _, pb := range extractDockerPorts(detail.HostConfig) {
					if hp, err := strconv.Atoi(pb.HostPort); err == nil && hp > 0 {
						recordPort(hp, pb.Protocol)
					}
				}
			}
		}
	}

	for _, procFile := range []struct {
		path  string
		isUDP bool
	}{
		{path: "/proc/net/tcp", isUDP: false},
		{path: "/proc/net/tcp6", isUDP: false},
		{path: "/proc/net/udp", isUDP: true},
		{path: "/proc/net/udp6", isUDP: true},
	} {
		b, err := a.tr.ReadFile(ctx, procFile.path)
		if err != nil || len(b) == 0 {
			continue
		}
		for _, port := range parseProcNetListeningPorts(b, procFile.isUDP) {
			if procFile.isUDP {
				if !exemptUDP[port] {
					udpUsed[port] = true
				}
			} else {
				if !exemptTCP[port] {
					tcpUsed[port] = true
				}
			}
		}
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
			used = udpUsed[hp] && !exemptUDP[hp]
		} else {
			used = tcpUsed[hp] && !exemptTCP[hp]
		}
		occupied[fmt.Sprintf("%d/%s", hp, proto)] = used
		if used {
			occupied[hpStr] = true
		} else if _, exists := occupied[hpStr]; !exists {
			occupied[hpStr] = false
		}
	}

	allTCP := make([]int, 0, len(tcpUsed))
	for p := range tcpUsed {
		if !exemptTCP[p] {
			allTCP = append(allTCP, p)
		}
	}
	sort.Ints(allTCP)

	allUDP := make([]int, 0, len(udpUsed))
	for p := range udpUsed {
		if !exemptUDP[p] {
			allUDP = append(allUDP, p)
		}
	}
	sort.Ints(allUDP)

	return &platform.PortCheckResult{
		Occupied:        occupied,
		AllOccupiedTCP:  allTCP,
		AllOccupiedUDP:  allUDP,
		SelfExemptPorts: selfExemptList,
	}, nil
}

func parseProcNetListeningPorts(b []byte, isUDP bool) []int {
	var ports []int
	sc := bufio.NewScanner(bytes.NewReader(b))
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		// TCP 仅统计 LISTEN (0A)；UDP 统计所有已绑定非零本地端口的活跃/等待套接字 (07 UNCONN / 01 ESTABLISHED)
		state := strings.ToUpper(fields[3])
		if !isUDP && state != "0A" {
			continue
		}
		_, hexPort, ok := strings.Cut(fields[1], ":")
		if !ok || hexPort == "" {
			continue
		}
		p, err := strconv.ParseInt(hexPort, 16, 32)
		if err == nil && p > 0 && p <= 65535 {
			ports = append(ports, int(p))
		}
	}
	return ports
}

// CheckHostDirs 批量检查目标机器上的挂载目录是否已存在。
func (a *Adapter) CheckHostDirs(ctx context.Context, paths []string) ([]platform.DirCheckItem, error) {
	dirTr, ok := a.tr.(transport.HostDirInspectTransport)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	states, err := dirTr.CheckDirectories(ctx, paths)
	if err != nil {
		return nil, err
	}
	out := make([]platform.DirCheckItem, 0, len(states))
	for _, st := range states {
		out = append(out, platform.DirCheckItem{
			Path:   st.Path,
			Exists: st.Exists,
		})
	}
	return out, nil
}

// EnsureHostDir 在目标机器上按完整绝对路径创建文件夹（含缺失父级目录）。
func (a *Adapter) EnsureHostDir(ctx context.Context, dirPath string) error {
	dirTr, ok := a.tr.(transport.HostDirInspectTransport)
	if !ok {
		return i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	return dirTr.EnsureDirectoryPath(ctx, dirPath)
}

// CreateComposeProject 在目标机器指定存放目录下写入 compose.yaml 并流式拉取镜像、创建及按需启动 Compose 项目。
func (a *Adapter) CreateComposeProject(
	ctx context.Context,
	req platform.CreateProjectRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	svcImgs, err := ValidateComposeYAML(req.Content)
	if err != nil {
		return nil, err
	}
	if _, err := ParseComposeServiceNames(req.Content); err != nil {
		return nil, err
	}
	projName := strings.TrimSpace(req.ProjectName)
	if !IsValidCreateEntityName(projName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	composeProjName := NormalizeComposeProjectPrefix(projName)
	if composeProjName == "" {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	matchesProjLabel := func(lbl string) bool {
		clean := strings.TrimSpace(lbl)
		return clean != "" && (strings.EqualFold(clean, projName) || strings.EqualFold(clean, composeProjName))
	}
	rawPath := strings.TrimSpace(req.ComposePath)
	if rawPath == "" {
		return nil, i18n.NewEngineError(i18n.MsgCreateMissingPath)
	}
	composePath := normalizeComposePosixPath(rawPath)
	if !strings.HasSuffix(strings.ToLower(composePath), ".yml") && !strings.HasSuffix(strings.ToLower(composePath), ".yaml") {
		composePath = path.Join(composePath, "compose.yaml")
	}
	cleanComposePath, pathErr := transport.ValidateFullWriteFilePath(composePath)
	if pathErr != nil {
		return nil, pathErr
	}
	composePath = cleanComposePath
	workDir := posixDirOf(composePath)
	if workDir == "" || workDir == "/" {
		return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}

	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return nil, &platform.UpdateError{
			Code:    "capability_unsupported",
			Message: i18n.EngineDetail(i18n.MsgDockerNoExec),
		}
	}

	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Preparing target directory & checking conflicts",
		Percent:    0,
		LogChunk:   fmt.Sprintf("Preparing Compose project %s at %s ...\r\n", projName, composePath),
	})

	defaultEnvPath := path.Join(workDir, ".env")
	targetEnvPath := defaultEnvPath
	if strings.TrimSpace(req.EnvPath) != "" {
		cleanEnv, vErr := transport.ValidateFullWriteFilePath(req.EnvPath)
		if vErr != nil {
			return nil, vErr
		}
		targetEnvPath = cleanEnv
	}

	// 检查是否已存在同名 Compose 项目或目标目录正被其他运行中容器占用（失败关闭，绝不跳过预检直接执行清理）
	var existingList []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &existingList); err != nil {
		return nil, &platform.UpdateError{
			Code:    "precheck_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerListFailed, i18n.DetailOf(err)),
		}
	}
	for _, cs := range existingList {
		if matchesProjLabel(cs.Labels["com.docker.compose.project"]) {
			return nil, &platform.UpdateError{
				Code:    "external_conflict",
				Message: i18n.EngineDetail(i18n.MsgCreateNameExists, projName),
			}
		}
	}
	if _, hasFS := a.tr.(transport.HostFSTransport); hasFS {
		chk, cErr := a.CheckComposeSaveDir(ctx, "", nil, workDir, "")
		if cErr != nil {
			return nil, &platform.UpdateError{
				Code:    "precheck_failed",
				Message: i18n.DetailOf(cErr),
			}
		}
		if chk != nil && (chk.ExistKind == "other_running" || (req.CleanResiduals && chk.ExistKind == "other_stopped")) {
			return nil, &platform.UpdateError{
				Code:    "external_conflict",
				Message: i18n.EngineDetail(i18n.MsgComposeTargetInUse, chk.Owner),
			}
		}
		if req.CleanResiduals && chk != nil && !chk.Writable {
			return nil, &platform.UpdateError{
				Code:    "precheck_failed",
				Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, "target directory is not writable"),
			}
		}
	}

	// 若用户选择“清理旧残留并全新安装”，在写入新配置前先清理旧残留文件与指定的孤立命名卷
	if req.CleanResiduals {
		occupants := a.collectContainerDirOccupants(ctx, existingList)
		if owner, _ := matchDirOccupant(workDir, occupants); owner != "" {
			return nil, &platform.UpdateError{
				Code:    "external_conflict",
				Message: i18n.EngineDetail(i18n.MsgComposeTargetInUse, owner),
			}
		}
		emit(platform.PullProgress{
			Phase:      "precheck",
			StatusText: "Cleaning residual files and orphan volumes",
			Percent:    1,
			LogChunk:   "Cleaning residual files and orphan volumes before clean install...\r\n",
		})
		if len(req.CleanVolumeNames) > 0 {
			refs, refErr := a.collectOtherContainerMountRefsStrict(ctx, existingList, nil)
			if refErr != nil {
				return nil, &platform.UpdateError{
					Code:    "precheck_failed",
					Message: i18n.DetailOf(refErr),
				}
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
			applyMountReferenceProtection(volItems, refs)
			for _, it := range volItems {
				if it.Protected {
					continue
				}
				if resp, dErr := execTr.RequestDocker(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(it.Path)+"?force=1", nil, nil); dErr == nil {
					_ = resp.Body.Close()
				}
			}
		}
		if cleanTr, ok := a.tr.(transport.CleanupTransport); ok {
			if !platform.IsProtectedHostPath(workDir) {
				_ = cleanTr.RemoveHostPaths(ctx, []string{workDir})
			} else {
				var oldCfgFiles []string
				for _, fn := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml", ".env"} {
					p := path.Join(workDir, fn)
					if !platform.IsProtectedHostPath(p) {
						oldCfgFiles = append(oldCfgFiles, p)
					}
				}
				if len(oldCfgFiles) > 0 {
					_ = cleanTr.RemoveHostPaths(ctx, oldCfgFiles)
				}
			}
		}
	}

	// 确保项目存放目录已创建（若刚清理了整个项目目录，同步重建位于项目目录内部的子挂载目录）
	if err := a.EnsureHostDir(ctx, workDir); err != nil {
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, i18n.DetailOf(err)),
		}
	}
	if req.CleanResiduals {
		var preEnv map[string]string
		if req.EnvContent != nil {
			preEnv = ParseDotEnv([]byte(*req.EnvContent))
		}
		_, declBinds, _ := ParseComposeDeclaredResources([]byte(req.Content), workDir, projName, preEnv)
		for _, db := range declBinds {
			if db.HostPath != "" && db.HostPath != workDir && platform.IsSubPathOrSame(workDir, db.HostPath) {
				_ = a.EnsureHostDir(ctx, db.HostPath)
			}
		}
	}

	fileExistedBefore := false
	var prevComposeBytes []byte
	if oldCompose, rErr := a.tr.ReadFile(ctx, composePath); rErr == nil {
		fileExistedBefore = true
		prevComposeBytes = oldCompose
	} else if !transport.IsNotExistError(rErr) {
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, rErr.Error()),
		}
	}

	var (
		wroteEnvFile     bool
		envExistedBefore bool
		prevEnvBytes     []byte
		envBytes         []byte
		envFiles         []string
	)
	if req.EnvContent != nil {
		if oldEnv, rErr := a.tr.ReadFile(ctx, targetEnvPath); rErr == nil {
			envExistedBefore = true
			prevEnvBytes = oldEnv
		} else if !transport.IsNotExistError(rErr) {
			return nil, &platform.UpdateError{
				Code:    "recreate_failed",
				Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, targetEnvPath, rErr.Error()),
			}
		}
		envBytes = []byte(*req.EnvContent)
		if envExistedBefore || strings.TrimSpace(*req.EnvContent) != "" || targetEnvPath != defaultEnvPath {
			if err := a.WriteHostFile(ctx, targetEnvPath, envBytes, 0o600); err != nil {
				return nil, &platform.UpdateError{
					Code:    "recreate_failed",
					Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, targetEnvPath, err.Error()),
				}
			}
			wroteEnvFile = true
		}
		if targetEnvPath != defaultEnvPath && wroteEnvFile {
			envFiles = []string{targetEnvPath}
		}
	} else if existingEnv, rErr := a.tr.ReadFile(ctx, targetEnvPath); rErr == nil {
		envBytes = existingEnv
		if targetEnvPath != defaultEnvPath {
			envFiles = []string{targetEnvPath}
		}
	}

	rollbackEnv := func(rctx context.Context) {
		if !wroteEnvFile {
			return
		}
		if envExistedBefore {
			_ = a.WriteHostFile(rctx, targetEnvPath, prevEnvBytes, 0o600)
		} else if cleanTr, ok := execTr.(transport.CleanupTransport); ok {
			_ = cleanTr.RemoveHostPaths(rctx, []string{targetEnvPath})
		}
	}

	yamlBytes := []byte(req.Content)
	if err := execTr.WriteFileAtomic(ctx, composePath, yamlBytes, ""); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		rollbackEnv(rctx)
		cancel()
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, err.Error()),
		}
	}
	sum := sha256.Sum256(yamlBytes)
	composeSHA := hex.EncodeToString(sum[:])

	parser := platform.NewComposeStreamParserWithSizes(req.LayerSizes)
	emit(platform.PullProgress{
		Phase:      "pulling",
		StatusText: "Pulling images and creating Compose project",
		Percent:    5,
		LogChunk:   "Pulling images and creating Compose project...\r\n",
	})

	envMap := ParseDotEnv(envBytes)
	resolvedRefs := make([]string, 0, len(svcImgs))
	allConcrete := true
	hasAuthOrMirror := false
	for _, rawRef := range svcImgs {
		ref := strings.TrimSpace(ExpandEnv(rawRef, envMap))
		if ref == "" {
			continue
		}
		if strings.Contains(ref, "$") {
			allConcrete = false
			break
		}
		resolvedRefs = append(resolvedRefs, ref)
		if req.RegistryAuths[ref] != "" {
			hasAuthOrMirror = true
		}
		regHost, _, _ := splitImageRegistryAndRepoPath(ref)
		if regHost != "" && regHost != "docker.io" {
			for _, mp := range req.MirrorPairs {
				if NormalizeRegistrySource(mp.Source) == regHost && len(mp.URLs) > 0 {
					hasAuthOrMirror = true
					break
				}
			}
		}
	}

	var runErr error
	pullViaCompose := true
	if hasAuthOrMirror && allConcrete && len(resolvedRefs) > 0 {
		prePullOK := true
		seenRef := make(map[string]bool)
		for _, ref := range resolvedRefs {
			if seenRef[ref] {
				continue
			}
			seenRef[ref] = true
			if _, _, pErr := a.pullImageWithMirrorPairsAndAuth(ctx, execTr, ref, req.RegistryAuths[ref], req.MirrorAuths, req.LayerSizes, req.MirrorPairs, emit); pErr != nil {
				prePullOK = false
				runErr = fmt.Errorf("compose pull: %w", pErr)
				break
			}
		}
		if prePullOK {
			pullViaCompose = false
		}
	}

	cfgFiles := []string{composePath}
	if runErr == nil {
		if !req.StartAfter {
			if lcTr, ok := execTr.(transport.ComposeLifecycleTransport); ok {
				_, runErr = lcTr.ExecComposeProjectNoStart(ctx, workDir, cfgFiles, envFiles, composeProjName, pullViaCompose, false, nil, func(chunk string) {
					emit(parser.Feed(chunk))
				})
				if runErr == nil {
					parser.FlushEmit(emit)
				} else {
					parser.Flush()
				}
			} else {
				_, runErr = execTr.ExecComposeProject(ctx, workDir, cfgFiles, envFiles, composeProjName, pullViaCompose)
			}
		} else if optsTr, ok := execTr.(transport.ComposeProjectOptionsTransport); ok {
			_, runErr = optsTr.ExecComposeProjectWithOptions(ctx, workDir, cfgFiles, envFiles, composeProjName, pullViaCompose, false, func(chunk string) {
				emit(parser.Feed(chunk))
			})
			if runErr == nil {
				parser.FlushEmit(emit)
			} else {
				parser.Flush()
			}
		} else if streamTr, ok := execTr.(transport.StreamingComposeTransport); ok {
			_, runErr = streamTr.ExecComposeProjectStream(ctx, workDir, cfgFiles, envFiles, composeProjName, false, func(chunk string) {
				emit(parser.Feed(chunk))
			})
			if runErr == nil {
				parser.FlushEmit(emit)
			} else {
				parser.Flush()
			}
		} else {
			out, cErr := execTr.ExecComposeProject(ctx, workDir, cfgFiles, envFiles, composeProjName, pullViaCompose)
			runErr = cErr
			if out != "" {
				emit(parser.Feed(out + "\r\n"))
				if runErr == nil {
					parser.FlushEmit(emit)
				} else {
					parser.Flush()
				}
			}
		}
	}

	if runErr != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		// 前置已确认宿主机无同名既有项目容器，失败时无论 compose.yaml 是否原本存在草稿均执行 down 清理本次新建半成品容器与网络
		if cleanTr, ok := execTr.(transport.CleanupTransport); ok {
			_, _ = cleanTr.ExecComposeDown(rctx, workDir, cfgFiles, envFiles, composeProjName, false)
		}
		rollbackEnv(rctx)
		if fileExistedBefore {
			_ = execTr.WriteFileAtomic(rctx, composePath, prevComposeBytes, "")
		} else if cleanTr, ok := execTr.(transport.CleanupTransport); ok {
			_ = cleanTr.RemoveHostPaths(rctx, []string{composePath})
		}
		cancel()
		errCode := "recreate_failed"
		if strings.Contains(strings.ToLower(runErr.Error()), "compose pull:") || strings.Contains(strings.ToLower(runErr.Error()), "pull access denied") || strings.Contains(strings.ToLower(runErr.Error()), "manifest unknown") {
			errCode = "pull_failed"
		}
		return nil, &platform.UpdateError{
			Code:    errCode,
			Message: runErr.Error(),
		}
	}

	emit(platform.PullProgress{
		Phase:      "verifying",
		StatusText: "Verifying created Compose project containers",
		Percent:    95,
		LogChunk:   "Verifying created Compose project containers...\r\n",
	})

	var afterList []containerSummary
	var firstCID, firstImgID, firstState string
	if a.getJSON(ctx, "/containers/json?all=1", &afterList) == nil {
		for _, cs := range afterList {
			if matchesProjLabel(cs.Labels["com.docker.compose.project"]) {
				firstCID = cs.ID
				firstState = cs.State
				var raw map[string]any
				if a.getJSON(ctx, "/containers/"+url.PathEscape(cs.ID)+"/json", &raw) == nil {
					firstImgID, _ = raw["Image"].(string)
				}
				break
			}
		}
	}

	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "Compose project created",
		Percent:    100,
		LogChunk:   "Compose project created.\r\n",
	})
	return &platform.UpdateResult{
		NewImageID:     firstImgID,
		NewContainerID: firstCID,
		ContainerState: firstState,
		ComposePath:    composePath,
		ComposeSHA256:  composeSHA,
	}, nil
}

// CreateStandaloneContainer 在目标机器上拉取镜像并直接创建独立单容器。
func (a *Adapter) CreateStandaloneContainer(
	ctx context.Context,
	req platform.CreateStandaloneRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	cName := strings.TrimPrefix(strings.TrimSpace(req.ContainerName), "/")
	if !IsValidCreateEntityName(cName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	imgRef := strings.TrimSpace(req.ImageRef)
	if imgRef == "" {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing image")
	}

	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return nil, &platform.UpdateError{
			Code:    "capability_unsupported",
			Message: i18n.EngineDetail(i18n.MsgDockerNoExec),
		}
	}

	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}

	var logs []string
	addLog := func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...)))
	}

	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Checking container name & host directories",
		Percent:    0,
		LogChunk:   fmt.Sprintf("Checking target machine for container %s ...\r\n", cName),
	})

	var existingList []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &existingList); err != nil {
		return nil, &platform.UpdateError{
			Code:    "precheck_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerListFailed, i18n.DetailOf(err)),
		}
	}
	for _, cs := range existingList {
		for _, nm := range cs.Names {
			if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(nm), "/"), cName) {
				return nil, &platform.UpdateError{
					Code:    "external_conflict",
					Message: i18n.EngineDetail(i18n.MsgCreateNameExists, cName),
				}
			}
		}
	}

	emit(platform.PullProgress{
		Phase:      "pulling",
		StatusText: "Pulling image " + imgRef,
		Percent:    2,
		LogChunk:   fmt.Sprintf("Pulling image %s ...\r\n", imgRef),
	})
	newImageID, newRepoDigest, err := a.pullImageWithMirrorPairsAndAuth(ctx, execTr, imgRef, req.RegistryAuthB64, req.MirrorAuths, req.LayerSizes, req.MirrorPairs, emit)
	if err != nil {
		return nil, &platform.UpdateError{Code: "pull_failed", Message: i18n.DetailOf(err)}
	}
	addLog("image pulled: id=%s digest=%s", shortID(newImageID), newRepoDigest)

	emit(platform.PullProgress{
		Phase:      "recreating",
		StatusText: "Creating container " + cName,
		Percent:    90,
		LogChunk:   fmt.Sprintf("Creating standalone container %s ...\r\n", cName),
	})

	netMode := strings.TrimSpace(req.NetworkMode)
	if netMode == "" {
		netMode = "bridge"
	}
	ports := req.Ports
	if netMode == "host" || netMode == "none" || strings.HasPrefix(netMode, "container:") {
		ports = nil
	}
	envCopy := append([]platform.EnvVar(nil), req.Env...)
	portsCopy := append([]platform.PortBinding(nil), ports...)
	volsCopy := append([]platform.VolumeBinding(nil), req.Volumes...)
	devsCopy := append([]platform.DeviceBinding(nil), req.Devices...)
	rp := strings.TrimSpace(req.RestartPolicy)
	user := strings.TrimSpace(req.User)
	priv := req.Privileged
	capsCopy := append([]string(nil), req.CapAdd...)
	hn := strings.TrimSpace(req.Hostname)
	extraHostsCopy := append([]string(nil), req.ExtraHosts...)

	payload := map[string]any{
		"Image":      imgRef,
		"HostConfig": map[string]any{},
	}
	var cmdPtr *[]string
	if len(req.Cmd) > 0 {
		cmdCopy := append([]string(nil), req.Cmd...)
		cmdPtr = &cmdCopy
	}
	applyStandaloneOverrides(payload, nil, &standaloneOverrides{
		env:           &envCopy,
		ports:         &portsCopy,
		volumes:       &volsCopy,
		devices:       &devsCopy,
		networkMode:   &netMode,
		restartPolicy: &rp,
		user:          &user,
		privileged:    &priv,
		capAdd:        &capsCopy,
		hostname:      &hn,
		extraHosts:    &extraHostsCopy,
		cmd:           cmdPtr,
	})
	if netMode != "host" && netMode != "none" && netMode != "bridge" && !strings.HasPrefix(netMode, "container:") {
		payload["NetworkingConfig"] = map[string]any{
			"EndpointsConfig": map[string]any{
				netMode: map[string]any{},
			},
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: err.Error()}
	}

	crResp, err := execTr.RequestDocker(ctx, http.MethodPost,
		"/containers/create?name="+url.QueryEscape(cName),
		bytes.NewReader(bodyBytes),
		map[string]string{"Content-Type": "application/json"},
	)
	if err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerCreateFailed, err.Error())}
	}
	if crResp.StatusCode < 200 || crResp.StatusCode >= 300 {
		msg := readBodyString(crResp.Body)
		_ = crResp.Body.Close()
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerCreateFailed, dockerHTTPErr(crResp.StatusCode, msg))}
	}
	var crRes struct {
		ID string `json:"Id"`
	}
	_ = json.NewDecoder(crResp.Body).Decode(&crRes)
	_ = crResp.Body.Close()
	newCID := crRes.ID

	if req.StartAfter {
		stResp, sErr := execTr.RequestDocker(ctx, http.MethodPost, "/containers/"+url.PathEscape(newCID)+"/start", nil, nil)
		if sErr != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
			if r, e := execTr.RequestDocker(rctx, http.MethodDelete, "/containers/"+url.PathEscape(newCID)+"?force=1", nil, nil); e == nil {
				_ = r.Body.Close()
			}
			cancel()
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerStartFailed, sErr.Error())}
		}
		if stResp.StatusCode >= 300 && stResp.StatusCode != http.StatusNotModified {
			msg := readBodyString(stResp.Body)
			_ = stResp.Body.Close()
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
			if r, e := execTr.RequestDocker(rctx, http.MethodDelete, "/containers/"+url.PathEscape(newCID)+"?force=1", nil, nil); e == nil {
				_ = r.Body.Close()
			}
			cancel()
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerStartFailed, dockerHTTPErr(stResp.StatusCode, msg))}
		}
		_ = stResp.Body.Close()
	}

	emit(platform.PullProgress{
		Phase:      "verifying",
		StatusText: "Verifying created container state",
		Percent:    95,
		LogChunk:   "Verifying created container state...\r\n",
	})

	res, err := a.verifyUpdatedService(ctx, platform.UpdateRequest{
		AppName:        cName,
		ServiceName:    cName,
		Source:         platform.SourceStandalone,
		TargetImageRef: imgRef,
	}, newImageID, newRepoDigest, req.StartAfter)
	if err != nil {
		// 核验失败清理本次新建的异常容器，避免残留阻塞用户返回修改重试
		if newCID != "" {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
			if r, e := execTr.RequestDocker(rctx, http.MethodDelete, "/containers/"+url.PathEscape(newCID)+"?force=1", nil, nil); e == nil && r != nil {
				_ = r.Body.Close()
			}
			cancel()
		}
		return nil, &platform.UpdateError{Code: "verify_failed", Message: i18n.DetailOf(err)}
	}
	res.Logs = logs
	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "Container created",
		Percent:    100,
	})
	return res, nil
}

// MigrateStandaloneToCompose 将已有独立单容器原位切换为 Compose 项目：先将原单容器停止并重命名为备份，再创建目标 Compose 项目，失败时自动恢复原单容器，成功时删除备份（保留全部数据卷）。
func (a *Adapter) MigrateStandaloneToCompose(
	ctx context.Context,
	containerName string,
	req platform.CreateProjectRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return nil, &platform.UpdateError{
			Code:    "capability_unsupported",
			Message: i18n.EngineDetail(i18n.MsgDockerNoExec),
		}
	}
	// 1. 在停止或重命名原单容器之前，先完成全部 YAML、项目名、写入路径、同名项目冲突与存放目录占用预检
	if _, err := ValidateComposeYAML(req.Content); err != nil {
		return nil, err
	}
	if _, err := ParseComposeServiceNames(req.Content); err != nil {
		return nil, err
	}
	projName := strings.TrimSpace(req.ProjectName)
	if !IsValidCreateEntityName(projName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	composeProjName := NormalizeComposeProjectPrefix(projName)
	if composeProjName == "" {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	matchesProjLabel := func(lbl string) bool {
		clean := strings.TrimSpace(lbl)
		return clean != "" && (strings.EqualFold(clean, projName) || strings.EqualFold(clean, composeProjName))
	}
	rawPath := strings.TrimSpace(req.ComposePath)
	if rawPath == "" {
		return nil, i18n.NewEngineError(i18n.MsgCreateMissingPath)
	}
	composePath := normalizeComposePosixPath(rawPath)
	if !strings.HasSuffix(strings.ToLower(composePath), ".yml") && !strings.HasSuffix(strings.ToLower(composePath), ".yaml") {
		composePath = path.Join(composePath, "compose.yaml")
	}
	cleanComposePath, pathErr := transport.ValidateFullWriteFilePath(composePath)
	if pathErr != nil {
		return nil, pathErr
	}
	workDir := posixDirOf(cleanComposePath)
	if workDir == "" || workDir == "/" {
		return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	if strings.TrimSpace(req.EnvPath) != "" {
		if _, vErr := transport.ValidateFullWriteFilePath(req.EnvPath); vErr != nil {
			return nil, vErr
		}
	}

	cName := strings.TrimPrefix(strings.TrimSpace(containerName), "/")
	oldID, _, wasRunning, err := a.findTargetContainer(ctx, platform.UpdateRequest{
		AppName:     cName,
		ServiceName: cName,
		Source:      platform.SourceStandalone,
	})
	if err != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: i18n.DetailOf(err)}
	}

	// 迁移既有单容器时强制禁止整目录清理残留，防止误删原单容器挂载数据
	req.CleanResiduals = false
	req.CleanVolumeNames = nil

	var preList []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &preList); err != nil {
		return nil, &platform.UpdateError{
			Code:    "precheck_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerListFailed, i18n.DetailOf(err)),
		}
	}
	for _, cs := range preList {
		if matchesProjLabel(cs.Labels["com.docker.compose.project"]) {
			return nil, &platform.UpdateError{
				Code:    "external_conflict",
				Message: i18n.EngineDetail(i18n.MsgCreateNameExists, projName),
			}
		}
	}
	if _, hasFS := a.tr.(transport.HostFSTransport); hasFS {
		chk, cErr := a.CheckComposeSaveDir(ctx, cName, &platform.ProjectInfo{Name: cName, MigratingStandalone: true}, workDir, "")
		if cErr != nil {
			return nil, &platform.UpdateError{
				Code:    "precheck_failed",
				Message: i18n.DetailOf(cErr),
			}
		}
		if chk != nil && chk.ExistKind == "other_running" {
			return nil, &platform.UpdateError{
				Code:    "external_conflict",
				Message: i18n.EngineDetail(i18n.MsgComposeTargetInUse, chk.Owner),
			}
		}
	}

	cleanupCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	}
	startOld := func() {
		if !wasRunning {
			return
		}
		rctx, cancel := cleanupCtx()
		defer cancel()
		if r, e := execTr.RequestDocker(rctx, http.MethodPost, "/containers/"+url.PathEscape(oldID)+"/start", nil, nil); e == nil && r != nil {
			_ = r.Body.Close()
		}
	}

	if wasRunning {
		resp, sErr := execTr.RequestDocker(ctx, http.MethodPost, "/containers/"+url.PathEscape(oldID)+"/stop?t=10", nil, nil)
		if sErr != nil {
			startOld()
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerStopFailed, sErr.Error())}
		}
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
			msg := readBodyString(resp.Body)
			_ = resp.Body.Close()
			startOld()
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerStopFailed, dockerHTTPErr(resp.StatusCode, msg))}
		}
		_ = resp.Body.Close()
	}

	stateTag := "ms"
	if wasRunning {
		stateTag = "mr"
	}
	backupName := cName + dkstoreBackupNameMarker + stateTag + "-" + strconv.FormatInt(time.Now().Unix()%10000, 10)
	renResp, rErr := execTr.RequestDocker(ctx, http.MethodPost,
		"/containers/"+url.PathEscape(oldID)+"/rename?name="+url.QueryEscape(backupName), nil, nil)
	if rErr != nil {
		startOld()
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerRenameFailed, rErr.Error())}
	}
	if renResp.StatusCode >= 300 {
		msg := readBodyString(renResp.Body)
		_ = renResp.Body.Close()
		startOld()
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.EngineDetail(i18n.MsgDockerRenameFailed, dockerHTTPErr(renResp.StatusCode, msg))}
	}
	_ = renResp.Body.Close()

	res, createErr := a.CreateComposeProject(ctx, req, onProgress)
	if createErr != nil {
		rctx, cancel := cleanupCtx()
		defer cancel()
		// 若 CreateComposeProject 在已有草稿 compose.yaml 的目录下半途创建出同名或同项目的半成品容器，先清理半成品再把备份容器改回原名
		var afterFailList []containerSummary
		if a.getJSON(rctx, "/containers/json?all=1", &afterFailList) == nil {
			for _, cs := range afterFailList {
				if cs.ID == oldID {
					continue
				}
				conflict := matchesProjLabel(cs.Labels["com.docker.compose.project"])
				if !conflict {
					for _, rawN := range cs.Names {
						if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(rawN), "/"), cName) {
							conflict = true
							break
						}
					}
				}
				if conflict {
					if delR, delE := execTr.RequestDocker(rctx, http.MethodDelete, "/containers/"+url.PathEscape(cs.ID)+"?force=1&v=0", nil, nil); delE == nil && delR != nil {
						_ = delR.Body.Close()
					}
				}
			}
		}

		var rbErrs []string
		rbRenResp, rbRenErr := execTr.RequestDocker(rctx, http.MethodPost,
			"/containers/"+url.PathEscape(oldID)+"/rename?name="+url.QueryEscape(cName), nil, nil)
		if rbRenErr != nil {
			rbErrs = append(rbErrs, rbRenErr.Error())
		} else if rbRenResp != nil {
			if rbRenResp.StatusCode >= 300 {
				rbErrs = append(rbErrs, dockerHTTPErr(rbRenResp.StatusCode, readBodyString(rbRenResp.Body)))
			}
			_ = rbRenResp.Body.Close()
		}
		if len(rbErrs) == 0 && wasRunning {
			rbStResp, rbStErr := execTr.RequestDocker(rctx, http.MethodPost,
				"/containers/"+url.PathEscape(oldID)+"/start", nil, nil)
			if rbStErr != nil {
				rbErrs = append(rbErrs, rbStErr.Error())
			} else if rbStResp != nil {
				if rbStResp.StatusCode >= 300 && rbStResp.StatusCode != http.StatusNotModified {
					rbErrs = append(rbErrs, dockerHTTPErr(rbStResp.StatusCode, readBodyString(rbStResp.Body)))
				}
				_ = rbStResp.Body.Close()
			}
		}
		if len(rbErrs) > 0 {
			return nil, &platform.UpdateError{
				Code:    "rollback_failed",
				Message: fmt.Sprintf("%s (rollback failed: %s)", i18n.DetailOf(createErr), strings.Join(rbErrs, "; ")),
			}
		}
		return nil, createErr
	}

	dctx, dcancel := cleanupCtx()
	if delResp, dErr := execTr.RequestDocker(dctx, http.MethodDelete, "/containers/"+url.PathEscape(oldID)+"?force=1&v=0", nil, nil); dErr == nil && delResp != nil {
		_ = delResp.Body.Close()
	}
	dcancel()
	return res, nil
}
