package synology

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
	"gopkg.in/yaml.v3"
)

type synoWebAPIProjectDeleter interface {
	ExecSynoWebAPIProjectDelete(ctx context.Context, projectID string) error
}

func (a *Adapter) invalidateProjectCache() {
	a.projMu.Lock()
	a.cachedProjs = nil
	a.projMu.Unlock()
}

type dsmDeletePlan struct {
	preview          *platform.DeleteAppPreview
	dsmProjectID     string
	dsmDetail        *dsmProjectDetail
	projectName      string
	shareWorkDir     string
	realWorkDir      string
	envMap           map[string]string
	resolvedCfgFiles []string
	shares           []dsmShareEntry
}

func normalizeAndClassifyDSMRealHostPath(shares []dsmShareEntry, rawHostPath string) (sharePath, normRealPath string, protected bool, reason string) {
	trimmed := strings.TrimSpace(rawHostPath)
	if trimmed == "" {
		return "", "", true, "system_protected"
	}
	sp, rp, ok := resolveDSMRealHostPathWithShares(shares, trimmed)
	if !ok {
		norm := platform.NormalizeHostPath(trimmed)
		if norm == "" || platform.IsProtectedHostPath(norm) {
			return "", norm, true, "system_protected"
		}
		return "", norm, true, "dsm_api_host_path_unsupported"
	}
	norm := platform.NormalizeHostPath(rp)
	if norm == "" || isDSMSharedFolderRoot(sp) || platform.IsProtectedHostPath(norm) {
		return sp, norm, true, "system_protected"
	}
	return sp, norm, false, ""
}

func normalizeAndClassifyDSMPath(shares []dsmShareEntry, rawPath string) (sharePath, normRealPath string, protected bool, reason string) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", "", true, "system_protected"
	}
	sp, rp, ok := resolveDSMSharePathWithShares(shares, trimmed)
	if !ok {
		norm := platform.NormalizeHostPath(trimmed)
		if norm == "" || platform.IsProtectedHostPath(norm) {
			return "", norm, true, "system_protected"
		}
		return "", norm, true, "dsm_api_host_path_unsupported"
	}
	norm := platform.NormalizeHostPath(rp)
	if norm == "" || isDSMSharedFolderRoot(sp) || platform.IsProtectedHostPath(norm) {
		return sp, norm, true, "system_protected"
	}
	return sp, norm, false, ""
}

func putDSMDeleteFileItem(
	fileMap map[string]platform.DeleteFileItem,
	fileOrder *[]string,
	item platform.DeleteFileItem,
) {
	if existing, ok := fileMap[item.ID]; ok {
		if existing.Target == "" && item.Target != "" {
			existing.Target = item.Target
		}
		if item.Reason == "external_bind" && existing.Kind == platform.DeleteFileVolume && !existing.Protected {
			existing.DefaultSelect = false
			existing.Reason = "external_bind"
		} else if item.DefaultSelect && !existing.Protected && !(existing.Kind == platform.DeleteFileVolume && existing.Reason == "external_bind") {
			existing.DefaultSelect = true
			existing.Reason = ""
		}
		fileMap[item.ID] = existing
		return
	}
	fileMap[item.ID] = item
	*fileOrder = append(*fileOrder, item.ID)
}

func (a *Adapter) inspectDSMProjectEnvFiles(ctx context.Context, realWorkDir string) (envMap map[string]string, hasDefaultEnv bool, externalEnvPath string) {
	envMap = make(map[string]string)
	cleanDir := strings.TrimRight(strings.TrimSpace(realWorkDir), "/")
	if cleanDir == "" {
		return envMap, false, ""
	}
	defaultEnv := cleanDir + "/.env"
	b, err := a.ReadHostFile(ctx, defaultEnv)
	if err != nil {
		return envMap, false, ""
	}
	hasDefaultEnv = true
	for k, v := range docker.ParseDotEnv(b) {
		envMap[k] = v
	}
	firstLine, _, _ := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if strings.HasPrefix(firstLine, dsmEnvRefHeaderPrefix) {
		ext := strings.TrimSpace(strings.TrimPrefix(firstLine, dsmEnvRefHeaderPrefix))
		if ext != "" && ext != defaultEnv {
			externalEnvPath = ext
			if extBytes, eErr := a.ReadHostFile(ctx, ext); eErr == nil {
				for k, v := range docker.ParseDotEnv(extBytes) {
					envMap[k] = v
				}
			}
		}
	}
	return envMap, hasDefaultEnv, externalEnvPath
}

func (a *Adapter) collectDSMExternalMountRefs(
	ctx context.Context,
	shares []dsmShareEntry,
	skipProjectID string,
	skipProjectName string,
	skipContainers map[string]bool,
) []docker.ExternalMountRef {
	refs, _ := a.collectDSMExternalMountRefsStrict(ctx, shares, skipProjectID, skipProjectName, len(skipContainers) == 0 && (skipProjectID != "" || skipProjectName != ""), skipContainers)
	return refs
}

func (a *Adapter) collectDSMExternalMountRefsStrict(
	ctx context.Context,
	shares []dsmShareEntry,
	skipProjectID string,
	skipProjectName string,
	skipWholeProject bool,
	skipContainers map[string]bool,
) ([]docker.ExternalMountRef, error) {
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	snap, err := a.fetchDSMWorkloadSnapshotStrict(ctx)
	if err != nil {
		return nil, err
	}
	return a.collectDSMExternalMountRefsFromSnapshot(
		ctx,
		shares,
		snap,
		skipProjectID,
		skipProjectName,
		skipWholeProject,
		skipContainers,
	), nil
}

func (a *Adapter) collectDSMExternalMountRefsFromSnapshot(
	ctx context.Context,
	shares []dsmShareEntry,
	snap dsmWorkloadSnapshot,
	skipProjectID string,
	skipProjectName string,
	skipWholeProject bool,
	skipContainers map[string]bool,
) []docker.ExternalMountRef {
	if a.dsmCli == nil {
		return nil
	}
	var out []docker.ExternalMountRef

	extractDetailedMounts := func(det dsmContainerDetailed, prof map[string]any) (hostPaths []string, volumes []string) {
		seenP := make(map[string]bool)
		seenV := make(map[string]bool)
		addP := func(raw string, fromEngine bool) {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || trimmed == "/etc/localtime" || trimmed == "/etc/timezone" {
				return
			}
			var norm string
			if fromEngine {
				_, norm, _, _ = normalizeAndClassifyDSMRealHostPath(shares, trimmed)
			} else {
				_, norm, _, _ = normalizeAndClassifyDSMPath(shares, trimmed)
			}
			if norm == "" || norm == "/etc/localtime" || norm == "/etc/timezone" || seenP[norm] {
				return
			}
			seenP[norm] = true
			hostPaths = append(hostPaths, norm)
		}
		addV := func(vn string) {
			vn = strings.TrimSpace(vn)
			if vn != "" && !seenV[vn] {
				seenV[vn] = true
				volumes = append(volumes, vn)
			}
		}
		for _, m := range det.Mounts {
			switch strings.ToLower(strings.TrimSpace(m.Type)) {
			case "volume":
				addV(m.Name)
			case "bind", "":
				if strings.TrimSpace(m.Source) != "" {
					addP(m.Source, true)
				}
			}
		}
		if prof != nil {
			for _, vb := range extractDSMVolumes(prof) {
				if vb.HostPath != "" {
					addP(vb.HostPath, false)
				}
			}
		}
		return hostPaths, volumes
	}

	isSkippedContainer := func(cName string) bool {
		if cName == "" || len(skipContainers) == 0 {
			return false
		}
		if skipContainers[cName] {
			return true
		}
		if stripped := stripTwelveHexRebuildPrefix(cName); stripped != "" && skipContainers[stripped] {
			return true
		}
		return false
	}

	for _, pr := range snap.projects {
		p := pr.summary
		det := pr.detail
		matchesTargetProj := (skipProjectID != "" && p.ID == skipProjectID) ||
			(skipProjectName != "" && strings.EqualFold(strings.TrimSpace(p.Name), skipProjectName))
		isSkippedProj := skipWholeProject && matchesTargetProj
		isUpdatingProj := !skipWholeProject && matchesTargetProj
		if det == nil {
			// 单项目 GetProject 失败（如 2105）时仍用 summary.Path 保底参与外部挂载路径保护
			if !isSkippedProj && !isUpdatingProj && strings.TrimSpace(p.Path) != "" {
				if _, normProjDir, projDirProtected, _ := normalizeAndClassifyDSMPath(shares, p.Path); normProjDir != "" && !projDirProtected {
					out = append(out, docker.ExternalMountRef{
						Label:     strings.TrimSpace(p.Name),
						HostPaths: []string{normProjDir},
					})
				}
			}
			continue
		}
		projLabel := strings.TrimSpace(det.Name)
		if projLabel == "" {
			projLabel = strings.TrimSpace(p.Name)
		}
		for _, c := range det.Containers {
			cName := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			if isSkippedProj || isSkippedContainer(cName) {
				continue
			}
			ps, vs := extractDetailedMounts(c, nil)
			if len(ps) > 0 || len(vs) > 0 {
				out = append(out, docker.ExternalMountRef{
					Label:     docker.FormatReferencerLabel(projLabel, c.Config.Labels["com.docker.compose.service"], cName),
					HostPaths: ps,
					Volumes:   vs,
				})
			}
		}
		if isSkippedProj || isUpdatingProj {
			continue
		}
		// 保护其他 DSM 项目（含当前已停止项目）的项目专属目录及 YAML 中声明的挂载与数据卷
		_, normProjDir, projDirProtected, _ := normalizeAndClassifyDSMPath(shares, det.Path)
		var declPaths, declVols []string
		if normProjDir != "" && !projDirProtected {
			declPaths = append(declPaths, normProjDir)
		}
		if strings.TrimSpace(det.Content) != "" {
			var envMap map[string]string
			if normProjDir != "" {
				var extEnv string
				envMap, _, extEnv = a.inspectDSMProjectEnvFiles(ctx, normProjDir)
				if extEnv != "" {
					if _, normExt, extProt, _ := normalizeAndClassifyDSMPath(shares, extEnv); normExt != "" && !extProt {
						declPaths = append(declPaths, normExt)
					}
				}
			}
			dVols, dBinds, _ := docker.ParseComposeDeclaredResources([]byte(det.Content), normProjDir, projLabel, envMap)
			for _, dv := range dVols {
				if dv.VolumeName != "" {
					declVols = append(declVols, dv.VolumeName)
				}
			}
			for _, db := range dBinds {
				if _, normB, _, _ := normalizeAndClassifyDSMPath(shares, db.HostPath); normB != "" {
					declPaths = append(declPaths, normB)
				}
			}
		}
		if len(declPaths) > 0 || len(declVols) > 0 {
			out = append(out, docker.ExternalMountRef{
				Label:     projLabel,
				HostPaths: declPaths,
				Volumes:   declVols,
			})
		}
	}

	for _, sc := range snap.standalone {
		c := sc.summary
		cName := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if cName == "" || isSkippedContainer(cName) || !sc.hasDet {
			continue
		}
		cProj := strings.TrimSpace(firstNonEmpty(c.Label("com.docker.compose.project"), sc.details.Config.Labels["com.docker.compose.project"]))
		if skipWholeProject && skipProjectName != "" && strings.EqualFold(cProj, skipProjectName) {
			continue
		}
		ps, vs := extractDetailedMounts(sc.details, sc.profile)
		if len(ps) > 0 || len(vs) > 0 {
			cSvc := strings.TrimSpace(firstNonEmpty(c.Label("com.docker.compose.service"), sc.details.Config.Labels["com.docker.compose.service"]))
			out = append(out, docker.ExternalMountRef{
				Label:     docker.FormatReferencerLabel(cProj, cSvc, cName),
				HostPaths: ps,
				Volumes:   vs,
			})
		}
	}

	return out
}

