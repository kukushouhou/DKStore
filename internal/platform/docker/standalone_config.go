package docker

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

type standaloneOverrides struct {
	env           *[]platform.EnvVar
	ports         *[]platform.PortBinding
	volumes       *[]platform.VolumeBinding
	devices       *[]platform.DeviceBinding
	networkMode   *string
	restartPolicy *string
	user          *string
	privileged    *bool
	capAdd        *[]string
	hostname      *string
	extraHosts    *[]string
	cmd           *[]string
}

// GetStandaloneConfig 读取非 YAML 独立容器当前的镜像、网络、权限、环境变量、端口映射、挂载目录与硬件设备（附录 E.4）。
func (a *Adapter) GetStandaloneConfig(ctx context.Context, appName, serviceName string) (*platform.StandaloneConfig, error) {
	cid, rawInspect, _, err := a.findTargetContainer(ctx, platform.UpdateRequest{
		AppName:     appName,
		ServiceName: serviceName,
		Source:      platform.SourceStandalone,
	})
	if err != nil {
		return nil, err
	}

	rawName, _ := rawInspect["Name"].(string)
	cName := strings.TrimPrefix(strings.TrimSpace(rawName), "/")
	if cName == "" {
		cName = appName
	}

	cfgMap, _ := rawInspect["Config"].(map[string]any)
	imageRef, _ := cfgMap["Image"].(string)
	if labels, ok := cfgMap["Labels"].(map[string]any); ok {
		if proj, _ := labels["com.docker.compose.project"].(string); strings.TrimSpace(proj) != "" {
			return &platform.StandaloneConfig{
				Editable:      false,
				ContainerName: cName,
				ImageRef:      imageRef,
				Env:           []platform.EnvVar{},
				Ports:         []platform.PortBinding{},
				Volumes:       []platform.VolumeBinding{},
				Devices:       []platform.DeviceBinding{},
			}, nil
		}
	}

	// 读取旧镜像默认 Env、User、Entrypoint 与 Cmd，仅返回用户自定义的部分（避免镜像内置 PATH/默认用户/默认启动命令污染表单）
	imgEnvSet := make(map[string]bool)
	imgDefaultUser := ""
	var imgDefaultCmd, imgDefaultEntrypoint any
	if oldImage, _ := rawInspect["Image"].(string); oldImage != "" {
		var img struct {
			Config map[string]any `json:"Config"`
		}
		if a.getJSON(ctx, "/images/"+url.PathEscape(oldImage)+"/json", &img) == nil && img.Config != nil {
			for _, e := range toStringSlice(img.Config["Env"]) {
				imgEnvSet[e] = true
			}
			imgDefaultUser, _ = img.Config["User"].(string)
			imgDefaultCmd = img.Config["Cmd"]
			imgDefaultEntrypoint = img.Config["Entrypoint"]
		}
	}

	var customCmd []string
	if rawCmd := toStringSlice(cfgMap["Cmd"]); len(rawCmd) > 0 &&
		(!sameJSONValue(cfgMap["Cmd"], imgDefaultCmd) || !sameJSONValue(cfgMap["Entrypoint"], imgDefaultEntrypoint)) {
		customCmd = rawCmd
	}

	envList := []platform.EnvVar{}
	for _, rawEnv := range toStringSlice(cfgMap["Env"]) {
		if imgEnvSet[rawEnv] {
			continue
		}
		k, v, ok := strings.Cut(rawEnv, "=")
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if !ok {
			v = ""
		}
		envList = append(envList, platform.EnvVar{Key: k, Value: v})
	}

	customUser, _ := cfgMap["User"].(string)
	customUser = strings.TrimSpace(customUser)
	if customUser == strings.TrimSpace(imgDefaultUser) {
		customUser = ""
	}

	customHostname, _ := cfgMap["Hostname"].(string)
	customHostname = strings.TrimSpace(customHostname)
	domainName, _ := cfgMap["Domainname"].(string)
	if customHostname != "" {
		if (cid != "" && strings.HasPrefix(strings.TrimPrefix(cid, "sha256:"), customHostname)) ||
			(strings.TrimSpace(domainName) == "" && isAutoDockerHexHostname(customHostname)) {
			customHostname = ""
		}
	}

	hostCfg, _ := rawInspect["HostConfig"].(map[string]any)
	netMode := extractDockerNetworkMode(hostCfg, rawInspect["NetworkSettings"])
	restartPolicy := extractDockerRestartPolicy(hostCfg)
	privileged := false
	if hostCfg != nil {
		privileged, _ = hostCfg["Privileged"].(bool)
	}
	var capAdd, extraHosts []string
	if hostCfg != nil {
		rawCaps := toStringSlice(hostCfg["CapAdd"])
		// 仅当未配置 CapDrop 时过滤 14 项默认能力；若设置了 CapDrop（如 ALL），必须完整保留全部 CapAdd 避免启动权限失败
		if len(toStringSlice(hostCfg["CapDrop"])) > 0 {
			for _, c := range rawCaps {
				if clean := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_"); clean != "" {
					capAdd = append(capAdd, clean)
				}
			}
		} else {
			capAdd = filterNonDefaultCapAdd(rawCaps)
		}
		extraHosts = toStringSlice(hostCfg["ExtraHosts"])
	}
	ports := extractDockerPorts(hostCfg)
	volumes := extractDockerVolumes(rawInspect["Mounts"], hostCfg)
	devices := extractDockerDevices(hostCfg)

	return &platform.StandaloneConfig{
		Editable:      true,
		ContainerName: cName,
		ImageRef:      imageRef,
		NetworkMode:   netMode,
		RestartPolicy: restartPolicy,
		User:          customUser,
		Privileged:    privileged,
		CapAdd:        capAdd,
		Hostname:      customHostname,
		ExtraHosts:    extraHosts,
		Cmd:           customCmd,
		Env:           envList,
		Ports:         ports,
		Volumes:       volumes,
		Devices:       devices,
	}, nil
}

