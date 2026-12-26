package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
	"gopkg.in/yaml.v3"
)

func isASCIIAlphaByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func normalizeComposePosixPath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" {
		return ""
	}
	// 保留 Windows 盘符绝对路径，不强行前置 "/"
	if len(s) >= 2 && isASCIIAlphaByte(s[0]) && s[1] == ':' {
		rest := s[2:]
		if rest == "" || !strings.HasPrefix(rest, "/") {
			rest = "/" + strings.TrimPrefix(rest, "/")
		}
		return s[:2] + path.Clean(rest)
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	clean := path.Clean(s)
	if clean == "." {
		return "/"
	}
	return clean
}

func posixDirOf(filePath string) string {
	clean := normalizeComposePosixPath(filePath)
	if clean == "" || clean == "/" {
		return "/"
	}
	if len(clean) >= 3 && isASCIIAlphaByte(clean[0]) && clean[1] == ':' && clean[2] == '/' {
		d := path.Dir(clean[2:])
		if d == "" || d == "." {
			return clean[:2] + "/"
		}
		return clean[:2] + d
	}
	d := path.Dir(clean)
	if d == "" || d == "." {
		return "/"
	}
	return d
}

// resolveExistingOrDefaultComposeFile 返回项目的主配置文件路径；当 ConfigFiles 为空但 WorkingDir 存在其他常见命名文件时优先返回实际存在的文件。
func (a *Adapter) resolveExistingOrDefaultComposeFile(ctx context.Context, project *platform.ProjectInfo) string {
	if project == nil {
		return ""
	}
	if len(project.ConfigFiles) > 0 && strings.TrimSpace(project.ConfigFiles[0]) != "" {
		return resolvePath(project.WorkingDir, strings.TrimSpace(project.ConfigFiles[0]))
	}
	if strings.TrimSpace(project.WorkingDir) == "" {
		return ""
	}
	candidates := []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml"}
	if fsTr, ok := a.tr.(transport.HostFSTransport); ok {
		for _, name := range candidates {
			cand := resolvePath(project.WorkingDir, name)
			if st, err := fsTr.ProbeFileAccess(ctx, cand); err == nil && st.Exists {
				return cand
			}
		}
	} else {
		for _, name := range candidates {
			cand := resolvePath(project.WorkingDir, name)
			if _, err := a.tr.ReadFile(ctx, cand); err == nil {
				return cand
			}
		}
	}
	return resolvePath(project.WorkingDir, "compose.yaml")
}

// resolveProjectEnvFileAndContent 读取项目当前生效的主 .env 文件路径与现有内容（若文件尚未创建则返回默认 <workDir>/.env 路径与空内容；非 NotExist 读取错误直接返回）。
func (a *Adapter) resolveProjectEnvFileAndContent(ctx context.Context, project *platform.ProjectInfo, composePath string) (string, string, error) {
	workDir := ""
	if project != nil && strings.TrimSpace(project.WorkingDir) != "" {
		workDir = normalizeComposePosixPath(project.WorkingDir)
	}
	if workDir == "" && composePath != "" {
		workDir = posixDirOf(composePath)
	}
	var candidates []string
	if project != nil {
		for _, ef := range project.EnvFiles {
			ef = strings.TrimSpace(ef)
			if ef != "" {
				candidates = append(candidates, resolvePath(workDir, ef))
			}
		}
	}
	defaultEnvPath := ""
	if workDir != "" && workDir != "/" {
		defaultEnvPath = path.Join(workDir, ".env")
		candidates = append(candidates, defaultEnvPath)
	}
	for _, cand := range candidates {
		b, err := a.tr.ReadFile(ctx, cand)
		if err == nil {
			return cand, string(b), nil
		}
		// NOTE: .env 读取遇权限不足或异常时降级为空继续，避免 root:root 0600 .env 导致无法打开编辑器或反推另存。
	}
	if len(candidates) > 0 {
		return candidates[0], "", nil
	}
	return defaultEnvPath, "", nil
}

// InspectProjectComposeEdit 预检项目配置文件的存在性与读写权限；若原文件缺失或不可读，自动从当前容器运行参数反推生成等效 compose.yaml。
func (a *Adapter) InspectProjectComposeEdit(ctx context.Context, appName string, project *platform.ProjectInfo) (*platform.ProjectComposeInspection, error) {
	projName := strings.TrimSpace(appName)
	if project != nil && strings.TrimSpace(project.Name) != "" {
		projName = strings.TrimSpace(project.Name)
	}
	composePath := a.resolveExistingOrDefaultComposeFile(ctx, project)

	var access transport.FileAccessState
	if composePath != "" {
		if fsTr, ok := a.tr.(transport.HostFSTransport); ok {
			st, err := fsTr.ProbeFileAccess(ctx, composePath)
			if err != nil {
				return nil, err
			}
			access = st
		} else {
			_, err := a.tr.ReadFile(ctx, composePath)
			if err == nil {
				access = transport.FileAccessState{Exists: true, Readable: true, Writable: true}
			} else if errors.Is(err, os.ErrPermission) || strings.Contains(strings.ToLower(err.Error()), "permission denied") {
				access = transport.FileAccessState{Exists: true, Readable: false, Writable: false}
			} else if !transport.IsNotExistError(err) {
				return nil, err
			}
		}
	}

	extraSvcs := a.readExtraComposeServiceNames(ctx, project)
	liveSvcs := a.listLiveComposeServiceNames(ctx, projName)

	// 1. 原文件存在且可读：读取失败必须直接返回错误，严禁跌落反推后以 PathMissing=false 诱使覆盖原文件
	if composePath != "" && access.Exists && access.Readable {
		b, err := a.tr.ReadFile(ctx, composePath)
		if err != nil {
			return nil, err
		}
		primarySvcs, _ := ParseComposeServiceNames(string(b))
		var suggested []platform.SuggestedComposeDir
		if !access.Writable {
			suggested = a.collectSuggestedComposeDirs(ctx, projName)
		}
		envPath, envContent, envErr := a.resolveProjectEnvFileAndContent(ctx, project, composePath)
		if envErr != nil {
			return nil, envErr
		}
		return &platform.ProjectComposeInspection{
			ComposePath:       composePath,
			ProjectName:       projName,
			Content:           string(b),
			EnvPath:           envPath,
			EnvContent:        envContent,
			PathMissing:       false,
			PathReadOnly:      !access.Writable,
			OrigWritable:      access.Writable,
			SuggestedDirs:     suggested,
			EffectiveServices: unionOrderedStrings(primarySvcs, extraSvcs, liveSvcs),
			ExtraFileServices: extraSvcs,
		}, nil
	}

	// 2. 原文件缺失或无权读取：从运行中的项目容器反推生成等效 compose.yaml
	reconstructed, suggested, reconSvcs, err := a.reconstructProjectCompose(ctx, projName)
	if err != nil {
		return nil, err
	}
	pathMissing := composePath == "" || !access.Exists
	origWritable := composePath != "" && access.Writable
	pathReadOnly := !pathMissing && !origWritable

	envPath, envContent, envErr := a.resolveProjectEnvFileAndContent(ctx, project, composePath)
	if envErr != nil {
		return nil, envErr
	}
	return &platform.ProjectComposeInspection{
		ComposePath:       composePath,
		ProjectName:       projName,
		Content:           reconstructed,
		EnvPath:           envPath,
		EnvContent:        envContent,
		PathMissing:       pathMissing,
		PathReadOnly:      pathReadOnly,
		OrigWritable:      origWritable,
		SuggestedDirs:     suggested,
		EffectiveServices: unionOrderedStrings(reconSvcs, extraSvcs, liveSvcs),
		ExtraFileServices: extraSvcs,
	}, nil
}

