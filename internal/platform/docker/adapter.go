// Package docker 实现原生 Docker Engine 与 Docker Compose 的只读平台适配器（实施文档 §4.1）。
package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
	"gopkg.in/yaml.v3"
)

type cpuSample struct {
	stats dockerCPUStats
	at    time.Time
}

// Adapter 实现 platform.Adapter。
type Adapter struct {
	hostID      string
	tr          transport.Transport
	statsMu     sync.Mutex
	prevCPU     map[string]cpuSample
	prevHostCPU *hostCPUSample
}

// New 创建原生 Docker 适配器。
func New(hostID string, tr transport.Transport) *Adapter {
	return &Adapter{
		hostID:  hostID,
		tr:      tr,
		prevCPU: make(map[string]cpuSample),
	}
}

func (a *Adapter) Kind() string { return "docker" }

func (a *Adapter) Close() error { return a.tr.Close() }

type dockerInfoResp struct {
	OSType          string `json:"OSType"`
	Architecture    string `json:"Architecture"`
	OperatingSystem string `json:"OperatingSystem"`
	KernelVersion   string `json:"KernelVersion"`
	ServerVersion   string `json:"ServerVersion"`
	NCPU            int    `json:"NCPU"`
	MemTotal        int64  `json:"MemTotal"`
}

// Probe 探测主机系统架构、Docker 版本与能力声明。
func (a *Adapter) Probe(ctx context.Context) (*platform.HostInfo, error) {
	var info dockerInfoResp
	if err := a.getJSON(ctx, "/info", &info); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgDockerProbeFailed, i18n.DetailOf(err))
	}
	osName, arch, variant := normalizePlatform(info.OSType, info.Architecture)
	platVer := a.detectPlatformVersion(ctx, info)
	return &platform.HostInfo{
		OS:              osName,
		Arch:            arch,
		Variant:         variant,
		DockerVersion:   info.ServerVersion,
		PlatformVersion: platVer,
		Capabilities: platform.Capabilities{
			Discover:            true,
			CheckUpdate:         true,
			NativeProjects:      false,
			PullImage:           true,
			UpdateSingleService: true,
			UpdateWholeProject:  true,
			Rollback:            true,
		},
	}, nil
}

func parseOpenWrtRelease(b []byte) string {
	kv := make(map[string]string)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		kv[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	id := kv["DISTRIB_ID"]
	rel := kv["DISTRIB_RELEASE"]
	desc := kv["DISTRIB_DESCRIPTION"]
	if id != "" && rel != "" && !strings.EqualFold(rel, "SNAPSHOT") {
		return id + " " + rel
	}
	if desc != "" {
		return desc
	}
	if id != "" {
		return id
	}
	return ""
}

func (a *Adapter) detectPlatformVersion(ctx context.Context, info dockerInfoResp) string {
	platVer := strings.TrimSpace(info.OperatingSystem)
	kvLower := strings.ToLower(strings.TrimSpace(info.KernelVersion))
	osLower := strings.ToLower(platVer)
	if strings.Contains(kvLower, "-trim") || strings.Contains(osLower, "fnos") || strings.Contains(osLower, "trim") {
		for _, verFile := range []string{"/usr/trim/etc/version", "/etc/trim_version"} {
			if b, err := a.tr.ReadFile(ctx, verFile); err == nil {
				if tv := strings.TrimSpace(string(b)); tv != "" {
					if strings.HasPrefix(strings.ToLower(tv), "fnos") {
						return tv
					}
					return "fnOS " + tv
				}
			}
		}
		if !strings.Contains(osLower, "fnos") {
			if platVer != "" {
				return "fnOS (" + platVer + ")"
			}
			return "fnOS"
		}
	}
	if osLower == "" || osLower == "linux" || strings.Contains(osLower, "wrt") || strings.Contains(osLower, "istore") || strings.Contains(osLower, "lede") {
		if b, err := a.tr.ReadFile(ctx, "/etc/openwrt_release"); err == nil && len(b) > 0 {
			if owVer := parseOpenWrtRelease(b); owVer != "" {
				return owVer
			}
		}
	}
	return platVer
}

type dockerSummaryPort struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

type containerSummary struct {
	ID         string              `json:"Id"`
	Names      []string            `json:"Names"`
	Image      string              `json:"Image"`
	State      string              `json:"State"`
	Status     string              `json:"Status"`
	Created    int64               `json:"Created"`
	Labels     map[string]string   `json:"Labels"`
	Ports      []dockerSummaryPort `json:"Ports"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
}

type containerInspect struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Status string `json:"Status"`
	} `json:"State"`
	Image  string `json:"Image"`
	Config struct {
		Image        string            `json:"Image"`
		Env          []string          `json:"Env"`
		Labels       map[string]string `json:"Labels"`
		ExposedPorts map[string]any    `json:"ExposedPorts"`
	} `json:"Config"`
	HostConfig      map[string]any `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string]any `json:"Ports"`
	} `json:"NetworkSettings"`
	Mounts []struct {
		Source string `json:"Source"`
	} `json:"Mounts"`
}