// UpdateStandaloneConfig 拉取目标镜像并更新独立容器的环境变量与端口映射，失败时自动恢复原备份容器（附录 E.4）。
func (a *Adapter) UpdateStandaloneConfig(
	ctx context.Context,
	req platform.StandaloneUpdateRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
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

	upReq := platform.UpdateRequest{
		AppName:         req.AppName,
		ServiceName:     req.ServiceName,
		Source:          platform.SourceStandalone,
		ExpectedImageID: req.ExpectedImageID,
		OldImageRef:     req.OldImageRef,
		TargetImageRef:  req.TargetImageRef,
		RegistryAuthB64: req.RegistryAuthB64,
	}

	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Checking standalone container & configuration",
		Percent:    0,
		LogChunk:   "Checking standalone container & configuration...\r\n",
	})
	targetContainerID, rawInspect, wasRunning, err := a.findTargetContainer(ctx, upReq)
	if err != nil {
		return nil, &platform.UpdateError{Code: "precheck_failed", Message: i18n.DetailOf(err)}
	}
	curImageID, _ := rawInspect["Image"].(string)
	if req.ExpectedImageID != "" && curImageID != "" &&
		!strings.HasPrefix(curImageID, req.ExpectedImageID) && !strings.HasPrefix(req.ExpectedImageID, curImageID) {
		return nil, &platform.UpdateError{
			Code:    "external_conflict",
			Message: i18n.EngineDetail(i18n.MsgDockerImageChanged, shortID(req.ExpectedImageID), shortID(curImageID)),
		}
	}
	wantRunning := wasRunning
	if req.StartAfter != nil {
		wantRunning = *req.StartAfter
	}
	addLog("precheck ok: container=%s image=%s wasRunning=%v wantRunning=%v", shortID(targetContainerID), shortID(curImageID), wasRunning, wantRunning)

	var (
		newImageID    string
		newRepoDigest string
	)
	if req.LocalImageOnly {
		// 先解析 TargetImageRef 在宿主机本地实际指向的镜像 ID 与摘要，避免同标签已被其他任务拉新时与 curImageID 不一致导致 verify_failed 误回滚
		if strings.TrimSpace(req.TargetImageRef) != "" {
			var ii imageInspect
			if iErr := a.getJSON(ctx, "/images/"+url.PathEscape(req.TargetImageRef)+"/json", &ii); iErr == nil && ii.ID != "" {
				newImageID = ii.ID
				for _, rd := range ii.RepoDigests {
					if idx := strings.Index(rd, "@"); idx >= 0 {
						newRepoDigest = rd[idx+1:]
						break
					}
				}
			}
		}
		if newImageID == "" {
			newImageID = curImageID
		}
		if newImageID == "" {
			newImageID = req.LocalImageID
		}
		emit(platform.PullProgress{
			Phase:      "recreating",
			StatusText: "Reusing existing local image",
			Percent:    85,
			LogChunk:   fmt.Sprintf("Image unchanged, reusing existing local image %s ...\r\n", shortID(newImageID)),
		})
		addLog("image unchanged, skipping remote pull: id=%s", shortID(newImageID))
	} else {
		emit(platform.PullProgress{
			Phase:      "pulling",
			StatusText: "Pulling image " + req.TargetImageRef,
			Percent:    0,
			LogChunk:   fmt.Sprintf("Pulling image %s ...\r\n", req.TargetImageRef),
		})
		newImageID, newRepoDigest, err = a.pullImageWithMirrorPairsAndAuth(ctx, execTr, req.TargetImageRef, req.RegistryAuthB64, req.MirrorAuths, req.LayerSizes, req.MirrorPairs, emit)
		if err != nil {
			return nil, &platform.UpdateError{Code: "pull_failed", Message: i18n.DetailOf(err)}
		}
		addLog("image pulled: id=%s digest=%s", shortID(newImageID), newRepoDigest)
	}

	emit(platform.PullProgress{
		Phase:      "recreating",
		StatusText: "Recreating standalone container with updated config",
		Percent:    90,
		LogChunk:   "Applying updated environment & port bindings and recreating container...\r\n",
	})
	envCopy := append([]platform.EnvVar(nil), req.Env...)
	portsCopy := append([]platform.PortBinding(nil), req.Ports...)
	ov := &standaloneOverrides{
		env:           &envCopy,
		ports:         &portsCopy,
		volumes:       req.Volumes,
		devices:       req.Devices,
		networkMode:   req.NetworkMode,
		restartPolicy: req.RestartPolicy,
		user:          req.User,
		privileged:    req.Privileged,
		capAdd:        req.CapAdd,
		hostname:      req.Hostname,
		extraHosts:    req.ExtraHosts,
		cmd:           req.Cmd,
	}
	newCID, commitCleanup, rollbackOld, err := a.recreateContainerViaEngineDeferred(ctx, execTr, targetContainerID, rawInspect, req.TargetImageRef, wasRunning, wantRunning, ov)
	if err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: i18n.DetailOf(err)}
	}
	addLog("recreated standalone container via Engine API: %s", shortID(newCID))

	emit(platform.PullProgress{
		Phase:      "verifying",
		StatusText: "Verifying container state & switched image",
		Percent:    95,
		LogChunk:   "Verifying container state & switched image...\r\n",
	})
	res, err := a.verifyUpdatedService(ctx, upReq, newImageID, newRepoDigest, wantRunning)
	if err != nil {
		detail := i18n.DetailOf(err)
		if rollbackOld != nil {
			if rbErr := rollbackOld(); rbErr != nil {
				addLog("verify failed, rollback standalone container to %s FAILED: %v", shortID(targetContainerID), rbErr)
				detail = i18n.EngineDetail(i18n.MsgDockerRollbackFailed, detail, rbErr.Error())
			} else {
				addLog("verify failed, rolled back standalone container to %s", shortID(targetContainerID))
			}
		}
		return nil, &platform.UpdateError{Code: "verify_failed", Message: detail}
	}
	if commitCleanup != nil {
		commitCleanup()
	}
	res.Logs = logs
	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "Update completed",
		Percent:    100,
	})
	return res, nil
}

