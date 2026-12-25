package docker

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

func (a *Adapter) listRunningComposeServiceNames(ctx context.Context, projectName string, filterAllowed []string) []string {
	if strings.TrimSpace(projectName) == "" {
		return nil
	}
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil
	}
	allowed := make(map[string]bool, len(filterAllowed))
	for _, s := range filterAllowed {
		allowed[strings.TrimSpace(s)] = true
	}
	var out []string
	seen := make(map[string]bool)
	normProj := NormalizeComposeProjectPrefix(projectName)
	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		if !matchesComposeProjectName(cs.Labels["com.docker.compose.project"], projectName, normProj) {
			continue
		}
		if strings.ToLower(strings.TrimSpace(cs.State)) != "running" {
			continue
		}
		svc := strings.TrimSpace(cs.Labels["com.docker.compose.service"])
		if svc == "" || seen[svc] {
			continue
		}
		if len(allowed) > 0 && !allowed[svc] {
			continue
		}
		seen[svc] = true
		out = append(out, svc)
	}
	return out
}

// ControlLifecycle 在 Docker 主机上执行单容器或整项目的启动、停止或重启操作。
func (a *Adapter) ControlLifecycle(ctx context.Context, req platform.LifecycleRequest) error {
	if req.Source == platform.SourceVendorManaged {
		return &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: i18n.EngineDetail(i18n.MsgDockerVendorReadonly),
		}
	}
	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return &platform.UpdateError{
			Code:    "capability_unsupported",
			Message: i18n.EngineDetail(i18n.MsgDockerNoExec),
		}
	}

	action := strings.ToLower(strings.TrimSpace(string(req.Action)))
	switch action {
	case string(platform.ActionStart), string(platform.ActionStop), string(platform.ActionRestart):
	default:
		return &platform.UpdateError{Code: "bad_request", Message: "unsupported lifecycle action: " + action}
	}

	isSingleContainer := strings.TrimSpace(req.ContainerID) != "" ||
		strings.TrimSpace(req.ContainerName) != "" ||
		strings.TrimSpace(req.ServiceName) != "" ||
		req.Source == platform.SourceStandalone

	if isSingleContainer {
		cid, err := a.findLifecycleContainerID(ctx, req)
		if err != nil {
			return err
		}
		return a.execEngineContainerAction(ctx, execTr, cid, action)
	}

	// 整项目操作（Compose / DSM Project）
	projName := strings.TrimSpace(req.AppName)
	if req.Project != nil && strings.TrimSpace(req.Project.Name) != "" {
		projName = strings.TrimSpace(req.Project.Name)
	}

	var list []containerSummary
	listErr := a.getJSON(ctx, "/containers/json?all=1", &list)
	if listErr != nil {
		return listErr
	}
	var projContainerIDs []string
	var nonSelfServices []string
	seenSvc := make(map[string]bool)
	hasSelfContainer := false
	normProj := NormalizeComposeProjectPrefix(projName)
	for _, cs := range list {
		if isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		if !matchesComposeProjectName(cs.Labels["com.docker.compose.project"], projName, normProj) {
			continue
		}
		if cs.Labels["dkstore.self"] == "true" {
			hasSelfContainer = true
			continue
		}
		projContainerIDs = append(projContainerIDs, cs.ID)
		if svc := strings.TrimSpace(cs.Labels["com.docker.compose.service"]); svc != "" && !seenSvc[svc] {
			seenSvc[svc] = true
			nonSelfServices = append(nonSelfServices, svc)
		}
	}
	if hasSelfContainer && len(projContainerIDs) == 0 && len(nonSelfServices) == 0 {
		return &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: i18n.EngineDetail(i18n.MsgDockerVendorReadonly),
		}
	}

	var composeErr error
	if lcTr, ok := execTr.(transport.ComposeLifecycleTransport); ok && req.Project != nil && (len(req.Project.ConfigFiles) > 0 || req.Project.WorkingDir != "") {
		var targetServices []string
		if hasSelfContainer {
			// 多服务 Compose 项目包含 DKStore 自身容器时，仅对非自身服务执行启停，严禁整项目停服自杀
			targetServices = nonSelfServices
		}
		if !hasSelfContainer || len(targetServices) > 0 {
			if action == string(platform.ActionStart) && listErr == nil && len(projContainerIDs) == 0 && !hasSelfContainer {
				if _, err := lcTr.ExecComposeAction(ctx, req.Project.WorkingDir, req.Project.ConfigFiles, req.Project.EnvFiles, projName, "up", nil); err == nil {
					return nil
				} else {
					composeErr = err
				}
			} else if _, err := lcTr.ExecComposeAction(ctx, req.Project.WorkingDir, req.Project.ConfigFiles, req.Project.EnvFiles, projName, action, targetServices); err == nil {
				return nil
			} else {
				composeErr = err
			}
		}
	}

	if len(projContainerIDs) == 0 {
		if composeErr != nil {
			return &platform.UpdateError{
				Code:    "lifecycle_failed",
				Message: i18n.DetailOf(composeErr),
			}
		}
		if listErr != nil {
			return listErr
		}
		return i18n.NewEngineError(i18n.MsgDockerContainerNotFound, req.AppName, projName)
	}
	for _, cid := range projContainerIDs {
		if err := a.execEngineContainerAction(ctx, execTr, cid, action); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) findLifecycleContainerID(ctx context.Context, req platform.LifecycleRequest) (string, error) {
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return "", err
	}
	wantID := strings.TrimSpace(req.ContainerID)
	wantName := strings.TrimPrefix(strings.TrimSpace(req.ContainerName), "/")
	wantSvc := strings.TrimSpace(req.ServiceName)
	projName := strings.TrimSpace(req.AppName)
	if req.Project != nil && strings.TrimSpace(req.Project.Name) != "" {
		projName = strings.TrimSpace(req.Project.Name)
	}

	isProjectScope := req.Source == platform.SourceCompose || req.Source == platform.SourceDSMProject
	normProj := NormalizeComposeProjectPrefix(projName)
	matchesScope := func(cs containerSummary) bool {
		cProj := strings.TrimSpace(cs.Labels["com.docker.compose.project"])
		if isProjectScope {
			return cProj != "" && matchesComposeProjectName(cProj, projName, normProj)
		}
		if req.Source == platform.SourceStandalone {
			return cProj == "" || strings.TrimSpace(cs.Labels["com.docker.compose.service"]) == ""
		}
		return true
	}

	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		if wantID != "" && matchesScope(cs) && (cs.ID == wantID || (len(wantID) >= 6 && strings.HasPrefix(cs.ID, wantID)) || (len(wantID) >= 6 && strings.HasPrefix(wantID, cs.ID))) {
			return cs.ID, nil
		}
		if wantName != "" && matchesScope(cs) {
			for _, n := range cs.Names {
				if strings.TrimPrefix(n, "/") == wantName {
					return cs.ID, nil
				}
			}
		}
	}

	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		if isProjectScope && wantSvc != "" {
			if matchesComposeProjectName(cs.Labels["com.docker.compose.project"], projName, normProj) &&
				strings.TrimSpace(cs.Labels["com.docker.compose.service"]) == wantSvc {
				return cs.ID, nil
			}
			continue
		}
		if !matchesScope(cs) {
			continue
		}
		for _, n := range cs.Names {
			clean := strings.TrimPrefix(n, "/")
			if (wantSvc != "" && clean == wantSvc) || (req.AppName != "" && clean == req.AppName) {
				return cs.ID, nil
			}
		}
	}

	targetDesc := wantName
	if targetDesc == "" {
		targetDesc = wantSvc
	}
	if targetDesc == "" {
		targetDesc = req.AppName
	}
	return "", i18n.NewEngineError(i18n.MsgDockerContainerNotFound, req.AppName, targetDesc)
}

func (a *Adapter) execEngineContainerAction(ctx context.Context, execTr transport.ExecutableTransport, cid, action string) error {
	var path string
	switch action {
	case string(platform.ActionStart):
		path = "/containers/" + url.PathEscape(cid) + "/start"
	case string(platform.ActionStop):
		path = "/containers/" + url.PathEscape(cid) + "/stop?t=10"
	case string(platform.ActionRestart):
		path = "/containers/" + url.PathEscape(cid) + "/restart?t=10"
	default:
		return &platform.UpdateError{Code: "bad_request", Message: "unsupported action"}
	}

	resp, err := execTr.RequestDocker(ctx, http.MethodPost, path, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 204 成功，304 表示已处于目标状态（如已启动或已停止），均视为成功
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		msg := readBodyString(resp.Body)
		return &platform.UpdateError{
			Code:    "lifecycle_failed",
			Message: dockerHTTPErr(resp.StatusCode, msg),
		}
	}
	return nil
}