type dirOccupant struct {
	label      string
	running    bool
	workDir    string
	configDirs []string
	mounts     []string
}

func (a *Adapter) collectContainerDirOccupants(ctx context.Context, list []containerSummary) []dirOccupant {
	out := make([]dirOccupant, 0, len(list)+1)
	if a.tr != nil && a.tr.Mode() == transport.ModeLocal {
		if selfDir := platform.LocalSelfDataDir(); selfDir != "" {
			out = append(out, dirOccupant{
				label:   "dkstore",
				running: true,
				workDir: selfDir,
				mounts:  []string{selfDir},
			})
		}
	}
	for _, cs := range list {
		if isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		cProj := strings.TrimSpace(cs.Labels["com.docker.compose.project"])
		var cName string
		for _, n := range cs.Names {
			if clean := strings.TrimPrefix(strings.TrimSpace(n), "/"); clean != "" {
				cName = clean
				break
			}
		}
		label := cProj
		if label == "" {
			label = cName
		}
		if label == "" {
			label = shortID(cs.ID)
		}
		stLower := strings.ToLower(strings.TrimSpace(cs.State))
		running := stLower == "running" || stLower == "restarting"

		cWorkRaw := strings.TrimSpace(cs.Labels["com.docker.compose.project.working_dir"])
		cWork := ""
		if cWorkRaw != "" {
			cWork = normalizeComposePosixPath(cWorkRaw)
		}
		var configDirs []string
		for _, cf := range splitFiles(cs.Labels["com.docker.compose.project.config_files"]) {
			full := resolvePath(cWorkRaw, cf)
			if dir := posixDirOf(full); dir != "" && dir != "/" {
				configDirs = append(configDirs, dir)
			}
		}
		var mounts []string
		for _, m := range cs.Mounts {
			if strings.EqualFold(strings.TrimSpace(m.Type), "bind") || m.Type == "" {
				norm := platform.NormalizeHostPath(m.Source)
				if norm != "" && norm != "/etc/localtime" && norm != "/etc/timezone" {
					mounts = append(mounts, norm)
				}
			}
		}
		if len(cs.Mounts) == 0 && a.tr != nil {
			var raw map[string]any
			if a.getJSON(ctx, "/containers/"+url.PathEscape(cs.ID)+"/json", &raw) == nil {
				ps, _ := extractMountsFromRawInspect(raw)
				mounts = append(mounts, ps...)
			}
		}
		out = append(out, dirOccupant{
			label:      label,
			running:    running,
			workDir:    cWork,
			configDirs: configDirs,
			mounts:     mounts,
		})
	}
	return out
}