func (a *Adapter) inspectDSMDeletePlan(
	ctx context.Context,
	appName string,
	source platform.SourceKind,
	project *platform.ProjectInfo,
) (*dsmDeletePlan, error) {
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	shares, err := a.dsmCli.listSharedFolders(ctx)
	if err != nil {
		return nil, err
	}
	isProject := source == platform.SourceCompose || source == platform.SourceDSMProject || project != nil

	seenImg := make(map[string]bool)
	var images []string
	addImg := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref != "" && !seenImg[ref] && !strings.Contains(ref, "$") {
			seenImg[ref] = true
			images = append(images, ref)
		}
	}

	fileMap := make(map[string]platform.DeleteFileItem)
	var fileOrder []string
	putFile := func(item platform.DeleteFileItem) {
		putDSMDeleteFileItem(fileMap, &fileOrder, item)
	}

	type rawBindItem struct {
		src        string
		dst        string
		rw         bool
		fromEngine bool
	}
	addBind := func(b rawBindItem, isProj bool, normWorkDir string, workProtected bool) {
		trimmed := strings.TrimSpace(b.src)
		if trimmed == "" || trimmed == "/etc/localtime" || trimmed == "/etc/timezone" {
			return
		}
		var normSrc, reason string
		var prot bool
		if b.fromEngine {
			_, normSrc, prot, reason = normalizeAndClassifyDSMRealHostPath(shares, trimmed)
		} else {
			_, normSrc, prot, reason = normalizeAndClassifyDSMPath(shares, trimmed)
		}
		if normSrc == "" || normSrc == "/etc/localtime" || normSrc == "/etc/timezone" {
			return
		}
		if isProj && normWorkDir != "" && !workProtected && normSrc == normWorkDir {
			return
		}
		if prot {
			putFile(platform.DeleteFileItem{
				ID:            "bind:" + normSrc,
				Kind:          platform.DeleteFileBindMount,
				Path:          normSrc,
				Target:        strings.TrimSpace(b.dst),
				DefaultSelect: false,
				Protected:     true,
				Reason:        reason,
			})
			return
		}
		defaultSel := isProj
		itemReason := ""
		if !b.rw {
			defaultSel = false
			itemReason = "readonly_bind"
		} else if isProj && normWorkDir != "" && !platform.IsSubPathOrSame(normWorkDir, normSrc) {
			defaultSel = false
			itemReason = "external_bind"
		}
		putFile(platform.DeleteFileItem{
			ID:            "bind:" + normSrc,
			Kind:          platform.DeleteFileBindMount,
			Path:          normSrc,
			Target:        strings.TrimSpace(b.dst),
			DefaultSelect: defaultSel,
			Protected:     false,
			Reason:        itemReason,
		})
	}

	dsmProjID := ""
	if project != nil {
		dsmProjID = strings.TrimSpace(project.DSMProjectID)
	}
	if dsmProjID == "" && isProject {
		wantName := strings.TrimSpace(appName)
		if project != nil && strings.TrimSpace(project.Name) != "" {
			wantName = strings.TrimSpace(project.Name)
		}
		projs, lErr := a.dsmCli.ListProjects(ctx)
		if lErr != nil {
			return nil, lErr
		}
		for _, p := range projs {
			if strings.EqualFold(strings.TrimSpace(p.Name), wantName) {
				dsmProjID = strings.TrimSpace(p.ID)
				break
			}
		}
	}

	if dsmProjID != "" {
		detail, err := a.dsmCli.GetProject(ctx, dsmProjID)
		if err != nil {
			return nil, err
		}
		if detail.IsPackage || strings.HasPrefix(detail.Path, "/var/packages/") {
			return nil, &platform.UpdateError{
				Code:    "vendor_managed_readonly",
				Message: bi("群晖套件中心托管的项目受只读保护", "This project is managed by Synology Package Center"),
			}
		}
		for _, dc := range detail.Containers {
			if dc.Config.Labels["dkstore.self"] == "true" {
				return nil, &platform.UpdateError{
					Code:    "vendor_managed_readonly",
					Message: bi("包含 DKStore 自身容器的项目受保护，不可直接删除", "Projects containing the DKStore self container are protected and cannot be deleted directly"),
				}
			}
		}

		projName := strings.TrimSpace(detail.Name)
		if projName == "" && project != nil {
			projName = strings.TrimSpace(project.Name)
		}
		if projName == "" {
			projName = strings.TrimSpace(appName)
		}

		spWork, normWorkDir, workProtected, workReason := normalizeAndClassifyDSMPath(shares, detail.Path)
		envMap, hasDefaultEnv, externalEnvPath := a.inspectDSMProjectEnvFiles(ctx, normWorkDir)

		var resolvedCfgFiles []string
		addCfg := func(p string) {
			if p != "" && !containsDSMString(resolvedCfgFiles, p) {
				resolvedCfgFiles = append(resolvedCfgFiles, p)
			}
		}

		if normWorkDir != "" {
			if !workProtected {
				targetDesc := "compose.yaml"
				foundCompose := false
				if spWork != "" && spWork != "/" {
					for _, fn := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
						if ex, isDir, sErr := a.dsmCli.statDSMPath(ctx, path.Join(spWork, fn)); sErr == nil && ex && !isDir {
							addCfg(normWorkDir + "/" + fn)
							if !foundCompose {
								targetDesc = fn
								foundCompose = true
							}
						}
					}
				}
				if !foundCompose {
					addCfg(normWorkDir + "/compose.yaml")
				}
				if hasDefaultEnv {
					targetDesc = targetDesc + " / .env"
					addCfg(normWorkDir + "/.env")
				}
				putFile(platform.DeleteFileItem{
					ID:            "project_dir:" + normWorkDir,
					Kind:          platform.DeleteFileProjectDir,
					Path:          normWorkDir,
					Target:        targetDesc,
					DefaultSelect: true,
					Protected:     false,
				})
				if externalEnvPath != "" && !platform.IsSubPathOrSame(normWorkDir, externalEnvPath) {
					if _, normExt, extProt, _ := normalizeAndClassifyDSMPath(shares, externalEnvPath); normExt != "" && !extProt {
						addCfg(normExt)
						putFile(platform.DeleteFileItem{
							ID:            "project_file:" + normExt,
							Kind:          platform.DeleteFileProjectDir,
							Path:          normExt,
							Target:        ".env",
							DefaultSelect: true,
							Protected:     false,
						})
					}
				}
			} else if spWork != "" && spWork != "/" {
				// 若项目被直接建在共享文件夹根目录（如 /volume1/docker），保护共享文件夹本身，仅提供单文件级清理选项
				for _, fn := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
					if ex, isDir, sErr := a.dsmCli.statDSMPath(ctx, path.Join(spWork, fn)); sErr == nil && ex && !isDir {
						fp := normWorkDir + "/" + fn
						addCfg(fp)
						putFile(platform.DeleteFileItem{
							ID:            "project_file:" + fp,
							Kind:          platform.DeleteFileProjectDir,
							Path:          fp,
							Target:        fn,
							DefaultSelect: true,
							Protected:     false,
						})
					}
				}
				if hasDefaultEnv {
					fp := normWorkDir + "/.env"
					addCfg(fp)
					putFile(platform.DeleteFileItem{
						ID:            "project_file:" + fp,
						Kind:          platform.DeleteFileProjectDir,
						Path:          fp,
						Target:        ".env",
						DefaultSelect: true,
						Protected:     false,
					})
				}
				if externalEnvPath != "" {
					if _, normExt, extProt, _ := normalizeAndClassifyDSMPath(shares, externalEnvPath); normExt != "" && !extProt {
						addCfg(normExt)
						putFile(platform.DeleteFileItem{
							ID:            "project_file:" + normExt,
							Kind:          platform.DeleteFileProjectDir,
							Path:          normExt,
							Target:        ".env",
							DefaultSelect: true,
							Protected:     false,
						})
					}
				}
			} else {
				putFile(platform.DeleteFileItem{
					ID:            "project_dir:" + normWorkDir,
					Kind:          platform.DeleteFileProjectDir,
					Path:          normWorkDir,
					Target:        "compose.yaml",
					DefaultSelect: false,
					Protected:     true,
					Reason:        workReason,
				})
			}
		}

		var rawBinds []rawBindItem
		if strings.TrimSpace(detail.Content) != "" {
			for _, img := range parseServicesFromComposeYAMLWithEnv(detail.Content, envMap) {
				addImg(img)
			}
			declVols, declBinds, _ := docker.ParseComposeDeclaredResources([]byte(detail.Content), normWorkDir, projName, envMap)
			for _, dv := range declVols {
				reason := ""
				if dv.External {
					reason = "external_bind"
				}
				putFile(platform.DeleteFileItem{
					ID:            "volume:" + dv.VolumeName,
					Kind:          platform.DeleteFileVolume,
					Path:          dv.VolumeName,
					Target:        dv.Target,
					DefaultSelect: !dv.External,
					Protected:     false,
					Reason:        reason,
				})
			}
			for _, db := range declBinds {
				rawBinds = append(rawBinds, rawBindItem{
					src: db.HostPath,
					dst: db.Target,
					rw:  !db.ReadOnly,
				})
			}
		}

		var containers []string
		skipContainers := make(map[string]bool, len(detail.Containers))
		for _, c := range detail.Containers {
			n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			if n != "" {
				containers = append(containers, n)
				skipContainers[n] = true
			}
			if c.Config.Image != "" {
				addImg(c.Config.Image)
			}
			if len(c.Mounts) > 0 {
				for _, m := range c.Mounts {
					rw := m.RW == nil || *m.RW
					switch strings.ToLower(strings.TrimSpace(m.Type)) {
					case "volume":
						vn := strings.TrimSpace(m.Name)
						if vn != "" {
							putFile(platform.DeleteFileItem{
								ID:            "volume:" + vn,
								Kind:          platform.DeleteFileVolume,
								Path:          vn,
								Target:        strings.TrimSpace(m.Destination),
								DefaultSelect: true,
								Protected:     false,
							})
						}
					case "bind", "":
						rawBinds = append(rawBinds, rawBindItem{
							src:        m.Source,
							dst:        m.Destination,
							rw:         rw,
							fromEngine: true,
						})
					}
				}
			} else if n != "" {
				if prof, det, dErr := a.dsmCli.GetContainerDetails(ctx, n); dErr == nil {
					for _, m := range det.Mounts {
						rw := m.RW == nil || *m.RW
						switch strings.ToLower(strings.TrimSpace(m.Type)) {
						case "volume":
							if vn := strings.TrimSpace(m.Name); vn != "" {
								putFile(platform.DeleteFileItem{
									ID:            "volume:" + vn,
									Kind:          platform.DeleteFileVolume,
									Path:          vn,
									Target:        strings.TrimSpace(m.Destination),
									DefaultSelect: true,
									Protected:     false,
								})
							}
						case "bind", "":
							if strings.TrimSpace(m.Source) != "" {
								rawBinds = append(rawBinds, rawBindItem{src: m.Source, dst: m.Destination, rw: rw, fromEngine: true})
							}
						}
					}
					for _, vb := range extractDSMVolumes(prof) {
						rawBinds = append(rawBinds, rawBindItem{
							src: vb.HostPath,
							dst: vb.ContainerPath,
							rw:  !strings.EqualFold(vb.Mode, "ro"),
						})
					}
				}
			}
		}
		sort.Strings(containers)

		for _, b := range rawBinds {
			addBind(b, true, normWorkDir, workProtected)
		}

		files := make([]platform.DeleteFileItem, 0, len(fileOrder))
		for _, id := range fileOrder {
			files = append(files, fileMap[id])
		}
		refs, refErr := a.collectDSMExternalMountRefsStrict(ctx, shares, detail.ID, projName, true, skipContainers)
		if refErr != nil {
			return nil, refErr
		}
		docker.ApplyMountReferenceProtection(files, refs)
		docker.SortDeleteFileItems(files)

		return &dsmDeletePlan{
			preview: &platform.DeleteAppPreview{
				AppName:    appName,
				Source:     source,
				IsProject:  true,
				Containers: containers,
				Images:     images,
				Files:      files,
			},
			dsmProjectID:     detail.ID,
			dsmDetail:        detail,
			projectName:      projName,
			shareWorkDir:     spWork,
			realWorkDir:      normWorkDir,
			envMap:           envMap,
			resolvedCfgFiles: resolvedCfgFiles,
			shares:           shares,
		}, nil
	}

	containers, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return nil, err
	}

	if isProject {
		projName := strings.TrimSpace(appName)
		if project != nil && strings.TrimSpace(project.Name) != "" {
			projName = strings.TrimSpace(project.Name)
		}
		var cNames []string
		skipContainers := make(map[string]bool)
		var rawWorkDir string
		if project != nil {
			rawWorkDir = strings.TrimSpace(project.WorkingDir)
		}
		var rawBinds []rawBindItem
		for _, c := range containers {
			if !strings.EqualFold(strings.TrimSpace(c.Label("com.docker.compose.project")), projName) {
				continue
			}
			if c.IsPackage || c.Label("dkstore.self") == "true" {
				return nil, &platform.UpdateError{
					Code:    "vendor_managed_readonly",
					Message: bi("群晖套件中心或受保护容器不支持删除", "This container is managed by Synology Package Center or protected and cannot be deleted"),
				}
			}
			cn := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
			if cn != "" {
				cNames = append(cNames, cn)
				skipContainers[cn] = true
			}
			addImg(containerImageRef(c))
			if rawWorkDir == "" {
				rawWorkDir = strings.TrimSpace(c.Label("com.docker.compose.project.working_dir"))
			}
			if cn != "" {
				if prof, det, dErr := a.dsmCli.GetContainerDetails(ctx, cn); dErr == nil {
					if rawWorkDir == "" {
						rawWorkDir = strings.TrimSpace(det.Config.Labels["com.docker.compose.project.working_dir"])
					}
					for _, m := range det.Mounts {
						rw := m.RW == nil || *m.RW
						switch strings.ToLower(strings.TrimSpace(m.Type)) {
						case "volume":
							if vn := strings.TrimSpace(m.Name); vn != "" {
								putFile(platform.DeleteFileItem{
									ID:            "volume:" + vn,
									Kind:          platform.DeleteFileVolume,
									Path:          vn,
									Target:        strings.TrimSpace(m.Destination),
									DefaultSelect: true,
									Protected:     false,
								})
							}
						case "bind", "":
							if strings.TrimSpace(m.Source) != "" {
								rawBinds = append(rawBinds, rawBindItem{src: m.Source, dst: m.Destination, rw: rw, fromEngine: true})
							}
						}
					}
					for _, vb := range extractDSMVolumes(prof) {
						rawBinds = append(rawBinds, rawBindItem{
							src: vb.HostPath,
							dst: vb.ContainerPath,
							rw:  !strings.EqualFold(vb.Mode, "ro"),
						})
					}
				}
			}
		}
		sort.Strings(cNames)
		spWork, normWorkDir, workProtected, workReason := normalizeAndClassifyDSMPath(shares, rawWorkDir)
		var resolvedCfgFiles []string
		if normWorkDir != "" {
			if !workProtected {
				targetDesc := "compose.yaml"
				foundCompose := false
				if spWork != "" && spWork != "/" {
					for _, fn := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
						if ex, isDir, sErr := a.dsmCli.statDSMPath(ctx, path.Join(spWork, fn)); sErr == nil && ex && !isDir {
							resolvedCfgFiles = append(resolvedCfgFiles, normWorkDir+"/"+fn)
							if !foundCompose {
								targetDesc = fn
								foundCompose = true
							}
						}
					}
					if ex, isDir, sErr := a.dsmCli.statDSMPath(ctx, path.Join(spWork, ".env")); sErr == nil && ex && !isDir {
						resolvedCfgFiles = append(resolvedCfgFiles, normWorkDir+"/.env")
						targetDesc = targetDesc + " / .env"
					}
				}
				if !foundCompose {
					resolvedCfgFiles = append(resolvedCfgFiles, normWorkDir+"/compose.yaml")
					if spWork == "" || spWork == "/" {
						resolvedCfgFiles = append(resolvedCfgFiles, normWorkDir+"/.env")
						targetDesc = "compose.yaml / .env"
					}
				}
				putFile(platform.DeleteFileItem{
					ID:            "project_dir:" + normWorkDir,
					Kind:          platform.DeleteFileProjectDir,
					Path:          normWorkDir,
					Target:        targetDesc,
					DefaultSelect: true,
					Protected:     false,
				})
			} else if spWork != "" && spWork != "/" {
				for _, fn := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
					if ex, isDir, sErr := a.dsmCli.statDSMPath(ctx, path.Join(spWork, fn)); sErr == nil && ex && !isDir {
						fp := normWorkDir + "/" + fn
						resolvedCfgFiles = append(resolvedCfgFiles, fp)
						putFile(platform.DeleteFileItem{
							ID:            "project_file:" + fp,
							Kind:          platform.DeleteFileProjectDir,
							Path:          fp,
							Target:        fn,
							DefaultSelect: true,
							Protected:     false,
						})
					}
				}
				if ex, isDir, sErr := a.dsmCli.statDSMPath(ctx, path.Join(spWork, ".env")); sErr == nil && ex && !isDir {
					fp := normWorkDir + "/.env"
					resolvedCfgFiles = append(resolvedCfgFiles, fp)
					putFile(platform.DeleteFileItem{
						ID:            "project_file:" + fp,
						Kind:          platform.DeleteFileProjectDir,
						Path:          fp,
						Target:        ".env",
						DefaultSelect: true,
						Protected:     false,
					})
				}
			} else {
				putFile(platform.DeleteFileItem{
					ID:            "project_dir:" + normWorkDir,
					Kind:          platform.DeleteFileProjectDir,
					Path:          normWorkDir,
					Target:        "compose.yaml",
					DefaultSelect: false,
					Protected:     true,
					Reason:        workReason,
				})
			}
		}
		for _, b := range rawBinds {
			addBind(b, true, normWorkDir, workProtected)
		}
		files := make([]platform.DeleteFileItem, 0, len(fileOrder))
		for _, id := range fileOrder {
			files = append(files, fileMap[id])
		}
		refs, refErr := a.collectDSMExternalMountRefsStrict(ctx, shares, "", projName, true, skipContainers)
		if refErr != nil {
			return nil, refErr
		}
		docker.ApplyMountReferenceProtection(files, refs)
		docker.SortDeleteFileItems(files)
		return &dsmDeletePlan{
			preview: &platform.DeleteAppPreview{
				AppName:    appName,
				Source:     source,
				IsProject:  true,
				Containers: cNames,
				Images:     images,
				Files:      files,
			},
			projectName:      projName,
			shareWorkDir:     spWork,
			realWorkDir:      normWorkDir,
			resolvedCfgFiles: resolvedCfgFiles,
			shares:           shares,
		}, nil
	}

	standalone := findStandaloneContainer(containers, platform.UpdateRequest{AppName: appName, ServiceName: appName})
	if standalone == nil {
		return nil, i18n.NewEngineError(i18n.MsgDeleteAppNotFound, appName)
	}
	if standalone.IsPackage || standalone.Label("dkstore.self") == "true" {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管或受保护的容器不可直接删除", "This container is managed by Synology Package Center or protected and cannot be deleted directly"),
		}
	}
	cName := strings.TrimPrefix(standalone.Name, "/")
	if cName == "" {
		cName = appName
	}
	addImg(containerImageRef(*standalone))

	var rawBinds []rawBindItem
	if prof, det, pErr := a.dsmCli.GetContainerDetails(ctx, cName); pErr == nil {
		for _, m := range det.Mounts {
			rw := m.RW == nil || *m.RW
			switch strings.ToLower(strings.TrimSpace(m.Type)) {
			case "volume":
				vn := strings.TrimSpace(m.Name)
				if vn != "" {
					putFile(platform.DeleteFileItem{
						ID:            "volume:" + vn,
						Kind:          platform.DeleteFileVolume,
						Path:          vn,
						Target:        strings.TrimSpace(m.Destination),
						DefaultSelect: true,
						Protected:     false,
					})
				}
			case "bind", "":
				if strings.TrimSpace(m.Source) != "" {
					rawBinds = append(rawBinds, rawBindItem{src: m.Source, dst: m.Destination, rw: rw, fromEngine: true})
				}
			}
		}
		for _, v := range extractDSMVolumes(prof) {
			if v.HostPath != "" {
				rawBinds = append(rawBinds, rawBindItem{
					src: v.HostPath,
					dst: v.ContainerPath,
					rw:  !strings.EqualFold(v.Mode, "ro"),
				})
			}
		}
	}
	for _, b := range rawBinds {
		addBind(b, false, "", false)
	}

	files := make([]platform.DeleteFileItem, 0, len(fileOrder))
	for _, id := range fileOrder {
		files = append(files, fileMap[id])
	}
	refs, refErr := a.collectDSMExternalMountRefsStrict(ctx, shares, "", "", false, map[string]bool{cName: true})
	if refErr != nil {
		return nil, refErr
	}
	docker.ApplyMountReferenceProtection(files, refs)
	docker.SortDeleteFileItems(files)

	return &dsmDeletePlan{
		preview: &platform.DeleteAppPreview{
			AppName:    appName,
			Source:     source,
			IsProject:  false,
			Containers: []string{cName},
			Images:     images,
			Files:      files,
		},
		shares: shares,
	}, nil
}

