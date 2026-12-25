package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

// restoreTimeout 是失败回滚（恢复旧容器、清理新容器）使用的独立超时，不受已取消的任务 ctx 影响（审计 L8）。
const restoreTimeout = 60 * time.Second

const dkstoreBackupNameMarker = "-dkstore-bak-"

// parseDKStoreBackupContainerNameEx 解析临时回滚备份容器名：
//   - 迁移格式：<orig>-dkstore-bak-mr-<digits>（单容器迁 Compose 原运行中）或 <orig>-dkstore-bak-ms-<digits>（原已停止）
//   - 重建格式：<orig>-dkstore-bak-r-<digits>（原运行中）或 <orig>-dkstore-bak-s-<digits>（原已停止）
//   - 兼容旧格式：<orig>-dkstore-bak-<digits>（默认按原已停止处理）
func parseDKStoreBackupContainerNameEx(name string) (origName string, wasRunning bool, isMigration bool, isLegacy bool, ok bool) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	idx := strings.LastIndex(clean, dkstoreBackupNameMarker)
	if idx <= 0 {
		return "", false, false, false, false
	}
	origName = clean[:idx]
	suffix := clean[idx+len(dkstoreBackupNameMarker):]
	switch {
	case strings.HasPrefix(suffix, "mr-"):
		wasRunning = true
		isMigration = true
		suffix = suffix[3:]
	case strings.HasPrefix(suffix, "ms-"):
		wasRunning = false
		isMigration = true
		suffix = suffix[3:]
	case strings.HasPrefix(suffix, "r-"):
		wasRunning = true
		suffix = suffix[2:]
	case strings.HasPrefix(suffix, "s-"):
		wasRunning = false
		suffix = suffix[2:]
	default:
		isLegacy = true
	}
	if len(suffix) == 0 {
		return "", false, false, false, false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return "", false, false, false, false
		}
	}
	return origName, wasRunning, isMigration, isLegacy, true
}

// parseDKStoreBackupContainerName 解析临时回滚备份容器名。
func parseDKStoreBackupContainerName(name string) (origName string, wasRunning bool, ok bool) {
	origName, wasRunning, _, _, ok = parseDKStoreBackupContainerNameEx(name)
	return origName, wasRunning, ok
}

// isDKStoreBackupContainerName 判断容器名是否为引擎重建与健康核验窗口期内暂留的旧回滚容器。
func isDKStoreBackupContainerName(name string) bool {
	_, _, ok := parseDKStoreBackupContainerName(name)
	return ok
}

// ReconcileBackupContainers 在当前主机无活跃更新任务时，清扫因断电、重启或网络中断残留的 -dkstore-bak- 备份容器。
func (a *Adapter) ReconcileBackupContainers(ctx context.Context) error {
	return a.ReconcileBackupContainersIfIdle(ctx, nil)
}