func matchDirOccupant(targetDir string, occupants []dirOccupant) (owner string, state string) {
	normDir := platform.NormalizeHostPath(targetDir)
	if normDir == "" {
		return "", ""
	}
	var runOwners, stopOwners []string
	seenRun := make(map[string]bool)
	seenStop := make(map[string]bool)
	for _, oc := range occupants {
		hit := false
		if oc.workDir != "" && platform.IsSubPathOrSame(normDir, oc.workDir) {
			hit = true
		}
		if !hit {
			for _, cfgDir := range oc.configDirs {
				if platform.IsSubPathOrSame(normDir, cfgDir) {
					hit = true
					break
				}
			}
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
		if oc.running {
			if !seenRun[oc.label] {
				seenRun[oc.label] = true
				runOwners = append(runOwners, oc.label)
			}
		} else {
			if !seenStop[oc.label] {
				seenStop[oc.label] = true
				stopOwners = append(stopOwners, oc.label)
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

// ListComposeHostDirs 列出宿主机指定路径下的子文件夹列表，并附带各子目录的容器占用与残留配置摘要。
func (a *Adapter) ListComposeHostDirs(ctx context.Context, dirPath string) (*platform.ComposeHostDirList, error) {
	fsTr, ok := a.tr.(transport.HostFSTransport)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	cur := strings.TrimSpace(dirPath)
	res, err := fsTr.ListDirectories(ctx, cur)
	for depth := 0; err != nil && transport.IsNotExistError(err) && depth < 6; depth++ {
		norm := normalizeComposePosixPath(cur)
		parent := posixDirOf(norm)
		if parent == "" || parent == norm || parent == "." {
			break
		}
		cur = parent
		res, err = fsTr.ListDirectories(ctx, cur)
	}
	if err != nil {
		return nil, err
	}
	out := &platform.ComposeHostDirList{
		Path:     res.Path,
		Dirs:     res.Dirs,
		Writable: res.Writable,
		HomeDir:  res.HomeDir,
	}
	if !res.Writable || len(res.Dirs) == 0 || res.Path == "" || res.Path == "/" {
		return out, nil
	}

	var list []containerSummary
	listErr := a.getJSON(ctx, "/containers/json?all=1", &list)
	var occupants []dirOccupant
	if listErr == nil {
		occupants = a.collectContainerDirOccupants(ctx, list)
	}

	entries := make([]platform.ComposeDirEntry, len(res.Dirs))
	var probePaths []string
	probeDirIdx := make(map[string]int)
	for i, d := range res.Dirs {
		subFull := path.Join(res.Path, d)
		owner, st := matchDirOccupant(subFull, occupants)
		protected := platform.IsProtectedHostPath(subFull)
		// 容器占用列表查询失败时禁止将任何目录标记为可删除（失败关闭）
		canDel := listErr == nil && !protected && owner == ""
		entries[i] = platform.ComposeDirEntry{
			Name:       d,
			InUseBy:    owner,
			InUseState: st,
			CanDelete:  canDel,
		}
		if canDel && len(probeDirIdx) < 60 {
			probeDirIdx[subFull] = i
			probePaths = append(probePaths,
				path.Join(subFull, "compose.yaml"),
				path.Join(subFull, "docker-compose.yml"),
				path.Join(subFull, "docker-compose.yaml"),
				path.Join(subFull, "compose.yml"),
				path.Join(subFull, ".env"),
			)
		}
	}

	if len(probePaths) > 0 {
		if dirTr, ok := a.tr.(transport.HostDirInspectTransport); ok {
			if states, cErr := dirTr.CheckDirectories(ctx, probePaths); cErr == nil {
				for _, st := range states {
					if !st.Exists {
						continue
					}
					parent := path.Dir(strings.ReplaceAll(st.Path, "\\", "/"))
					idx, has := probeDirIdx[parent]
					if !has {
						continue
					}
					base := path.Base(st.Path)
					if base == ".env" {
						entries[idx].HasEnv = true
					} else {
						entries[idx].HasCompose = true
					}
				}
			}
		} else {
			for subFull, idx := range probeDirIdx {
				for _, cf := range []string{"compose.yaml", "docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
					if st, pErr := fsTr.ProbeFileAccess(ctx, path.Join(subFull, cf)); pErr == nil && st.Exists {
						entries[idx].HasCompose = true
						break
					}
				}
				if stEnv, eErr := fsTr.ProbeFileAccess(ctx, path.Join(subFull, ".env")); eErr == nil && stEnv.Exists {
					entries[idx].HasEnv = true
				}
			}
		}
	}

	out.Entries = entries
	return out, nil
}

// CreateComposeHostDir 在宿主机指定父目录下安全创建新文件夹并返回完整路径。
func (a *Adapter) CreateComposeHostDir(ctx context.Context, parentDir, name string) (string, error) {
	fsTr, ok := a.tr.(transport.HostFSTransport)
	if !ok {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	trimmedName := strings.TrimSpace(name)
	if !transport.IsSafeDirSegment(trimmedName) {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	base := normalizeComposePosixPath(parentDir)
	if base == "" {
		base = "/"
	}
	full := path.Join(base, trimmedName)
	if err := fsTr.CreateDirectory(ctx, full); err != nil {
		return "", err
	}
	return full, nil
}

// CheckComposeSaveDir 核验用户在文件夹选择器中选定的保存目录是否可写，以及是否存在同名 compose.yaml 和容器占用冲突。
func (a *Adapter) CheckComposeSaveDir(ctx context.Context, appName string, project *platform.ProjectInfo, dirPath, subFolder string) (*platform.ComposeDirCheckResult, error) {
	fsTr, ok := a.tr.(transport.HostFSTransport)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	baseDir := normalizeComposePosixPath(dirPath)
	if baseDir == "" {
		baseDir = "/"
	}
	sub := strings.TrimSpace(subFolder)
	targetDir := baseDir
	if sub != "" {
		if !transport.IsSafeDirSegment(sub) {
			return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
		if path.Base(baseDir) != sub {
			targetDir = path.Join(baseDir, sub)
		}
	}
	targetFile := path.Join(targetDir, "compose.yaml")

	access, err := fsTr.ProbeFileAccess(ctx, targetFile)
	if err != nil || !access.Writable {
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   false,
			ExistKind:  "none",
		}, nil
	}

	curProj := strings.TrimSpace(appName)
	if project != nil && strings.TrimSpace(project.Name) != "" {
		curProj = strings.TrimSpace(project.Name)
	}

	hasCompose := access.Exists
	actualComposeFile := targetFile
	if !hasCompose {
		for _, alt := range []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
			cand := path.Join(targetDir, alt)
			if altSt, aErr := fsTr.ProbeFileAccess(ctx, cand); aErr == nil && altSt.Exists {
				hasCompose = true
				actualComposeFile = cand
				access.Readable = altSt.Readable
				break
			}
		}
	}
	hasEnv := false
	var envMap map[string]string
	dotEnvFile := path.Join(targetDir, ".env")
	if envSt, eErr := fsTr.ProbeFileAccess(ctx, dotEnvFile); eErr == nil && envSt.Exists {
		hasEnv = true
		if eb, rErr := a.tr.ReadFile(ctx, dotEnvFile); rErr == nil {
			envMap = ParseDotEnv(eb)
		}
	}

	// 读取已有 compose.yaml 内容（若存在且可读）用于识别归属与声明的数据卷
	var existingYAML string
	var existingYAMLBytes []byte
	var fileDeclProj string
	fileContainerNames := make(map[string]bool)
	fileServiceNames := make(map[string]bool)
	fileImageRepos := make(map[string]bool)
	if hasCompose && access.Readable {
		if b, rErr := a.tr.ReadFile(ctx, actualComposeFile); rErr == nil {
			existingYAMLBytes = b
			existingYAML = string(b)
			var doc struct {
				Name     string                    `yaml:"name"`
				Services map[string]map[string]any `yaml:"services"`
			}
			if yaml.Unmarshal(b, &doc) == nil {
				fileDeclProj = strings.TrimSpace(ExpandEnv(doc.Name, envMap))
				for sName, sMap := range doc.Services {
					fileServiceNames[strings.TrimSpace(sName)] = true
					if cn, ok := sMap["container_name"].(string); ok && strings.TrimSpace(cn) != "" {
						fileContainerNames[strings.TrimPrefix(strings.TrimSpace(cn), "/")] = true
					}
					if img, ok := sMap["image"].(string); ok && strings.TrimSpace(img) != "" {
						repo, _ := splitPullImageAndTag(ExpandEnv(img, envMap))
						fileImageRepos[normalizeRepoName(repo)] = true
					}
				}
			}
		}
	}

	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
	}

	var runningOwners []string
	var stoppedOwners []string
	seenRunning := make(map[string]bool)
	seenStopped := make(map[string]bool)
	curProjServices := make(map[string]bool)
	curProjRepos := make(map[string]bool)
	sameByWorkDir := false

	if a.tr != nil && a.tr.Mode() == transport.ModeLocal {
		if selfDir := platform.LocalSelfDataDir(); selfDir != "" && platform.PathsOverlap(targetDir, selfDir) {
			seenRunning["dkstore"] = true
			runningOwners = append(runningOwners, "dkstore")
		}
	}

	for _, cs := range list {
		if isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		cProj := strings.TrimSpace(cs.Labels["com.docker.compose.project"])
		cSvc := strings.TrimSpace(cs.Labels["com.docker.compose.service"])
		cWorkRaw := strings.TrimSpace(cs.Labels["com.docker.compose.project.working_dir"])
		cWork := ""
		if cWorkRaw != "" {
			cWork = normalizeComposePosixPath(cWorkRaw)
		}
		var dispName string
		for _, n := range cs.Names {
			clean := strings.TrimPrefix(strings.TrimSpace(n), "/")
			if clean != "" {
				dispName = clean
				break
			}
		}
		if dispName == "" {
			if cProj != "" {
				dispName = cProj
			} else {
				dispName = shortID(cs.ID)
			}
		}

		if cs.Labels["dkstore.self"] != "true" && project != nil && project.MigratingStandalone && cProj == "" && curProj != "" && strings.EqualFold(dispName, curProj) {
			continue
		}

		if cs.Labels["dkstore.self"] != "true" && project != nil && !project.MigratingStandalone && cProj != "" && cProj == curProj {
			if cSvc != "" {
				curProjServices[cSvc] = true
			}
			if cs.Image != "" {
				repo, _ := splitPullImageAndTag(cs.Image)
				curProjRepos[normalizeRepoName(repo)] = true
			}
			if cWork == targetDir {
				sameByWorkDir = true
			}
			continue
		}

		matchedOther := false
		if cWork != "" && platform.IsSubPathOrSame(targetDir, cWork) {
			matchedOther = true
		}
		if !matchedOther {
			for _, cf := range splitFiles(cs.Labels["com.docker.compose.project.config_files"]) {
				full := resolvePath(cWorkRaw, cf)
				if platform.IsSubPathOrSame(targetDir, posixDirOf(full)) {
					matchedOther = true
					break
				}
			}
		}
		if !matchedOther {
			for _, m := range cs.Mounts {
				if strings.EqualFold(strings.TrimSpace(m.Type), "bind") || m.Type == "" {
					if norm := platform.NormalizeHostPath(m.Source); norm != "" && norm != "/etc/localtime" && norm != "/etc/timezone" && platform.PathsOverlap(targetDir, norm) {
						matchedOther = true
						break
					}
				}
			}
		}
		if !matchedOther && hasCompose {
			if fileDeclProj != "" && cProj == fileDeclProj {
				matchedOther = true
			} else if dispName != "" && fileContainerNames[dispName] {
				matchedOther = true
			}
		}
		if !matchedOther {
			continue
		}

		ownerLabel := dispName
		if cProj != "" && cProj != dispName {
			ownerLabel = cProj + " / " + dispName
		}
		stLower := strings.ToLower(strings.TrimSpace(cs.State))
		if stLower == "running" || stLower == "restarting" {
			if !seenRunning[ownerLabel] {
				seenRunning[ownerLabel] = true
				runningOwners = append(runningOwners, ownerLabel)
			}
		} else {
			if !seenStopped[ownerLabel] {
				seenStopped[ownerLabel] = true
				stoppedOwners = append(stoppedOwners, ownerLabel)
			}
		}
	}

	if len(runningOwners) > 0 {
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   true,
			ExistKind:  "other_running",
			Owner:      strings.Join(runningOwners, ", "),
			HasCompose: hasCompose,
			HasEnv:     hasEnv,
		}, nil
	}

	if len(stoppedOwners) > 0 {
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   true,
			ExistKind:  "other_stopped",
			Owner:      strings.Join(stoppedOwners, ", "),
			HasCompose: hasCompose,
			HasEnv:     hasEnv,
		}, nil
	}

	isSameDirForCurProj := sameByWorkDir ||
		(fileDeclProj != "" && curProj != "" && strings.EqualFold(fileDeclProj, curProj)) ||
		(curProj != "" && strings.EqualFold(path.Base(targetDir), curProj))
	orphanCurProj := ""
	if isSameDirForCurProj {
		orphanCurProj = curProj
	}
	orphanVols, orphanErr := a.discoverResidualOrphanVolumes(ctx, targetDir, orphanCurProj, fileDeclProj, existingYAMLBytes, envMap, list)
	if orphanErr != nil {
		return nil, orphanErr
	}

	if !hasCompose && !hasEnv && len(orphanVols) == 0 {
		return &platform.ComposeDirCheckResult{
			TargetFile: targetFile,
			Writable:   true,
			ExistKind:  "none",
		}, nil
	}

	isSame := sameByWorkDir || (fileDeclProj != "" && curProj != "" && strings.EqualFold(fileDeclProj, curProj))
	if !isSame && existingYAML != "" && len(fileImageRepos) > 0 && len(curProjRepos) > 0 {
		allMatch := true
		for r := range fileImageRepos {
			if !curProjRepos[r] {
				allMatch = false
				break
			}
		}
		if allMatch {
			isSame = true
		}
	}
	if !isSame && curProj != "" && strings.EqualFold(path.Base(targetDir), curProj) && (hasCompose || hasEnv || len(orphanVols) > 0) {
		isSame = true
	}
	existKind := "other_untracked"
	if isSame {
		existKind = "same"
	}

	return &platform.ComposeDirCheckResult{
		TargetFile:    targetFile,
		Writable:      true,
		ExistKind:     existKind,
		HasCompose:    hasCompose,
		HasEnv:        hasEnv,
		OrphanVolumes: orphanVols,
	}, nil
}

func (a *Adapter) discoverResidualOrphanVolumes(
	ctx context.Context,
	targetDir string,
	curProj string,
	fileDeclProj string,
	yamlBytes []byte,
	envMap map[string]string,
	containers []containerSummary,
) ([]platform.DeleteFileItem, error) {
	var volResp struct {
		Volumes []struct {
			Name   string            `json:"Name"`
			Labels map[string]string `json:"Labels"`
		} `json:"Volumes"`
	}
	existingSet := make(map[string]bool)
	existingByProj := make(map[string][]string)
	hasEngineVols := a.getJSON(ctx, "/volumes", &volResp) == nil
	if hasEngineVols {
		for _, v := range volResp.Volumes {
			vn := strings.TrimSpace(v.Name)
			if vn == "" || IsAnonymousVolumeName(vn) {
				continue
			}
			existingSet[vn] = true
			if lp := strings.ToLower(strings.TrimSpace(v.Labels["com.docker.compose.project"])); lp != "" {
				existingByProj[lp] = append(existingByProj[lp], vn)
			}
		}
	}

	var items []platform.DeleteFileItem
	seen := make(map[string]bool)
	addVol := func(vn, target string, external bool) {
		vn = strings.TrimSpace(vn)
		if vn == "" || seen[vn] || IsAnonymousVolumeName(vn) {
			return
		}
		if hasEngineVols && !existingSet[vn] {
			return
		}
		seen[vn] = true
		defaultSel := !external
		reason := ""
		if external {
			reason = "external_bind"
		}
		items = append(items, platform.DeleteFileItem{
			ID:            "volume:" + vn,
			Kind:          platform.DeleteFileVolume,
			Path:          vn,
			Target:        target,
			DefaultSelect: defaultSel,
			Protected:     false,
			Reason:        reason,
		})
	}

	if len(yamlBytes) > 0 {
		declVols, _, _ := ParseComposeDeclaredResources(yamlBytes, targetDir, fileDeclProj, envMap)
		for _, dv := range declVols {
			addVol(dv.VolumeName, dv.Target, dv.External)
		}
	}

	for _, candProj := range []string{fileDeclProj, path.Base(targetDir), curProj} {
		norm := NormalizeComposeProjectPrefix(candProj)
		if norm == "" {
			continue
		}
		for _, vn := range existingByProj[norm] {
			addVol(vn, "", false)
		}
	}

	if len(items) > 0 {
		refs, refErr := a.collectOtherContainerMountRefsStrict(ctx, containers, nil)
		if refErr != nil {
			return nil, refErr
		}
		applyMountReferenceProtection(items, refs)
		sortDeleteFileItems(items)
	}
	return items, nil
}

// CleanHostResidualDir 清理未被任何容器占用的闲置残留项目目录及其关联的命名数据卷。
func (a *Adapter) CleanHostResidualDir(ctx context.Context, dirPath string, volumeNames []string) (*platform.DeleteAppResult, error) {
	cleanDir := platform.NormalizeHostPath(dirPath)
	if cleanDir == "" || platform.IsProtectedHostPath(cleanDir) {
		return nil, i18n.NewEngineError(i18n.MsgCleanDirProtected)
	}
	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgDeleteUnsupported)
	}
	cleanTr, ok := a.tr.(transport.CleanupTransport)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgDeleteUnsupported)
	}

	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
	}
	occupants := a.collectContainerDirOccupants(ctx, list)
	if owner, _ := matchDirOccupant(cleanDir, occupants); owner != "" {
		return nil, i18n.NewEngineError(i18n.MsgCleanDirInUse, owner)
	}

	res := &platform.DeleteAppResult{}
	if len(volumeNames) > 0 {
		refs, refErr := a.collectOtherContainerMountRefsStrict(ctx, list, nil)
		if refErr != nil {
			return nil, refErr
		}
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
		applyMountReferenceProtection(volItems, refs)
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
			resp, err := execTr.RequestDocker(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(it.Path)+"?force=1", nil, nil)
			if err != nil {
				reason := i18n.DetailOf(err)
				res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
					ID:     it.ID,
					Kind:   platform.DeleteFileVolume,
					Path:   it.Path,
					Reason: reason,
				})
				res.Warnings = append(res.Warnings, fmt.Sprintf("volume %s: %s", it.Path, reason))
				continue
			}
			status := resp.StatusCode
			body := readBodyString(resp.Body)
			_ = resp.Body.Close()
			if status >= 300 && status != http.StatusNotFound {
				reason := fmt.Sprintf("HTTP %d %s", status, strings.TrimSpace(body))
				res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
					ID:     it.ID,
					Kind:   platform.DeleteFileVolume,
					Path:   it.Path,
					Reason: reason,
				})
				res.Warnings = append(res.Warnings, fmt.Sprintf("volume %s: %s", it.Path, reason))
				continue
			}
			res.RemovedFiles++
		}
	}

	if err := cleanTr.RemoveHostPaths(ctx, []string{cleanDir}); err != nil {
		reason := i18n.DetailOf(err)
		res.FailedFiles = append(res.FailedFiles, platform.DeleteFailedItem{
			ID:     "project_dir:" + cleanDir,
			Kind:   platform.DeleteFileProjectDir,
			Path:   cleanDir,
			Reason: reason,
		})
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %s", cleanDir, reason))
		return res, nil
	}
	res.RemovedFiles++
	return res, nil
}