func containsDSMString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// PreviewDeleteApp 预览群晖容器或整项目关联的容器、镜像与挂载路径。
func (a *Adapter) PreviewDeleteApp(
	ctx context.Context,
	appName string,
	source platform.SourceKind,
	project *platform.ProjectInfo,
) (*platform.DeleteAppPreview, error) {
	if source == platform.SourceVendorManaged {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的容器受只读保护", "This container is managed by Synology Package Center"),
		}
	}
	if a.dock != nil {
		return a.dock.PreviewDeleteApp(ctx, appName, source, project)
	}
	plan, err := a.inspectDSMDeletePlan(ctx, appName, source, project)
	if err != nil {
		return nil, err
	}
	return plan.preview, nil
}

// PreviewComposeServiceRemoval 预览群晖项目按新版配置更新时被移除服务的容器、镜像与关联路径/数据卷。
func (a *Adapter) PreviewComposeServiceRemoval(
	ctx context.Context,
	req platform.ComposeRemovalPreviewRequest,
) (*platform.DeleteAppPreview, error) {
	if req.Source == platform.SourceVendorManaged {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的项目受只读保护", "This project is managed by Synology Package Center"),
		}
	}
	if a.dock != nil {
		return a.dock.PreviewComposeServiceRemoval(ctx, req)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	if req.Project == nil || strings.TrimSpace(req.Project.DSMProjectID) == "" {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	detail, err := a.dsmCli.GetProject(ctx, req.Project.DSMProjectID)
	if err != nil {
		return nil, err
	}
	if detail.IsPackage || strings.HasPrefix(detail.Path, "/var/packages/") {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的项目受只读保护", "This project is managed by Synology Package Center"),
		}
	}

	shares, shErr := a.dsmCli.listSharedFolders(ctx)
	if shErr != nil {
		return nil, shErr
	}
	removedSet := make(map[string]bool, len(req.RemovedServices))
	for _, s := range req.RemovedServices {
		if s = strings.TrimSpace(s); s != "" {
			removedSet[s] = true
		}
	}

	projName := strings.TrimSpace(detail.Name)
	if projName == "" {
		projName = strings.TrimSpace(req.AppName)
	}
	_, normWorkDir, _, _ := normalizeAndClassifyDSMPath(shares, detail.Path)
	envMap, _, _ := a.inspectDSMProjectEnvFiles(ctx, normWorkDir)
	if envMap == nil {
		envMap = make(map[string]string)
	}
	if strings.TrimSpace(req.EnvPath) != "" && req.EnvContent == nil {
		if spEnv, _, ok := resolveDSMSharePathWithShares(shares, strings.TrimSpace(req.EnvPath)); ok && spEnv != "" && spEnv != "/" {
			if eb, dErr := a.dsmCli.downloadDSMFile(ctx, spEnv); dErr == nil {
				for k, v := range docker.ParseDotEnv(eb) {
					envMap[k] = v
				}
			}
		}
	}
	if req.EnvContent != nil {
		for k, v := range docker.ParseDotEnv([]byte(*req.EnvContent)) {
			envMap[k] = v
		}
	}

	var containers []string
	var images []string
	seenImg := make(map[string]bool)
	addImg := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref != "" && !seenImg[ref] && !strings.Contains(ref, "$") {
			seenImg[ref] = true
			images = append(images, ref)
		}
	}

	fileMap := make(map[string]platform.DeleteFileItem)
	var fileOrder []string
	putFile := func(item platform.DeleteFileItem) {
		putDSMDeleteFileItem(fileMap, &fileOrder, item)
	}
	putBind := func(rawSrc, dst string, rw bool, fromEngine bool) {
		trimmed := strings.TrimSpace(rawSrc)
		if trimmed == "" || trimmed == "/etc/localtime" || trimmed == "/etc/timezone" {
			return
		}
		var normSrc, reason string
		var prot bool
		if fromEngine {
			_, normSrc, prot, reason = normalizeAndClassifyDSMRealHostPath(shares, trimmed)
		} else {
			_, normSrc, prot, reason = normalizeAndClassifyDSMPath(shares, trimmed)
		}
		if normSrc == "" || normSrc == "/etc/localtime" || normSrc == "/etc/timezone" {
			return
		}
		// 项目更新期间绝不可删除项目自身配置目录或其父目录
		if !prot && normWorkDir != "" && platform.IsSubPathOrSame(normSrc, normWorkDir) {
			prot = true
			reason = "system_protected"
		}
		if prot {
			putFile(platform.DeleteFileItem{
				ID:            "bind:" + normSrc,
				Kind:          platform.DeleteFileBindMount,
				Path:          normSrc,
				Target:        strings.TrimSpace(dst),
				DefaultSelect: false,
				Protected:     true,
				Reason:        reason,
			})
			return
		}
		defaultSel := true
		itemReason := ""
		if !rw {
			defaultSel = false
			itemReason = "readonly_bind"
		} else if normWorkDir != "" && !platform.IsSubPathOrSame(normWorkDir, normSrc) {
			defaultSel = false
			itemReason = "external_bind"
		}
		putFile(platform.DeleteFileItem{
			ID:            "bind:" + normSrc,
			Kind:          platform.DeleteFileBindMount,
			Path:          normSrc,
			Target:        strings.TrimSpace(dst),
			DefaultSelect: defaultSel,
			Protected:     false,
			Reason:        itemReason,
		})
	}

	if strings.TrimSpace(detail.Content) != "" {
		for svc, img := range parseServicesFromComposeYAMLWithEnv(detail.Content, envMap) {
			if removedSet[svc] {
				addImg(img)
			}
		}
		declVols, declBinds, _ := docker.ParseComposeDeclaredResources([]byte(detail.Content), normWorkDir, projName, envMap)
		for _, dv := range declVols {
			hitRemoved := false
			for _, s := range dv.Services {
				if removedSet[s] {
					hitRemoved = true
					break
				}
			}
			if !hitRemoved {
				continue
			}
			reason := ""
			if dv.External {
				reason = "external_bind"
			}
			putFile(platform.DeleteFileItem{
				ID:            "volume:" + dv.VolumeName,
				Kind:          platform.DeleteFileVolume,
				Path:          dv.VolumeName,
				Target:        dv.Target,
				DefaultSelect: !dv.External,
				Protected:     false,
				Reason:        reason,
			})
		}
		for _, db := range declBinds {
			hitRemoved := false
			for _, s := range db.Services {
				if removedSet[s] {
					hitRemoved = true
					break
				}
			}
			if hitRemoved {
				putBind(db.HostPath, db.Target, !db.ReadOnly, false)
			}
		}
	}

	skipContainers := make(map[string]bool)
	for _, c := range detail.Containers {
		svc := strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])
		if !removedSet[svc] {
			continue
		}
		cName := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if cName != "" {
			containers = append(containers, cName)
			skipContainers[cName] = true
		}
		addImg(c.Config.Image)
		if len(c.Mounts) > 0 {
			for _, m := range c.Mounts {
				rw := m.RW == nil || *m.RW
				switch strings.ToLower(strings.TrimSpace(m.Type)) {
				case "volume":
					if vn := strings.TrimSpace(m.Name); vn != "" {
						putFile(platform.DeleteFileItem{
							ID:            "volume:" + vn,
							Kind:          platform.DeleteFileVolume,
							Path:          vn,
							Target:        strings.TrimSpace(m.Destination),
							DefaultSelect: true,
							Protected:     false,
						})
					}
				case "bind", "":
					if strings.TrimSpace(m.Source) != "" {
						putBind(m.Source, m.Destination, rw, true)
					}
				}
			}
		} else if cName != "" {
			if prof, det, pErr := a.dsmCli.GetContainerDetails(ctx, cName); pErr == nil {
				for _, m := range det.Mounts {
					rw := m.RW == nil || *m.RW
					switch strings.ToLower(strings.TrimSpace(m.Type)) {
					case "volume":
						if vn := strings.TrimSpace(m.Name); vn != "" {
							putFile(platform.DeleteFileItem{
								ID:            "volume:" + vn,
								Kind:          platform.DeleteFileVolume,
								Path:          vn,
								Target:        strings.TrimSpace(m.Destination),
								DefaultSelect: true,
								Protected:     false,
							})
						}
					case "bind", "":
						if strings.TrimSpace(m.Source) != "" {
							putBind(m.Source, m.Destination, rw, true)
						}
					}
				}
				for _, v := range extractDSMVolumes(prof) {
					putBind(v.HostPath, v.ContainerPath, !strings.EqualFold(v.Mode, "ro"), false)
				}
			}
		}
	}

	if len(containers) == 0 {
		for _, s := range req.RemovedServices {
			if s = strings.TrimSpace(s); s != "" {
				containers = append(containers, s)
			}
		}
	}
	sort.Strings(containers)

	// 汇总引用方：1) 新配置中保留/新增的服务；2) 同设备其余项目与其余容器
	var refs []docker.ExternalMountRef
	if strings.TrimSpace(req.NewYAML) != "" {
		newMounts := docker.ParseComposeServiceMounts([]byte(req.NewYAML), normWorkDir, projName, envMap)
		var newSvcNames []string
		for svc := range newMounts {
			if !removedSet[svc] {
				newSvcNames = append(newSvcNames, svc)
			}
		}
		sort.Strings(newSvcNames)
		for _, svc := range newSvcNames {
			ms := newMounts[svc]
			var normPaths []string
			for _, hp := range ms.HostPaths {
				if _, np, _, _ := normalizeAndClassifyDSMPath(shares, hp); np != "" {
					normPaths = append(normPaths, np)
				}
			}
			if len(normPaths) > 0 || len(ms.Volumes) > 0 {
				refs = append(refs, docker.ExternalMountRef{
					Label:     docker.FormatReferencerLabel(projName, svc, svc),
					HostPaths: normPaths,
					Volumes:   ms.Volumes,
				})
			}
		}
	}
	extRefs, refErr := a.collectDSMExternalMountRefsStrict(ctx, shares, detail.ID, projName, false, skipContainers)
	if refErr != nil {
		return nil, refErr
	}
	refs = append(refs, extRefs...)

	files := make([]platform.DeleteFileItem, 0, len(fileOrder))
	for _, id := range fileOrder {
		files = append(files, fileMap[id])
	}
	docker.ApplyMountReferenceProtection(files, refs)
	docker.SortDeleteFileItems(files)

	return &platform.DeleteAppPreview{
		AppName:    req.AppName,
		Source:     req.Source,
		IsProject:  false,
		Containers: containers,
		Images:     images,
		Files:      files,
	}, nil
}