func extractSummaryWebPorts(ports []dockerSummaryPort) []platform.PortBinding {
	if len(ports) == 0 {
		return nil
	}
	raw := make([]platform.PortBinding, 0, len(ports))
	for _, p := range ports {
		if p.PublicPort <= 0 {
			continue
		}
		raw = append(raw, platform.PortBinding{
			HostIP:        p.IP,
			HostPort:      strconv.Itoa(p.PublicPort),
			ContainerPort: strconv.Itoa(p.PrivatePort),
			Protocol:      p.Type,
		})
	}
	return platform.FilterAndSortWebPorts(raw)
}

func extractInspectWebPorts(csPorts []dockerSummaryPort, detail containerInspect) []platform.PortBinding {
	var raw []platform.PortBinding
	for _, p := range csPorts {
		if p.PublicPort > 0 {
			raw = append(raw, platform.PortBinding{
				HostIP:        p.IP,
				HostPort:      strconv.Itoa(p.PublicPort),
				ContainerPort: strconv.Itoa(p.PrivatePort),
				Protocol:      p.Type,
			})
		}
	}
	if len(detail.NetworkSettings.Ports) > 0 {
		raw = append(raw, extractDockerPorts(map[string]any{"PortBindings": detail.NetworkSettings.Ports})...)
	}
	raw = append(raw, extractDockerPorts(detail.HostConfig)...)
	return platform.FilterAndSortWebPorts(raw)
}

func pickCustomIconLabel(labels map[string]string) string {
	for _, k := range []string{"net.unraid.docker.icon", "org.opencontainers.image.icon"} {
		u := strings.TrimSpace(labels[k])
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			return u
		}
	}
	return ""
}

var reFnOSAppCenterPath = regexp.MustCompile(`^/vol\d+/@(appcenter|appconf|appdata|apphome|appshare)(/|$)`)

func isVendorManagedPath(p string) bool {
	s := strings.TrimSpace(p)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "/var/packages/") || strings.HasPrefix(s, "/var/apps/") {
		return true
	}
	return reFnOSAppCenterPath.MatchString(s)
}

func isVendorManagedContainer(labels map[string]string, env []string, mountSources []string) bool {
	if isVendorManagedPath(labels["com.docker.compose.project.working_dir"]) {
		return true
	}
	for _, cf := range splitFiles(labels["com.docker.compose.project.config_files"]) {
		if isVendorManagedPath(cf) {
			return true
		}
	}
	for _, e := range env {
		if strings.HasPrefix(e, "TRIM_APPDEST=") || strings.HasPrefix(e, "TRIM_APPNAME=") || strings.HasPrefix(e, "TRIM_PKGVAR=") {
			return true
		}
	}
	for _, ms := range mountSources {
		s := strings.TrimSpace(ms)
		if strings.HasPrefix(s, "/var/packages/") {
			return true
		}
		if strings.HasPrefix(s, "/var/apps/") && !strings.Contains(s, "/share/") {
			return true
		}
		if strings.HasPrefix(s, "/vol") && strings.Contains(s, "/@appcenter/") {
			return true
		}
	}
	return false
}