type reconstructedNetEndpoint struct {
	IPv4Address string `yaml:"ipv4_address,omitempty"`
	IPv6Address string `yaml:"ipv6_address,omitempty"`
}

type reconstructedServiceSpec struct {
	ContainerName string   `yaml:"container_name,omitempty"`
	Image         string   `yaml:"image"`
	NetworkMode   string   `yaml:"network_mode,omitempty"`
	Networks      any      `yaml:"networks,omitempty"`
	Restart       string   `yaml:"restart,omitempty"`
	ShmSize       int64    `yaml:"shm_size,omitempty"`
	User          string   `yaml:"user,omitempty"`
	Hostname      string   `yaml:"hostname,omitempty"`
	Privileged    bool     `yaml:"privileged,omitempty"`
	CapAdd        []string `yaml:"cap_add,omitempty"`
	ExtraHosts    []string `yaml:"extra_hosts,omitempty"`
	WorkingDir    string   `yaml:"working_dir,omitempty"`
	Entrypoint    []string `yaml:"entrypoint,omitempty"`
	Command       []string `yaml:"command,omitempty"`
	Ports         []string `yaml:"ports,omitempty"`
	Environment   []string `yaml:"environment,omitempty"`
	Volumes       []string `yaml:"volumes,omitempty"`
	Tmpfs         []string `yaml:"tmpfs,omitempty"`
	Devices       []string `yaml:"devices,omitempty"`
}