// DeleteApp 删除群晖独立容器或整个项目（兼容 SSH 模式与纯 DSM WebAPI 免 SSH 模式）。
func (a *Adapter) DeleteApp(ctx context.Context, req platform.DeleteAppRequest) (*platform.DeleteAppResult, error) {
	if req.Source == platform.SourceVendorManaged {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的容器受只读保护", "This container is managed by Synology Package Center"),
		}
	}

	// SSH / 本机模式：先通过 Docker 引擎与传输层完成完整的容器、网络、文件/卷与镜像删除，再同步注销 DSM Project 记录
	if a.dock != nil {
		res, err := a.dock.DeleteApp(ctx, req)
		if err != nil {
			return nil, err
		}
		if req.Project != nil && strings.TrimSpace(req.Project.DSMProjectID) != "" {
			deletedViaSyno := false
			if delExec, ok := a.tr.(synoWebAPIProjectDeleter); ok {
				if err := delExec.ExecSynoWebAPIProjectDelete(ctx, req.Project.DSMProjectID); err == nil {
					deletedViaSyno = true
				}
			}
			if !deletedViaSyno && a.dsmCli != nil {
				_ = a.dsmCli.CleanAndDeleteProject(ctx, req.Project.DSMProjectID)
			}
		}
		a.invalidateProjectCache()
		return res, nil
	}

	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}

	plan, err := a.inspectDSMDeletePlan(ctx, req.AppName, req.Source, req.Project)
	if err != nil {
		return nil, err
	}
	prev := plan.preview

	selectedSet := make(map[string]bool, len(req.FileIDs))
	allowedByID := make(map[string]platform.DeleteFileItem, len(prev.Files))
	for _, f := range prev.Files {
		if !f.Protected {
			allowedByID[f.ID] = f
		}
	}
	for _, id := range req.FileIDs {
		id = strings.TrimSpace(id)
		if _, ok := allowedByID[id]; ok {
			selectedSet[id] = true
		}
	}

	type pendingDSMPath struct {
		id   string
		kind platform.DeleteFileKind
		path string
	}
	var selectedVolItems []platform.DeleteFileItem
	var selectedVolNames []string
	var pendingPaths []pendingDSMPath
	pathMeta := make(map[string]pendingDSMPath)
	addPendingPath := func(id string, kind platform.DeleteFileKind, p string) {
		_, norm, prot, _ := normalizeAndClassifyDSMPath(plan.shares, p)
		if norm == "" || prot {
			return
		}
		entry := pendingDSMPath{id: id, kind: kind, path: norm}
		pendingPaths = append(pendingPaths, entry)
		if _, exists := pathMeta[norm]; !exists {
			pathMeta[norm] = entry
		}
	}

	for _, item := range prev.Files {
		if item.Protected || !selectedSet[item.ID] {
			continue
		}
		switch item.Kind {
		case platform.DeleteFileVolume:
			selectedVolItems = append(selectedVolItems, item)
			selectedVolNames = append(selectedVolNames, item.Path)
		case platform.DeleteFileProjectDir:
			if strings.HasPrefix(item.ID, "project_file:") {
				addPendingPath(item.ID, platform.DeleteFileProjectDir, item.Path)
				continue
			}
			hasUncheckedChild := false
			for _, other := range prev.Files {
				if other.Kind == platform.DeleteFileBindMount && !other.Protected &&
					platform.IsSubPathOrSame(item.Path, other.Path) && !selectedSet[other.ID] {
					hasUncheckedChild = true
					break
				}
			}
			if hasUncheckedChild {
				for _, cf := range plan.resolvedCfgFiles {
					if !platform.IsSubPathOrSame(item.Path, cf) {
						continue
					}
					skipCfg := false
					for _, other := range prev.Files {
						if other.Protected && (other.Kind == platform.DeleteFileBindMount || other.Kind == platform.DeleteFileProjectDir) &&
							platform.PathsOverlap(cf, other.Path) {
							skipCfg = true
							break
						}
						if other.Kind == platform.DeleteFileBindMount && !selectedSet[other.ID] &&
							platform.IsSubPathOrSame(other.Path, cf) {
							skipCfg = true
							break
						}
					}
					if !skipCfg {
						addPendingPath("project_file:"+cf, platform.DeleteFileProjectDir, cf)
					}
				}
			} else {
				addPendingPath(item.ID, platform.DeleteFileProjectDir, item.Path)
			}
		case platform.DeleteFileBindMount:
			addPendingPath(item.ID, platform.DeleteFileBindMount, item.Path)
		}
	}

	res := &platform.DeleteAppResult{}
	recordVolumeFailures := func(vErr error) {
		reason := biErr(vErr)
		for _, vi := range selectedVolItems {
			res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
				ID:     vi.ID,
				Kind:   platform.DeleteFileVolume,
				Path:   vi.Path,
				Reason: reason,
			})
			res.Warnings = append(res.Warnings, fmt.Sprintf("volume %s: %s", vi.Path, reason))
		}
	}

	// 1. 停止并移除项目/容器（若为 DSM Project 且勾选了数据卷，优先走原生 clean_stream volumes=true）
	if plan.dsmProjectID != "" {
		if len(selectedVolNames) == 0 {
			_ = a.dsmCli.cleanProject(ctx, plan.dsmProjectID, false)
			if err := a.dsmCli.deleteProject(ctx, plan.dsmProjectID); err != nil {
				return nil, err
			}
		} else {
			var origContent []byte
			if plan.dsmDetail != nil {
				origContent = []byte(plan.dsmDetail.Content)
			}
			// 判断用户是否打算保留项目目录（不删除项目目录本身时，严禁通过 updateProjectContent 覆写磁盘上的原 compose.yaml）
			deletingProjectDir := false
			for _, pp := range pendingPaths {
				if pp.kind == platform.DeleteFileProjectDir && !strings.HasPrefix(pp.id, "project_file:") {
					deletingProjectDir = true
					break
				}
			}
			patchedYAML, needsPatch := docker.BuildSelectiveProjectCleanYAML(origContent, plan.projectName, plan.envMap, selectedVolNames)
			canDirectCleanVols := true
			patchedOnDisk := false
			if needsPatch {
				if !deletingProjectDir {
					// 保留项目目录且仅清部分卷：不改动原 compose.yaml，走隔离临时清卷
					canDirectCleanVols = false
				} else if uErr := a.dsmCli.updateProjectContent(ctx, plan.dsmProjectID, string(patchedYAML)); uErr != nil {
					canDirectCleanVols = false
				} else {
					patchedOnDisk = true
				}
			}
			cleanupRemainingProjectContainers := func() {
				if remList, lErr := a.dsmCli.ListContainers(ctx); lErr == nil && len(remList) > 0 {
					wantNames := make(map[string]bool, len(prev.Containers))
					for _, n := range prev.Containers {
						wantNames[n] = true
					}
					for _, rc := range remList {
						if rc.IsPackage || rc.Label("dkstore.self") == "true" {
							continue
						}
						rcName := strings.TrimPrefix(strings.TrimSpace(rc.Name), "/")
						if rcName == "" {
							continue
						}
						if wantNames[rcName] || (plan.projectName != "" && strings.EqualFold(strings.TrimSpace(rc.Label("com.docker.compose.project")), plan.projectName)) {
							if rc.IsRunning() {
								_ = a.dsmCli.StopContainer(ctx, rcName)
							}
							_ = a.dsmCli.DeleteContainer(ctx, rcName)
						}
					}
				}
			}
			if canDirectCleanVols {
				cleanErr := a.dsmCli.cleanProject(ctx, plan.dsmProjectID, true)
				if delErr := a.dsmCli.deleteProject(ctx, plan.dsmProjectID); delErr != nil {
					if patchedOnDisk {
						rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
						_ = a.dsmCli.updateProjectContent(rctx, plan.dsmProjectID, string(origContent))
						cancel()
					}
					return nil, delErr
				}
				if cleanErr == nil {
					res.RemovedFiles += len(selectedVolItems)
				} else {
					cleanupRemainingProjectContainers()
					if fbErr := a.dsmCli.cleanOrphanVolumes(ctx, plan.shareWorkDir, selectedVolNames); fbErr == nil {
						res.RemovedFiles += len(selectedVolItems)
					} else {
						recordVolumeFailures(cleanErr)
					}
				}
			} else {
				_ = a.dsmCli.cleanProject(ctx, plan.dsmProjectID, false)
				if delErr := a.dsmCli.deleteProject(ctx, plan.dsmProjectID); delErr != nil {
					return nil, delErr
				}
				cleanupRemainingProjectContainers()
				if fbErr := a.dsmCli.cleanOrphanVolumes(ctx, plan.shareWorkDir, selectedVolNames); fbErr == nil {
					res.RemovedFiles += len(selectedVolItems)
				} else {
					recordVolumeFailures(fbErr)
				}
			}
		}
		// 兜底清扫：若 cleanProject 部分失败导致项目容器残留，逐个停止并删除
		if remList, lErr := a.dsmCli.ListContainers(ctx); lErr == nil && len(remList) > 0 {
			wantNames := make(map[string]bool, len(prev.Containers))
			for _, n := range prev.Containers {
				wantNames[n] = true
			}
			for _, rc := range remList {
				if rc.IsPackage || rc.Label("dkstore.self") == "true" {
					continue
				}
				rcName := strings.TrimPrefix(strings.TrimSpace(rc.Name), "/")
				if rcName == "" {
					continue
				}
				if wantNames[rcName] || (plan.projectName != "" && strings.EqualFold(strings.TrimSpace(rc.Label("com.docker.compose.project")), plan.projectName)) {
					if rc.IsRunning() {
						_ = a.dsmCli.StopContainer(ctx, rcName)
					}
					_ = a.dsmCli.DeleteContainer(ctx, rcName)
				}
			}
		}
		res.RemovedContainers = len(prev.Containers)
		if res.RemovedContainers == 0 {
			res.RemovedContainers = 1
		}
	} else {
		containers, err := a.dsmCli.ListContainers(ctx)
		if err != nil {
			return nil, err
		}
		wantSet := make(map[string]bool, len(prev.Containers))
		for _, n := range prev.Containers {
			wantSet[n] = true
		}
		for _, c := range containers {
			cName := strings.TrimPrefix(c.Name, "/")
			if !wantSet[cName] {
				continue
			}
			if c.IsRunning() {
				_ = a.dsmCli.StopContainer(ctx, cName)
			}
			if err := a.dsmCli.DeleteContainer(ctx, cName); err != nil {
				return nil, err
			}
			res.RemovedContainers++
		}
		if len(selectedVolNames) > 0 {
			if vErr := a.dsmCli.cleanOrphanVolumes(ctx, plan.shareWorkDir, selectedVolNames); vErr == nil {
				res.RemovedFiles += len(selectedVolItems)
			} else {
				recordVolumeFailures(vErr)
			}
		}
	}
	a.invalidateProjectCache()

	// 2. 通过 FileStation 清理勾选的项目子目录、编排文件、环境文件及挂载子目录（严格跳过共享文件夹根）
	if len(pendingPaths) > 0 {
		rawPaths := make([]string, 0, len(pendingPaths))
		for _, pp := range pendingPaths {
			rawPaths = append(rawPaths, pp.path)
		}
		for _, dp := range docker.DedupHostPathsForRemoval(rawPaths) {
			meta := pathMeta[dp]
			if meta.kind == "" {
				meta.kind = platform.DeleteFileProjectDir
			}
			sp, _, prot, _ := normalizeAndClassifyDSMPath(plan.shares, dp)
			if sp == "" || prot {
				reason := i18n.EngineDetail(i18n.MsgCleanDirProtected)
				res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
					ID:     meta.id,
					Kind:   meta.kind,
					Path:   dp,
					Reason: reason,
				})
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: protected", dp))
				continue
			}
			if dErr := a.dsmCli.deleteDSMSharePathRecursive(ctx, sp); dErr != nil {
				reason := biErr(dErr)
				res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
					ID:     meta.id,
					Kind:   meta.kind,
					Path:   dp,
					Reason: reason,
				})
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %s", dp, reason))
			} else {
				res.RemovedFiles++
			}
		}
	}

	// 3. 按需删除不再被其他容器占用的本地镜像
	if req.DeleteImages {
		for _, imgRef := range prev.Images {
			if err := a.dsmCli.DeleteImage(ctx, imgRef); err != nil {
				res.SkippedImages = append(res.SkippedImages, imgRef)
			} else {
				res.RemovedImages++
			}
		}
	}
	return res, nil
}

