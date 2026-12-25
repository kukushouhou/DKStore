package synology

import (
	"context"
	"strings"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
)

func (c *dsmClient) StartContainer(ctx context.Context, name string) error {
	return c.callContainerByName(ctx, "start", name, nil, nil)
}

func (c *dsmClient) RestartContainer(ctx context.Context, name string) error {
	return c.callContainerByName(ctx, "restart", name, nil, nil)
}

func (c *dsmClient) StartProject(ctx context.Context, projectID string) error {
	return c.call(ctx, "SYNO.Docker.Project", "1", "start", map[string]string{
		"id": jsonParam(projectID),
	}, nil)
}

func (c *dsmClient) StopProject(ctx context.Context, projectID string) error {
	return c.call(ctx, "SYNO.Docker.Project", "1", "stop", map[string]string{
		"id": jsonParam(projectID),
	}, nil)
}

func (c *dsmClient) RestartProject(ctx context.Context, projectID string) error {
	if err := c.call(ctx, "SYNO.Docker.Project", "1", "restart", map[string]string{
		"id": jsonParam(projectID),
	}, nil); err == nil {
		return nil
	}
	if err := c.StopProject(ctx, projectID); err != nil {
		return err
	}
	return c.StartProject(ctx, projectID)
}

// ControlLifecycle 在群晖主机上执行单容器或整项目的启动、停止或重启操作（兼容 SSH/Local 与免 SSH 的 DSM WebAPI 模式）。
func (a *Adapter) ControlLifecycle(ctx context.Context, req platform.LifecycleRequest) error {
	if req.Source == platform.SourceVendorManaged {
		return &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的容器受只读保护", "This container is managed by Synology Package Center and is read-only"),
		}
	}
	if a.dock != nil {
		err := a.dock.ControlLifecycle(ctx, req)
		a.invalidateProjectCache()
		return err
	}
	if a.dsmCli == nil {
		return &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}

	action := strings.ToLower(strings.TrimSpace(string(req.Action)))
	isSingleContainer := strings.TrimSpace(req.ContainerID) != "" ||
		strings.TrimSpace(req.ContainerName) != "" ||
		strings.TrimSpace(req.ServiceName) != "" ||
		req.Source == platform.SourceStandalone

	if isSingleContainer {
		cName, err := a.resolveDSMLifecycleContainerName(ctx, req)
		if err != nil {
			return err
		}
		var actErr error
		switch action {
		case string(platform.ActionStart):
			actErr = a.dsmCli.StartContainer(ctx, cName)
		case string(platform.ActionStop):
			actErr = a.dsmCli.StopContainer(ctx, cName)
		case string(platform.ActionRestart):
			actErr = a.dsmCli.RestartContainer(ctx, cName)
		default:
			return &platform.UpdateError{Code: "bad_request", Message: "unsupported action: " + action}
		}
		a.invalidateProjectCache()
		if actErr != nil {
			return &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(actErr)}
		}
		return nil
	}

	// 整项目操作
	if req.Project != nil && strings.TrimSpace(req.Project.DSMProjectID) != "" {
		pid := strings.TrimSpace(req.Project.DSMProjectID)
		// NOTE: 前端仅透传合法启停动作且 GetProject 失败不阻断整项目操作，避免单次瞬时查询失败卡死启停。
		if detail, dErr := a.dsmCli.GetProject(ctx, pid); dErr == nil && detail != nil {
			if detail.IsPackage || strings.HasPrefix(strings.TrimSpace(detail.Path), "/var/packages/") {
				return &platform.UpdateError{
					Code:    "vendor_managed_readonly",
					Message: bi("群晖套件中心托管的项目受只读保护", "This project is managed by Synology Package Center and is read-only"),
				}
			}
			hasSelf := false
			var nonSelfNames []string
			for _, c := range detail.Containers {
				if c.Config.Labels["dkstore.self"] == "true" {
					hasSelf = true
					continue
				}
				if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
					nonSelfNames = append(nonSelfNames, n)
				}
			}
			if hasSelf {
				if len(nonSelfNames) == 0 {
					return &platform.UpdateError{
						Code:    "vendor_managed_readonly",
						Message: bi("DKStore 自身容器受保护，不支持直接启停", "DKStore self container is protected and cannot be controlled directly"),
					}
				}
				for _, n := range nonSelfNames {
					var actErr error
					switch action {
					case string(platform.ActionStart):
						actErr = a.dsmCli.StartContainer(ctx, n)
					case string(platform.ActionStop):
						actErr = a.dsmCli.StopContainer(ctx, n)
					case string(platform.ActionRestart):
						actErr = a.dsmCli.RestartContainer(ctx, n)
					default:
						return &platform.UpdateError{Code: "bad_request", Message: "unsupported action: " + action}
					}
					if actErr != nil {
						a.invalidateProjectCache()
						return &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(actErr)}
					}
				}
				a.invalidateProjectCache()
				return nil
			}
		}

		var projErr error
		switch action {
		case string(platform.ActionStart):
			projErr = a.dsmCli.StartProject(ctx, pid)
			if projErr != nil && ctx.Err() == nil {
				// 若项目尚未构建容器，回退调用 buildProject 拉起
				if buildErr := a.dsmCli.buildProject(ctx, pid); buildErr == nil {
					projErr = nil
				} else {
					projErr = buildErr
				}
			}
		case string(platform.ActionStop):
			projErr = a.dsmCli.StopProject(ctx, pid)
		case string(platform.ActionRestart):
			projErr = a.dsmCli.RestartProject(ctx, pid)
		default:
			return &platform.UpdateError{Code: "bad_request", Message: "unsupported action: " + action}
		}
		a.invalidateProjectCache()
		if projErr == nil {
			return nil
		}
		// NOTE: 若项目接口异常（如群晖 2105）且操作为 stop/restart，回退按容器逐个执行以允许用户止损。
		if ctx.Err() != nil || action == string(platform.ActionStart) {
			return &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(projErr)}
		}
	}

	// 无 DSMProjectID 时按项目所属容器逐个执行（跳过套件与自身容器）
	containers, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(err)}
	}
	projName := strings.TrimSpace(req.AppName)
	if req.Project != nil && strings.TrimSpace(req.Project.Name) != "" {
		projName = strings.TrimSpace(req.Project.Name)
	}
	normProj := docker.NormalizeComposeProjectPrefix(projName)
	var names []string
	var sawProtected bool
	for _, c := range containers {
		cProj := strings.TrimSpace(c.Label("com.docker.compose.project"))
		if !matchesDSMLifecycleProject(cProj, projName, normProj) {
			continue
		}
		if c.IsPackage || c.Label("dkstore.self") == "true" {
			sawProtected = true
			continue
		}
		if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		if sawProtected {
			return &platform.UpdateError{
				Code:    "vendor_managed_readonly",
				Message: bi("群晖套件中心或受保护容器不支持启停操作", "This container is managed by Synology Package Center or protected and cannot be controlled"),
			}
		}
		return &platform.UpdateError{
			Code:    "lifecycle_failed",
			Message: bi("未找到项目所属容器："+projName, "No containers found for project: "+projName),
		}
	}
	for _, n := range names {
		var actErr error
		switch action {
		case string(platform.ActionStart):
			actErr = a.dsmCli.StartContainer(ctx, n)
		case string(platform.ActionStop):
			actErr = a.dsmCli.StopContainer(ctx, n)
		case string(platform.ActionRestart):
			actErr = a.dsmCli.RestartContainer(ctx, n)
		default:
			return &platform.UpdateError{Code: "bad_request", Message: "unsupported action: " + action}
		}
		if actErr != nil {
			a.invalidateProjectCache()
			return &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(actErr)}
		}
	}
	a.invalidateProjectCache()
	return nil
}