func (a *Adapter) collectSuggestedComposeDirs(ctx context.Context, projName string) []platform.SuggestedComposeDir {
	_, dirs, _, _ := a.reconstructProjectCompose(ctx, projName)
	return dirs
}

func isSystemSkipSuggestedParent(dir string) bool {
	clean := normalizeComposePosixPath(dir)
	switch clean {
	case "", "/", "/etc", "/var", "/var/lib", "/var/run", "/run", "/usr", "/tmp", "/proc", "/sys", "/dev":
		return true
	}
	return strings.HasPrefix(clean, "/var/lib/docker")
}

// reconstructProjectCompose 从宿主机上当前归属 projName 的容器实例反推生成标准 compose.yaml 与快捷挂载父目录建议。
func (a *Adapter) reconstructProjectCompose(ctx context.Context, projName string) (string, []platform.SuggestedComposeDir, []string, error) {
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
	}

	type svcContainer struct {
		svcName string
		cs      containerSummary
	}
	picked := make(map[string]containerSummary)
	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		if strings.TrimSpace(cs.Labels["com.docker.compose.project"]) != projName {
			continue
		}
		svc := strings.TrimSpace(cs.Labels["com.docker.compose.service"])
		if svc == "" {
			continue
		}
		prev, exists := picked[svc]
		if !exists || (prev.State != "running" && cs.State == "running") {
			picked[svc] = cs
		}
	}
	if len(picked) == 0 {
		return "", nil, nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	svcNames := make([]string, 0, len(picked))
	for s := range picked {
		svcNames = append(svcNames, s)
	}
	sort.Strings(svcNames)

	servicesNode := &yaml.Node{Kind: yaml.MappingNode}
	externalVols := make(map[string]bool)
	externalNets := make(map[string]bool)
	var suggested []platform.SuggestedComposeDir
	seenSuggested := make(map[string]bool)

	addSuggested := func(kind, rawDir string) {
		clean := normalizeComposePosixPath(rawDir)
		if isSystemSkipSuggestedParent(clean) || seenSuggested[clean] {
			return
		}
		seenSuggested[clean] = true
		suggested = append(suggested, platform.SuggestedComposeDir{Kind: kind, Path: clean})
	}

	var reconSvcs []string
	var lastInspectErr error
	for _, svcName := range svcNames {
		cs := picked[svcName]
		rawInspect := make(map[string]any)
		if err := a.getJSON(ctx, "/containers/"+url.PathEscape(cs.ID)+"/json", &rawInspect); err != nil {
			if ctx.Err() != nil {
				return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(err))
			}
			lastInspectErr = err
			// NOTE: 多服务项目中单个一次性/异常容器 inspect 失败跳过继续反推其余服务。
			continue
		}
		cfgMap, _ := rawInspect["Config"].(map[string]any)
		hostCfg, _ := rawInspect["HostConfig"].(map[string]any)
		imageRef, _ := cfgMap["Image"].(string)
		if strings.TrimSpace(imageRef) == "" {
			imageRef = cs.Image
		}

		// 读取镜像默认 Config，仅输出用户自定义的差异项
		imgEnvSet := make(map[string]bool)
		var imgCfg map[string]any
		if imgID, _ := rawInspect["Image"].(string); imgID != "" {
			var img struct {
				Config map[string]any `json:"Config"`
			}
			if a.getJSON(ctx, "/images/"+url.PathEscape(imgID)+"/json", &img) == nil && img.Config != nil {
				imgCfg = img.Config
				for _, e := range toStringSlice(img.Config["Env"]) {
					imgEnvSet[e] = true
				}
			}
		}

		var spec reconstructedServiceSpec
		spec.Image = imageRef

		rawName, _ := rawInspect["Name"].(string)
		cName := stripComposeRebuildHexPrefix(strings.TrimPrefix(strings.TrimSpace(rawName), "/"))
		defaultNameV2 := projName + "-" + svcName + "-1"
		defaultNameV1 := projName + "_" + svcName + "_1"
		if cName != "" && cName != defaultNameV2 && cName != defaultNameV1 {
			spec.ContainerName = cName
		}

		nm := extractDockerNetworkMode(hostCfg, rawInspect["NetworkSettings"])
		if strings.HasPrefix(nm, "container:") {
			targetRef := strings.TrimSpace(strings.TrimPrefix(nm, "container:"))
			normProj := NormalizeComposeProjectPrefix(projName)
			for _, item := range list {
				if targetRef != "" && (item.ID == targetRef || (len(targetRef) >= 12 && strings.HasPrefix(item.ID, targetRef))) {
					if matchesComposeProjectName(item.Labels["com.docker.compose.project"], projName, normProj) {
						if tSvc := strings.TrimSpace(item.Labels["com.docker.compose.service"]); tSvc != "" {
							nm = "service:" + tSvc
							break
						}
					}
					for _, rawN := range item.Names {
						if cn := stripComposeRebuildHexPrefix(strings.TrimPrefix(strings.TrimSpace(rawN), "/")); cn != "" {
							nm = "container:" + cn
							break
						}
					}
					break
				}
			}
		}
		defaultProjNet := projName + "_default"
		// NOTE: 仅在标准 network_mode 显式命中时输出 network_mode，不额外覆盖多自定义网络且 NetworkMode 为空的罕见容器反推分支。
		if nm == "host" || nm == "none" || nm == "bridge" || strings.HasPrefix(nm, "container:") || strings.HasPrefix(nm, "service:") {
			spec.NetworkMode = nm
		} else {
			var attachedNets []string
			netIPAM := make(map[string]reconstructedNetEndpoint)
			hasStaticIP := false
			if nsMap, ok := rawInspect["NetworkSettings"].(map[string]any); ok {
				if netsMap, ok := nsMap["Networks"].(map[string]any); ok && len(netsMap) > 0 {
					for netName, rawEP := range netsMap {
						netName = strings.TrimSpace(netName)
						if netName == "" || netName == "bridge" || netName == "host" || netName == "none" {
							continue
						}
						attachedNets = append(attachedNets, netName)
						if epMap, ok := rawEP.(map[string]any); ok {
							if ipam, ok := epMap["IPAMConfig"].(map[string]any); ok && ipam != nil {
								v4 := strings.TrimSpace(anyToString(ipam["IPv4Address"]))
								v6 := strings.TrimSpace(anyToString(ipam["IPv6Address"]))
								if v4 != "" || v6 != "" {
									netIPAM[netName] = reconstructedNetEndpoint{IPv4Address: v4, IPv6Address: v6}
									hasStaticIP = true
								}
							}
						}
					}
					sort.Strings(attachedNets)
				}
			}
			if len(attachedNets) == 0 && nm != "" && nm != "default" && nm != defaultProjNet {
				attachedNets = []string{nm}
			}
			// 若仅连接了项目默认网络且无静态 IP，使用 Compose 默认网络无需显式声明
			if len(attachedNets) == 1 && attachedNets[0] == defaultProjNet && !hasStaticIP {
				attachedNets = nil
			}
			for _, netName := range attachedNets {
				if netName != defaultProjNet {
					externalNets[netName] = true
				}
			}
			if len(attachedNets) > 0 {
				if hasStaticIP {
					netObj := make(map[string]any, len(attachedNets))
					for _, netName := range attachedNets {
						svcNetKey := netName
						if netName == defaultProjNet {
							svcNetKey = "default"
						}
						if ep, ok := netIPAM[netName]; ok {
							netObj[svcNetKey] = ep
						} else {
							netObj[svcNetKey] = map[string]any{}
						}
					}
					spec.Networks = netObj
				} else {
					svcNets := make([]string, 0, len(attachedNets))
					for _, netName := range attachedNets {
						if netName == defaultProjNet {
							svcNets = append(svcNets, "default")
						} else {
							svcNets = append(svcNets, netName)
						}
					}
					spec.Networks = svcNets
				}
			}
		}

		spec.Restart = extractDockerRestartPolicy(hostCfg)
		if spec.Restart == "on-failure" && hostCfg != nil {
			if rp, ok := hostCfg["RestartPolicy"].(map[string]any); ok {
				if maxRetry, ok := anyToInt64(rp["MaximumRetryCount"]); ok && maxRetry > 0 {
					spec.Restart = fmt.Sprintf("on-failure:%d", maxRetry)
				}
			}
		}

		customUser := strings.TrimSpace(anyToString(cfgMap["User"]))
		if imgCfg != nil && customUser == strings.TrimSpace(anyToString(imgCfg["User"])) {
			customUser = ""
		}
		spec.User = customUser

		sharedNetNamespace := strings.HasPrefix(spec.NetworkMode, "container:") || strings.HasPrefix(spec.NetworkMode, "service:")
		customHostname := ""
		if spec.NetworkMode != "host" && !sharedNetNamespace {
			customHostname = strings.TrimSpace(anyToString(cfgMap["Hostname"]))
			domainName := strings.TrimSpace(anyToString(cfgMap["Domainname"]))
			if customHostname != "" {
				if strings.HasPrefix(strings.TrimPrefix(cs.ID, "sha256:"), customHostname) ||
					(domainName == "" && isAutoDockerHexHostname(customHostname)) {
					customHostname = ""
				}
			}
		}
		spec.Hostname = customHostname

		if hostCfg != nil {
			spec.Privileged, _ = hostCfg["Privileged"].(bool)
			spec.CapAdd = filterNonDefaultCapAdd(toStringSlice(hostCfg["CapAdd"]))
			if !sharedNetNamespace {
				spec.ExtraHosts = toStringSlice(hostCfg["ExtraHosts"])
			}
			if shm, ok := anyToInt64(hostCfg["ShmSize"]); ok && shm > 0 && shm != 67108864 {
				spec.ShmSize = shm
			}
			if tmpfsMap, ok := hostCfg["Tmpfs"].(map[string]any); ok && len(tmpfsMap) > 0 {
				tKeys := make([]string, 0, len(tmpfsMap))
				for tk := range tmpfsMap {
					tKeys = append(tKeys, tk)
				}
				sort.Strings(tKeys)
				for _, tk := range tKeys {
					opts := strings.TrimSpace(anyToString(tmpfsMap[tk]))
					if opts != "" {
						spec.Tmpfs = append(spec.Tmpfs, tk+":"+opts)
					} else {
						spec.Tmpfs = append(spec.Tmpfs, tk)
					}
				}
			}
		}

		if imgCfg != nil {
			curWD := strings.TrimSpace(anyToString(cfgMap["WorkingDir"]))
			if curWD != "" && curWD != strings.TrimSpace(anyToString(imgCfg["WorkingDir"])) {
				spec.WorkingDir = curWD
			}
			if !sameJSONValue(cfgMap["Entrypoint"], imgCfg["Entrypoint"]) {
				spec.Entrypoint = escapeComposeDollarsSlice(toStringSlice(cfgMap["Entrypoint"]))
				spec.Command = escapeComposeDollarsSlice(toStringSlice(cfgMap["Cmd"]))
			} else if !sameJSONValue(cfgMap["Cmd"], imgCfg["Cmd"]) {
				spec.Command = escapeComposeDollarsSlice(toStringSlice(cfgMap["Cmd"]))
			}
		}

		if spec.NetworkMode != "host" && spec.NetworkMode != "none" && !sharedNetNamespace {
			seenPort := make(map[string]bool)
			for _, p := range extractDockerPorts(hostCfg) {
				if p.ContainerPort == "" {
					continue
				}
				entry := p.ContainerPort
				if p.HostIP != "" && p.HostIP != "0.0.0.0" && p.HostIP != "::" {
					hostIP := p.HostIP
					if strings.Contains(hostIP, ":") && !strings.HasPrefix(hostIP, "[") {
						hostIP = "[" + hostIP + "]"
					}
					entry = hostIP + ":" + p.HostPort + ":" + p.ContainerPort
				} else if p.HostPort != "" {
					entry = p.HostPort + ":" + p.ContainerPort
				}
				proto := strings.ToLower(strings.TrimSpace(p.Protocol))
				if proto != "" && proto != "tcp" {
					entry += "/" + proto
				}
				if seenPort[entry] {
					continue
				}
				seenPort[entry] = true
				spec.Ports = append(spec.Ports, entry)
			}
		}

		for _, rawEnv := range toStringSlice(cfgMap["Env"]) {
			if imgEnvSet[rawEnv] {
				continue
			}
			k, v, ok := strings.Cut(rawEnv, "=")
			if !ok || strings.TrimSpace(k) == "" {
				continue
			}
			// 反推运行时环境变量中的字面 $ 必须转义为 $$，避免 bcrypt/argon2 哈希或含 $ 密码在 Compose 插值时被破坏
			spec.Environment = append(spec.Environment, k+"="+strings.ReplaceAll(v, "$", "$$"))
		}

		seenVolTarget := make(map[string]bool)
		formatMountModeSuffix := func(m map[string]any) string {
			mode := strings.TrimSpace(anyToString(m["Mode"]))
			if mode == "" {
				if rw, ok := m["RW"].(bool); ok && !rw {
					mode = "ro"
				} else {
					mode = "rw"
				}
			}
			if prop := strings.TrimSpace(anyToString(m["Propagation"])); prop != "" && prop != "rprivate" {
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
			if mode == "" || strings.EqualFold(mode, "rw") {
				return ""
			}
			return ":" + mode
		}
		if mountList, ok := rawInspect["Mounts"].([]any); ok {
			for _, mRaw := range mountList {
				m, ok := mRaw.(map[string]any)
				if !ok {
					continue
				}
				mType := strings.TrimSpace(anyToString(m["Type"]))
				dst := strings.TrimSpace(anyToString(m["Destination"]))
				if dst == "" || seenVolTarget[dst] {
					continue
				}
				modeSuffix := formatMountModeSuffix(m)
				switch mType {
				case "bind":
					src := strings.TrimSpace(anyToString(m["Source"]))
					if src == "" {
						continue
					}
					seenVolTarget[dst] = true
					spec.Volumes = append(spec.Volumes, src+":"+dst+modeSuffix)
					if src != "/etc/localtime" && src != "/etc/timezone" && !strings.HasSuffix(src, "docker.sock") {
						addSuggested("data_parent", posixDirOf(src))
					}
				case "volume":
					volName := strings.TrimSpace(anyToString(m["Name"]))
					if volName == "" || isAnonymousVolumeID(volName) {
						continue
					}
					seenVolTarget[dst] = true
					spec.Volumes = append(spec.Volumes, volName+":"+dst+modeSuffix)
					externalVols[volName] = true
				}
			}
		}
		for _, v := range extractDockerVolumes(rawInspect["Mounts"], hostCfg) {
			if v.ContainerPath == "" || seenVolTarget[v.ContainerPath] || v.HostPath == "" {
				continue
			}
			seenVolTarget[v.ContainerPath] = true
			line := v.HostPath + ":" + v.ContainerPath
			if mode := strings.TrimSpace(v.Mode); mode != "" && !strings.EqualFold(mode, "rw") {
				line += ":" + mode
			}
			spec.Volumes = append(spec.Volumes, line)
			if strings.HasPrefix(v.HostPath, "/") && v.HostPath != "/etc/localtime" && v.HostPath != "/etc/timezone" {
				addSuggested("data_parent", posixDirOf(v.HostPath))
			} else if !strings.HasPrefix(v.HostPath, "/") && !isAnonymousVolumeID(v.HostPath) {
				externalVols[v.HostPath] = true
			}
		}

		for _, d := range extractDockerDevices(hostCfg) {
			if d.HostPath == "" && d.ContainerPath == "" {
				continue
			}
			hp, cp := d.HostPath, d.ContainerPath
			if cp == "" {
				cp = hp
			}
			if hp == "" {
				hp = cp
			}
			entry := hp + ":" + cp
			if d.Permissions != "" && d.Permissions != "rwm" {
				entry += ":" + d.Permissions
			}
			spec.Devices = append(spec.Devices, entry)
		}

		var svcValNode yaml.Node
		if mErr := svcValNode.Encode(&spec); mErr == nil {
			servicesNode.Content = append(servicesNode.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: svcName},
				&svcValNode,
			)
			reconSvcs = append(reconSvcs, svcName)
		}
	}
	if len(servicesNode.Content) == 0 {
		if lastInspectErr != nil {
			return "", nil, nil, i18n.NewEngineError(i18n.MsgDockerListFailed, i18n.DetailOf(lastInspectErr))
		}
		return "", nil, nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	rootMap := &yaml.Node{Kind: yaml.MappingNode}
	rootMap.Content = append(rootMap.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "services"},
		servicesNode,
	)

	if len(externalVols) > 0 {
		volKeys := make([]string, 0, len(externalVols))
		for k := range externalVols {
			volKeys = append(volKeys, k)
		}
		sort.Strings(volKeys)
		volsNode := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range volKeys {
			extMap := &yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "external"},
					{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
				},
			}
			volsNode.Content = append(volsNode.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, extMap)
		}
		rootMap.Content = append(rootMap.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "volumes"}, volsNode)
	}

	if len(externalNets) > 0 {
		netKeys := make([]string, 0, len(externalNets))
		for k := range externalNets {
			netKeys = append(netKeys, k)
		}
		sort.Strings(netKeys)
		netsNode := &yaml.Node{Kind: yaml.MappingNode}
		for _, k := range netKeys {
			extMap := &yaml.Node{
				Kind: yaml.MappingNode,
				Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Value: "external"},
					{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"},
				},
			}
			netsNode.Content = append(netsNode.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, extMap)
		}
		rootMap.Content = append(rootMap.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "networks"}, netsNode)
	}

	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(rootMap); err != nil {
		return "", nil, nil, err
	}
	_ = enc.Close()

	// 追加 /opt 与用户主目录作为常用快捷目录（仅当宿主机上真实存在时加入）
	if fsTr, ok := a.tr.(transport.HostFSTransport); ok {
		if ls, err := fsTr.ListDirectories(ctx, "/"); err == nil && ls != nil {
			for _, d := range ls.Dirs {
				if d == "opt" {
					addSuggested("opt", "/opt")
				}
			}
			if ls.HomeDir != "" && !seenSuggested[normalizeComposePosixPath(ls.HomeDir)] {
				seenSuggested[normalizeComposePosixPath(ls.HomeDir)] = true
				suggested = append(suggested, platform.SuggestedComposeDir{
					Kind: "home",
					Path: normalizeComposePosixPath(ls.HomeDir),
				})
			}
		}
	}

	return strings.TrimRight(buf.String(), "\n") + "\n", suggested, reconSvcs, nil
}