type imageInspect struct {
	ID          string   `json:"Id"`
	RepoDigests []string `json:"RepoDigests"`
	Config      struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

// ListApps 列出主机上的全部 Compose 项目与独立容器。
func (a *Adapter) ListApps(ctx context.Context) ([]platform.App, error) {
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
	}

	imageCache := make(map[string]*imageInspect)
	composeMap := make(map[string]*platform.App)
	serviceMap := make(map[string]*platform.Service)
	var standaloneApps []platform.App

	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		var detail containerInspect
		if err := a.getJSON(ctx, "/containers/"+url.PathEscape(cs.ID)+"/json", &detail); err != nil {
			if ctx.Err() != nil {
				return nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
			}
			// NOTE: 单个损坏或瞬间消失的容器 inspect 失败必须跳过，严禁中止整机扫描把正常主机误标离线。
			continue
		}
		labels := detail.Config.Labels
		if labels == nil {
			labels = cs.Labels
		}
		if labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, detail.Name) {
			continue
		}

		img, ok := imageCache[detail.Image]
		if !ok {
			var ii imageInspect
			if err := a.getJSON(ctx, "/images/"+url.PathEscape(detail.Image)+"/json", &ii); err == nil {
				img = &ii
				imageCache[detail.Image] = img
			}
		}
		var repoDigests []string
		if img != nil {
			repoDigests = img.RepoDigests
			if len(img.Config.Labels) > 0 {
				merged := make(map[string]string, len(img.Config.Labels)+len(labels))
				for k, v := range img.Config.Labels {
					merged[k] = v
				}
				for k, v := range labels {
					merged[k] = v
				}
				labels = merged
			}
		}

		var mountSources []string
		for _, m := range detail.Mounts {
			if m.Source != "" {
				mountSources = append(mountSources, m.Source)
			}
		}
		vendorManaged := isVendorManagedContainer(labels, detail.Config.Env, mountSources)

		projName := strings.TrimSpace(labels["com.docker.compose.project"])
		svcName := strings.TrimSpace(labels["com.docker.compose.service"])

		if projName != "" && svcName != "" {
			appKey := fmt.Sprintf("%s/compose/%s", a.hostID, projName)
			app, exists := composeMap[appKey]
			if !exists {
				workDir := labels["com.docker.compose.project.working_dir"]
				cfgFiles := splitFiles(labels["com.docker.compose.project.config_files"])
				envFiles := splitFiles(labels["com.docker.compose.project.environment_file"])
				src := platform.SourceCompose
				if vendorManaged {
					src = platform.SourceVendorManaged
				}
				app = &platform.App{
					Key:    appKey,
					Name:   projName,
					Source: src,
					Project: &platform.ProjectInfo{
						Name:        projName,
						WorkingDir:  workDir,
						ConfigFiles: cfgFiles,
						EnvFiles:    envFiles,
					},
				}
				composeMap[appKey] = app
			} else if vendorManaged {
				app.Source = platform.SourceVendorManaged
			}
			svcKey := fmt.Sprintf("%s/%s", appKey, svcName)
			svcPorts := extractInspectWebPorts(cs.Ports, detail)
			svc, sExists := serviceMap[svcKey]
			if !sExists {
				svc = &platform.Service{
					Key:          svcKey,
					Name:         svcName,
					ContainerIDs: []string{detail.ID[:minLen(len(detail.ID), 12)]},
					State:        detail.State.Status,
					ImageRef:     detail.Config.Image,
					ImageID:      detail.Image,
					RepoDigests:  repoDigests,
					Labels:       filterLabels(labels),
					Ports:        svcPorts,
				}
				serviceMap[svcKey] = svc
			} else {
				svc.ContainerIDs = append(svc.ContainerIDs, detail.ID[:minLen(len(detail.ID), 12)])
				if detail.State.Status == "running" {
					if svc.State != "running" {
						svc.ImageRef = detail.Config.Image
						svc.ImageID = detail.Image
						svc.RepoDigests = repoDigests
						svc.Labels = filterLabels(labels)
					}
					svc.State = "running"
				}
				if len(svcPorts) > 0 {
					svc.Ports = platform.FilterAndSortWebPorts(append(svc.Ports, svcPorts...))
				}
			}
			continue
		}

		// 独立容器
		cName := strings.TrimPrefix(detail.Name, "/")
		if cName == "" && len(cs.Names) > 0 {
			cName = strings.TrimPrefix(cs.Names[0], "/")
		}
		appKey := fmt.Sprintf("%s/container/%s", a.hostID, cName)
		svcKey := appKey + "/main"
		standaloneSrc := platform.SourceStandalone
		if vendorManaged {
			standaloneSrc = platform.SourceVendorManaged
		}
		standaloneApps = append(standaloneApps, platform.App{
			Key:    appKey,
			Name:   cName,
			Source: standaloneSrc,
			Services: []platform.Service{
				{
					Key:          svcKey,
					Name:         cName,
					ContainerIDs: []string{detail.ID[:minLen(len(detail.ID), 12)]},
					State:        detail.State.Status,
					ImageRef:     detail.Config.Image,
					ImageID:      detail.Image,
					RepoDigests:  repoDigests,
					Labels:       filterLabels(labels),
					Ports:        extractInspectWebPorts(cs.Ports, detail),
				},
			},
		})
	}

	// 组装 Compose 应用并尝试读取原始 YAML 获取声明镜像
	var result []platform.App
	for appKey, app := range composeMap {
		prefix := appKey + "/"
		for sk, svc := range serviceMap {
			if strings.HasPrefix(sk, prefix) {
				app.Services = append(app.Services, *svc)
			}
		}
		sort.Slice(app.Services, func(i, j int) bool {
			return app.Services[i].Name < app.Services[j].Name
		})
		a.enrichComposeSource(ctx, app)
		result = append(result, *app)
	}
	result = append(result, standaloneApps...)
	sort.Slice(result, func(i, j int) bool {
		if result[i].Source != result[j].Source {
			return result[i].Source < result[j].Source
		}
		return result[i].Name < result[j].Name
	})
	return result, nil
}