// ReconcileBackupContainersIfIdle 在网络往返后与每次删除/改名前复核 isBusy，防止与刚启动的并发更新任务撞车：
//   - 若同名正式容器已不存在（且对单容器迁 Compose 备份，目标 Compose 项目也无已落定容器）：改回原名并按 r/s 决定是否启动；
//   - 若正式容器或迁移目标 Compose 项目已落定：安全删除残留备份容器（不删任何卷）。
func (a *Adapter) ReconcileBackupContainersIfIdle(ctx context.Context, isBusy func() bool) error {
	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return nil
	}
	if isBusy != nil && isBusy() {
		return nil
	}
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return err
	}
	if isBusy != nil && isBusy() {
		return nil
	}
	existingByName := make(map[string]containerSummary, len(list))
	composeByProj := make(map[string][]containerSummary)
	for _, c := range list {
		isBakEntry := isDKStoreBackupContainer(c.Names, "")
		for _, raw := range c.Names {
			clean := strings.TrimPrefix(strings.TrimSpace(raw), "/")
			if clean != "" {
				existingByName[clean] = c
			}
		}
		if !isBakEntry {
			if p := strings.TrimSpace(c.Labels["com.docker.compose.project"]); p != "" {
				lp := strings.ToLower(p)
				composeByProj[lp] = append(composeByProj[lp], c)
				if norm := NormalizeComposeProjectPrefix(p); norm != "" && norm != lp {
					composeByProj[norm] = append(composeByProj[norm], c)
				}
			}
		}
	}
	for _, c := range list {
		if isBusy != nil && isBusy() {
			return nil
		}
		var origName string
		var wasRunning bool
		var isMigration bool
		var isLegacy bool
		var isBak bool
		for _, raw := range c.Names {
			if o, r, mig, leg, ok := parseDKStoreBackupContainerNameEx(raw); ok {
				origName, wasRunning, isMigration, isLegacy, isBak = o, r, mig, leg, true
				break
			}
		}
		if !isBak {
			continue
		}

		// 若属于单容器迁 Compose 的备份（显式 -mr-/-ms- 标记，或旧格式无 r/s 标记且无 compose.project 标签的独立备份），
		// 先检查是否存在项目名匹配 origName / NormalizeComposeProjectPrefix(origName) 的已落定 Compose 项目容器，
		// 避免断电发生在 compose up 成功、删备份之前时误复活旧单容器导致双实例并发写坏挂载数据。
		if isMigration || (isLegacy && strings.TrimSpace(c.Labels["com.docker.compose.project"]) == "") {
			var migratedLive []containerSummary
			seenMigID := make(map[string]bool)
			for _, key := range []string{strings.ToLower(origName), NormalizeComposeProjectPrefix(origName)} {
				if key == "" {
					continue
				}
				for _, mc := range composeByProj[key] {
					if mc.ID != c.ID && !seenMigID[mc.ID] {
						seenMigID[mc.ID] = true
						migratedLive = append(migratedLive, mc)
					}
				}
			}
			if len(migratedLive) > 0 {
				allCreated := true
				for _, mc := range migratedLive {
					if !strings.EqualFold(strings.TrimSpace(mc.State), "created") {
						allCreated = false
						break
					}
				}
				if wasRunning && allCreated {
					allDelOK := true
					for _, mc := range migratedLive {
						if isBusy != nil && isBusy() {
							return nil
						}
						delOK := false
						if resp, err := execTr.RequestDocker(ctx, http.MethodDelete, "/containers/"+url.PathEscape(mc.ID)+"?force=1&v=0", nil, nil); err == nil && resp != nil {
							delOK = resp.StatusCode < 300 || resp.StatusCode == http.StatusNotFound
							_ = resp.Body.Close()
						}
						if !delOK {
							allDelOK = false
						}
					}
					if !allDelOK {
						continue
					}
				} else {
					if isBusy != nil && isBusy() {
						return nil
					}
					if resp, err := execTr.RequestDocker(ctx, http.MethodDelete, "/containers/"+url.PathEscape(c.ID)+"?force=1&v=0", nil, nil); err == nil && resp != nil {
						_ = resp.Body.Close()
					}
					continue
				}
			}
		}

		if live, exists := existingByName[origName]; exists {
			// 若断电发生在同名新容器刚 create 但尚未 start 的瞬间，且更新前原容器处于运行态：
			// 移除未启动的半成品空壳容器，并继续往下将原备份容器改回原名并重新拉起。
			if wasRunning && strings.EqualFold(strings.TrimSpace(live.State), "created") {
				if isBusy != nil && isBusy() {
					return nil
				}
				delOK := false
				if resp, err := execTr.RequestDocker(ctx, http.MethodDelete, "/containers/"+url.PathEscape(live.ID)+"?force=1&v=0", nil, nil); err == nil && resp != nil {
					delOK = resp.StatusCode < 300 || resp.StatusCode == http.StatusNotFound
					_ = resp.Body.Close()
				}
				if !delOK {
					continue
				}
				delete(existingByName, origName)
			} else {
				if isBusy != nil && isBusy() {
					return nil
				}
				// 正式容器已落定（正在运行、更新前本就停止、或已运行后正常退出）：清理遗留的隐藏备份容器（保留全部数据卷）。
				if resp, err := execTr.RequestDocker(ctx, http.MethodDelete, "/containers/"+url.PathEscape(c.ID)+"?force=1&v=0", nil, nil); err == nil && resp != nil {
					_ = resp.Body.Close()
				}
				continue
			}
		}
		if isBusy != nil && isBusy() {
			return nil
		}
		renResp, err := execTr.RequestDocker(ctx, http.MethodPost,
			"/containers/"+url.PathEscape(c.ID)+"/rename?name="+url.QueryEscape(origName), nil, nil)
		if err != nil {
			continue
		}
		renOK := renResp.StatusCode >= 200 && renResp.StatusCode < 300
		_ = renResp.Body.Close()
		if !renOK {
			continue
		}
		existingByName[origName] = c
		if wasRunning && !strings.EqualFold(c.State, "running") {
			if isBusy != nil && isBusy() {
				return nil
			}
			if stResp, stErr := execTr.RequestDocker(ctx, http.MethodPost,
				"/containers/"+url.PathEscape(c.ID)+"/start", nil, nil); stErr == nil && stResp != nil {
				_ = stResp.Body.Close()
			}
		}
	}
	return nil
}

func isDKStoreBackupContainer(names []string, singleName string) bool {
	if singleName != "" && isDKStoreBackupContainerName(singleName) {
		return true
	}
	for _, n := range names {
		if isDKStoreBackupContainerName(n) {
			return true
		}
	}
	return false
}