func matchesDSMLifecycleProject(labelProj, targetProj, targetNorm string) bool {
	if labelProj == "" {
		return false
	}
	if targetProj != "" && strings.EqualFold(labelProj, targetProj) {
		return true
	}
	if targetNorm != "" && docker.NormalizeComposeProjectPrefix(labelProj) == targetNorm {
		return true
	}
	return false
}

func matchesDSMContainerID(actualID, wantID string) bool {
	a := strings.TrimSpace(actualID)
	w := strings.TrimSpace(wantID)
	if a == "" || w == "" {
		return false
	}
	return a == w || strings.HasPrefix(a, w) || strings.HasPrefix(w, a)
}

// stripTwelveHexRebuildPrefix 严格剥离 Docker Compose v2 重建容器的 <12位hex>_ 前缀，避免误碰 8 位日期或 6 位短词前缀。
func stripTwelveHexRebuildPrefix(name string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	if len(clean) <= 13 || clean[12] != '_' {
		return ""
	}
	for i := 0; i < 12; i++ {
		ch := clean[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return ""
		}
	}
	return clean[13:]
}

func matchesDSMLifecycleContainerName(actualName, wantName string) bool {
	actual := strings.TrimPrefix(strings.TrimSpace(actualName), "/")
	want := strings.TrimPrefix(strings.TrimSpace(wantName), "/")
	if actual == "" || want == "" {
		return false
	}
	if strings.EqualFold(actual, want) {
		return true
	}
	if stripped := stripTwelveHexRebuildPrefix(actual); stripped != "" && strings.EqualFold(stripped, want) {
		return true
	}
	if strippedWant := stripTwelveHexRebuildPrefix(want); strippedWant != "" {
		if strings.EqualFold(actual, strippedWant) {
			return true
		}
		if stripped := stripTwelveHexRebuildPrefix(actual); stripped != "" && strings.EqualFold(stripped, strippedWant) {
			return true
		}
	}
	return false
}

