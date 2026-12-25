package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
	"github.com/kukushouhou/DKStore/internal/transport"
	"github.com/kukushouhou/DKStore/internal/version"
)

// CreateComposeSubmitRequest 是前端提交的新建 Compose 项目请求体。
type CreateComposeSubmitRequest struct {
	HostID           string   `json:"hostId"`
	ProjectName      string   `json:"projectName"`
	ComposePath      string   `json:"composePath"`
	Content          string   `json:"content"`
	EnvPath          string   `json:"envPath,omitempty"`
	EnvContent       *string  `json:"envContent,omitempty"`
	CleanResiduals   bool     `json:"cleanResiduals,omitempty"`
	CleanVolumeNames []string `json:"cleanVolumeNames,omitempty"`
	StartAfter       *bool    `json:"startAfter,omitempty"`
}

// CreateStandaloneSubmitRequest 是前端提交的新建独立单容器请求体。
type CreateStandaloneSubmitRequest struct {
	HostID        string                   `json:"hostId"`
	ContainerName string                   `json:"containerName"`
	ImageRef      string                   `json:"imageRef"`
	StartAfter    *bool                    `json:"startAfter,omitempty"`
	NetworkMode   string                   `json:"networkMode,omitempty"`
	RestartPolicy string                   `json:"restartPolicy,omitempty"`
	User          string                   `json:"user,omitempty"`
	Privileged    bool                     `json:"privileged,omitempty"`
	CapAdd        []string                 `json:"capAdd,omitempty"`
	Hostname      string                   `json:"hostname,omitempty"`
	ExtraHosts    []string                 `json:"extraHosts,omitempty"`
	Cmd           []string                 `json:"cmd,omitempty"`
	Env           []platform.EnvVar        `json:"env"`
	Ports         []platform.PortBinding   `json:"ports"`
	Volumes       []platform.VolumeBinding `json:"volumes"`
	Devices       []platform.DeviceBinding `json:"devices"`
}

type storedCreatePayload struct {
	Mode                string                         `json:"mode"` // compose | standalone | compose_update | standalone_config | rollback
	Compose             *CreateComposeSubmitRequest    `json:"compose,omitempty"`
	Standalone          *CreateStandaloneSubmitRequest `json:"standalone,omitempty"`
	ComposeUpdate       *ComposeUpdateRequest          `json:"composeUpdate,omitempty"`
	StandaloneConfig    *StandaloneConfigUpdateRequest `json:"standaloneConfig,omitempty"`
	RollbackSourceJobID string                         `json:"rollbackSourceJobId,omitempty"`
}

// SyncHostInventory 按需将指定设备的实时容器同步进 app / service 库存表。
func (s *Service) SyncHostInventory(ctx context.Context, hostID string) {
	if s.inv != nil {
		_, _, _ = s.inv.SyncHost(ctx, strings.TrimSpace(hostID))
	}
}

// InspectHostCreateEnv 查询目标机器的自定义网络、命名数据卷、可用账号与目录快捷入口。
func (s *Service) InspectHostCreateEnv(ctx context.Context, hostID string) (*platform.HostCreateEnvInfo, error) {
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	insAd, ok := ad.(platform.HostCreateInspectAdapter)
	if !ok {
		return &platform.HostCreateEnvInfo{
			CustomNetworks: []string{},
			Volumes:        []string{},
			Users:          []platform.HostUserItem{},
		}, nil
	}
	return insAd.InspectCreateEnv(ctx)
}