func applyPayloadOverrides(payload map[string]any, overrideEnv *[]platform.EnvVar, overridePorts *[]platform.PortBinding) {
	applyStandaloneOverrides(payload, nil, &standaloneOverrides{
		env:   overrideEnv,
		ports: overridePorts,
	})
}

func applyStandaloneOverrides(payload map[string]any, origMounts any, ov *standaloneOverrides) {
	if ov == nil {
		return
	}
	ensureHC := func() map[string]any {
		hc, _ := payload["HostConfig"].(map[string]any)
		if hc == nil {
			hc = make(map[string]any)
			payload["HostConfig"] = hc
		}
		return hc
	}

	if ov.env != nil {
		envStrs := make([]string, 0, len(*ov.env))
		for _, e := range *ov.env {
			k := strings.TrimSpace(e.Key)
			if k == "" {
				continue
			}
			envStrs = append(envStrs, k+"="+e.Value)
		}
		if len(envStrs) == 0 {
			delete(payload, "Env")
		} else {
			payload["Env"] = toAnySlice(envStrs)
		}
	}

	if ov.ports != nil {
		hc := ensureHC()
		prevBindings := make(map[string]bool)
		if oldPB, ok := hc["PortBindings"].(map[string]any); ok {
			for k := range oldPB {
				prevBindings[k] = true
			}
		}
		exposed := make(map[string]any)
		if prevExp, ok := payload["ExposedPorts"].(map[string]any); ok {
			for k, v := range prevExp {
				if !prevBindings[k] {
					exposed[k] = v
				}
			}
		}
		portBindings := make(map[string]any)
		for _, p := range *ov.ports {
			cPortSpec := strings.TrimSpace(p.ContainerPort)
			if cPortSpec == "" {
				continue
			}
			proto := strings.ToLower(strings.TrimSpace(p.Protocol))
			if proto == "" {
				proto = "tcp"
			}
			cPorts := expandPortRangeSpec(cPortSpec)
			rawHP := strings.TrimSpace(p.HostPort)
			if len(cPorts) == 1 {
				// 单容器端口保留原始 HostPort（支持 Docker 原生 `-p 8000-8002:80` 宿主机范围绑定单容器端口）
				key := cPorts[0] + "/" + proto
				exposed[key] = map[string]any{}
				curList, _ := portBindings[key].([]map[string]string)
				curList = append(curList, map[string]string{
					"HostIp":   strings.TrimSpace(p.HostIP),
					"HostPort": rawHP,
				})
				portBindings[key] = curList
				continue
			}
			hPorts := expandPortRangeSpec(rawHP)
			for i, cp := range cPorts {
				key := cp + "/" + proto
				exposed[key] = map[string]any{}
				hp := ""
				if len(hPorts) == len(cPorts) {
					hp = hPorts[i]
				}
				curList, _ := portBindings[key].([]map[string]string)
				curList = append(curList, map[string]string{
					"HostIp":   strings.TrimSpace(p.HostIP),
					"HostPort": hp,
				})
				portBindings[key] = curList
			}
		}
		hc["PortBindings"] = portBindings
		if len(exposed) == 0 {
			delete(payload, "ExposedPorts")
		} else {
			payload["ExposedPorts"] = exposed
		}
	}

	if ov.volumes != nil {
		hc := ensureHC()
		binds := make([]string, 0, len(*ov.volumes))
		anonVols, _ := payload["Volumes"].(map[string]any)
		for _, v := range *ov.volumes {
			hp := strings.TrimSpace(v.HostPath)
			cp := strings.TrimSpace(v.ContainerPath)
			if cp == "" {
				continue
			}
			if hp == "" {
				if anonVols == nil {
					anonVols = make(map[string]any)
				}
				anonVols[cp] = map[string]any{}
				continue
			}
			spec := hp + ":" + cp
			modeStr := strings.TrimSpace(v.Mode)
			if modeStr != "" && !strings.EqualFold(modeStr, "rw") {
				spec += ":" + modeStr
			}
			binds = append(binds, spec)
		}
		if len(anonVols) > 0 {
			payload["Volumes"] = anonVols
		}
		if prevMounts, ok := hc["Mounts"].([]any); ok && len(prevMounts) > 0 {
			var keptSpecial []any
			for _, m := range prevMounts {
				if mm, ok := m.(map[string]any); ok {
					typ := strings.TrimSpace(anyToString(mm["Type"]))
					if typ != "" && !strings.EqualFold(typ, "bind") && !strings.EqualFold(typ, "volume") {
						keptSpecial = append(keptSpecial, m)
					}
				}
			}
			if len(keptSpecial) > 0 {
				hc["Mounts"] = keptSpecial
			} else {
				delete(hc, "Mounts")
			}
		} else {
			delete(hc, "Mounts")
		}
		hc["Binds"] = toAnySlice(binds)
		attachExistingAnonymousVolumes(hc, origMounts)
	}

	if ov.devices != nil {
		hc := ensureHC()
		devs := make([]any, 0, len(*ov.devices))
		for _, d := range *ov.devices {
			hp := strings.TrimSpace(d.HostPath)
			cp := strings.TrimSpace(d.ContainerPath)
			if hp == "" && cp == "" {
				continue
			}
			if cp == "" {
				cp = hp
			}
			if hp == "" {
				hp = cp
			}
			perm := strings.TrimSpace(d.Permissions)
			if perm == "" {
				perm = "rwm"
			}
			devs = append(devs, map[string]any{
				"PathOnHost":        hp,
				"PathInContainer":   cp,
				"CgroupPermissions": perm,
			})
		}
		hc["Devices"] = devs
	}

	if ov.networkMode != nil {
		hc := ensureHC()
		nm := strings.TrimSpace(*ov.networkMode)
		if nm == "" || nm == "default" {
			nm = "bridge"
		}
		hc["NetworkMode"] = nm
		if nm == "host" || nm == "none" || strings.HasPrefix(nm, "container:") {
			delete(hc, "PortBindings")
		}
		if strings.HasPrefix(nm, "container:") {
			delete(payload, "ExposedPorts")
			delete(payload, "Hostname")
			delete(payload, "Domainname")
			delete(hc, "ExtraHosts")
		}
	}

	if ov.restartPolicy != nil {
		hc := ensureHC()
		rp := strings.TrimSpace(*ov.restartPolicy)
		if rp == "" {
			rp = "no"
		}
		rpMap := map[string]any{"Name": rp}
		if baseName, retryStr, hasColon := strings.Cut(rp, ":"); hasColon && strings.EqualFold(strings.TrimSpace(baseName), "on-failure") {
			rpMap["Name"] = "on-failure"
			if n, err := strconv.Atoi(strings.TrimSpace(retryStr)); err == nil && n > 0 {
				rpMap["MaximumRetryCount"] = n
			}
		} else if rp == "on-failure" {
			if prevRP, ok := hc["RestartPolicy"].(map[string]any); ok {
				if prevName, _ := prevRP["Name"].(string); prevName == "on-failure" {
					if maxRetry, exists := prevRP["MaximumRetryCount"]; exists {
						rpMap["MaximumRetryCount"] = maxRetry
					}
				}
			}
		}
		hc["RestartPolicy"] = rpMap
	}

	if ov.user != nil {
		u := strings.TrimSpace(*ov.user)
		if u == "" {
			delete(payload, "User")
		} else {
			payload["User"] = u
		}
	}

	if ov.privileged != nil {
		hc := ensureHC()
		hc["Privileged"] = *ov.privileged
	}

	if ov.capAdd != nil {
		hc := ensureHC()
		var caps []string
		for _, c := range *ov.capAdd {
			if s := strings.TrimSpace(c); s != "" {
				caps = append(caps, s)
			}
		}
		if len(caps) == 0 {
			delete(hc, "CapAdd")
		} else {
			hc["CapAdd"] = toAnySlice(caps)
		}
	}

	if ov.hostname != nil {
		hc, _ := payload["HostConfig"].(map[string]any)
		nm, _ := hc["NetworkMode"].(string)
		hn := strings.TrimSpace(*ov.hostname)
		if hn == "" || strings.HasPrefix(strings.TrimSpace(nm), "container:") {
			delete(payload, "Hostname")
		} else {
			payload["Hostname"] = hn
		}
	}

	if ov.extraHosts != nil {
		hc := ensureHC()
		nm, _ := hc["NetworkMode"].(string)
		if strings.HasPrefix(strings.TrimSpace(nm), "container:") {
			delete(hc, "ExtraHosts")
		} else {
			var hosts []string
			for _, h := range *ov.extraHosts {
				if s := strings.TrimSpace(h); s != "" {
					hosts = append(hosts, s)
				}
			}
			if len(hosts) == 0 {
				delete(hc, "ExtraHosts")
			} else {
				hc["ExtraHosts"] = toAnySlice(hosts)
			}
		}
	}

	if ov.cmd != nil {
		if len(*ov.cmd) == 0 {
			delete(payload, "Cmd")
		} else {
			payload["Cmd"] = toAnySlice(*ov.cmd)
		}
	}
}