type dockerCPUUsage struct {
	TotalUsage  uint64   `json:"total_usage"`
	PercpuUsage []uint64 `json:"percpu_usage"`
}

type dockerCPUStats struct {
	CPUUsage       dockerCPUUsage `json:"cpu_usage"`
	SystemCPUUsage uint64         `json:"system_cpu_usage"`
	OnlineCPUs     int            `json:"online_cpus"`
}

type dockerMemoryStats struct {
	Usage uint64            `json:"usage"`
	Limit uint64            `json:"limit"`
	Stats map[string]uint64 `json:"stats"`
}

type dockerContainerStats struct {
	CPUStats    dockerCPUStats    `json:"cpu_stats"`
	PreCPUStats dockerCPUStats    `json:"precpu_stats"`
	MemoryStats dockerMemoryStats `json:"memory_stats"`
}

func computeStats(st dockerContainerStats) (cpuPct float64, memUsage int64, memLimit int64) {
	if st.PreCPUStats.SystemCPUUsage > 0 && st.CPUStats.SystemCPUUsage > st.PreCPUStats.SystemCPUUsage && st.CPUStats.CPUUsage.TotalUsage > st.PreCPUStats.CPUUsage.TotalUsage {
		cpuDelta := st.CPUStats.CPUUsage.TotalUsage - st.PreCPUStats.CPUUsage.TotalUsage
		sysDelta := st.CPUStats.SystemCPUUsage - st.PreCPUStats.SystemCPUUsage
		onlineCPUs := st.CPUStats.OnlineCPUs
		if onlineCPUs <= 0 {
			onlineCPUs = len(st.CPUStats.CPUUsage.PercpuUsage)
		}
		if onlineCPUs <= 0 {
			onlineCPUs = 1
		}
		pct := (float64(cpuDelta) / float64(sysDelta)) * float64(onlineCPUs) * 100.0
		cpuPct = math.Round(pct*100) / 100
	}
	inactive, ok := st.MemoryStats.Stats["total_inactive_file"]
	if !ok {
		inactive = st.MemoryStats.Stats["inactive_file"]
	}
	if st.MemoryStats.Usage > inactive {
		memUsage = int64(st.MemoryStats.Usage - inactive)
	}
	memLimit = int64(st.MemoryStats.Limit)
	return
}