// CheckHostPorts 检查目标机器上的候选端口是否已被占用（修改已有容器配置时自动豁免该容器/项目自身正在使用的端口）。
func (s *Service) CheckHostPorts(ctx context.Context, hostID string, ports []platform.PortBinding, excludeAppKey string, excludeNames []string) (*platform.PortCheckResult, error) {
	exempt := make([]string, 0, len(excludeNames)+4)
	seen := make(map[string]bool)
	addExempt := func(name string) {
		clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
		if clean != "" && !seen[strings.ToLower(clean)] {
			seen[strings.ToLower(clean)] = true
			exempt = append(exempt, clean)
		}
	}
	for _, n := range excludeNames {
		addExempt(n)
	}
	if ak := strings.TrimSpace(excludeAppKey); ak != "" {
		foundInDB := false
		if s.st != nil && s.st.DB != nil {
			var appName, projJSON string
			if s.st.DB.QueryRowContext(ctx, `SELECT COALESCE(name,''), COALESCE(project_json,'') FROM app WHERE key=?`, ak).Scan(&appName, &projJSON) == nil {
				foundInDB = true
				addExempt(appName)
				addExempt(docker.NormalizeComposeProjectPrefix(appName))
				if projJSON != "" {
					var proj platform.ProjectInfo
					if json.Unmarshal([]byte(projJSON), &proj) == nil {
						addExempt(proj.Name)
						addExempt(docker.NormalizeComposeProjectPrefix(proj.Name))
						addExempt(proj.DSMProjectID)
					}
				}
			}
			rows, rErr := s.st.DB.QueryContext(ctx, `SELECT COALESCE(name,'') FROM service WHERE app_key=? AND gone_at IS NULL`, ak)
			if rErr == nil {
				for rows.Next() {
					var sn string
					if rows.Scan(&sn) == nil {
						addExempt(sn)
					}
				}
				rows.Close()
			}
		}
		if !foundInDB {
			// 未入库的新容器/项目（如刚创建尚未同步库存）：从 <hostId>/<kind>/<name> 提取名称及归一化前缀豁免
			if parts := strings.SplitN(ak, "/", 3); len(parts) == 3 && parts[2] != "" {
				addExempt(parts[2])
				addExempt(docker.NormalizeComposeProjectPrefix(parts[2]))
			}
		}
	}

	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	insAd, ok := ad.(platform.HostCreateInspectAdapter)
	if !ok {
		return &platform.PortCheckResult{Occupied: map[string]bool{}}, nil
	}
	return insAd.CheckHostPorts(ctx, ports, exempt)
}

// CheckHostDirs 批量检查目标机器上的挂载目录或文件路径是否已存在。
func (s *Service) CheckHostDirs(ctx context.Context, hostID string, paths []string) ([]platform.DirCheckItem, error) {
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	insAd, ok := ad.(platform.HostCreateInspectAdapter)
	if !ok {
		return []platform.DirCheckItem{}, nil
	}
	return insAd.CheckHostDirs(ctx, paths)
}