func (a *Adapter) findTargetContainer(ctx context.Context, req platform.UpdateRequest) (containerID string, rawInspect map[string]any, wasRunning bool, err error) {
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return "", nil, false, err
	}
	var matchedID string
	var fallbackID string
	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		isHit := false
		if req.Source == platform.SourceCompose || req.Source == platform.SourceDSMProject {
			projName := req.AppName
			if req.Project != nil && req.Project.Name != "" {
				projName = req.Project.Name
			}
			if cs.Labels["com.docker.compose.project"] == projName &&
				cs.Labels["com.docker.compose.service"] == req.ServiceName {
				isHit = true
			}
		} else {
			for _, n := range cs.Names {
				clean := strings.TrimPrefix(n, "/")
				if clean == req.ServiceName || clean == req.AppName {
					isHit = true
					break
				}
			}
		}
		if !isHit {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(cs.State), "running") {
			matchedID = cs.ID
			break
		}
		if fallbackID == "" {
			fallbackID = cs.ID
		}
	}
	if matchedID == "" {
		matchedID = fallbackID
	}
	if matchedID == "" {
		return "", nil, false, i18n.NewEngineError(i18n.MsgDockerContainerNotFound, req.AppName, req.ServiceName)
	}

	raw := make(map[string]any)
	if err := a.getJSON(ctx, "/containers/"+url.PathEscape(matchedID)+"/json", &raw); err != nil {
		return "", nil, false, err
	}
	if cfgMap, _ := raw["Config"].(map[string]any); cfgMap != nil {
		if rawLabels, _ := cfgMap["Labels"].(map[string]any); rawLabels != nil {
			if v, _ := rawLabels["dkstore.self"].(string); v == "true" {
				return "", nil, false, i18n.NewEngineError(i18n.MsgDockerContainerNotFound, req.AppName, req.ServiceName)
			}
		}
	}
	running := false
	if st, ok := raw["State"].(map[string]any); ok {
		restarting, _ := st["Restarting"].(bool)
		status, _ := st["Status"].(string)
		statusTrim := strings.ToLower(strings.TrimSpace(status))
		// restarting 崩溃循环中的容器仍占宿主机端口并持续写卷，更新/迁移前需视作运行态先停止并在修复后默认重启；
		// verifyUpdatedService 会单独基于 State.Status == "running" && !Restarting 严格校验新容器。
		if statusTrim != "" {
			running = statusTrim == "running" || statusTrim == "restarting" || restarting
		} else if r, ok := st["Running"].(bool); ok && (r || restarting) {
			running = true
		}
	}
	return matchedID, raw, running, nil
}

// buildCreatePayload 生成新容器的创建参数（审计 H6）：
//   - 只继承用户自定义的 Config：与旧镜像默认 Config 相同的 Env 项、Cmd、Entrypoint、WorkingDir、User、Labels、
//     ExposedPorts、Healthcheck、Volumes、StopSignal 不再传递，让新镜像的默认值生效；
//   - 旧容器 Mounts 中 Type=volume 且未在 HostConfig 中声明的卷（匿名卷或镜像 VOLUME 卷）以同名卷挂载到新容器。
//
// imageCfg 为 nil（读取旧镜像失败）时退化为完整复制旧容器 Config。
func buildCreatePayload(oldID string, rawInspect map[string]any, imageCfg map[string]any, targetImageRef string) map[string]any {
	cfgMap, _ := rawInspect["Config"].(map[string]any)
	payload := make(map[string]any, len(cfgMap)+2)
	for k, v := range cfgMap {
		payload[k] = v
	}
	payload["Image"] = targetImageRef
	if hn, _ := payload["Hostname"].(string); hn != "" && strings.HasPrefix(oldID, hn) {
		delete(payload, "Hostname")
	}

	if imageCfg != nil {
		diffConfigAgainstImage(payload, imageCfg)
	}
	sanitizePayloadVolumes(payload)

	if hostCfg, ok := rawInspect["HostConfig"].(map[string]any); ok && hostCfg != nil {
		hc := make(map[string]any, len(hostCfg)+1)
		for k, v := range hostCfg {
			hc[k] = v
		}
		attachExistingVolumes(hc, rawInspect["Mounts"])
		payload["HostConfig"] = hc
	} else if extra := volumeBindsFromMounts(nil, nil, rawInspect["Mounts"]); len(extra) > 0 {
		payload["HostConfig"] = map[string]any{"Binds": toAnySlice(extra)}
	}
	return payload
}