func expandPortRangeSpec(spec string) []string {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	if startStr, endStr, ok := strings.Cut(spec, "-"); ok {
		sNum, err1 := strconv.Atoi(strings.TrimSpace(startStr))
		eNum, err2 := strconv.Atoi(strings.TrimSpace(endStr))
		if err1 == nil && err2 == nil && sNum > 0 && eNum >= sNum && eNum <= 65535 && (eNum-sNum) <= 1024 {
			out := make([]string, 0, eNum-sNum+1)
			for p := sNum; p <= eNum; p++ {
				out = append(out, strconv.Itoa(p))
			}
			return out
		}
	}
	return []string{spec}
}

func extractDockerNetworkMode(hostCfg map[string]any, netSettings any) string {
	nm := ""
	if hostCfg != nil {
		nm, _ = hostCfg["NetworkMode"].(string)
		nm = strings.TrimSpace(nm)
	}
	if nm == "" || nm == "default" {
		if nsMap, ok := netSettings.(map[string]any); ok {
			if nets, ok := nsMap["Networks"].(map[string]any); ok && len(nets) == 1 {
				for k := range nets {
					if k != "" && k != "bridge" {
						return k
					}
				}
			}
		}
		return "bridge"
	}
	// 若 HostConfig.NetworkMode 存的是 12/64 位十六进制网络 ID，尝试从 NetworkSettings.Networks 反解网络名，避免改配丢失静态 IP
	if nsMap, ok := netSettings.(map[string]any); ok {
		if nets, ok := nsMap["Networks"].(map[string]any); ok {
			if _, directOK := nets[nm]; !directOK {
				for netName, rawEP := range nets {
					ep, _ := rawEP.(map[string]any)
					if ep == nil {
						continue
					}
					nid, _ := ep["NetworkID"].(string)
					nid = strings.TrimSpace(nid)
					if nid != "" && (nid == nm || (len(nm) >= 12 && strings.HasPrefix(nid, nm))) {
						return netName
					}
				}
			}
		}
	}
	return nm
}