var reDockerUpDuration = regexp.MustCompile(`(?i)^up\s+(?:about\s+)?(\d+|an|a)\s+(second|minute|hour|day|week|month|year)s?`)

func startedAtFromDockerStatus(status string, created int64, nowUnix int64) int64 {
	s := strings.TrimSpace(status)
	ls := strings.ToLower(s)
	if strings.HasPrefix(ls, "up less than a second") {
		return nowUnix
	}
	if m := reDockerUpDuration.FindStringSubmatch(s); len(m) == 3 {
		n := int64(1)
		if m[1] != "a" && m[1] != "an" && m[1] != "A" && m[1] != "An" {
			if parsed, err := strconv.ParseInt(m[1], 10, 64); err == nil && parsed > 0 {
				n = parsed
			}
		}
		var unitSec int64 = 1
		switch strings.ToLower(m[2]) {
		case "minute":
			unitSec = 60
		case "hour":
			unitSec = 3600
		case "day":
			unitSec = 86400
		case "week":
			unitSec = 7 * 86400
		case "month":
			unitSec = 30 * 86400
		case "year":
			unitSec = 365 * 86400
		}
		return nowUnix - n*unitSec
	}
	return created
}

func parseHealthFromStatus(status string) string {
	s := strings.ToLower(status)
	switch {
	case strings.Contains(s, "(healthy)"):
		return "healthy"
	case strings.Contains(s, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(s, "(health: starting)"), strings.Contains(s, "(starting)"):
		return "starting"
	default:
		return ""
	}
}

type statVal struct {
	cpu      float64
	memUsage int64
	memLimit int64
}

func (a *Adapter) fetchOneShotStats(ctx context.Context, ids []string) map[string]dockerContainerStats {
	out := make(map[string]dockerContainerStats, len(ids))
	if len(ids) == 0 {
		return out
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 12)
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(cid string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			var st dockerContainerStats
			if err := a.getJSON(sCtx, "/containers/"+url.PathEscape(cid)+"/stats?stream=false&one-shot=true", &st); err != nil {
				return
			}
			mu.Lock()
			out[cid] = st
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

func (a *Adapter) collectRuntimeStats(ctx context.Context, runningIDs []string) map[string]statVal {
	statsMap := make(map[string]statVal, len(runningIDs))
	if len(runningIDs) == 0 {
		return statsMap
	}

	raw1 := a.fetchOneShotStats(ctx, runningIDs)
	now := time.Now()
	var coldIDs []string

	a.statsMu.Lock()
	if a.prevCPU == nil {
		a.prevCPU = make(map[string]cpuSample)
	}
	for k, v := range a.prevCPU {
		if now.Sub(v.at) > 2*time.Minute {
			delete(a.prevCPU, k)
		}
	}
	for _, id := range runningIDs {
		st, ok := raw1[id]
		if !ok {
			continue
		}
		if st.PreCPUStats.SystemCPUUsage > 0 {
			cpu, memU, memL := computeStats(st)
			statsMap[id] = statVal{cpu: cpu, memUsage: memU, memLimit: memL}
			a.prevCPU[id] = cpuSample{stats: st.CPUStats, at: now}
			continue
		}
		prev, hasPrev := a.prevCPU[id]
		a.prevCPU[id] = cpuSample{stats: st.CPUStats, at: now}
		if hasPrev && now.Sub(prev.at) <= 60*time.Second && prev.stats.SystemCPUUsage > 0 && st.CPUStats.SystemCPUUsage > prev.stats.SystemCPUUsage {
			st.PreCPUStats = prev.stats
			cpu, memU, memL := computeStats(st)
			statsMap[id] = statVal{cpu: cpu, memUsage: memU, memLimit: memL}
		} else {
			_, memU, memL := computeStats(st)
			statsMap[id] = statVal{cpu: 0, memUsage: memU, memLimit: memL}
			coldIDs = append(coldIDs, id)
		}
	}
	a.statsMu.Unlock()

	if len(coldIDs) > 0 && ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return statsMap
		case <-time.After(150 * time.Millisecond):
		}
		raw2 := a.fetchOneShotStats(ctx, coldIDs)
		now2 := time.Now()
		a.statsMu.Lock()
		for _, id := range coldIDs {
			st2, ok := raw2[id]
			if !ok {
				continue
			}
			if st2.PreCPUStats.SystemCPUUsage == 0 {
				if prev, hasPrev := a.prevCPU[id]; hasPrev && prev.stats.SystemCPUUsage > 0 {
					st2.PreCPUStats = prev.stats
				}
			}
			cpu, memU, memL := computeStats(st2)
			statsMap[id] = statVal{cpu: cpu, memUsage: memU, memLimit: memL}
			a.prevCPU[id] = cpuSample{stats: st2.CPUStats, at: now2}
		}
		a.statsMu.Unlock()
	}

	return statsMap
}

type unhealthyDetail struct {
	streak   int
	exitCode *int
	log      string
}

func (a *Adapter) collectUnhealthyDetails(ctx context.Context, ids []string) map[string]unhealthyDetail {
	out := make(map[string]unhealthyDetail, len(ids))
	if len(ids) == 0 {
		return out
	}
	var mu sync.Mutex
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(cid string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			iCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			var detail struct {
				State struct {
					Health *struct {
						Status        string                         `json:"Status"`
						FailingStreak int                            `json:"FailingStreak"`
						Log           []platform.HealthProbeLogEntry `json:"Log"`
					} `json:"Health"`
				} `json:"State"`
			}
			if err := a.getJSON(iCtx, "/containers/"+url.PathEscape(cid)+"/json", &detail); err != nil || detail.State.Health == nil {
				return
			}
			streak, code, summary := platform.ExtractUnhealthySummary("unhealthy", detail.State.Health.FailingStreak, detail.State.Health.Log)
			mu.Lock()
			out[cid] = unhealthyDetail{streak: streak, exitCode: code, log: summary}
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

// ListRuntimeApps 采集主机上全部容器的树状实时运行状态与资源占用。
func (a *Adapter) ListRuntimeApps(ctx context.Context) ([]platform.AppRuntimeTree, error) {
	return a.ListRuntimeAppsWithOptions(ctx, true)
}

// ListRuntimeAppsWithOptions 按需采集主机容器树（withStats=false 时跳过 stats 采样以实现毫秒级首屏）。
func (a *Adapter) ListRuntimeAppsWithOptions(ctx context.Context, withStats bool) ([]platform.AppRuntimeTree, error) {
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
	}

	var filtered []containerSummary
	var runningIDs []string
	var unhealthyIDs []string
	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		filtered = append(filtered, cs)
		if strings.ToLower(cs.State) == "running" {
			runningIDs = append(runningIDs, cs.ID)
			if parseHealthFromStatus(cs.Status) == "unhealthy" {
				unhealthyIDs = append(unhealthyIDs, cs.ID)
			}
		}
	}

	var statsMap map[string]statVal
	if withStats {
		statsMap = a.collectRuntimeStats(ctx, runningIDs)
	}
	unhealthyMap := a.collectUnhealthyDetails(ctx, unhealthyIDs)

	composeMap := make(map[string]*platform.AppRuntimeTree)
	var standaloneApps []platform.AppRuntimeTree
	nowUnix := time.Now().Unix()

	for _, cs := range filtered {
		cName := ""
		if len(cs.Names) > 0 {
			cName = strings.TrimPrefix(cs.Names[0], "/")
		}
		if cName == "" {
			cName = cs.ID[:minLen(len(cs.ID), 12)]
		}
		state := strings.ToLower(strings.TrimSpace(cs.State))
		if state == "" {
			state = "unknown"
		}
		sv := statsMap[cs.ID]
		uh := unhealthyMap[cs.ID]
		cPorts := extractSummaryWebPorts(cs.Ports)
		cStat := platform.ContainerRuntimeStat{
			ID:                  cs.ID[:minLen(len(cs.ID), 12)],
			Name:                cName,
			Service:             strings.TrimSpace(cs.Labels["com.docker.compose.service"]),
			Image:               cs.Image,
			CustomIcon:          pickCustomIconLabel(cs.Labels),
			State:               state,
			Health:              parseHealthFromStatus(cs.Status),
			HealthFailingStreak: uh.streak,
			HealthExitCode:      uh.exitCode,
			HealthLog:           uh.log,
			Uptime:              cs.Status,
			StartedAt:           startedAtFromDockerStatus(cs.Status, cs.Created, nowUnix),
			CPUPercent:          sv.cpu,
			MemUsage:            sv.memUsage,
			MemLimit:            sv.memLimit,
			Ports:               cPorts,
		}

		projName := strings.TrimSpace(cs.Labels["com.docker.compose.project"])
		svcName := strings.TrimSpace(cs.Labels["com.docker.compose.service"])
		projWorkDir := strings.TrimSpace(cs.Labels["com.docker.compose.project.working_dir"])
		var summaryMountSources []string
		for _, m := range cs.Mounts {
			if m.Source != "" {
				summaryMountSources = append(summaryMountSources, m.Source)
			}
		}
		vendorManaged := isVendorManagedContainer(cs.Labels, nil, summaryMountSources)
		if projName != "" && svcName != "" {
			appKey := fmt.Sprintf("%s/compose/%s", a.hostID, projName)
			tree, exists := composeMap[appKey]
			if !exists {
				src := platform.SourceCompose
				if vendorManaged {
					src = platform.SourceVendorManaged
				}
				tree = &platform.AppRuntimeTree{
					Key:        appKey,
					HostID:     a.hostID,
					Name:       projName,
					WorkingDir: projWorkDir,
					Source:     src,
					StatsReady: withStats,
				}
				composeMap[appKey] = tree
			} else {
				if vendorManaged {
					tree.Source = platform.SourceVendorManaged
				}
				if tree.WorkingDir == "" && projWorkDir != "" {
					tree.WorkingDir = projWorkDir
				}
			}
			tree.TotalCount++
			if state == "running" {
				tree.RunningCount++
			}
			tree.CPUPercent = math.Round((tree.CPUPercent+cStat.CPUPercent)*100) / 100
			tree.MemUsage += cStat.MemUsage
			tree.Containers = append(tree.Containers, cStat)
			continue
		}

		src := platform.SourceStandalone
		if vendorManaged {
			src = platform.SourceVendorManaged
		}
		appKey := fmt.Sprintf("%s/container/%s", a.hostID, cName)
		runCnt := 0
		if state == "running" {
			runCnt = 1
		}
		standaloneApps = append(standaloneApps, platform.AppRuntimeTree{
			Key:          appKey,
			HostID:       a.hostID,
			Name:         cName,
			Source:       src,
			RunningCount: runCnt,
			TotalCount:   1,
			CPUPercent:   cStat.CPUPercent,
			MemUsage:     cStat.MemUsage,
			StatsReady:   withStats,
			Containers:   []platform.ContainerRuntimeStat{cStat},
		})
	}

	var result []platform.AppRuntimeTree
	for _, tree := range composeMap {
		sort.Slice(tree.Containers, func(i, j int) bool {
			return tree.Containers[i].Name < tree.Containers[j].Name
		})
		result = append(result, *tree)
	}
	result = append(result, standaloneApps...)
	sort.Slice(result, func(i, j int) bool {
		if result[i].Source != result[j].Source {
			return result[i].Source < result[j].Source
		}
		return result[i].Name < result[j].Name
	})
	return result, nil
}

// enrichComposeSource 读取 Compose YAML 与 .env，提取声明的 services.<name>.image。
func (a *Adapter) enrichComposeSource(ctx context.Context, app *platform.App) {
	if app.Project == nil || len(app.Project.ConfigFiles) == 0 {
		return
	}
	envVars := make(map[string]string)
	envPaths := app.Project.EnvFiles
	if len(envPaths) == 0 && app.Project.WorkingDir != "" {
		envPaths = []string{filepath.ToSlash(filepath.Join(app.Project.WorkingDir, ".env"))}
	}
	for _, ep := range envPaths {
		if b, err := a.tr.ReadFile(ctx, resolvePath(app.Project.WorkingDir, ep)); err == nil {
			for k, v := range parseDotEnv(b) {
				envVars[k] = v
			}
		}
	}

	declaredImages := make(map[string]string)
	readable := false
	for _, cf := range app.Project.ConfigFiles {
		fullPath := resolvePath(app.Project.WorkingDir, cf)
		b, err := a.tr.ReadFile(ctx, fullPath)
		if err != nil {
			continue
		}
		readable = true
		for svc, img := range parseComposeImages(b, envVars) {
			if img != "" {
				declaredImages[svc] = img
			}
		}
	}
	app.Project.SourceReadable = readable
	for i := range app.Services {
		svc := &app.Services[i]
		if img, ok := declaredImages[svc.Name]; ok && img != "" &&
			!strings.Contains(img, "$") &&
			!strings.HasSuffix(img, ":") && !strings.HasSuffix(img, "@") &&
			!strings.HasPrefix(img, ":") && !strings.HasPrefix(img, "@") &&
			!strings.HasPrefix(svc.ImageRef, "sha256:") {
			svc.ImageRef = img
		}
	}
}

// ReadHostFile 读取目标主机指定绝对路径的文件内容（供 .env 读取等调用）。
func (a *Adapter) ReadHostFile(ctx context.Context, filePath string) ([]byte, error) {
	clean, err := transport.ValidateFullWriteFilePath(filePath)
	if err != nil {
		return nil, err
	}
	return a.tr.ReadFile(ctx, clean)
}

// WriteHostFile 将单文件按指定权限原子写入目标主机指定绝对路径（自动创建缺失父目录）。
func (a *Adapter) WriteHostFile(ctx context.Context, filePath string, data []byte, mode uint32) error {
	clean, err := transport.ValidateFullWriteFilePath(filePath)
	if err != nil {
		return err
	}
	perm := os.FileMode(mode)
	if perm == 0 {
		perm = 0o644
	}
	if fwTr, ok := a.tr.(transport.HostFileWriteTransport); ok {
		return fwTr.WriteFileWithPerm(ctx, clean, data, perm)
	}
	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return i18n.NewEngineError(i18n.MsgDockerNoExec)
	}
	return execTr.WriteFileAtomic(ctx, clean, data, "")
}