// diffConfigAgainstImage 从 payload 中移除与旧镜像默认 Config 相同的部分。
func diffConfigAgainstImage(payload, imageCfg map[string]any) {
	// Env：去掉与旧镜像默认完全相同的 KEY=VALUE 项
	if env := toStringSlice(payload["Env"]); env != nil {
		imgEnv := make(map[string]bool)
		for _, e := range toStringSlice(imageCfg["Env"]) {
			imgEnv[e] = true
		}
		var keep []string
		for _, e := range env {
			if !imgEnv[e] {
				keep = append(keep, e)
			}
		}
		if len(keep) == 0 {
			delete(payload, "Env")
		} else {
			payload["Env"] = toAnySlice(keep)
		}
	}

	// Entrypoint / Cmd：Docker 在 Entrypoint 被覆盖时不会再使用镜像的 Cmd，因此仅在 Entrypoint 也沿用镜像默认时才可省略 Cmd
	if sameJSONValue(payload["Entrypoint"], imageCfg["Entrypoint"]) {
		delete(payload, "Entrypoint")
		if sameJSONValue(payload["Cmd"], imageCfg["Cmd"]) {
			delete(payload, "Cmd")
		}
	}

	for _, k := range []string{"WorkingDir", "User", "Healthcheck", "StopSignal"} {
		if v, ok := payload[k]; ok && sameJSONValue(v, imageCfg[k]) {
			delete(payload, k)
		}
	}

	// Labels / ExposedPorts / Volumes：按键去掉与镜像默认相同的项
	for _, k := range []string{"Labels", "ExposedPorts", "Volumes"} {
		cur, ok := payload[k].(map[string]any)
		if !ok {
			if v, exists := payload[k]; exists && v == nil {
				delete(payload, k)
			}
			continue
		}
		img, _ := imageCfg[k].(map[string]any)
		keep := make(map[string]any, len(cur))
		for kk, vv := range cur {
			if iv, exists := img[kk]; exists && sameJSONValue(iv, vv) {
				continue
			}
			keep[kk] = vv
		}
		if len(keep) == 0 {
			delete(payload, k)
		} else {
			payload[k] = keep
		}
	}
}

// attachExistingVolumes 将旧容器上未在 HostConfig.Binds / HostConfig.Mounts 中声明的 volume 挂载以同名卷追加到 Binds。
func attachExistingVolumes(hc map[string]any, mounts any) {
	binds := toStringSlice(hc["Binds"])
	extra := volumeBindsFromMountsFiltered(binds, hc["Mounts"], mounts, false)
	if len(extra) == 0 {
		return
	}
	hc["Binds"] = toAnySlice(append(append([]string(nil), binds...), extra...))
}

// attachExistingAnonymousVolumes 仅继承旧容器上未声明的 64 位匿名卷（避免用户在改配置中删改命名卷后被重新塞回）。
func attachExistingAnonymousVolumes(hc map[string]any, mounts any) {
	binds := toStringSlice(hc["Binds"])
	extra := volumeBindsFromMountsFiltered(binds, hc["Mounts"], mounts, true)
	if len(extra) == 0 {
		return
	}
	hc["Binds"] = toAnySlice(append(append([]string(nil), binds...), extra...))
}

func volumeBindsFromMounts(binds []string, hcMounts any, mounts any) []string {
	return volumeBindsFromMountsFiltered(binds, hcMounts, mounts, false)
}

func volumeBindsFromMountsFiltered(binds []string, hcMounts any, mounts any, anonymousOnly bool) []string {
	cleanMountDest := func(p string) string {
		p = strings.TrimSpace(p)
		if p == "" {
			return ""
		}
		return path.Clean(p)
	}
	declared := make(map[string]bool)
	for _, b := range binds {
		// NOTE: DKStore 管理的容器宿主机均为 Linux Docker，Binds 路径不含 Windows 盘符冒号，保持轻量 strings.Split 即可。
		parts := strings.Split(b, ":")
		if len(parts) >= 2 {
			if cd := cleanMountDest(parts[1]); cd != "" {
				declared[cd] = true
			}
		} else if len(parts) == 1 {
			if cd := cleanMountDest(parts[0]); cd != "" {
				declared[cd] = true
			}
		}
	}
	if list, ok := hcMounts.([]any); ok {
		for _, m := range list {
			if mm, ok := m.(map[string]any); ok {
				if tgt, _ := mm["Target"].(string); tgt != "" {
					if cd := cleanMountDest(tgt); cd != "" {
						declared[cd] = true
					}
				}
			}
		}
	}
	list, _ := mounts.([]any)
	var extra []string
	for _, m := range list {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := mm["Type"].(string)
		name, _ := mm["Name"].(string)
		dest, _ := mm["Destination"].(string)
		cleanDest := cleanMountDest(dest)
		if typ != "volume" || name == "" || cleanDest == "" || !IsValidContainerMountPath(cleanDest) || declared[cleanDest] {
			continue
		}
		if anonymousOnly && !isAnonymousHexVolumeName(strings.TrimSpace(name)) {
			continue
		}
		spec := name + ":" + cleanDest
		if rw, ok := mm["RW"].(bool); ok && !rw {
			spec += ":ro"
		}
		extra = append(extra, spec)
		declared[cleanDest] = true
	}
	return extra
}

// IsValidContainerMountPath 判断容器内挂载目标路径是否为合法绝对路径（排除上游脏镜像遗留的 "--net=host" 等非法 VOLUME 项）。
func IsValidContainerMountPath(dest string) bool {
	s := strings.TrimSpace(dest)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "/") {
		return true
	}
	return len(s) >= 3 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) && s[1] == ':' && (s[2] == '/' || s[2] == '\\')
}

func sanitizePayloadVolumes(payload map[string]any) {
	vols, ok := payload["Volumes"].(map[string]any)
	if !ok {
		return
	}
	keep := make(map[string]any, len(vols))
	for k, v := range vols {
		if IsValidContainerMountPath(k) {
			keep[k] = v
		}
	}
	if len(keep) == 0 {
		delete(payload, "Volumes")
	} else {
		payload["Volumes"] = keep
	}
}

func toStringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, x := range s {
			if str, ok := x.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func toAnySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// sameJSONValue 按 JSON 语义比较两个值（nil 与空数组/空对象/空字符串视为相同）。
func sameJSONValue(a, b any) bool {
	if isEmptyJSON(a) && isEmptyJSON(b) {
		return true
	}
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return reflect.DeepEqual(a, b)
	}
	var na, nb any
	_ = json.Unmarshal(ab, &na)
	_ = json.Unmarshal(bb, &nb)
	return reflect.DeepEqual(na, nb)
}

func isEmptyJSON(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case []string:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	default:
		return false
	}
}

func dockerHTTPErr(status int, body string) string {
	return i18n.EngineDetail(i18n.MsgDockerHTTPStatus, strconv.Itoa(status), body)
}

// recreateContainerViaEngine 通过 Docker Engine API 原位重建单个容器，保留原容器名称、端口、用户自定义环境变量、挂载卷（含匿名卷）、
// 网络、重启策略与 Labels，且若原容器处于停止状态则重建后保持停止（立项文档 §7.2 / 审计 H6）。
func (a *Adapter) recreateContainerViaEngine(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	oldID string,
	rawInspect map[string]any,
	targetImageRef string,
	wasRunning bool,
) (newID string, err error) {
	return a.recreateContainerViaEngineWithOverrides(ctx, execTr, oldID, rawInspect, targetImageRef, wasRunning, nil, nil)
}

func (a *Adapter) recreateContainerViaEngineWithOverrides(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	oldID string,
	rawInspect map[string]any,
	targetImageRef string,
	wasRunning bool,
	overrideEnv *[]platform.EnvVar,
	overridePorts *[]platform.PortBinding,
) (newID string, err error) {
	return a.recreateContainerViaEngineWithState(ctx, execTr, oldID, rawInspect, targetImageRef, wasRunning, wasRunning, overrideEnv, overridePorts)
}

func (a *Adapter) recreateContainerViaEngineWithState(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	oldID string,
	rawInspect map[string]any,
	targetImageRef string,
	wasRunning bool,
	wantRunning bool,
	overrideEnv *[]platform.EnvVar,
	overridePorts *[]platform.PortBinding,
) (newID string, err error) {
	var ov *standaloneOverrides
	if overrideEnv != nil || overridePorts != nil {
		ov = &standaloneOverrides{
			env:   overrideEnv,
			ports: overridePorts,
		}
	}
	return a.recreateContainerViaEngineWithFullOverrides(ctx, execTr, oldID, rawInspect, targetImageRef, wasRunning, wantRunning, ov)
}

func (a *Adapter) recreateContainerViaEngineWithFullOverrides(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	oldID string,
	rawInspect map[string]any,
	targetImageRef string,
	wasRunning bool,
	wantRunning bool,
	ov *standaloneOverrides,
) (newID string, err error) {
	id, commitCleanup, _, err := a.recreateContainerViaEngineDeferred(ctx, execTr, oldID, rawInspect, targetImageRef, wasRunning, wantRunning, ov)
	if err != nil {
		return "", err
	}
	if commitCleanup != nil {
		commitCleanup()
	}
	return id, nil
}