// EnsureHostDirs 在目标机器上创建一个或多个缺失文件夹。
func (s *Service) EnsureHostDirs(ctx context.Context, hostID string, paths []string) error {
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return err
	}
	defer ad.Close()
	insAd, ok := ad.(platform.HostCreateInspectAdapter)
	if !ok {
		return i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if err := insAd.EnsureHostDir(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// ListHostDirs 直接按设备 ID 浏览目标机器目录树（无需先存在 appKey，供新建容器与挂载目录选择器共用）。
func (s *Service) ListHostDirs(ctx context.Context, hostID, dirPath string) (*platform.ComposeHostDirList, error) {
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	locAd, ok := ad.(platform.ComposeLocationAdapter)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	return locAd.ListComposeHostDirs(ctx, dirPath)
}

// CreateHostSubDir 直接按设备 ID 在目标机器指定父目录下创建新子文件夹。
func (s *Service) CreateHostSubDir(ctx context.Context, hostID, parentPath, name string) (string, error) {
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return "", err
	}
	defer ad.Close()
	locAd, ok := ad.(platform.ComposeLocationAdapter)
	if !ok {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	return locAd.CreateComposeHostDir(ctx, parentPath, name)
}

// CheckHostComposeSaveDir 直接按设备 ID 核验目标机器上的 Compose 存放文件夹权限与同名配置占用情况。
func (s *Service) CheckHostComposeSaveDir(ctx context.Context, hostID, projectName, dirPath, subFolder string) (*platform.ComposeDirCheckResult, error) {
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	locAd, ok := ad.(platform.ComposeLocationAdapter)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	return locAd.CheckComposeSaveDir(ctx, strings.TrimSpace(projectName), nil, dirPath, subFolder)
}

// CleanHostComposeDir 清理目标机器上未被任何容器占用的闲置残留项目子目录及其关联命名数据卷（兼容按 hostId 或 appKey 调用）。
func (s *Service) CleanHostComposeDir(ctx context.Context, hostID, appKey, dirPath string, volumeNames []string, lang i18n.Lang) (*platform.DeleteAppResult, error) {
	resolvedHostID := strings.TrimSpace(hostID)
	if resolvedHostID == "" && strings.TrimSpace(appKey) != "" {
		hid, _, _, _, err := s.resolveAppTarget(ctx, appKey, lang)
		if err != nil {
			return nil, err
		}
		resolvedHostID = hid
	}
	if resolvedHostID == "" {
		return nil, errors.New("missing hostId")
	}
	ad, _, err := s.hosts.OpenAdapter(ctx, resolvedHostID)
	if err != nil {
		return nil, err
	}
	defer ad.Close()
	cleanAd, ok := ad.(platform.HostDirCleanupAdapter)
	if !ok {
		return nil, i18n.NewEngineError(i18n.MsgDeleteUnsupported)
	}
	res, err := cleanAd.CleanHostResidualDir(ctx, strings.TrimSpace(dirPath), volumeNames)
	if err != nil {
		var ue *platform.UpdateError
		if errors.As(err, &ue) {
			return nil, errors.New(i18n.FormatUpdateError(lang, ue.Code, i18n.LocalizeDetail(lang, ue.Message)))
		}
		return nil, err
	}
	localizeDeleteAppResult(res, lang)
	return res, nil
}

// UploadHostFile 将用户从浏览器选择的本地配置文件或环境文件直接上传写入目标机器指定路径。
func (s *Service) UploadHostFile(ctx context.Context, hostID, targetPath string, data []byte, mode uint32) (string, error) {
	if len(data) > transport.MaxUploadFileBytes {
		return "", fmt.Errorf("file size exceeds %d MiB limit", transport.MaxUploadFileBytes>>20)
	}
	cleanPath, err := transport.ValidateFullWriteFilePath(targetPath)
	if err != nil {
		return "", err
	}
	if mode == 0 {
		base := strings.ToLower(path.Base(cleanPath))
		if base == ".env" || strings.HasPrefix(base, ".env.") {
			mode = 0o600
		} else {
			mode = 0o644
		}
	}
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return "", err
	}
	defer ad.Close()
	fuAd, ok := ad.(platform.HostFileUploadAdapter)
	if !ok {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	if err := fuAd.WriteHostFile(ctx, cleanPath, data, mode); err != nil {
		return "", err
	}
	return cleanPath, nil
}

// ReadHostFile 读取目标机器上指定配置文件（如 .env）的文本内容。
func (s *Service) ReadHostFile(ctx context.Context, hostID, filePath string) (string, error) {
	cleanPath, err := transport.ValidateFullWriteFilePath(filePath)
	if err != nil {
		return "", err
	}
	ad, _, err := s.hosts.OpenAdapter(ctx, strings.TrimSpace(hostID))
	if err != nil {
		return "", err
	}
	defer ad.Close()
	fuAd, ok := ad.(platform.HostFileUploadAdapter)
	if !ok {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	b, err := fuAd.ReadHostFile(ctx, cleanPath)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// StartCreateCompose 校验并启动异步新建 Compose 项目任务（实时通过 SSE 广播安装进度）。
func (s *Service) StartCreateCompose(ctx context.Context, req CreateComposeSubmitRequest, lang i18n.Lang) (*Job, error) {
	hostID := strings.TrimSpace(req.HostID)
	projName := strings.TrimSpace(req.ProjectName)
	composePath := strings.TrimSpace(req.ComposePath)
	content := req.Content

	if hostID == "" {
		return nil, errors.New("missing hostId")
	}
	if !docker.IsValidCreateEntityName(projName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	if composePath == "" {
		return nil, i18n.NewEngineError(i18n.MsgCreateMissingPath)
	}
	normComposePath := strings.ReplaceAll(composePath, "\\", "/")
	if !strings.HasSuffix(strings.ToLower(normComposePath), ".yaml") && !strings.HasSuffix(strings.ToLower(normComposePath), ".yml") {
		normComposePath = path.Join(normComposePath, "compose.yaml")
	}
	if _, vErr := transport.ValidateFullWriteFilePath(normComposePath); vErr != nil {
		return nil, vErr
	}
	if envP := strings.TrimSpace(req.EnvPath); envP != "" {
		if _, vErr := transport.ValidateFullWriteFilePath(envP); vErr != nil {
			return nil, vErr
		}
	}
	var envMap map[string]string
	if req.EnvContent != nil {
		envMap = docker.ParseDotEnv([]byte(*req.EnvContent))
	} else if strings.Contains(content, "$") {
		if ad, _, aErr := s.hosts.OpenAdapter(ctx, hostID); aErr == nil && ad != nil {
			envMap = readCreateComposeHostEnvMap(ctx, ad, normComposePath, req.EnvPath, req.CleanResiduals)
			_ = ad.Close()
		}
	}
	svcImgs, missingReq, err := docker.ValidateComposeInterpolated(content, envMap)
	if err != nil {
		return nil, err
	}
	if len(missingReq) > 0 {
		return nil, i18n.NewEngineError(i18n.MsgComposeMissingRequired, docker.FormatMissingRequiredVars(missingReq))
	}
	svcNames, err := docker.ParseComposeServiceNames(content)
	if err != nil {
		return nil, err
	}
	h, err := s.hosts.Get(ctx, hostID)
	if err != nil {
		return nil, err
	}

	firstSvc := projName
	if len(svcNames) > 0 && svcNames[0] != "" {
		firstSvc = svcNames[0]
	}
	firstImg := svcImgs[firstSvc]
	if firstImg == "" {
		for _, img := range svcImgs {
			firstImg = img
			break
		}
	}
	_, targetVer := splitRefAndTag(firstImg)
	targetResolved := ""
	if version.ParseTag(targetVer).Scheme != version.SchemeUnknown {
		targetResolved = targetVer
	}

	keyKind := "compose"
	sourceStr := string(platform.SourceCompose)
	keyProjName := docker.NormalizeComposeProjectPrefix(projName)
	if keyProjName == "" {
		keyProjName = projName
	}
	if h.Kind == "synology" {
		keyKind = "dsm_project"
		sourceStr = string(platform.SourceDSMProject)
		keyProjName = projName
	}
	appKey := fmt.Sprintf("%s/%s/%s", hostID, keyKind, keyProjName)
	svcKey := fmt.Sprintf("%s/%s", appKey, firstSvc)

	s.mu.Lock()
	if active, ok := s.findActiveJobLocked(svcKey, appKey); ok {
		s.mu.Unlock()
		if active.ID == "" {
			return nil, activeOpBusyErr(lang)
		}
		loc := active.LocalizeFor(lang)
		return &loc, nil
	}
	s.activeJobs[svcKey] = Job{HostID: hostID, AppKey: appKey, ServiceKey: svcKey, Kind: "create", Status: "queued", Phase: "precheck"}
	s.mu.Unlock()

	cleanupPlaceholder := func() {
		s.mu.Lock()
		if cur, ok := s.activeJobs[svcKey]; ok && cur.ID == "" {
			delete(s.activeJobs, svcKey)
		}
		s.mu.Unlock()
	}

	startAfter := true
	if req.StartAfter != nil {
		startAfter = *req.StartAfter
	}
	req.StartAfter = &startAfter

	now := time.Now().Unix()
	job := Job{
		ID:                 newJobID(),
		Kind:               "create",
		HostID:             hostID,
		HostName:           h.Name,
		AppKey:             appKey,
		AppName:            projName,
		ServiceKey:         svcKey,
		ServiceName:        firstSvc,
		Source:             sourceStr,
		Status:             "running",
		Phase:              "precheck",
		Progress:           platform.PullProgress{Phase: "precheck", StatusText: "Preparing Compose project directory", Percent: 0},
		TargetImageRef:     firstImg,
		TargetVersion:      targetVer,
		TargetResolvedTag:  targetResolved,
		RollbackEligible:   false,
		RollbackReason:     "no_exact_version_tag",
		RollbackReasonText: i18n.FormatRollbackReason(lang, "no_exact_version_tag"),
		redactSecrets:      collectComposeAndDotEnvSecrets(content, req.EnvContent, envMap),
		startAfter:         &startAfter,
		StartedAt:          now,
	}
	initHeader := formatJobHeader(job)
	job.Logs = initHeader
	job.LogChunk = initHeader
	job.LogOffset = len(initHeader)

	storedReq := req
	storedReq.CleanResiduals = false
	storedReq.CleanVolumeNames = nil
	payloadBytes, _ := json.Marshal(storedCreatePayload{
		Mode:    "compose",
		Compose: &storedReq,
	})
	if err := s.insertCreateJob(ctx, job, string(payloadBytes)); err != nil {
		cleanupPlaceholder()
		return nil, err
	}
	s.broadcast(job)
	go s.executeCreateComposeJob(job, req)
	loc := job.LocalizeFor(lang)
	return &loc, nil
}

// StartCreateStandalone 校验并启动异步新建独立单容器任务（实时通过 SSE 广播安装进度）。
func (s *Service) StartCreateStandalone(ctx context.Context, req CreateStandaloneSubmitRequest, lang i18n.Lang) (*Job, error) {
	hostID := strings.TrimSpace(req.HostID)
	cName := strings.TrimPrefix(strings.TrimSpace(req.ContainerName), "/")
	imgRef := strings.TrimSpace(req.ImageRef)

	if hostID == "" {
		return nil, errors.New("missing hostId")
	}
	if !docker.IsValidCreateEntityName(cName) {
		return nil, i18n.NewEngineError(i18n.MsgCreateInvalidName)
	}
	if imgRef == "" {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing image")
	}
	if _, err := version.ParseImageRef(imgRef); err != nil {
		return nil, err
	}
	h, err := s.hosts.Get(ctx, hostID)
	if err != nil {
		return nil, err
	}

	_, targetVer := splitRefAndTag(imgRef)
	targetResolved := ""
	if version.ParseTag(targetVer).Scheme != version.SchemeUnknown {
		targetResolved = targetVer
	}

	appKey := fmt.Sprintf("%s/container/%s", hostID, cName)
	svcKey := appKey + "/main"

	s.mu.Lock()
	if active, ok := s.findActiveJobLocked(svcKey, appKey); ok {
		s.mu.Unlock()
		if active.ID == "" {
			return nil, activeOpBusyErr(lang)
		}
		loc := active.LocalizeFor(lang)
		return &loc, nil
	}
	s.activeJobs[svcKey] = Job{HostID: hostID, AppKey: appKey, ServiceKey: svcKey, Kind: "create", Status: "queued", Phase: "precheck"}
	s.mu.Unlock()

	cleanupPlaceholder := func() {
		s.mu.Lock()
		if cur, ok := s.activeJobs[svcKey]; ok && cur.ID == "" {
			delete(s.activeJobs, svcKey)
		}
		s.mu.Unlock()
	}

	startAfter := true
	if req.StartAfter != nil {
		startAfter = *req.StartAfter
	}
	req.ContainerName = cName
	req.ImageRef = imgRef
	req.StartAfter = &startAfter

	now := time.Now().Unix()
	job := Job{
		ID:                 newJobID(),
		Kind:               "create",
		HostID:             hostID,
		HostName:           h.Name,
		AppKey:             appKey,
		AppName:            cName,
		ServiceKey:         svcKey,
		ServiceName:        cName,
		Source:             string(platform.SourceStandalone),
		Status:             "running",
		Phase:              "precheck",
		Progress:           platform.PullProgress{Phase: "precheck", StatusText: "Checking target machine environment", Percent: 0},
		TargetImageRef:     imgRef,
		TargetVersion:      targetVer,
		TargetResolvedTag:  targetResolved,
		RollbackEligible:   false,
		RollbackReason:     "no_exact_version_tag",
		RollbackReasonText: i18n.FormatRollbackReason(lang, "no_exact_version_tag"),
		redactSecrets:      collectEnvVarSecrets(req.Env),
		startAfter:         &startAfter,
		StartedAt:          now,
	}
	initHeader := formatJobHeader(job)
	job.Logs = initHeader
	job.LogChunk = initHeader
	job.LogOffset = len(initHeader)

	payloadBytes, _ := json.Marshal(storedCreatePayload{
		Mode:       "standalone",
		Standalone: &req,
	})
	if err := s.insertCreateJob(ctx, job, string(payloadBytes)); err != nil {
		cleanupPlaceholder()
		return nil, err
	}
	s.broadcast(job)
	go s.executeCreateStandaloneJob(job, req)
	loc := job.LocalizeFor(lang)
	return &loc, nil
}

func (s *Service) saveJobPayload(ctx context.Context, jobID, payloadJSON string) {
	if payloadJSON != "" && jobID != "" && s.st != nil && s.st.DB != nil {
		stored := s.encryptCreatePayload(payloadJSON)
		_, _ = s.st.DB.ExecContext(ctx, `UPDATE update_job SET create_payload_json=? WHERE id=?`, stored, jobID)
	}
}

func (s *Service) insertCreateJob(ctx context.Context, j Job, createPayloadJSON string) error {
	if err := s.insertJob(ctx, j); err != nil {
		return err
	}
	s.saveJobPayload(ctx, j.ID, createPayloadJSON)
	return nil
}

func (s *Service) retryCreateJob(ctx context.Context, orig Job, createPayloadJSON string, lang i18n.Lang) (*Job, error) {
	if strings.TrimSpace(createPayloadJSON) == "" {
		return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
	}
	plainPayload, err := s.decryptCreatePayload(createPayloadJSON)
	if err != nil {
		return nil, err
	}
	var stored storedCreatePayload
	if err := json.Unmarshal([]byte(plainPayload), &stored); err != nil {
		return nil, err
	}
	switch stored.Mode {
	case "compose":
		if stored.Compose == nil {
			return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
		}
		return s.StartCreateCompose(ctx, *stored.Compose, lang)
	case "standalone":
		if stored.Standalone == nil {
			return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
		}
		return s.StartCreateStandalone(ctx, *stored.Standalone, lang)
	case "compose_update":
		if stored.ComposeUpdate == nil {
			return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
		}
		return s.StartComposeUpdate(ctx, *stored.ComposeUpdate, lang)
	case "standalone_config":
		if stored.StandaloneConfig == nil {
			return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
		}
		return s.StartStandaloneConfigUpdate(ctx, *stored.StandaloneConfig, lang)
	case "rollback":
		if strings.TrimSpace(stored.RollbackSourceJobID) == "" {
			return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
		}
		return s.ExecuteRollback(ctx, stored.RollbackSourceJobID, lang)
	default:
		return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, orig.ID)
	}
}

func extractComposeBindPaths(yamlContent, composePath, projName string, envMap map[string]string) []string {
	workDir := path.Dir(strings.ReplaceAll(strings.TrimSpace(composePath), "\\", "/"))
	mounts := docker.ParseComposeServiceMounts([]byte(yamlContent), workDir, projName, envMap)
	var out []string
	seen := make(map[string]bool)
	for _, ms := range mounts {
		for _, hp := range ms.HostPaths {
			hp = strings.TrimSpace(hp)
			if strings.HasPrefix(hp, "/") && !seen[hp] {
				seen[hp] = true
				out = append(out, hp)
			}
		}
	}
	return out
}

func readCreateComposeHostEnvMap(
	ctx context.Context,
	ad platform.Adapter,
	normComposePath string,
	reqEnvPath string,
	cleanResiduals bool,
) map[string]string {
	upAd, ok := ad.(platform.HostFileUploadAdapter)
	if !ok {
		return nil
	}
	workDir := path.Dir(normComposePath)
	candidate := strings.ReplaceAll(strings.TrimSpace(reqEnvPath), "\\", "/")
	if candidate == "" && !cleanResiduals {
		if workDir != "" && workDir != "." && workDir != "/" {
			candidate = path.Join(workDir, ".env")
		}
	}
	if candidate == "" {
		return nil
	}
	if cleanResiduals && workDir != "" && workDir != "." && workDir != "/" && platform.IsSubPathOrSame(workDir, candidate) {
		return nil
	}
	b, err := upAd.ReadHostFile(ctx, candidate)
	if err != nil || len(b) == 0 {
		return nil
	}
	return docker.ParseDotEnv(b)
}

func (s *Service) executeCreateComposeJob(j Job, req CreateComposeSubmitRequest) {
	tracker := newJobProgressTracker(s, &j)
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				s.log.Error("新建 Compose 项目任务发生 panic", "job", j.ID, "recover", r)
			}
			tracker.fail(j, "recreate_failed", i18n.EngineDetail(i18n.MsgUpdatePanic, fmt.Sprint(r)))
		}
	}()

	unlockApp := s.lockApp(j.AppKey)
	defer unlockApp()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	ad, h, err := s.hosts.OpenAdapter(ctx, j.HostID)
	if err != nil {
		tracker.fail(j, "connect_failed", i18n.DetailOf(err))
		return
	}
	defer ad.Close()

	crAd, ok := ad.(platform.ContainerCreateAdapter)
	if !ok {
		tracker.fail(j, "capability_unsupported", i18n.EngineDetail(i18n.MsgUpdateAdapterNoUpdate))
		return
	}

	normCompose := strings.ReplaceAll(strings.TrimSpace(req.ComposePath), "\\", "/")
	if !strings.HasSuffix(strings.ToLower(normCompose), ".yaml") && !strings.HasSuffix(strings.ToLower(normCompose), ".yml") {
		normCompose = path.Join(normCompose, "compose.yaml")
	}

	var envMap map[string]string
	if req.EnvContent != nil {
		envMap = docker.ParseDotEnv([]byte(*req.EnvContent))
	} else {
		envMap = readCreateComposeHostEnvMap(ctx, ad, normCompose, req.EnvPath, req.CleanResiduals)
	}

	// 服务端兜底校验：确认所有宿主机目录挂载均已在目标机器存在（若勾选清理旧残留，则跳过位于待清理项目目录内部的子目录预检，由清理后重建目录兜底）
	if insAd, ok := ad.(platform.HostCreateInspectAdapter); ok {
		workDir := path.Dir(normCompose)
		bindPaths := extractComposeBindPaths(req.Content, normCompose, req.ProjectName, envMap)
		if len(bindPaths) > 0 {
			// NOTE: 目录辅助预检接口本身失败时降级放行给后续 Docker/Compose 真实创建流程，仅在明确返回 Exists==false 时拦截。
			if items, dErr := insAd.CheckHostDirs(ctx, bindPaths); dErr == nil {
				for _, it := range items {
					if !it.Exists && !(req.CleanResiduals && platform.IsSubPathOrSame(workDir, it.Path)) {
						tracker.fail(j, "precheck_failed", i18n.EngineDetail(i18n.MsgCreateMissingBindDir, it.Path))
						return
					}
				}
			}
		}
	}

	mirrorPairs := s.resolveHostMirrorPairs(ctx, j.HostID, ad)
	mirrorAuths := s.resolveMirrorAuths(ctx, mirrorPairs)
	j.configuredMirrors = matchingMirrorURLsForRef(mirrorPairs, j.TargetImageRef)

	var layerSizes map[string]int64
	var regAuths map[string]string
	var composeImageRefs []string
	if svcImgs, _, vErr := docker.ValidateComposeInterpolated(req.Content, envMap); vErr == nil && len(svcImgs) > 0 {
		composeImageRefs = make([]string, 0, len(svcImgs))
		for _, r := range svcImgs {
			if strings.TrimSpace(r) != "" {
				composeImageRefs = append(composeImageRefs, strings.TrimSpace(r))
			}
		}
		layerSizes = s.prefetchLayerSizes(ctx, "", h, composeImageRefs...)
		if s.reg != nil {
			regAuths = s.reg.DockerAuthHeadersForImages(ctx, composeImageRefs)
		}
	}

	startAfter := true
	if req.StartAfter != nil {
		startAfter = *req.StartAfter
	}

	res, err := crAd.CreateComposeProject(ctx, platform.CreateProjectRequest{
		ProjectName:      req.ProjectName,
		ComposePath:      req.ComposePath,
		Content:          req.Content,
		EnvPath:          strings.TrimSpace(req.EnvPath),
		EnvContent:       req.EnvContent,
		CleanResiduals:   req.CleanResiduals,
		CleanVolumeNames: req.CleanVolumeNames,
		StartAfter:       startAfter,
		LayerSizes:       layerSizes,
		MirrorPairs:      mirrorPairs,
		RegistryAuths:    regAuths,
		MirrorAuths:      mirrorAuths,
	}, func(p platform.PullProgress) {
		tracker.handleProgress(ctx, &j, p)
	})
	if err != nil {
		code := "recreate_failed"
		msg := i18n.DetailOf(err)
		var ue *platform.UpdateError
		if errors.As(err, &ue) {
			code = ue.Code
			msg = ue.Message
		}
		code, msg = normalizeUpdateError(code, msg, h)
		if matchedRef := matchFailedComposeImageRef(msg, composeImageRefs); matchedRef != "" {
			j.TargetImageRef = matchedRef
			j.configuredMirrors = matchingMirrorURLsForRef(mirrorPairs, matchedRef)
		}
		tracker.fail(j, code, msg)
		return
	}

	s.finalizeCreateSucceeded(&j, tracker, res)
}

func (s *Service) executeCreateStandaloneJob(j Job, req CreateStandaloneSubmitRequest) {
	tracker := newJobProgressTracker(s, &j)
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				s.log.Error("新建独立容器任务发生 panic", "job", j.ID, "recover", r)
			}
			tracker.fail(j, "recreate_failed", i18n.EngineDetail(i18n.MsgUpdatePanic, fmt.Sprint(r)))
		}
	}()

	unlockApp := s.lockApp(j.AppKey)
	defer unlockApp()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	ad, h, err := s.hosts.OpenAdapter(ctx, j.HostID)
	if err != nil {
		tracker.fail(j, "connect_failed", i18n.DetailOf(err))
		return
	}
	defer ad.Close()

	crAd, ok := ad.(platform.ContainerCreateAdapter)
	if !ok {
		tracker.fail(j, "capability_unsupported", i18n.EngineDetail(i18n.MsgUpdateAdapterNoUpdate))
		return
	}

	// 服务端兜底校验：对绝对路径目录挂载（非命名数据卷）确认已在目标机器存在
	if insAd, ok := ad.(platform.HostCreateInspectAdapter); ok {
		var bindPaths []string
		for _, v := range req.Volumes {
			hp := strings.TrimSpace(v.HostPath)
			if strings.HasPrefix(hp, "/") {
				bindPaths = append(bindPaths, hp)
			}
		}
		if len(bindPaths) > 0 {
			// NOTE: 目录辅助预检接口本身失败时降级放行给后续 Docker 真实创建流程，仅在明确返回 Exists==false 时拦截。
			if items, dErr := insAd.CheckHostDirs(ctx, bindPaths); dErr == nil {
				for _, it := range items {
					if !it.Exists {
						tracker.fail(j, "precheck_failed", i18n.EngineDetail(i18n.MsgCreateMissingBindDir, it.Path))
						return
					}
				}
			}
		}
	}

	var regAuth string
	if s.reg != nil {
		regAuth = s.reg.DockerAuthHeaderForImageRef(ctx, req.ImageRef)
	}
	mirrorPairs := s.resolveHostMirrorPairs(ctx, j.HostID, ad)
	mirrorAuths := s.resolveMirrorAuths(ctx, mirrorPairs)
	j.configuredMirrors = matchingMirrorURLsForRef(mirrorPairs, req.ImageRef)
	layerSizes := s.prefetchLayerSizes(ctx, "", h, req.ImageRef)

	startAfter := true
	if req.StartAfter != nil {
		startAfter = *req.StartAfter
	}

	res, err := crAd.CreateStandaloneContainer(ctx, platform.CreateStandaloneRequest{
		ContainerName:   req.ContainerName,
		ImageRef:        req.ImageRef,
		RegistryAuthB64: regAuth,
		MirrorAuths:     mirrorAuths,
		StartAfter:      startAfter,
		LayerSizes:      layerSizes,
		MirrorPairs:     mirrorPairs,
		NetworkMode:     req.NetworkMode,
		RestartPolicy:   req.RestartPolicy,
		User:            req.User,
		Privileged:      req.Privileged,
		CapAdd:          req.CapAdd,
		Hostname:        req.Hostname,
		ExtraHosts:      req.ExtraHosts,
		Cmd:             req.Cmd,
		Env:             req.Env,
		Ports:           req.Ports,
		Volumes:         req.Volumes,
		Devices:         req.Devices,
	}, func(p platform.PullProgress) {
		tracker.handleProgress(ctx, &j, p)
	})
	if err != nil {
		code := "recreate_failed"
		msg := i18n.DetailOf(err)
		var ue *platform.UpdateError
		if errors.As(err, &ue) {
			code = ue.Code
			msg = ue.Message
		}
		code, msg = normalizeUpdateError(code, msg, h)
		tracker.fail(j, code, msg)
		return
	}

	s.finalizeCreateSucceeded(&j, tracker, res)
}