// executeDSMServiceRemovalCleanup 在群晖免 SSH 项目按配置更新并移除旧服务后，二次核验引用保护并清理用户勾选的旧服务挂载目录与命名数据卷。
func (a *Adapter) executeDSMServiceRemovalCleanup(
	ctx context.Context,
	projectID string,
	projectName string,
	shareWorkDir string,
	realWorkDir string,
	removalPreview *platform.DeleteAppPreview,
	selectedFileIDs []string,
) {
	if a.dsmCli == nil || removalPreview == nil || len(selectedFileIDs) == 0 {
		return
	}
	shares, shErr := a.dsmCli.listSharedFolders(ctx)
	if shErr != nil {
		return
	}
	files := append([]platform.DeleteFileItem(nil), removalPreview.Files...)
	liveRefs, refErr := a.collectDSMExternalMountRefsStrict(ctx, shares, projectID, projectName, false, nil)
	if refErr != nil {
		return
	}
	docker.ApplyMountReferenceProtection(files, liveRefs)

	selectedSet := make(map[string]bool, len(selectedFileIDs))
	for _, id := range selectedFileIDs {
		if id = strings.TrimSpace(id); id != "" {
			selectedSet[id] = true
		}
	}
	var volNames []string
	var bindPaths []string
	for _, item := range files {
		if item.Protected || !selectedSet[item.ID] {
			continue
		}
		switch item.Kind {
		case platform.DeleteFileVolume:
			volNames = append(volNames, item.Path)
		case platform.DeleteFileBindMount:
			if realWorkDir != "" && platform.IsSubPathOrSame(item.Path, realWorkDir) {
				continue
			}
			bindPaths = append(bindPaths, item.Path)
		}
	}
	if len(volNames) > 0 {
		_ = a.dsmCli.cleanOrphanVolumes(ctx, shareWorkDir, volNames)
	}
	for _, dp := range docker.DedupHostPathsForRemoval(bindPaths) {
		if sp, _, prot, _ := normalizeAndClassifyDSMPath(shares, dp); sp != "" && !prot {
			_ = a.dsmCli.deleteDSMSharePathRecursive(ctx, sp)
		}
	}
}