func (a *Adapter) recreateContainerViaEngineDeferred(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	oldID string,
	rawInspect map[string]any,
	targetImageRef string,
	wasRunning bool,
	wantRunning bool,
	ov *standaloneOverrides,
) (newID string, commitCleanup func(), rollbackToOld func() error, err error) {
	rawName, _ := rawInspect["Name"].(string)
	origName := strings.TrimPrefix(rawName, "/")
	if origName == "" {
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerNoContainerName)
	}
	if cfgMap, _ := rawInspect["Config"].(map[string]any); cfgMap == nil {
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerNoContainerConfig)
	}

	// 读取旧镜像默认 Config，用于差分出用户自定义部分
	var imageCfg map[string]any
	if oldImage, _ := rawInspect["Image"].(string); oldImage != "" {
		var img struct {
			Config map[string]any `json:"Config"`
		}
		if err := a.getJSON(ctx, "/images/"+url.PathEscape(oldImage)+"/json", &img); err == nil {
			imageCfg = img.Config
			if imageCfg == nil {
				imageCfg = map[string]any{}
			}
		}
	}
	origNetMode := extractDockerNetworkMode(
		func() map[string]any { h, _ := rawInspect["HostConfig"].(map[string]any); return h }(),
		rawInspect["NetworkSettings"],
	)
	createPayload := buildCreatePayload(oldID, rawInspect, imageCfg, targetImageRef)
	applyStandaloneOverrides(createPayload, rawInspect["Mounts"], ov)

	// 提取原容器连接的全部网络（首个网络放入 NetworkingConfig.EndpointsConfig，其余在 create 后 connect）
	type extraNet struct {
		name string
		cfg  map[string]any
	}
	var extraNetworks []extraNet
	newNetMode := origNetMode
	if ov != nil && ov.networkMode != nil {
		nm := strings.TrimSpace(*ov.networkMode)
		if nm == "" || nm == "default" {
			nm = "bridge"
		}
		newNetMode = nm
	}

	if newNetMode != origNetMode {
		// 用户显式切换了网络模式：host / none / bridge / container:* 不传 EndpointsConfig，自定义网络仅挂载目标网络
		if newNetMode != "host" && newNetMode != "none" && newNetMode != "bridge" && !strings.HasPrefix(newNetMode, "container:") {
			createPayload["NetworkingConfig"] = map[string]any{
				"EndpointsConfig": map[string]any{
					newNetMode: map[string]any{},
				},
			}
		} else {
			delete(createPayload, "NetworkingConfig")
		}
	} else if netSettings, ok := rawInspect["NetworkSettings"].(map[string]any); ok {
		if nets, ok := netSettings["Networks"].(map[string]any); ok && len(nets) > 0 &&
			newNetMode != "host" && newNetMode != "none" && !strings.HasPrefix(newNetMode, "container:") {
			preferredNet := newNetMode
			if preferredNet == "" || preferredNet == "default" {
				preferredNet = "bridge"
			}
			netNames := make([]string, 0, len(nets))
			for netName := range nets {
				netNames = append(netNames, netName)
			}
			sort.Slice(netNames, func(i, j int) bool {
				if (netNames[i] == preferredNet) != (netNames[j] == preferredNet) {
					return netNames[i] == preferredNet
				}
				return netNames[i] < netNames[j]
			})
			firstPlaced := false
			for _, netName := range netNames {
				epCfg, _ := nets[netName].(map[string]any)
				if epCfg == nil {
					continue
				}
				// 清理旧容器专属的运行时状态字段（EndpointID / Gateway / IPAddress / MacAddress），保留 Aliases（剔除旧容器短/全 ID 防无限累加）与 IPAMConfig
				cleanEP := make(map[string]any)
				if rawAliases, ok := epCfg["Aliases"]; ok {
					oldShort := shortID(oldID)
					var kept []any
					for _, a := range toStringSlice(rawAliases) {
						if a == "" || a == oldID || (oldShort != "" && a == oldShort) {
							continue
						}
						kept = append(kept, a)
					}
					if len(kept) > 0 {
						cleanEP["Aliases"] = kept
					}
				}
				if ipam, ok := epCfg["IPAMConfig"]; ok && ipam != nil {
					cleanEP["IPAMConfig"] = ipam
				}
				if !firstPlaced {
					createPayload["NetworkingConfig"] = map[string]any{
						"EndpointsConfig": map[string]any{
							netName: cleanEP,
						},
					}
					if hc, ok := createPayload["HostConfig"].(map[string]any); ok && hc != nil {
						hc["NetworkMode"] = netName
					}
					firstPlaced = true
				} else {
					extraNetworks = append(extraNetworks, extraNet{name: netName, cfg: cleanEP})
				}
			}
		}
	}

	bodyBytes, err := json.Marshal(createPayload)
	if err != nil {
		return "", nil, nil, err
	}

	// 失败回滚使用独立上下文，避免任务 ctx 已取消导致旧容器无法恢复（审计 L8）
	cleanupCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	}
	startOld := func() {
		if !wasRunning {
			return
		}
		rctx, cancel := cleanupCtx()
		defer cancel()
		if r, e := execTr.RequestDocker(rctx, http.MethodPost,
			"/containers/"+url.PathEscape(oldID)+"/start", nil, nil); e == nil {
			_ = r.Body.Close()
		}
	}

	// 1. 若原容器正在运行、崩溃重启中或暂停，先优雅停止（204 已停止，304 原本已停止）
	needStop := wasRunning
	if !needStop {
		if st, ok := rawInspect["State"].(map[string]any); ok {
			stStr := strings.ToLower(strings.TrimSpace(anyToString(st["Status"])))
			restarting, _ := st["Restarting"].(bool)
			runningFlag, _ := st["Running"].(bool)
			if runningFlag || restarting || stStr == "running" || stStr == "restarting" || stStr == "paused" {
				needStop = true
			}
		}
	}
	if needStop {
		resp, err := execTr.RequestDocker(ctx, http.MethodPost, "/containers/"+url.PathEscape(oldID)+"/stop?t=10", nil, nil)
		if err != nil {
			startOld()
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerStopFailed, err.Error())
		}
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
			msg := readBodyString(resp.Body)
			_ = resp.Body.Close()
			startOld()
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerStopFailed, dockerHTTPErr(resp.StatusCode, msg))
		}
		_ = resp.Body.Close()
	}

	// 2. 将旧容器临时改名，以便新容器沿用原名；在后缀中编码更新前运行状态（r=运行中 / s=已停止），
	// 即使本机或远端设备异常断电，恢复上线后也能按原状态精确还原。
	stateTag := "s"
	if wasRunning {
		stateTag = "r"
	}
	backupName := origName + dkstoreBackupNameMarker + stateTag + "-" + strconv.FormatInt(time.Now().Unix()%10000, 10)
	renResp, err := execTr.RequestDocker(ctx, http.MethodPost,
		"/containers/"+url.PathEscape(oldID)+"/rename?name="+url.QueryEscape(backupName), nil, nil)
	if err != nil {
		startOld()
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerRenameFailed, err.Error())
	}
	if renResp.StatusCode >= 300 {
		msg := readBodyString(renResp.Body)
		_ = renResp.Body.Close()
		startOld()
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerRenameFailed, dockerHTTPErr(renResp.StatusCode, msg))
	}
	_ = renResp.Body.Close()

	restoreOld := func() error {
		rctx, cancel := cleanupCtx()
		defer cancel()
		var errs []string
		if r, e := execTr.RequestDocker(rctx, http.MethodPost,
			"/containers/"+url.PathEscape(oldID)+"/rename?name="+url.QueryEscape(origName), nil, nil); e != nil {
			errs = append(errs, "rename backup: "+e.Error())
		} else {
			if r.StatusCode >= 300 {
				errs = append(errs, "rename backup: "+dockerHTTPErr(r.StatusCode, readBodyString(r.Body)))
			}
			_ = r.Body.Close()
		}
		if wasRunning {
			if r, e := execTr.RequestDocker(rctx, http.MethodPost,
				"/containers/"+url.PathEscape(oldID)+"/start", nil, nil); e != nil {
				errs = append(errs, "start backup: "+e.Error())
			} else {
				if r.StatusCode >= 300 && r.StatusCode != http.StatusNotModified {
					errs = append(errs, "start backup: "+dockerHTTPErr(r.StatusCode, readBodyString(r.Body)))
				}
				_ = r.Body.Close()
			}
		}
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, "; "))
		}
		return nil
	}
	removeNew := func(id string) error {
		if id == "" {
			return nil
		}
		rctx, cancel := cleanupCtx()
		defer cancel()
		// 仅删除新容器本身，不带 v=1，避免误删沿用的卷
		r, e := execTr.RequestDocker(rctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=1", nil, nil)
		if e != nil {
			return fmt.Errorf("remove new container: %w", e)
		}
		defer r.Body.Close()
		if r.StatusCode >= 300 && r.StatusCode != http.StatusNotFound {
			return fmt.Errorf("remove new container: %s", dockerHTTPErr(r.StatusCode, readBodyString(r.Body)))
		}
		return nil
	}
	withRollbackErr := func(base string, rbErr error) string {
		if rbErr == nil {
			return base
		}
		return base + " (rollback failed: " + rbErr.Error() + ")"
	}

	// 3. 创建新容器
	crResp, err := execTr.RequestDocker(ctx, http.MethodPost,
		"/containers/create?name="+url.QueryEscape(origName),
		bytes.NewReader(bodyBytes),
		map[string]string{"Content-Type": "application/json"},
	)
	if err != nil {
		rbErr := restoreOld()
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerCreateFailed, withRollbackErr(err.Error(), rbErr))
	}
	if crResp.StatusCode < 200 || crResp.StatusCode >= 300 {
		msg := readBodyString(crResp.Body)
		_ = crResp.Body.Close()
		rbErr := restoreOld()
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerCreateFailed, withRollbackErr(dockerHTTPErr(crResp.StatusCode, msg), rbErr))
	}
	var crRes struct {
		ID string `json:"Id"`
	}
	_ = json.NewDecoder(crResp.Body).Decode(&crRes)
	_ = crResp.Body.Close()
	newID = crRes.ID

	// 4. 连接附加网络
	for _, en := range extraNetworks {
		connBody, _ := json.Marshal(map[string]any{
			"Container":      newID,
			"EndpointConfig": en.cfg,
		})
		r, e := execTr.RequestDocker(ctx, http.MethodPost,
			"/networks/"+url.PathEscape(en.name)+"/connect",
			bytes.NewReader(connBody),
			map[string]string{"Content-Type": "application/json"},
		)
		if e != nil {
			rmErr := removeNew(newID)
			rbErr := restoreOld()
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerCreateFailed, withRollbackErr("network connect "+en.name+": "+e.Error(), errors.Join(rmErr, rbErr)))
		}
		if r.StatusCode >= 300 {
			msg := readBodyString(r.Body)
			_ = r.Body.Close()
			rmErr := removeNew(newID)
			rbErr := restoreOld()
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerCreateFailed, withRollbackErr("network connect "+en.name+": "+dockerHTTPErr(r.StatusCode, msg), errors.Join(rmErr, rbErr)))
		}
		_ = r.Body.Close()
	}

	// 5. 按目标运行状态启动新容器（默认继承原容器运行状态，或按用户显式选择更新后启动/保持停止）
	if wantRunning {
		stResp, err := execTr.RequestDocker(ctx, http.MethodPost, "/containers/"+url.PathEscape(newID)+"/start", nil, nil)
		if err != nil {
			rmErr := removeNew(newID)
			rbErr := restoreOld()
			combined := errors.Join(rmErr, rbErr)
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerStartFailed, withRollbackErr(err.Error(), combined))
		}
		if stResp.StatusCode >= 300 && stResp.StatusCode != http.StatusNotModified {
			msg := readBodyString(stResp.Body)
			_ = stResp.Body.Close()
			rmErr := removeNew(newID)
			rbErr := restoreOld()
			combined := errors.Join(rmErr, rbErr)
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerStartFailed, withRollbackErr(dockerHTTPErr(stResp.StatusCode, msg), combined))
		}
		_ = stResp.Body.Close()
	}

	createdID := newID
	commitCleanup = func() {
		// 新容器健康核验通过后，使用独立上下文移除旧备份容器（force=1&v=0：不删除任何卷，且不受任务 ctx 超时影响避免残留 -dkstore-bak-）
		dctx, dcancel := cleanupCtx()
		if delResp, dErr := execTr.RequestDocker(dctx, http.MethodDelete, "/containers/"+url.PathEscape(oldID)+"?force=1&v=0", nil, nil); dErr == nil {
			_ = delResp.Body.Close()
		}
		dcancel()
	}
	rollbackToOld = func() error {
		rmErr := removeNew(createdID)
		rbErr := restoreOld()
		return errors.Join(rmErr, rbErr)
	}
	return createdID, commitCleanup, rollbackToOld, nil
}