func (a *Adapter) resolveDSMLifecycleContainerName(ctx context.Context, req platform.LifecycleRequest) (string, error) {
	wantName := strings.TrimPrefix(strings.TrimSpace(req.ContainerName), "/")
	wantID := strings.TrimSpace(req.ContainerID)
	wantSvc := strings.TrimSpace(req.ServiceName)
	projName := strings.TrimSpace(req.AppName)
	if req.Project != nil && strings.TrimSpace(req.Project.Name) != "" {
		projName = strings.TrimSpace(req.Project.Name)
	}
	normProj := docker.NormalizeComposeProjectPrefix(projName)
	isProject := req.Source == platform.SourceCompose || req.Source == platform.SourceDSMProject || req.Project != nil

	protectedErr := func() error {
		return &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管或受保护的容器不支持直接操作", "This container is managed by Synology Package Center or protected and cannot be controlled directly"),
		}
	}

	if req.Project != nil && strings.TrimSpace(req.Project.DSMProjectID) != "" {
		if detail, err := a.dsmCli.GetProject(ctx, strings.TrimSpace(req.Project.DSMProjectID)); err == nil && detail != nil {
			if detail.IsPackage || strings.HasPrefix(strings.TrimSpace(detail.Path), "/var/packages/") {
				return "", protectedErr()
			}
			// 优先级：1) wantID 优先匹配；2) 未命中时回退 wantName；3) 最后按 wantSvc 匹配（避免页面未刷新时容器重建换 ID 导致无法启停）。
			if wantID != "" {
				for _, c := range detail.Containers {
					if matchesDSMContainerID(c.ID, wantID) {
						if c.Config.Labels["dkstore.self"] == "true" {
							return "", protectedErr()
						}
						if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
							return n, nil
						}
					}
				}
			}
			if wantName != "" {
				for _, c := range detail.Containers {
					n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
					if matchesDSMLifecycleContainerName(n, wantName) {
						if c.Config.Labels["dkstore.self"] == "true" {
							return "", protectedErr()
						}
						if n != "" {
							return n, nil
						}
					}
				}
			}
			if wantSvc != "" {
				for _, c := range detail.Containers {
					if strings.TrimSpace(c.Config.Labels["com.docker.compose.service"]) == wantSvc {
						if c.Config.Labels["dkstore.self"] == "true" {
							return "", protectedErr()
						}
						if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
							return n, nil
						}
					}
				}
			}
		}
	}

	containers, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return "", &platform.UpdateError{Code: "lifecycle_failed", Message: biErr(err)}
	}
	if wantID != "" {
		for _, c := range containers {
			n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			if n != "" && matchesDSMContainerID(c.ID, wantID) {
				if c.IsPackage || c.Label("dkstore.self") == "true" {
					return "", protectedErr()
				}
				return n, nil
			}
		}
		// NOTE: 若前端缓存的 ContainerID 已过时（容器已重建），不直接报错，回退按名称/服务名匹配。
	}

	if isProject {
		if wantName != "" {
			for _, c := range containers {
				n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
				if n == "" || !matchesDSMLifecycleProject(strings.TrimSpace(c.Label("com.docker.compose.project")), projName, normProj) {
					continue
				}
				if matchesDSMLifecycleContainerName(n, wantName) {
					if c.IsPackage || c.Label("dkstore.self") == "true" {
						return "", protectedErr()
					}
					return n, nil
				}
			}
		}
		if wantSvc != "" {
			for _, c := range containers {
				n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
				if n == "" || !matchesDSMLifecycleProject(strings.TrimSpace(c.Label("com.docker.compose.project")), projName, normProj) {
					continue
				}
				if strings.TrimSpace(c.Label("com.docker.compose.service")) == wantSvc {
					if c.IsPackage || c.Label("dkstore.self") == "true" {
						return "", protectedErr()
					}
					return n, nil
				}
			}
		}
		return "", &platform.UpdateError{
			Code:    "lifecycle_failed",
			Message: bi("未找到目标容器", "Target container not found"),
		}
	}

	// 独立单容器：严禁匹配归属 Compose 项目的容器
	for _, c := range containers {
		n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if n == "" || strings.TrimSpace(c.Label("com.docker.compose.project")) != "" {
			continue
		}
		if (wantName != "" && matchesDSMLifecycleContainerName(n, wantName)) ||
			(wantName == "" && (matchesDSMLifecycleContainerName(n, wantSvc) || matchesDSMLifecycleContainerName(n, req.AppName))) {
			if c.IsPackage || c.Label("dkstore.self") == "true" {
				return "", protectedErr()
			}
			return n, nil
		}
	}
	return "", &platform.UpdateError{
		Code:    "lifecycle_failed",
		Message: bi("未找到目标容器", "Target container not found"),
	}
}