func (c *dsmClient) updateProjectContent(ctx context.Context, projectID, content string) error {
	return c.call(ctx, "SYNO.Docker.Project", "1", "update", map[string]string{
		"id":      jsonParam(projectID),
		"content": jsonParam(content),
	}, nil)
}

func (c *dsmClient) cleanProject(ctx context.Context, projectID string, removeVolumes bool) error {
	var extra map[string]string
	if removeVolumes {
		extra = map[string]string{"volumes": "true"}
	}
	return c.streamOrCallProjectMethodWithParams(ctx, projectID, "clean_stream", "clean", extra)
}

func (c *dsmClient) deleteProject(ctx context.Context, projectID string) error {
	return c.streamOrCallProjectMethodWithParams(ctx, projectID, "delete", "delete_stream", nil)
}

// CleanAndDeleteProject 通过 SYNO.Docker.Project 先清理项目容器与网络，再注销该项目定义。
func (c *dsmClient) CleanAndDeleteProject(ctx context.Context, projectID string) error {
	_ = c.cleanProject(ctx, projectID, false)
	return c.deleteProject(ctx, projectID)
}

func (c *dsmClient) streamOrCallProjectMethodWithParams(
	ctx context.Context,
	projectID string,
	primaryMethod string,
	fallbackMethod string,
	extraParams map[string]string,
) error {
	doStream := func(sid, method string) error {
		cctx, cancel := context.WithTimeout(ctx, dsmLongCallTimeout)
		defer cancel()
		vals := url.Values{
			"api":     {"SYNO.Docker.Project"},
			"version": {"1"},
			"method":  {method},
			"id":      {jsonParam(projectID)},
			"_sid":    {sid},
		}
		for k, v := range extraParams {
			vals.Set(k, v)
		}
		req, err := http.NewRequestWithContext(cctx, http.MethodPost, c.cfg.URL+"/webapi/entry.cgi", strings.NewReader(vals.Encode()))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return &DSMError{API: "SYNO.Docker.Project", Method: method, Code: resp.StatusCode}
		}

		rawBody, rErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if rErr != nil {
			return rErr
		}
		trimmed := bytes.TrimSpace(rawBody)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var env struct {
				Success *bool `json:"success"`
				Error   struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(trimmed, &env) == nil && env.Success != nil {
				if !*env.Success {
					return &DSMError{API: "SYNO.Docker.Project", Method: method, Code: env.Error.Code}
				}
				return nil
			}
		}
		parser := platform.NewComposeStreamParser()
		parser.Feed(string(rawBody))
		parser.Flush()
		if fatal := parser.FatalError(); fatal != "" {
			return &dsmStreamDaemonError{Line: fatal}
		}
		if exitErr := detectDSMStreamNonZeroExit(string(rawBody)); exitErr != "" {
			return &dsmStreamDaemonError{Line: exitErr}
		}
		return nil
	}

	runOne := func(method string) error {
		if strings.HasSuffix(method, "_stream") {
			sid, err := c.currentSID(ctx)
			if err != nil {
				return err
			}
			err = doStream(sid, method)
			var de *DSMError
			if errors.As(err, &de) && de.SessionExpired() {
				newSID, loginErr := c.relogin(ctx, sid)
				if loginErr != nil {
					return loginErr
				}
				return doStream(newSID, method)
			}
			return err
		}
		params := map[string]string{
			"id": jsonParam(projectID),
		}
		for k, v := range extraParams {
			params[k] = v
		}
		return c.call(ctx, "SYNO.Docker.Project", "1", method, params, nil)
	}
	errPrimary := runOne(primaryMethod)
	if errPrimary == nil {
		return nil
	}
	var daemonErr *dsmStreamDaemonError
	if errors.As(errPrimary, &daemonErr) {
		return errPrimary
	}
	return runOne(fallbackMethod)
}