func (a *Adapter) getJSON(ctx context.Context, path string, out any) error {
	resp, err := a.tr.DoDocker(ctx, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func normalizePlatform(osType, arch string) (osName, normArch, variant string) {
	osName = strings.ToLower(strings.TrimSpace(osType))
	if osName == "" {
		osName = "linux"
	}
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "x86_64", "amd64":
		normArch = "amd64"
	case "aarch64", "arm64":
		normArch = "arm64"
	case "armv7l", "armv7", "armhf":
		normArch = "arm"
		variant = "v7"
	case "armv6l", "armv6":
		normArch = "arm"
		variant = "v6"
	default:
		normArch = strings.ToLower(arch)
	}
	return
}

func splitFiles(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var out []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func resolvePath(workDir, p string) string {
	if strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':') || workDir == "" {
		return p
	}
	return strings.TrimRight(workDir, "/") + "/" + p
}

func filterLabels(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keep := make(map[string]string)
	for k, v := range in {
		if strings.HasPrefix(k, "org.opencontainers.image.") ||
			strings.HasPrefix(k, "org.label-schema.") ||
			strings.HasPrefix(k, "net.unraid.docker.") ||
			strings.HasPrefix(k, "com.docker.compose.") ||
			k == "homepage.icon" {
			keep[k] = v
		}
	}
	return keep
}

func minLen(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// parseComposeImages 解析 Compose YAML 中的 services.<name>.image 并做环境变量插值。
func parseComposeImages(yamlBytes []byte, env map[string]string) map[string]string {
	var doc struct {
		Services map[string]struct {
			Image string `yaml:"image"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil {
		return nil
	}
	out := make(map[string]string, len(doc.Services))
	for name, s := range doc.Services {
		if s.Image != "" {
			out[name] = expandEnv(strings.TrimSpace(s.Image), env)
		}
	}
	return out
}

func expandEnv(s string, env map[string]string) string {
	return ExpandEnv(s, env)
}

func parseDotEnv(b []byte) map[string]string {
	return ParseDotEnv(b)
}