func (a *Adapter) verifyUpdatedService(
	ctx context.Context,
	req platform.UpdateRequest,
	expectedNewImageID string,
	expectedNewRepoDigest string,
	wasRunning bool,
) (*platform.UpdateResult, error) {
	cid, raw, running, err := a.findTargetContainer(ctx, req)
	if err != nil {
		return nil, err
	}
	actualImageID, _ := raw["Image"].(string)
	if expectedNewImageID != "" && actualImageID != expectedNewImageID {
		return nil, i18n.NewEngineError(i18n.MsgDockerImageNotSwitched, shortID(expectedNewImageID), shortID(actualImageID))
	}
	if wasRunning && !running {
		return nil, i18n.NewEngineError(i18n.MsgDockerNotRunning)
	}

	stateStr := "stopped"
	healthStr := "none"
	restartingNow := false
	if st, ok := raw["State"].(map[string]any); ok {
		if s, ok := st["Status"].(string); ok && s != "" {
			stateStr = s
		}
		if r, ok := st["Restarting"].(bool); ok && r {
			restartingNow = true
		}
		if h, ok := st["Health"].(map[string]any); ok {
			if hs, ok := h["Status"].(string); ok && hs != "" {
				healthStr = hs
			}
		}
	}
	if wasRunning {
		if restartingNow || !strings.EqualFold(strings.TrimSpace(stateStr), "running") {
			return nil, i18n.NewEngineError(i18n.MsgDockerNotRunning)
		}
	}

	// 若容器配置了 Healthcheck 且处于 starting（或启动瞬间短暂 unhealthy），最多等待 12 秒观察健康状态；避免低配 NAS 重型应用首检短暂 unhealthy 直接误触发回滚。
	if wasRunning && (strings.EqualFold(strings.TrimSpace(healthStr), "starting") || strings.EqualFold(strings.TrimSpace(healthStr), "unhealthy")) {
		deadline := time.NewTimer(12 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(1500 * time.Millisecond)
		defer tick.Stop()
	waitLoop:
		for {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-deadline.C:
				break waitLoop
			case <-tick.C:
			}
			cidCur, latestRaw, runningNow, err := a.findTargetContainer(ctx, req)
			if err != nil {
				return nil, err
			}
			if cidCur == "" || !runningNow {
				return nil, i18n.NewEngineError(i18n.MsgDockerNotRunning)
			}
			cid = cidCur
			if st, ok := latestRaw["State"].(map[string]any); ok {
				if s, ok := st["Status"].(string); ok && s != "" {
					stateStr = s
					if !strings.EqualFold(strings.TrimSpace(s), "running") {
						return nil, i18n.NewEngineError(i18n.MsgDockerNotRunning)
					}
				}
				if restarting, ok := st["Restarting"].(bool); ok && restarting {
					return nil, i18n.NewEngineError(i18n.MsgDockerNotRunning)
				}
				if h, ok := st["Health"].(map[string]any); ok {
					if hs, ok := h["Status"].(string); ok {
						healthStr = hs
						if strings.EqualFold(strings.TrimSpace(hs), "healthy") {
							break waitLoop
						}
					}
				}
			}
		}
		if strings.EqualFold(strings.TrimSpace(healthStr), "unhealthy") {
			return nil, i18n.NewEngineError(i18n.MsgDockerUnhealthy)
		}
	}

	return &platform.UpdateResult{
		NewImageID:     actualImageID,
		NewRepoDigest:  expectedNewRepoDigest,
		NewContainerID: cid,
		ContainerState: stateStr,
		HealthStatus:   healthStr,
	}, nil
}