func pickLocalCachedImageForVolumeClean(images []dsmImageListItem) string {
	var fallback string
	for _, img := range images {
		repo := strings.TrimSpace(img.Repository)
		if repo == "" || repo == "<none>" {
			continue
		}
		for _, rawTag := range img.Tags {
			tag := strings.TrimSpace(rawTag)
			if tag == "" || tag == "<none>" {
				continue
			}
			ref := repo + ":" + tag
			lower := strings.ToLower(repo)
			if strings.HasSuffix(lower, "/alpine") || lower == "alpine" ||
				strings.HasSuffix(lower, "/busybox") || lower == "busybox" {
				return ref
			}
			if fallback == "" {
				fallback = ref
			}
		}
	}
	return fallback
}

// cleanOrphanVolumes 在纯 DSM WebAPI 模式下精确清理指定的孤立命名数据卷：
// 1. 优先复用原 Compose 项目名与卷键（com.docker.compose.project / com.docker.compose.volume）执行未构建 Project 的 clean(volumes=true)，零镜像拉取、零容器创建；
// 2. 若原项目名当前仍处于活跃占用状态（如单服务移除）或无项目归属标签，自动回退选用本地已有缓存镜像瞬间创建挂载并执行 clean(volumes=true)，全程无需联网拉取。
func (c *dsmClient) cleanOrphanVolumes(ctx context.Context, preferredSharePath string, volumeNames []string) error {
	var dedupVols []string
	seenV := make(map[string]bool, len(volumeNames))
	for _, raw := range volumeNames {
		vn := strings.TrimSpace(raw)
		if vn == "" || seenV[vn] || strings.ContainsAny(vn, "/\\\x00\r\n") {
			continue
		}
		seenV[vn] = true
		dedupVols = append(dedupVols, vn)
	}
	if len(dedupVols) == 0 {
		return nil
	}

	cleanPref := path.Clean("/" + strings.TrimSpace(preferredSharePath))
	shareRoot := ""
	if cleanPref != "/" && cleanPref != "." {
		firstSeg, _, _ := strings.Cut(strings.TrimPrefix(cleanPref, "/"), "/")
		if firstSeg != "" {
			shareRoot = "/" + firstSeg
		}
	}
	if shareRoot == "" {
		if shares, err := c.listSharedFolders(ctx); err == nil {
			for _, sh := range shares {
				sp := path.Clean(strings.TrimSpace(sh.Path))
				if strings.EqualFold(sh.Name, "docker") && sp != "" && sp != "/" && sp != "." {
					shareRoot = sp
					break
				}
				if shareRoot == "" && sp != "" && sp != "/" && sp != "." {
					shareRoot = sp
				}
			}
		}
	}
	if shareRoot == "" {
		return i18n.NewEngineError(i18n.MsgDeleteUnsupported)
	}

	// 若目标残留目录下仍存在 compose.yaml / .env，先解析出原项目名与每个命名卷对应的精确 YAML 键名
	type resolvedVolMeta struct {
		proj string
		key  string
	}
	metaByVol := make(map[string]resolvedVolMeta, len(dedupVols))
	dirBaseProj := ""
	if cleanPref != "/" && cleanPref != "." && !isDSMSharedFolderRoot(cleanPref) {
		dirBaseProj = docker.NormalizeComposeProjectPrefix(path.Base(cleanPref))
		cands := []string{
			path.Join(cleanPref, "compose.yaml"),
			path.Join(cleanPref, "docker-compose.yml"),
			path.Join(cleanPref, "docker-compose.yaml"),
			path.Join(cleanPref, "compose.yml"),
			path.Join(cleanPref, ".env"),
		}
		st := c.batchStatDSMPaths(ctx, cands)
		var envMap map[string]string
		if st[cands[4]] {
			if eb, rErr := c.downloadDSMFile(ctx, cands[4]); rErr == nil {
				envMap = docker.ParseDotEnv(eb)
			}
		}
		for _, cf := range cands[:4] {
			if !st[cf] {
				continue
			}
			if yb, rErr := c.downloadDSMFile(ctx, cf); rErr == nil && len(yb) > 0 {
				var doc struct {
					Name string `yaml:"name"`
				}
				declProj := ""
				if yaml.Unmarshal(yb, &doc) == nil {
					declProj = strings.TrimSpace(docker.ExpandEnv(doc.Name, envMap))
				}
				declVols, _, effProj := docker.ParseComposeDeclaredResources(yb, cleanPref, declProj, envMap)
				normEff := docker.NormalizeComposeProjectPrefix(effProj)
				if normEff == "" {
					normEff = dirBaseProj
				}
				for _, dv := range declVols {
					if !dv.External && dv.VolumeName != "" && dv.Key != "" && dv.VolumeName == normEff+"_"+dv.Key {
						metaByVol[dv.VolumeName] = resolvedVolMeta{proj: normEff, key: dv.Key}
					}
				}
			}
			break
		}
	}

	occupiedProj := make(map[string]bool)
	if projs, err := c.ListProjects(ctx); err == nil {
		for _, p := range projs {
			if pn := strings.ToLower(strings.TrimSpace(p.Name)); pn != "" {
				occupiedProj[pn] = true
			}
			if pn2 := docker.NormalizeComposeProjectPrefix(p.Name); pn2 != "" {
				occupiedProj[pn2] = true
			}
		}
	}

	var projOrder []string
	byProj := make(map[string][]docker.VolumeCleanSpec)
	var fallbackSpecs []docker.VolumeCleanSpec

	for i, vn := range dedupVols {
		var proj, key string
		if m, ok := metaByVol[vn]; ok {
			proj, key = m.proj, m.key
		}
		if proj != "" && key != "" && docker.IsValidCreateEntityName(proj) && !occupiedProj[strings.ToLower(proj)] {
			if _, exists := byProj[proj]; !exists {
				projOrder = append(projOrder, proj)
			}
			byProj[proj] = append(byProj[proj], docker.VolumeCleanSpec{Key: key, VolumeName: vn})
		} else {
			fallbackSpecs = append(fallbackSpecs, docker.VolumeCleanSpec{
				Key:        fmt.Sprintf("v%d", i),
				VolumeName: vn,
			})
		}
	}

	runTransientClean := func(projName string, yamlText string, needBuild bool) error {
		if yamlText == "" {
			return nil
		}
		tmpDirName := fmt.Sprintf("dkstore-vc-%d", time.Now().UnixNano()%1_000_000_000)
		tmpSharePath := path.Join(shareRoot, tmpDirName)
		_ = c.createDSMFolder(ctx, shareRoot, tmpDirName)
		defer func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			_ = c.deleteDSMSharePathRecursive(rctx, tmpSharePath)
		}()

		var crData struct {
			ID string `json:"id"`
		}
		if err := c.call(ctx, "SYNO.Docker.Project", "1", "create", map[string]string{
			"name":                  jsonParam(projName),
			"share_path":            jsonParam(tmpSharePath),
			"content":               jsonParam(yamlText),
			"service_portal_enable": "false",
		}, &crData); err != nil {
			return err
		}

		tmpID := strings.TrimSpace(crData.ID)
		if tmpID == "" {
			if projs, lErr := c.ListProjects(ctx); lErr == nil {
				for _, p := range projs {
					if strings.EqualFold(strings.TrimSpace(p.Name), projName) {
						tmpID = p.ID
						break
					}
				}
			}
		}
		if tmpID == "" {
			return fmt.Errorf("temporary volume cleanup project created without ID")
		}
		cleanedOK := false
		defer func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if needBuild && !cleanedOK {
				_ = c.cleanProject(rctx, tmpID, false)
			}
			_ = c.deleteProject(rctx, tmpID)
		}()

		if needBuild {
			if bErr := c.buildProjectWithStream(ctx, tmpID, nil); bErr != nil {
				if det, gErr := c.GetProject(ctx, tmpID); gErr != nil || det == nil || len(det.Containers) == 0 {
					return bErr
				}
			}
		}
		if err := c.cleanProject(ctx, tmpID, true); err != nil {
			return err
		}
		cleanedOK = true
		return nil
	}

	var firstErr error
	for _, proj := range projOrder {
		yamlText := docker.BuildVolumeCleanYAML("scratch", false, byProj[proj])
		if err := runTransientClean(proj, yamlText, false); err != nil {
			// 若零容器快速路径异常，降级至本地缓存镜像挂载清理路径
			fallbackSpecs = append(fallbackSpecs, byProj[proj]...)
		}
	}

	if len(fallbackSpecs) > 0 {
		images, iErr := c.ListImages(ctx)
		localImg := ""
		if iErr == nil {
			localImg = pickLocalCachedImageForVolumeClean(images)
		}
		if localImg == "" {
			if firstErr != nil {
				return firstErr
			}
			return i18n.NewEngineError(i18n.MsgDeleteUnsupported)
		}
		tmpProjName := fmt.Sprintf("dkstore-vc-%d", time.Now().UnixNano()%1_000_000_000)
		yamlText := docker.BuildVolumeCleanYAML(localImg, true, fallbackSpecs)
		if err := runTransientClean(tmpProjName, yamlText, true); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

var errDSMImageDeleteSkipped = errors.New("dsm image delete skipped")

// DeleteImage 通过 SYNO.Docker.Image 删除本地未被其他容器占用的镜像标签。
func (c *dsmClient) DeleteImage(ctx context.Context, imageRef string) error {
	raw := strings.TrimSpace(imageRef)
	if raw == "" || strings.Contains(raw, "$") || strings.HasSuffix(raw, ":") || strings.HasSuffix(raw, "@") {
		return errDSMImageDeleteSkipped
	}
	// 无显式标签的纯摘要引用（如 nginx@sha256:...）禁止默认补 latest 误删无关镜像
	if at := strings.Index(raw, "@"); at >= 0 {
		beforeAt := raw[:at]
		lastSlash := strings.LastIndex(beforeAt, "/")
		colon := strings.LastIndex(beforeAt, ":")
		if colon <= lastSlash {
			return errDSMImageDeleteSkipped
		}
		raw = beforeAt
	}
	repo, tag := splitDSMRepoTag(raw)
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(tag) == "" {
		return errDSMImageDeleteSkipped
	}
	regURL, strippedRepo := splitDSMRegistryAndRepo(repo)
	if strippedRepo == "" {
		strippedRepo = repo
	}
	primaryRepo := strippedRepo
	fallbackRepo := repo
	if regURL != "" {
		// 第三方仓库（如 ghcr.io/foo/bar）在本地 Docker 中保留完整域名前缀，严禁回退删除剥离域名后的 strippedRepo，避免误删同名 Docker Hub 镜像
		primaryRepo = repo
		fallbackRepo = ""
	}
	items := []map[string]string{
		{
			"repository": primaryRepo,
			"tag":        tag,
		},
	}
	if err := c.call(ctx, "SYNO.Docker.Image", "1", "delete", map[string]string{
		"images": jsonParam(items),
	}, nil); err != nil {
		if fallbackRepo != "" && fallbackRepo != primaryRepo {
			itemsAlt := []map[string]string{{"repository": fallbackRepo, "tag": tag}}
			return c.call(ctx, "SYNO.Docker.Image", "1", "delete", map[string]string{
				"images": jsonParam(itemsAlt),
			}, nil)
		}
		return err
	}
	return nil
}