func extractDockerRestartPolicy(hostCfg map[string]any) string {
	if hostCfg == nil {
		return ""
	}
	rp, _ := hostCfg["RestartPolicy"].(map[string]any)
	if rp == nil {
		return ""
	}
	name, _ := rp["Name"].(string)
	name = strings.TrimSpace(name)
	if name == "no" {
		return ""
	}
	return name
}

func extractDockerDevices(hostCfg map[string]any) []platform.DeviceBinding {
	out := []platform.DeviceBinding{}
	if hostCfg == nil {
		return out
	}
	list, _ := hostCfg["Devices"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		hp, _ := m["PathOnHost"].(string)
		cp, _ := m["PathInContainer"].(string)
		perm, _ := m["CgroupPermissions"].(string)
		hp = strings.TrimSpace(hp)
		cp = strings.TrimSpace(cp)
		perm = strings.TrimSpace(perm)
		if hp == "" && cp == "" {
			continue
		}
		if cp == "" {
			cp = hp
		}
		out = append(out, platform.DeviceBinding{
			HostPath:      hp,
			ContainerPath: cp,
			Permissions:   perm,
		})
	}
	return out
}

func isAnonymousHexVolumeName(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func extractDockerPorts(hostCfg map[string]any) []platform.PortBinding {
	out := []platform.PortBinding{}
	if hostCfg == nil {
		return out
	}
	pbMap, ok := hostCfg["PortBindings"].(map[string]any)
	if !ok || len(pbMap) == 0 {
		return out
	}
	keys := make([]string, 0, len(pbMap))
	for k := range pbMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cPort, proto, hasProto := strings.Cut(k, "/")
		if !hasProto || proto == "" {
			proto = "tcp"
		}
		list, _ := pbMap[k].([]any)
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			hostIP, _ := m["HostIp"].(string)
			hostPort, _ := m["HostPort"].(string)
			out = append(out, platform.PortBinding{
				HostIP:        strings.TrimSpace(hostIP),
				HostPort:      strings.TrimSpace(hostPort),
				ContainerPort: strings.TrimSpace(cPort),
				Protocol:      strings.ToLower(strings.TrimSpace(proto)),
			})
		}
	}
	return out
}