func anyToString(v any) string {
	s, _ := v.(string)
	return s
}

func anyToInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		iv, err := n.Int64()
		return iv, err == nil
	case string:
		iv, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return iv, err == nil
	default:
		return 0, false
	}
}

func isAnonymousVolumeID(name string) bool {
	if len(name) != 64 {
		return false
	}
	for _, r := range name {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func escapeComposeDollarsSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ReplaceAll(s, "$", "$$")
	}
	return out
}

func stripComposeRebuildHexPrefix(name string) string {
	if len(name) > 13 && name[12] == '_' {
		allHex := true
		for i := 0; i < 12; i++ {
			c := name[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				allHex = false
				break
			}
		}
		if allHex {
			return name[13:]
		}
	}
	return name
}

// RelocateComposeRelativePaths 在将原 compose.yaml 另存到新目录时，把相对于原工作目录的挂载路径与 env_file 转为绝对路径，防止换目录后读不到原数据。
func RelocateComposeRelativePaths(rawYAML, oldWorkDir, newWorkDir string) string {
	oldDir := normalizeComposePosixPath(oldWorkDir)
	newDir := normalizeComposePosixPath(newWorkDir)
	if oldWorkDir == "" || newWorkDir == "" || oldDir == "" || oldDir == newDir {
		return rawYAML
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(rawYAML), &doc); err != nil || len(doc.Content) == 0 {
		return rawYAML
	}
	top := doc.Content[0]
	if top.Kind != yaml.MappingNode {
		return rawYAML
	}
	changed := false
	joinOldDir := func(rel string) string {
		if len(oldDir) >= 3 && isASCIIAlphaByte(oldDir[0]) && oldDir[1] == ':' && oldDir[2] == '/' {
			return oldDir[:2] + path.Clean(path.Join(oldDir[2:], rel))
		}
		return path.Clean(path.Join(oldDir, rel))
	}
	resolveRelExplicit := func(rel string) (string, bool) {
		trimmed := strings.TrimSpace(rel)
		if trimmed == "." || trimmed == ".." || strings.HasPrefix(trimmed, "./") || strings.HasPrefix(trimmed, "../") {
			return joinOldDir(trimmed), true
		}
		// Docker 命名卷不允许包含路径分隔符；不含前导 ./ 但包含 / 的写法（如 config/nginx.conf）同样是相对宿主机路径
		if strings.Contains(trimmed, "/") &&
			!strings.HasPrefix(trimmed, "/") &&
			!strings.HasPrefix(trimmed, "~") &&
			!strings.HasPrefix(trimmed, "$") &&
			!(len(trimmed) >= 2 && isASCIIAlphaByte(trimmed[0]) && trimmed[1] == ':') {
			return joinOldDir(trimmed), true
		}
		return rel, false
	}
	// 适用于 env_file 与显式 type: bind 的 source：凡非绝对路径/非 ~/ 非变量开头均按相对路径转换
	resolveRelAny := func(rel string) (string, bool) {
		trimmed := strings.TrimSpace(rel)
		if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~") || strings.HasPrefix(trimmed, "$") {
			return rel, false
		}
		if len(trimmed) >= 2 && isASCIIAlphaByte(trimmed[0]) && trimmed[1] == ':' {
			return rel, false
		}
		return joinOldDir(trimmed), true
	}

	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != "services" || top.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		svcsNode := top.Content[i+1]
		for j := 0; j+1 < len(svcsNode.Content); j += 2 {
			sMap := svcsNode.Content[j+1]
			if sMap.Kind != yaml.MappingNode {
				continue
			}
			for k := 0; k+1 < len(sMap.Content); k += 2 {
				field := sMap.Content[k].Value
				val := sMap.Content[k+1]
				if field == "volumes" && val.Kind == yaml.SequenceNode {
					for _, item := range val.Content {
						switch item.Kind {
						case yaml.ScalarNode:
							src, rest, hasColon := strings.Cut(item.Value, ":")
							if hasColon {
								if abs, ok := resolveRelExplicit(src); ok {
									item.Value = abs + ":" + rest
									changed = true
								}
							}
						case yaml.MappingNode:
							isBind := false
							for m := 0; m+1 < len(item.Content); m += 2 {
								if item.Content[m].Value == "type" && strings.EqualFold(strings.TrimSpace(item.Content[m+1].Value), "bind") {
									isBind = true
									break
								}
							}
							for m := 0; m+1 < len(item.Content); m += 2 {
								if item.Content[m].Value == "source" && item.Content[m+1].Kind == yaml.ScalarNode {
									fn := resolveRelExplicit
									if isBind {
										fn = resolveRelAny
									}
									if abs, ok := fn(item.Content[m+1].Value); ok {
										item.Content[m+1].Value = abs
										changed = true
									}
								}
							}
						}
					}
				} else if field == "env_file" {
					if val.Kind == yaml.ScalarNode {
						if abs, ok := resolveRelAny(val.Value); ok {
							val.Value = abs
							changed = true
						}
					} else if val.Kind == yaml.SequenceNode {
						for _, item := range val.Content {
							switch item.Kind {
							case yaml.ScalarNode:
								if abs, ok := resolveRelAny(item.Value); ok {
									item.Value = abs
									changed = true
								}
							case yaml.MappingNode:
								for m := 0; m+1 < len(item.Content); m += 2 {
									if item.Content[m].Value == "path" && item.Content[m+1].Kind == yaml.ScalarNode {
										if abs, ok := resolveRelAny(item.Content[m+1].Value); ok {
											item.Content[m+1].Value = abs
											changed = true
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if !changed {
		return rawYAML
	}
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return rawYAML
	}
	_ = enc.Close()
	return strings.TrimRight(buf.String(), "\n") + "\n"
}