func (s *Service) finalizeCreateSucceeded(j *Job, tracker *jobProgressTracker, res *platform.UpdateResult) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	if s.inv != nil {
		_, _, _ = s.inv.SyncHost(ctx, j.HostID)
	}
	cancel()

	finished := time.Now().Unix()
	var extraLogs []string
	if res != nil {
		extraLogs = res.Logs
		j.NewImageID = res.NewImageID
		j.NewRepoDigest = res.NewRepoDigest
	}
	tracker.succeed(j, extraLogs)
	j.FinishedAt = finished

	fCtx, fCancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer fCancel()
	progBytes, _ := json.Marshal(j.Progress)
	var composePath, composeSHA string
	if res != nil {
		composePath = res.ComposePath
		composeSHA = res.ComposeSHA256
	}
	_, _ = s.st.DB.ExecContext(fCtx, `
		UPDATE update_job
		SET status='succeeded', phase='done', progress_json=?,
		    new_image_id=?, new_repo_digest=?,
		    old_compose_path=?, old_compose_sha256=?,
		    logs_text=?, finished_at=?
		WHERE id=?`,
		string(progBytes), j.NewImageID, j.NewRepoDigest,
		composePath, composeSHA, j.Logs, finished, j.ID,
	)

	if s.hosts != nil {
		s.hosts.RefreshRuntimeAsync(j.HostID)
	}
	s.broadcast(*j)

	if s.onHostUpdated != nil {
		s.onHostUpdated(j.HostID)
	}
}