func extractDockerVolumes(mounts any, hostCfg map[string]any) []platform.VolumeBinding {
	out := []platform.VolumeBinding{}
	if list, ok := mounts.([]any); ok && len(list) > 0 {
		for _, m := range list {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := mm["Type"].(string)
			volName, _ := mm["Name"].(string)
			src, _ := mm["Source"].(string)
			dst, _ := mm["Destination"].(string)
			volName = strings.TrimSpace(volName)
			src = strings.TrimSpace(src)
			dst = strings.TrimSpace(dst)
			if dst == "" {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(typ)) {
			case "bind":
				if src == "" {
					continue
				}
			case "volume":
				if volName == "" || isAnonymousHexVolumeName(volName) {
					// 镜像自身或重建继承的 64 位匿名卷不在可视化/命令行中展开（重建时由 attachExistingVolumes 自动继承原卷）
					continue
				}
				src = volName
			case "":
				// 兼容旧版 Docker Engine API（Mounts 条目未返回 Type 字段：有 Name 为卷，否则有 Source 为目录挂载）
				if volName != "" {
					if isAnonymousHexVolumeName(volName) {
						continue
					}
					src = volName
				} else if src == "" {
					continue
				}
			default:
				// tmpfs / npipe 等非卷挂载类型由 HostConfig.Mounts 独立保留，不可混入 Volumes / Binds
				continue
			}
			mode := strings.TrimSpace(func() string {
				s, _ := mm["Mode"].(string)
				return s
			}())
			if mode == "" {
				if rw, ok := mm["RW"].(bool); ok && !rw {
					mode = "ro"
				} else {
					mode = "rw"
				}
			}
			// 若 Propagation 为非默认传播方式（shared/rshared/slave/rslave/private/rprivate）且未包含在 Mode 中，一并保留
			if prop, _ := mm["Propagation"].(string); prop != "" && prop != "rprivate" {
				hasProp := false
				for _, seg := range strings.Split(mode, ",") {
					if strings.EqualFold(strings.TrimSpace(seg), prop) {
						hasProp = true
						break
					}
				}
				if !hasProp {
					mode = mode + "," + prop
				}
			}
			out = append(out, platform.VolumeBinding{
				HostPath:      src,
				ContainerPath: dst,
				Mode:          mode,
			})
		}
		return out
	}
	if hostCfg != nil {
		for _, b := range toStringSlice(hostCfg["Binds"]) {
			parts := SplitComposeColonFields(b)
			if len(parts) < 2 {
				continue
			}
			if isAnonymousHexVolumeName(strings.TrimSpace(parts[0])) {
				continue
			}
			mode := "rw"
			if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
				mode = strings.TrimSpace(parts[2])
			}
			out = append(out, platform.VolumeBinding{
				HostPath:      parts[0],
				ContainerPath: parts[1],
				Mode:          mode,
			})
		}
	}
	return out
}

func isAutoDockerHexHostname(h string) bool {
	if len(h) != 12 {
		return false
	}
	for i := 0; i < 12; i++ {
		c := h[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

var defaultDockerCaps = map[string]bool{
	"AUDIT_WRITE":      true,
	"CHOWN":            true,
	"DAC_OVERRIDE":     true,
	"FOWNER":           true,
	"FSETID":           true,
	"KILL":             true,
	"MKNOD":            true,
	"NET_BIND_SERVICE": true,
	"NET_RAW":          true,
	"SETFCAP":          true,
	"SETGID":           true,
	"SETPCAP":          true,
	"SETUID":           true,
	"SYS_CHROOT":       true,
}

func filterNonDefaultCapAdd(caps []string) []string {
	var out []string
	for _, c := range caps {
		clean := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")
		if clean == "" || defaultDockerCaps[clean] {
			continue
		}
		out = append(out, clean)
	}
	return out
}
