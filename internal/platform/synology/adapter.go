// Package synology 实现群晖 DSM / Container Manager（及旧版 Docker 套件）的平台适配器（实施文档 §3.1 / §4.2）。
package synology

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"reflect"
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

// DSMConfig 是群晖 DSM WebAPI 连接配置（支持纯 DSM WebAPI 免 SSH 模式，或作为 SSH 模式的补充）。
type DSMConfig struct {
	URL           string
	Username      string
	Secret        string
	OTPCode       string
	DeviceToken   string
	Session       string
	SkipTLSVerify bool
}

// dsmProject 对应 SYNO.Docker.Project method=list 返回的单个项目项。
type dsmProject struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Path            string   `json:"path"`
	Status          string   `json:"status"`
	IsPackage       bool     `json:"is_package"`
	ContainerIDs    []string `json:"containerIds"`
	AltContainerIDs []string `json:"container_ids"`
}

type synoWebAPIExecutor interface {
	ExecSynoWebAPIProjectList(ctx context.Context) ([]byte, error)
}

// Adapter 实现群晖 DSM 平台适配器（兼容免 SSH 的纯 DSM WebAPI 模式与 SSH/Local 模式）。
type Adapter struct {
	hostID    string
	tr        transport.Transport
	dock      *docker.Adapter
	dsm          DSMConfig
	dsmCli       *dsmClient
	sharedDSM    bool
	initDID      string
	onDIDRefresh func(newDID string)

	projMu        sync.Mutex
	cachedProjs   []dsmProject
	cachedProjsAt time.Time

	statsMu       sync.Mutex
	prevDSMStats  map[string]dsmCPUStats
	prevDSMStatAt time.Time

	portsMu       sync.Mutex
	portsByCID    map[string][]platform.PortBinding
	realNameByCID map[string]string
}

// New 创建群晖 DSM 平台适配器。当 tr == nil 时工作在纯 DSM WebAPI 免 SSH 模式。
func New(hostID string, tr transport.Transport, dsm DSMConfig) *Adapter {
	return NewWithSharedSession(hostID, tr, dsm, nil)
}

// NewWithSharedSession 创建复用共享 DSMSession 的群晖平台适配器（Close 时不会注销共享 DSM 会话）。
func NewWithSharedSession(hostID string, tr transport.Transport, dsm DSMConfig, sess *DSMSession) *Adapter {
	var dock *docker.Adapter
	if tr != nil {
		dock = docker.New(hostID, tr)
	}
	var dsmCli *dsmClient
	shared := false
	if sess != nil && sess.cli != nil {
		dsmCli = sess.cli
		shared = true
	} else if strings.TrimSpace(dsm.URL) != "" {
		dsmCli = newDSMClient(dsm)
	}
	return &Adapter{
		hostID:    hostID,
		tr:        tr,
		dock:      dock,
		dsm:       dsm,
		dsmCli:    dsmCli,
		sharedDSM: shared,
		initDID:   dsm.DeviceToken,
	}
}

func (a *Adapter) Kind() string { return "synology" }

// SetOnDeviceTokenRefresh 注册设备令牌（did）在运行期发生续期轮换时的持久化回调。
func (a *Adapter) SetOnDeviceTokenRefresh(fn func(newDID string)) {
	a.onDIDRefresh = fn
}

// DeviceToken 返回 DSM WebAPI 2FA 登录成功后颁发的免二次验证设备令牌（did）。
func (a *Adapter) DeviceToken() string {
	if a.dsmCli == nil {
		return ""
	}
	return a.dsmCli.DeviceToken()
}

// Login 确保 DSM WebAPI 已建立有效登录会话（共享会话模式下优先复用已有 SID，避免每次短请求重复调用 SYNO.API.Auth）。
func (a *Adapter) Login(ctx context.Context) error {
	if a.dsmCli == nil {
		return i18n.NewHostError("dsm.not_configured", nil)
	}
	var err error
	if a.sharedDSM {
		_, err = a.dsmCli.currentSID(ctx)
	} else {
		_, err = a.dsmCli.login(ctx)
	}
	if err == nil && a.onDIDRefresh != nil {
		if newDID := a.DeviceToken(); newDID != "" && newDID != a.initDID {
			a.initDID = newDID
			a.onDIDRefresh(newDID)
		}
	}
	return err
}

// Close 关闭底层传输；仅在非共享独立会话（如连接测试）时注销 DSM 会话并释放连接池。
func (a *Adapter) Close() error {
	if a.dsmCli != nil {
		if a.onDIDRefresh != nil {
			if newDID := a.DeviceToken(); newDID != "" && newDID != a.initDID {
				a.initDID = newDID
				a.onDIDRefresh(newDID)
			}
		}
		if !a.sharedDSM {
			a.dsmCli.closeClient()
		}
	}
	if a.dock != nil {
		return a.dock.Close()
	}
	return nil
}

// CollectHostMetrics 采集群晖宿主机真实 CPU、内存与存储空间容量（兼容 SSH/Local 与免 SSH 的 DSM WebAPI 模式）。
func (a *Adapter) CollectHostMetrics(ctx context.Context) (*platform.HostRuntimeStat, error) {
	if a.dock != nil {
		st, err := a.dock.CollectHostMetrics(ctx)
		if err != nil {
			return nil, err
		}
		st.HostID = a.hostID
		return st, nil
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	st, err := a.dsmCli.GetHostMetrics(ctx)
	if err != nil {
		return nil, err
	}
	st.HostID = a.hostID
	return st, nil
}

// ReconcileBackupContainers 在群晖 SSH/本机模式下转发清扫因异常中断遗留的 -dkstore-bak- 容器。
func (a *Adapter) ReconcileBackupContainers(ctx context.Context) error {
	if a.dock != nil {
		return a.dock.ReconcileBackupContainers(ctx)
	}
	return nil
}

// HasLocalImage 检查群晖本地 Docker 是否仍保留指定镜像（支持完整镜像 ID、带/不带 docker.io/library 前缀的 repo:tag）。
func (a *Adapter) HasLocalImage(ctx context.Context, imageIDOrRef string) bool {
	if a.dock != nil {
		return a.dock.HasLocalImage(ctx, imageIDOrRef)
	}
	if a.dsmCli == nil {
		return false
	}
	imgs, err := a.dsmCli.ListImages(ctx)
	if err != nil {
		return false
	}
	target := strings.TrimSpace(imageIDOrRef)
	if target == "" {
		return false
	}
	for _, img := range imgs {
		if img.ID != "" && sameImageID(img.ID, target) {
			return true
		}
	}
	targetRepo, targetTag := splitDSMRepoTag(target)
	return targetRepo != "" && findImageID(imgs, targetRepo, targetTag) != ""
}

// verifyLocalRollbackImage 在 LocalImageOnly 模式下校验本地 repo:tag 存在且与期望 LocalImageID 一致，
// 防止 DSM WebAPI 按标签重建时偷偷联网拉取被覆盖的远端标签或误用错误镜像。
func (a *Adapter) verifyLocalRollbackImage(ctx context.Context, repo, tag, localImageID string) (string, error) {
	imgs, err := a.dsmCli.ListImages(ctx)
	if err != nil {
		return "", &platform.UpdateError{Code: "pull_failed", Message: biErr(err)}
	}
	matchedID := findImageID(imgs, repo, tag)
	if matchedID == "" {
		return "", &platform.UpdateError{
			Code: "pull_failed",
			Message: bi(
				fmt.Sprintf("本地未找到目标回退镜像标签 %s:%s", repo, tag),
				fmt.Sprintf("Local rollback image tag %s:%s not found", repo, tag),
			),
		}
	}
	if localImageID != "" && !sameImageID(matchedID, localImageID) {
		return "", &platform.UpdateError{
			Code: "pull_failed",
			Message: bi(
				fmt.Sprintf("本地标签 %s:%s 已指向其他镜像（当前 %s，期望 %s），已中止回退", repo, tag, shortID(matchedID), shortID(localImageID)),
				fmt.Sprintf("Local tag %s:%s points to a different image (current %s, expected %s); rollback aborted", repo, tag, shortID(matchedID), shortID(localImageID)),
			),
		}
	}
	return matchedID, nil
}

// bi 生成中英双语文案（UpdateError 不携带语言，由前端/上层原样展示）。
func bi(zh, en string) string { return i18n.Bilingual(zh, en) }

func biErr(err error) string {
	return bi(i18n.LocalizeErr(i18n.ZhCN, err), i18n.LocalizeErr(i18n.EnUS, err))
}

// 校验阶段轮询参数（测试中可调小）。
var (
	verifyTimeout  = 90 * time.Second
	verifyInterval = 3 * time.Second
)

// UpdateService 在群晖主机上执行单服务更新（保持 DSM Project 原生路径、YAML 与 Container Manager 状态同步，立项文档 §9.2 / A13 / A14）。
func (a *Adapter) UpdateService(
	ctx context.Context,
	req platform.UpdateRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	if a.dock != nil {
		return a.dock.UpdateService(ctx, req, onProgress)
	}
	if a.dsmCli == nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}
	if req.Source == platform.SourceVendorManaged {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的容器受只读保护，请前往套件中心升级", "This container is managed by Synology Package Center, please upgrade it there"),
		}
	}

	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Prechecking DSM Container Manager state",
		Percent:    0,
		LogChunk:   "Prechecking DSM Container Manager state...\r\n",
	})

	repo, tag := splitDSMRepoTag(req.TargetImageRef)
	authUser, authPass := decodeRegistryAuth(req.RegistryAuthB64)
	isProject := req.Project != nil && req.Project.DSMProjectID != ""

	if isProject {
		oldRepo, oldTag := splitDSMRepoTag(req.OldImageRef)
		sameRepoTag := req.OldImageRef != "" && normalizeRepo(oldRepo) == normalizeRepo(repo) && oldTag == tag
		imageReady := req.LocalImageOnly
		if req.LocalImageOnly {
			if _, lErr := a.verifyLocalRollbackImage(ctx, repo, tag, req.LocalImageID); lErr != nil {
				return nil, lErr
			}
		}
		if !req.LocalImageOnly {
			if !sameRepoTag {
				if imgs, lErr := a.dsmCli.ListImages(ctx); lErr == nil && findImageID(imgs, repo, tag) != "" {
					imageReady = true
				}
			}
			if !imageReady {
				// 预先尝试通过 SYNO.Docker.Image.pull_start 拉取目标镜像：
				// 1) 同标签 digest_update 时确保拉取到最新层；
				// 2) 版本更新时提前将新镜像拉取到位，使后续可在 build_stream 重建前经由 SYNO.Docker.Container.stop 优雅停掉旧容器，
				//    让群晖 Container Manager 登记为主动停止，避免触发「容器意外停止」误报；
				// 3) 若群晖后台不支持该仓库拉取（返回 1202/1051/1052 等 DSMError）或非同标签预拉取失败，不中断任务，
				//    交由 updateProjectService 的原生 build_stream 拉取并重建（且此时不提前停容器，避免拉镜像期间停服）。
				if authUser != "" {
					regURL, _ := splitDSMRegistryAndRepo(repo)
					a.dsmCli.ensureRegistryRegistered(ctx, regURL)
				}
				if err := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); err != nil {
					if ctx.Err() != nil {
						return nil, &platform.UpdateError{
							Code:    "pull_failed",
							Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(err)),
						}
					}
					var de *DSMError
					if sameRepoTag && !errors.As(err, &de) {
						return nil, &platform.UpdateError{
							Code:    "pull_failed",
							Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(err)),
						}
					}
					emit(platform.PullProgress{
						Phase:      "pulling",
						StatusText: "Fallback to native Docker Compose build_stream",
						Percent:    0,
						LogChunk:   fmt.Sprintf("Pre-pull skipped (%v), delegating pull to native Compose build_stream...\r\n", err),
					})
				} else {
					imageReady = true
				}
			}
		}
		return a.updateProjectService(ctx, req, repo, tag, authUser, authPass, imageReady, onProgress, emit)
	}

	containers, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}
	standalone := findStandaloneContainer(containers, req)
	oldRef := req.OldImageRef
	if oldRef == "" && standalone != nil {
		oldRef = containerImageRef(*standalone)
	}
	oldRepo, oldTag := splitDSMRepoTag(oldRef)
	sameRepoTag := oldRef != "" && normalizeRepo(oldRepo) == normalizeRepo(repo) && oldTag == tag

	isCLICompose := req.Source == platform.SourceCompose ||
		(standalone != nil && strings.TrimSpace(standalone.Label("com.docker.compose.project")) != "")
	if isCLICompose && !sameRepoTag {
		return nil, dsmCLIComposeUnsupportedErr()
	}
	if standalone == nil {
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: bi("未在群晖容器列表中找到目标容器 "+req.AppName, "Target container not found in DSM container list: "+req.AppName),
		}
	}
	if standalone.IsPackage || standalone.Label("dkstore.self") == "true" {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管或受保护的容器不可直接更新", "This container is managed by Synology Package Center or protected and cannot be updated directly"),
		}
	}
	// NOTE: 不对显式版本升级做 ExpectedImageID 乐观锁拦截，避免前端列表缓存稍旧时误报 external_conflict 阻断用户升级。
	if !sameRepoTag {
		return a.recreateStandalone(ctx, req, repo, tag, authUser, authPass, standalone, onProgress, emit, nil, nil, nil)
	}
	// 同标签升级：若主机上存在其他容器共用同一镜像仓库，单容器改走克隆重建，CLI Compose 项目拒绝整仓升级避免 UpgradeByRepository 连带重启其他容器
	sharedCount := 0
	normTargetRepo := normalizeRepo(repo)
	for _, item := range containers {
		itemRepo, _ := splitDSMRepoTag(containerImageRef(item))
		if normalizeRepo(itemRepo) == normTargetRepo {
			sharedCount++
		}
	}
	if sharedCount > 1 {
		if isCLICompose {
			return nil, dsmCLIComposeUnsupportedErr()
		}
		return a.recreateStandalone(ctx, req, repo, tag, authUser, authPass, standalone, onProgress, emit, nil, nil, nil)
	}

	if req.LocalImageOnly {
		if isCLICompose {
			return nil, dsmCLIComposeUnsupportedErr()
		}
		if _, lErr := a.verifyLocalRollbackImage(ctx, repo, tag, req.LocalImageID); lErr != nil {
			return nil, lErr
		}
		return a.recreateStandalone(ctx, req, repo, tag, authUser, authPass, standalone, onProgress, emit, nil, nil, nil)
	}

	if err := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); err != nil {
		return nil, &platform.UpdateError{
			Code:    "pull_failed",
			Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(err)),
		}
	}
	// 拉取后通过镜像列表取得 repo:tag 对应的镜像 ID，作为校验阶段的期望值
	expectedID := ""
	if req.LocalImageOnly && req.LocalImageID != "" {
		expectedID = req.LocalImageID
	} else if imgs, err := a.dsmCli.ListImages(ctx); err == nil {
		expectedID = findImageID(imgs, repo, tag)
	}
	return a.upgradeStandalone(ctx, req, repo, expectedID, standalone, emit)
}

func (a *Adapter) updateProjectService(
	ctx context.Context,
	req platform.UpdateRequest,
	repo, tag, authUser, authPass string,
	imageReady bool,
	onProgress func(platform.PullProgress),
	emit func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	projectID := req.Project.DSMProjectID
	detail, err := a.dsmCli.GetProject(ctx, projectID)
	if err != nil {
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: fmt.Sprintf("%s — %s", req.Project.Name, biErr(err)),
		}
	}
	if detail.IsPackage || strings.HasPrefix(strings.TrimSpace(detail.Path), "/var/packages/") {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的项目受只读保护", "This project is managed by Synology Package Center and is read-only"),
		}
	}
	beforeYAML := detail.Content
	origSvcRunning := make(map[string]bool, len(detail.Containers))
	for _, dc := range detail.Containers {
		sn := strings.TrimSpace(dc.Config.Labels["com.docker.compose.service"])
		if sn == "" {
			sn = strings.TrimPrefix(dc.Name, "/")
		}
		if sn != "" && dsmDetailedIsRunning(dc) {
			origSvcRunning[sn] = true
		}
	}
	svcWasRunning := origSvcRunning[req.ServiceName]
	wantSvcRunning := svcWasRunning
	if req.StartAfter != nil {
		wantSvcRunning = *req.StartAfter
	}
	oldImageID := ""
	oldImgRef := strings.TrimSpace(req.OldImageRef)
	if c := findProjectServiceContainer(detail, req.ServiceName); c != nil {
		if c.Config.Labels["dkstore.self"] == "true" {
			return nil, &platform.UpdateError{
				Code:    "vendor_managed_readonly",
				Message: bi("DKStore 自身容器受保护，不支持直接更新", "DKStore self container is protected and cannot be updated directly"),
			}
		}
		oldImageID = c.Image
		if oldImgRef == "" {
			oldImgRef = strings.TrimSpace(c.Config.Image)
		}
		// NOTE: 不对显式项目服务升级做 ExpectedImageID 乐观锁拦截，避免缓存稍旧时误伤正常更新。
	}
	if oldImageID == "" {
		oldImageID = req.ExpectedImageID
	}
	var (
		existingEnvPath string
		existingEnvStr  string
		envReadErr      error
	)
	if strings.TrimSpace(detail.Path) != "" && strings.Contains(beforeYAML, "$") {
		// NOTE: 辅助读取 .env 失败时先暂存 envReadErr，仅在目标服务 image 确实依赖 .env 变量需要写回时才拦截，
		// 避免既因 YAML 别处含 ${TZ} 阻断普通更新，也防止读取失败降级为空后覆写清空既有 .env 变量。
		existingEnvPath, existingEnvStr, envReadErr = a.resolveDSMProjectEnvFileAndContentStrict(ctx, detail.Path)
	}
	afterBytes, yamlChanged, updatedEnvBytes, envVarName, ok := docker.UpdateServiceImageOrEnv(
		[]byte(beforeYAML),
		[]byte(existingEnvStr),
		req.ServiceName,
		req.TargetImageRef,
	)
	if !ok {
		return nil, &platform.UpdateError{
			Code: "recreate_failed",
			Message: bi(
				fmt.Sprintf("未能在项目 %s 的 compose.yaml 中定位服务 %s 的 image 字段", req.Project.Name, req.ServiceName),
				fmt.Sprintf("Cannot locate the image field of service %s in compose.yaml of project %s", req.ServiceName, req.Project.Name),
			),
		}
	}
	var envBackup *dsmEnvBackup
	if envVarName != "" && strings.TrimSpace(detail.Path) != "" {
		if envReadErr != nil {
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(envReadErr)}
		}
		updatedStr := string(updatedEnvBytes)
		bk, eErr := a.writeDSMProjectEnvWithBackup(ctx, detail.Path, existingEnvPath, &updatedStr)
		if eErr != nil {
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(eErr)}
		}
		envBackup = bk
	}

	parser := platform.NewComposeStreamParserWithSizes(req.LayerSizes)
	emit(platform.PullProgress{
		Phase:      "pulling",
		StatusText: "Updating DSM Project YAML & streaming Docker Compose build",
		Percent:    0,
		LogChunk:   fmt.Sprintf("==> Updating DSM Project %s (service %s -> %s)\r\n", req.Project.Name, req.ServiceName, req.TargetImageRef),
	})
	streamChunk := func(chunk string) {
		emit(parser.Feed(chunk))
	}
	var (
		stopBeforeBuild      func()
		stoppedContainerName string
	)
	if imageReady && svcWasRunning {
		if targetC := findProjectServiceContainer(detail, req.ServiceName); targetC != nil {
			if cName := strings.TrimPrefix(strings.TrimSpace(targetC.Name), "/"); cName != "" {
				stopBeforeBuild = func() {
					emit(platform.PullProgress{
						Phase:      "recreating",
						StatusText: "Stopping old container gracefully via DSM WebAPI",
						Percent:    88,
						LogChunk:   fmt.Sprintf("Stopping old container %s via DSM WebAPI before rebuild...\r\n", cName),
					})
					if sErr := a.dsmCli.StopContainer(ctx, cName); sErr == nil {
						stoppedContainerName = cName
					}
				}
			}
		}
	}
	var buildErr error
	if yamlChanged {
		buildErr = a.dsmCli.UpdateAndBuildProjectStreamWithBeforeBuild(ctx, projectID, string(afterBytes), stopBeforeBuild, streamChunk)
	} else {
		if stopBeforeBuild != nil {
			stopBeforeBuild()
		}
		buildErr = a.dsmCli.buildProjectWithStream(ctx, projectID, streamChunk)
	}
	if buildErr != nil && !req.LocalImageOnly && authUser != "" && isRegistryAuthStreamErr(buildErr) {
		regURL, _ := splitDSMRegistryAndRepo(repo)
		a.dsmCli.ensureRegistryRegistered(ctx, regURL)
		if pErr := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); pErr == nil {
			buildErr = a.dsmCli.buildProjectWithStream(ctx, projectID, streamChunk)
		}
	}
	if buildErr != nil && isInvalidVolumeMountPathErr(buildErr) && !docker.ComposeHasInvalidVolumeTarget(afterBytes) {
		if a.removeLegacyInvalidVolumeContainers(ctx, detail, req.ServiceName, emit) {
			buildErr = a.dsmCli.buildProjectWithStream(ctx, projectID, streamChunk)
		}
	}
	if buildErr != nil {
		envCtx, envCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		a.rollbackDSMProjectEnv(envCtx, envBackup)
		envCancel()
		var pbe *ProjectBuildError
		restoreNote := ""
		needRestartStopped := stoppedContainerName != ""
		if (yamlChanged && (!errors.As(buildErr, &pbe) || pbe.YAMLWritten)) || (envBackup != nil && envBackup.wrote) {
			var rebuiltOK bool
			restoreNote, rebuiltOK = a.restoreProjectYAMLWithStatus(ctx, projectID, beforeYAML)
			if rebuiltOK {
				needRestartStopped = false
				a.enforceDSMProjectRunningServices(ctx, projectID, origSvcRunning)
			}
		}
		if needRestartStopped {
			startCtx, startCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			_ = a.dsmCli.StartContainer(startCtx, stoppedContainerName)
			startCancel()
		}
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: biErr(buildErr) + restoreNote,
		}
	}
	parser.FlushEmit(emit)

	// build_stream 默认执行 up -d 会启动项目内全部服务；对原本未运行且未要求启动的服务恢复停止状态
	if curDetail, gErr := a.dsmCli.GetProject(ctx, projectID); gErr == nil && curDetail != nil {
		for _, dc := range curDetail.Containers {
			sn := strings.TrimSpace(dc.Config.Labels["com.docker.compose.service"])
			cName := strings.TrimPrefix(strings.TrimSpace(dc.Name), "/")
			if cName == "" {
				continue
			}
			if sn == "" {
				sn = cName
			}
			isTarget := sn == req.ServiceName || cName == req.ServiceName
			shouldRun := origSvcRunning[sn]
			if isTarget {
				shouldRun = wantSvcRunning
			}
			nowRun := dsmDetailedIsRunning(dc)
			if !shouldRun && nowRun {
				_ = a.dsmCli.StopContainer(ctx, cName)
			} else if isTarget && shouldRun && !nowRun {
				_ = a.dsmCli.StartContainer(ctx, cName)
			}
		}
	}

	expectedID := ""
	if req.LocalImageOnly && req.LocalImageID != "" {
		expectedID = req.LocalImageID
	} else if imgs, err := a.dsmCli.ListImages(ctx); err == nil {
		expectedID = findImageID(imgs, repo, tag)
	}

	emit(platform.PullProgress{
		Phase:      "verifying",
		StatusText: "Verifying container image via DSM WebAPI",
		Percent:    95,
		LogChunk:   "Verifying container state & switched image via DSM WebAPI...\r\n",
	})
	var (
		found      *dsmContainerDetailed
		lastReason string
	)
	deadline := time.Now().Add(verifyTimeout)
	for {
		found = nil
		afterDetail, err := a.dsmCli.GetProject(ctx, projectID)
		if err != nil {
			lastReason = biErr(err)
		} else if c := findProjectServiceContainer(afterDetail, req.ServiceName); c == nil {
			lastReason = bi("未读到服务 "+req.ServiceName+" 的容器", "No container found for service "+req.ServiceName)
		} else if !imageSwitched(c.Image, expectedID, oldImageID) {
			// NOTE: 若国内加速源尚未同步导致拉回同 ID 镜像，不强制要求镜像 ID 必须变化，避免对健康运行的容器触发破坏性回滚。
			lastReason = bi(
				fmt.Sprintf("容器镜像未切换为新拉取的镜像（当前 %s，期望 %s）", shortID(c.Image), shortID(expectedID)),
				fmt.Sprintf("container image did not switch to the newly pulled image (current %s, expected %s)", shortID(c.Image), shortID(expectedID)),
			)
		} else if strings.EqualFold(strings.TrimSpace(c.State.Health.Status), "unhealthy") {
			lastReason = bi("容器健康检查未通过（unhealthy）", "container health check failed (unhealthy)")
			break
		} else if wantSvcRunning && !dsmDetailedIsRunning(*c) {
			lastReason = bi("更新后容器未处于运行状态", "container is not running after update")
		} else if strings.EqualFold(strings.TrimSpace(c.State.Health.Status), "starting") {
			cc := *c
			found = &cc
		} else {
			cc := *c
			found = &cc
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(verifyInterval):
		}
	}
	if found == nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		a.rollbackDSMProjectEnv(rctx, envBackup)
		cancel()
		restoreNote, rebuiltOK := a.restoreProjectYAMLWithStatus(ctx, projectID, beforeYAML)
		if rebuiltOK {
			a.enforceDSMProjectRunningServices(ctx, projectID, origSvcRunning)
		}
		return nil, &platform.UpdateError{Code: "verify_failed", Message: lastReason + restoreNote}
	}

	state := found.State.Status
	if state == "" {
		if found.State.Running {
			state = "running"
		} else {
			state = "unknown"
		}
	}
	health := found.State.Health.Status
	if health == "" {
		health = "none"
	}
	sum := sha256.Sum256([]byte(beforeYAML))
	composePath := strings.TrimRight(detail.Path, "/") + "/compose.yaml"
	emit(platform.PullProgress{Phase: "done", StatusText: "Update completed", Percent: 100})
	return &platform.UpdateResult{
		NewImageID:     found.Image,
		NewContainerID: found.ID,
		ContainerState: state,
		HealthStatus:   health,
		ComposePath:    composePath,
		ComposeSHA256:  hex.EncodeToString(sum[:]),
		Logs:           []string{"Updated via Synology DSM WebAPI SYNO.Docker.Project"},
	}, nil
}

// restoreProjectYAML 写回原 YAML 并尽力按原配置重建，返回附加到错误消息中的说明。
func (a *Adapter) restoreProjectYAML(ctx context.Context, projectID, beforeYAML string) string {
	note, _ := a.restoreProjectYAMLWithStatus(ctx, projectID, beforeYAML)
	return note
}

func (a *Adapter) restoreProjectYAMLWithStatus(ctx context.Context, projectID, beforeYAML string) (string, bool) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dsmLongCallTimeout)
	defer cancel()
	if err := a.dsmCli.call(rctx, "SYNO.Docker.Project", "1", "update", map[string]string{
		"id":      jsonParam(projectID),
		"content": jsonParam(beforeYAML),
	}, nil); err != nil {
		return " | " + bi("写回原 YAML 失败，请在 Container Manager 中手动检查："+i18n.LocalizeErr(i18n.ZhCN, err),
			"failed to restore original YAML, please check in Container Manager: "+i18n.LocalizeErr(i18n.EnUS, err)), false
	}
	if err := a.dsmCli.buildProject(rctx, projectID); err != nil {
		return " | " + bi("已写回原 YAML，但按原配置重建失败，请在 Container Manager 中手动构建",
			"original YAML restored, but rebuilding with it failed; please build it manually in Container Manager"), false
	}
	return " | " + bi("已写回原 YAML", "original YAML restored"), true
}

// enforceDSMProjectRunningServices 在回滚 buildProject 之后按更新前的服务运行态收敛，防止原本停止的项目/服务被强行拉起。
func (a *Adapter) enforceDSMProjectRunningServices(ctx context.Context, projectID string, beforeRunning map[string]bool) {
	if a.dsmCli == nil || projectID == "" {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if len(beforeRunning) == 0 {
		_ = a.dsmCli.StopProject(rctx, projectID)
		return
	}
	curDet, err := a.dsmCli.GetProject(rctx, projectID)
	if err != nil || curDet == nil {
		return
	}
	for _, dc := range curDet.Containers {
		sn := strings.TrimSpace(dc.Config.Labels["com.docker.compose.service"])
		cName := strings.TrimPrefix(strings.TrimSpace(dc.Name), "/")
		if cName == "" {
			continue
		}
		if sn == "" {
			sn = cName
		}
		if dsmDetailedIsRunning(dc) && !beforeRunning[sn] {
			_ = a.dsmCli.StopContainer(rctx, cName)
		}
	}
}

func isInvalidVolumeMountPathErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "mount path must be absolute") ||
		(strings.Contains(lower, "invalid mount config") && strings.Contains(lower, "invalid mount path"))
}

func containerHasInvalidVolume(c dsmContainerDetailed) bool {
	for k := range c.Config.Volumes {
		if strings.TrimSpace(k) != "" && !docker.IsValidContainerMountPath(k) {
			return true
		}
	}
	for _, m := range c.Mounts {
		if strings.EqualFold(strings.TrimSpace(m.Type), "volume") &&
			strings.TrimSpace(m.Destination) != "" &&
			!docker.IsValidContainerMountPath(m.Destination) {
			return true
		}
	}
	return false
}

// removeLegacyInvalidVolumeContainers 移除项目内携带非法匿名卷挂载（如 "--net=host"）的旧容器实例，
// 使随后执行的 SYNO.Docker.Project build_stream 按全新容器重建而不再继承旧容器脏匿名卷。
func (a *Adapter) removeLegacyInvalidVolumeContainers(
	ctx context.Context,
	detail *dsmProjectDetail,
	targetService string,
	emit func(platform.PullProgress),
) bool {
	if a.dsmCli == nil || detail == nil || len(detail.Containers) == 0 {
		return false
	}
	type cand struct {
		name    string
		running bool
	}
	var targets []cand
	seen := make(map[string]bool)
	addCand := func(c dsmContainerDetailed) {
		n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if n == "" || seen[n] {
			return
		}
		seen[n] = true
		running := c.State.Running || strings.EqualFold(c.State.Status, "running")
		targets = append(targets, cand{name: n, running: running})
	}

	for _, c := range detail.Containers {
		if containerHasInvalidVolume(c) {
			addCand(c)
		}
	}
	if len(targets) == 0 && targetService != "" {
		if c := findProjectServiceContainer(detail, targetService); c != nil {
			addCand(*c)
		}
	}
	if len(targets) == 0 {
		return false
	}

	var names []string
	for _, t := range targets {
		names = append(names, t.name)
	}
	if emit != nil {
		emit(platform.PullProgress{
			Phase:      "recreating",
			StatusText: "Cleaning legacy invalid anonymous volume mount before rebuild",
			Percent:    85,
			LogChunk:   fmt.Sprintf("==> Detected legacy invalid anonymous volume mount on [%s], removing old container instance before clean rebuild...\r\n", strings.Join(names, ", ")),
		})
	}

	removedAny := false
	for _, t := range targets {
		if t.running {
			_ = a.dsmCli.StopContainer(ctx, t.name)
		}
		if err := a.dsmCli.DeleteContainer(ctx, t.name); err != nil {
			if fErr := a.dsmCli.DeleteContainerForce(ctx, t.name); fErr == nil {
				removedAny = true
			}
		} else {
			removedAny = true
		}
	}
	return removedAny
}

func (a *Adapter) upgradeStandalone(ctx context.Context, req platform.UpdateRequest, repo, expectedID string, before *dsmContainerListItem, emit func(platform.PullProgress)) (*platform.UpdateResult, error) {
	oldImageID := before.ImageID
	if oldImageID == "" {
		oldImageID = req.ExpectedImageID
	}
	beforeRunning := before.IsRunning()
	wantRunning := beforeRunning
	if req.StartAfter != nil {
		wantRunning = *req.StartAfter
	}
	cName := strings.TrimPrefix(before.Name, "/")
	if cName == "" {
		cName = req.AppName
	}
	emit(platform.PullProgress{Phase: "recreating", StatusText: "Upgrading container via DSM WebAPI", Percent: 90})
	if err := a.dsmCli.UpgradeByRepository(ctx, repo); err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}
	if cName != "" {
		if wantRunning {
			_ = a.dsmCli.StartContainer(ctx, cName)
		} else {
			_ = a.dsmCli.StopContainer(ctx, cName)
		}
	}

	emit(platform.PullProgress{Phase: "verifying", StatusText: "Verifying container image via DSM WebAPI", Percent: 95})
	var (
		found      *dsmContainerListItem
		lastReason string
	)
	deadline := time.Now().Add(verifyTimeout)
	for {
		found = nil
		containers, err := a.dsmCli.ListContainers(ctx)
		if err != nil {
			lastReason = biErr(err)
		} else if c := findStandaloneContainer(containers, req); c == nil {
			lastReason = bi("升级后未找到容器 "+req.AppName, "Container not found after upgrade: "+req.AppName)
		} else if !imageSwitched(c.ImageID, expectedID, oldImageID) {
			lastReason = bi(
				fmt.Sprintf("容器镜像 ID 未改变或与新拉取的镜像不一致（当前 %s，原 %s，期望 %s）", shortID(c.ImageID), shortID(oldImageID), shortID(expectedID)),
				fmt.Sprintf("container image ID did not change or does not match the pulled image (current %s, old %s, expected %s)", shortID(c.ImageID), shortID(oldImageID), shortID(expectedID)),
			)
		} else if strings.EqualFold(strings.TrimSpace(c.State.Health.Status), "unhealthy") {
			lastReason = bi("容器健康检查未通过（unhealthy）", "container health check failed (unhealthy)")
			break
		} else if !standaloneStateMatches(*c, wantRunning) {
			lastReason = bi("升级后容器运行状态未达到预期", "container running state does not match expected state after upgrade")
		} else if strings.EqualFold(strings.TrimSpace(c.State.Health.Status), "starting") {
			cc := *c
			found = &cc
		} else {
			cc := *c
			found = &cc
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(verifyInterval):
		}
	}
	if found == nil {
		return nil, &platform.UpdateError{Code: "verify_failed", Message: lastReason}
	}
	state := found.State.Status
	if state == "" {
		state = found.Status
	}
	if state == "" {
		state = "running"
	}
	health := strings.TrimSpace(found.State.Health.Status)
	if health == "" {
		health = "none"
	}
	emit(platform.PullProgress{Phase: "done", StatusText: "Update completed", Percent: 100})
	return &platform.UpdateResult{
		NewImageID:     found.ImageID,
		NewContainerID: found.ID,
		ContainerState: state,
		HealthStatus:   health,
		Logs:           []string{"Upgraded via Synology DSM WebAPI SYNO.Docker.Image"},
	}, nil
}

func dsmCLIComposeUnsupportedErr() *platform.UpdateError {
	return &platform.UpdateError{
		Code: "dsm_cli_compose_unsupported",
		Message: bi(
			"该容器是在终端里用命令安装的，管理后台连接无法修改其命令行配置文件，请改用 SSH 连接更新",
			"This container was installed via terminal commands; the DSM admin connection cannot modify its command-line config file, please switch to an SSH connection to update it",
		),
	}
}

// recreateStandalone 跨版本号升级、回退或修改独立单容器配置：
// 先读取原 profile 再拉取新镜像（拉取失败不影响运行中的旧容器），随后停止、删除并用新镜像/新配置重建，失败时自动用备份 profile 恢复原容器。
func (a *Adapter) recreateStandalone(
	ctx context.Context,
	req platform.UpdateRequest,
	repo, tag, authUser, authPass string,
	before *dsmContainerListItem,
	onProgress func(platform.PullProgress),
	emit func(platform.PullProgress),
	overrideEnv *[]platform.EnvVar,
	overridePorts *[]platform.PortBinding,
	fullReq *platform.StandaloneUpdateRequest,
) (*platform.UpdateResult, error) {
	cName := ""
	if before != nil {
		cName = strings.TrimPrefix(strings.TrimSpace(before.Name), "/")
	}
	if cName == "" {
		cName = strings.TrimSpace(req.ServiceName)
		if cName == "" || cName == "main" {
			cName = strings.TrimSpace(req.AppName)
		}
	}

	origProfile, origDet, err := a.dsmCli.GetContainerDetails(ctx, cName)
	if err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}
	if origProfile == nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: "empty container profile for " + cName}
	}
	wasRunning := origDet.State.Running
	if strings.TrimSpace(profileLabelValue(origProfile, "com.docker.compose.project")) != "" ||
		strings.TrimSpace(origDet.Config.Labels["com.docker.compose.project"]) != "" {
		return nil, dsmCLIComposeUnsupportedErr()
	}
	hasExtraMounts := hasDSMExtraEngineBindMount(origProfile, origDet)
	needShares := hasExtraMounts || (fullReq != nil && fullReq.Volumes != nil && hasAnyDSMHostBindPath(*fullReq.Volumes))
	var shares []dsmShareEntry
	if needShares {
		var shErr error
		shares, shErr = a.dsmCli.listSharedFolders(ctx)
		if shErr != nil {
			return nil, &platform.UpdateError{Code: "precheck_failed", Message: biErr(shErr)}
		}
	}
	existingVols := mergeDSMStandaloneVolumes(shares, origProfile, origDet)

	if fullReq != nil {
		checkVols := existingVols
		if fullReq.Volumes != nil {
			checkVols = *fullReq.Volumes
		}
		var checkDevs []platform.DeviceBinding
		if fullReq.Devices != nil {
			checkDevs = *fullReq.Devices
		} else {
			checkDevs = extractDSMDetDevices(origDet.HostConfig)
		}
		checkUser := ""
		if fullReq.User != nil {
			checkUser = *fullReq.User
		}
		var checkCaps []string
		if fullReq.CapAdd != nil {
			checkCaps = *fullReq.CapAdd
		} else {
			checkCaps = extractDSMDetNonDefaultCapAdd(origDet.HostConfig)
		}
		checkHostname := ""
		if fullReq.Hostname != nil {
			checkHostname = *fullReq.Hostname
		} else {
			checkHostname = extractDSMDetCustomHostname(origDet)
		}
		var checkExtraHosts []string
		if fullReq.ExtraHosts != nil {
			checkExtraHosts = *fullReq.ExtraHosts
		} else {
			checkExtraHosts = extractDSMDetStringSlice(origDet.HostConfig, "ExtraHosts")
		}
		checkNet := extractDSMStandaloneNetworkMode(origProfile, origDet.HostConfig)
		if fullReq.NetworkMode != nil {
			checkNet = strings.TrimSpace(*fullReq.NetworkMode)
		}
		checkNetLow := strings.ToLower(checkNet)
		if checkNetLow == "host" || strings.HasPrefix(checkNetLow, "container:") || strings.HasPrefix(checkNetLow, "service:") {
			checkHostname = ""
		}
		if vErr := validateDSMStandaloneSupported(shares, needShares, checkVols, checkDevs, checkUser, checkCaps, checkHostname, checkExtraHosts, checkNet); vErr != nil {
			return nil, vErr
		}
	} else {
		existingDevs := extractDSMDetDevices(origDet.HostConfig)
		existingCaps := extractDSMDetNonDefaultCapAdd(origDet.HostConfig)
		existingNet := extractDSMStandaloneNetworkMode(origProfile, origDet.HostConfig)
		existingHostname := extractDSMDetCustomHostname(origDet)
		existingNetLow := strings.ToLower(existingNet)
		if existingNetLow == "host" || strings.HasPrefix(existingNetLow, "container:") || strings.HasPrefix(existingNetLow, "service:") {
			existingHostname = ""
		}
		existingExtraHosts := extractDSMDetStringSlice(origDet.HostConfig, "ExtraHosts")
		if vErr := validateDSMStandaloneSupported(shares, needShares, existingVols, existingDevs, "", existingCaps, existingHostname, existingExtraHosts, existingNet); vErr != nil {
			return nil, vErr
		}
	}
	wantRunning := wasRunning
	if req.StartAfter != nil {
		wantRunning = *req.StartAfter
	}
	backupProfile := cloneProfile(origProfile)
	if hasExtraMounts && len(existingVols) > 0 {
		applyDSMVolumesToProfileWithShares(shares, backupProfile, existingVols)
	}

	oldImageID := ""
	beforeID := ""
	if before != nil {
		oldImageID = before.ImageID
		beforeID = before.ID
	}
	if oldImageID == "" {
		oldImageID = req.ExpectedImageID
	}

	expectedID := ""
	if req.LocalImageOnly {
		if fullReq != nil {
			// 纯配置修改优先解析宿主机本地 repo:tag 实际指向的镜像 ID（兼容同标签已被拉新的场景），未命中（如裸 sha256 摘要）时再回退 oldImageID
			if imgs, lErr := a.dsmCli.ListImages(ctx); lErr == nil {
				expectedID = findImageID(imgs, repo, tag)
			}
			if expectedID == "" {
				expectedID = oldImageID
			}
			if expectedID == "" {
				expectedID = req.LocalImageID
			}
		} else {
			matchedID, lErr := a.verifyLocalRollbackImage(ctx, repo, tag, req.LocalImageID)
			if lErr != nil {
				return nil, lErr
			}
			expectedID = matchedID
		}
	} else {
		if err := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); err != nil {
			return nil, &platform.UpdateError{
				Code:    "pull_failed",
				Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(err)),
			}
		}
		if imgs, err := a.dsmCli.ListImages(ctx); err == nil {
			expectedID = findImageID(imgs, repo, tag)
		}
	}

	newProfile := cloneProfile(origProfile)
	newProfile["image"] = req.TargetImageRef
	isConfigOverride := overrideEnv != nil || overridePorts != nil || fullReq != nil
	if overrideEnv != nil {
		applyDSMEnvToProfile(newProfile, *overrideEnv)
	}
	if overridePorts != nil {
		applyDSMPortsToProfile(newProfile, *overridePorts)
	}
	if fullReq != nil {
		if fullReq.Volumes != nil {
			if needShares {
				applyDSMVolumesToProfileWithShares(shares, newProfile, *fullReq.Volumes)
			} else {
				a.applyDSMVolumesToProfile(ctx, newProfile, *fullReq.Volumes)
			}
		} else if hasExtraMounts && len(existingVols) > 0 {
			applyDSMVolumesToProfileWithShares(shares, newProfile, existingVols)
		}
		applyDSMRuntimeFieldsToProfile(newProfile, fullReq.NetworkMode, fullReq.RestartPolicy, fullReq.Privileged)
		if fullReq.Cmd != nil {
			newProfile["cmd"] = joinDSMShellArgs(*fullReq.Cmd)
		}
	} else if hasExtraMounts && len(existingVols) > 0 {
		applyDSMVolumesToProfileWithShares(shares, newProfile, existingVols)
	}

	emit(platform.PullProgress{
		Phase:      "recreating",
		StatusText: "Recreating standalone container via DSM WebAPI",
		Percent:    90,
		LogChunk:   fmt.Sprintf("Recreating standalone container %s via DSM WebAPI...\r\n", cName),
	})
	if wasRunning {
		if err := a.dsmCli.StopContainer(ctx, cName); err != nil {
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
		}
	}
	if err := a.dsmCli.DeleteContainer(ctx, cName); err != nil {
		// NOTE: 本机 DSM 在 StopContainer 成功紧接着 DeleteContainer 瞬态失败属极端罕见场景，
		// 刻意不在此处自动回拉重启，避免与用户主动取消动作冲突。
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}

	restoreBackup := func(cleanCurrent bool) string {
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dsmDefaultTimeout)
		defer cancel()
		if cleanCurrent {
			_ = a.dsmCli.StopContainer(restoreCtx, cName)
			_ = a.dsmCli.DeleteContainer(restoreCtx, cName)
		}
		if rErr := a.dsmCli.CreateContainer(restoreCtx, backupProfile, wasRunning); rErr != nil {
			return " | " + bi(
				"恢复原容器失败，请在 Container Manager 中手动检查："+i18n.LocalizeErr(i18n.ZhCN, rErr),
				"failed to restore original container, please check in Container Manager: "+i18n.LocalizeErr(i18n.EnUS, rErr),
			)
		}
		return " | " + bi("已自动恢复原容器", "original container restored")
	}

	if err := a.dsmCli.CreateContainer(ctx, newProfile, wantRunning); err != nil {
		// CreateContainer(is_run_instantly=true) 若创建成功但启动失败可能已留下同名半成品停止态容器，回滚前先清理同名残留再恢复原容器
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: biErr(err) + restoreBackup(true),
		}
	}

	emit(platform.PullProgress{
		Phase:      "verifying",
		StatusText: "Verifying container image via DSM WebAPI",
		Percent:    95,
		LogChunk:   "Verifying container state via DSM WebAPI...\r\n",
	})
	var (
		found      *dsmContainerListItem
		lastReason string
	)
	deadline := time.Now().Add(verifyTimeout)
	for {
		found = nil
		containers, err := a.dsmCli.ListContainers(ctx)
		if err != nil {
			lastReason = biErr(err)
		} else if c := findStandaloneContainer(containers, req); c == nil {
			lastReason = bi("重建后未找到容器 "+cName, "Container not found after recreate: "+cName)
		} else if !imageSwitched(c.ImageID, expectedID, oldImageID) && !(isConfigOverride && expectedID == "" && c.ID != "" && c.ID != beforeID) {
			// NOTE: 同标签更新若加速源返回同 ID 镜像，不触发破坏性回滚。
			lastReason = bi(
				fmt.Sprintf("容器镜像 ID 未切换为新镜像（当前 %s，原 %s，期望 %s）", shortID(c.ImageID), shortID(oldImageID), shortID(expectedID)),
				fmt.Sprintf("container image ID did not switch to the new image (current %s, old %s, expected %s)", shortID(c.ImageID), shortID(oldImageID), shortID(expectedID)),
			)
		} else if strings.EqualFold(strings.TrimSpace(c.State.Health.Status), "unhealthy") {
			lastReason = bi("容器健康检查未通过（unhealthy）", "container health check failed (unhealthy)")
			break
		} else if !standaloneStateMatches(*c, wantRunning) {
			lastReason = bi("重建后容器运行状态未达到预期", "container running state does not match expected state after recreate")
		} else if strings.EqualFold(strings.TrimSpace(c.State.Health.Status), "starting") {
			cc := *c
			found = &cc
		} else {
			cc := *c
			found = &cc
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(verifyInterval):
		}
	}
	if found == nil {
		restoreNote := restoreBackup(true)
		return nil, &platform.UpdateError{Code: "verify_failed", Message: lastReason + restoreNote}
	}

	state := found.State.Status
	if state == "" {
		state = found.Status
	}
	if state == "" {
		if wantRunning || found.State.Running {
			state = "running"
		} else {
			state = "stopped"
		}
	}
	health := found.State.Health.Status
	if health == "" {
		health = "none"
	}
	emit(platform.PullProgress{Phase: "done", StatusText: "Update completed", Percent: 100})
	return &platform.UpdateResult{
		NewImageID:     found.ImageID,
		NewContainerID: found.ID,
		ContainerState: state,
		HealthStatus:   health,
		Logs:           []string{"Recreated via Synology DSM WebAPI SYNO.Docker.Container"},
	}, nil
}

// GetStandaloneConfig 读取群晖独立容器当前生效的镜像、环境变量、端口映射与只读挂载卷（附录 E.4）。
func (a *Adapter) GetStandaloneConfig(ctx context.Context, appName, serviceName string) (*platform.StandaloneConfig, error) {
	if a.dock != nil {
		return a.dock.GetStandaloneConfig(ctx, appName, serviceName)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	cName := strings.TrimSpace(serviceName)
	if cName == "" || cName == "main" {
		cName = strings.TrimSpace(appName)
	}
	if containers, err := a.dsmCli.ListContainers(ctx); err == nil {
		if c := findStandaloneContainer(containers, platform.UpdateRequest{AppName: appName, ServiceName: serviceName}); c != nil {
			if n := strings.TrimPrefix(c.Name, "/"); n != "" {
				cName = n
			}
		}
	}
	prof, det, err := a.dsmCli.GetContainerDetails(ctx, cName)
	if err != nil {
		return nil, err
	}
	if prof == nil {
		return nil, fmt.Errorf("empty container profile for %s", cName)
	}
	if strings.TrimSpace(profileLabelValue(prof, "com.docker.compose.project")) != "" ||
		strings.TrimSpace(det.Config.Labels["com.docker.compose.project"]) != "" {
		return &platform.StandaloneConfig{
			Editable: false,
			Reason:   dsmCLIComposeUnsupportedErr().Message,
			ImageRef: anyString(prof["image"]),
			Env:      []platform.EnvVar{},
			Ports:    []platform.PortBinding{},
			Volumes:  []platform.VolumeBinding{},
		}, nil
	}
	dsmNet := extractDSMStandaloneNetworkMode(prof, det.HostConfig)
	dsmRestart := extractDSMStandaloneRestartPolicy(prof, det.HostConfig)
	dsmPriv := anyBool(prof["is_privilege"]) || (det.HostConfig != nil && anyBool(det.HostConfig["Privileged"]))
	var dsmCmd []string
	if rawCmd := strings.TrimSpace(anyString(prof["cmd"])); rawCmd != "" {
		dsmCmd = splitDSMShellArgs(rawCmd)
	}
	// NOTE: listSharedFolders 失败时降级为空继续返回单容器配置，避免缺 FileStation 权限时无法编辑环境变量或端口。
	shares, _ := a.dsmCli.listSharedFolders(ctx)
	ports := extractDSMPorts(prof)
	if len(ports) == 0 && det.HostConfig != nil {
		ports = extractDSMDetPortBindings(det.HostConfig)
	}
	dsmHostname := extractDSMDetCustomHostname(det)
	dsmNetLow := strings.ToLower(strings.TrimSpace(dsmNet))
	if dsmNetLow == "host" || strings.HasPrefix(dsmNetLow, "container:") || strings.HasPrefix(dsmNetLow, "service:") {
		dsmHostname = ""
	}
	return &platform.StandaloneConfig{
		Editable:      true,
		ContainerName: cName,
		ImageRef:      anyString(prof["image"]),
		NetworkMode:   dsmNet,
		RestartPolicy: dsmRestart,
		Privileged:    dsmPriv,
		CapAdd:        extractDSMDetNonDefaultCapAdd(det.HostConfig),
		Hostname:      dsmHostname,
		ExtraHosts:    extractDSMDetStringSlice(det.HostConfig, "ExtraHosts"),
		Cmd:           dsmCmd,
		Env:           extractDSMEnv(prof),
		Ports:         ports,
		Volumes:       mergeDSMStandaloneVolumes(shares, prof, det),
		Devices:       extractDSMDetDevices(det.HostConfig),
	}, nil
}

func extractDSMStandaloneNetworkMode(prof map[string]any, hostCfg map[string]any) string {
	// 优先读取底层 Docker Engine 的权威 HostConfig.NetworkMode，避免 DSM profile 默认写入 bridge 掩盖 container:* 等模式
	if hostCfg != nil {
		if nm := strings.TrimSpace(anyString(hostCfg["NetworkMode"])); nm != "" && !strings.EqualFold(nm, "default") {
			return nm
		}
	}
	if prof != nil {
		if nm := strings.TrimSpace(anyString(prof["network_mode"])); nm != "" && !strings.EqualFold(nm, "default") {
			return nm
		}
		if anyBool(prof["is_host_network"]) || anyBool(prof["use_host_network"]) {
			return "host"
		}
		if netList, ok := prof["network"].([]any); ok && len(netList) > 0 {
			for _, item := range netList {
				if m, ok := item.(map[string]any); ok {
					if name := strings.TrimSpace(anyString(m["name"])); name != "" && !strings.EqualFold(name, "default") {
						return name
					}
					if drv := strings.TrimSpace(anyString(m["driver"])); strings.EqualFold(drv, "host") {
						return "host"
					}
				}
			}
		}
	}
	return "bridge"
}

func extractDSMStandaloneRestartPolicy(prof map[string]any, hostCfg map[string]any) string {
	if hostCfg != nil {
		if rp, ok := hostCfg["RestartPolicy"].(map[string]any); ok {
			if name := strings.TrimSpace(anyString(rp["Name"])); name != "" && !strings.EqualFold(name, "no") {
				return name
			}
		}
	}
	if prof != nil && anyBool(prof["enable_restart_policy"]) {
		return "always"
	}
	return ""
}

func extractDSMDetPortBindings(hostCfg map[string]any) []platform.PortBinding {
	out := []platform.PortBinding{}
	if hostCfg == nil {
		return out
	}
	pb, ok := hostCfg["PortBindings"].(map[string]any)
	if !ok {
		return out
	}
	keys := make([]string, 0, len(pb))
	for k := range pb {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cPort, proto, hasProto := strings.Cut(strings.TrimSpace(k), "/")
		if cPort == "" {
			continue
		}
		if !hasProto || proto == "" {
			proto = "tcp"
		}
		arr, ok := pb[k].([]any)
		if !ok {
			continue
		}
		for _, item := range arr {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = append(out, platform.PortBinding{
				HostIP:        strings.TrimSpace(anyString(m["HostIp"])),
				HostPort:      strings.TrimSpace(anyString(m["HostPort"])),
				ContainerPort: cPort,
				Protocol:      strings.ToLower(proto),
			})
		}
	}
	return out
}

// splitDSMShellArgs 按 POSIX shell 引号/转义规则切分 DSM profile["cmd"] 字符串，保留带空格或引号的参数。
func splitDSMShellArgs(raw string) []string {
	var args []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false
	escaped := false

	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if escaped {
			cur.WriteByte(ch)
			inToken = true
			escaped = false
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			inToken = true
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			} else if ch == '\\' && i+1 < len(raw) {
				next := raw[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
				} else {
					cur.WriteByte(ch)
				}
			} else {
				cur.WriteByte(ch)
			}
			inToken = true
			continue
		}
		switch ch {
		case '\\':
			escaped = true
			inToken = true
		case '\'':
			inSingle = true
			inToken = true
		case '"':
			inDouble = true
			inToken = true
		case ' ', '\t', '\r', '\n':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(ch)
			inToken = true
		}
	}
	if escaped {
		cur.WriteByte('\\')
		inToken = true
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args
}

// joinDSMShellArgs 将命令参数数组安全拼回 DSM profile["cmd"] 字符串，对含空白、引号或元字符的参数加引号保护。
func joinDSMShellArgs(args []string) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a == "" {
			parts = append(parts, `""`)
			continue
		}
		needsQuote := false
		for i := 0; i < len(a); i++ {
			ch := a[i]
			if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '"' || ch == '\'' || ch == '\\' || ch == '$' || ch == '`' {
				needsQuote = true
				break
			}
		}
		if !needsQuote {
			parts = append(parts, a)
			continue
		}
		var sb strings.Builder
		sb.WriteByte('"')
		for i := 0; i < len(a); i++ {
			ch := a[i]
			if ch == '"' || ch == '\\' || ch == '$' || ch == '`' {
				sb.WriteByte('\\')
			}
			sb.WriteByte(ch)
		}
		sb.WriteByte('"')
		parts = append(parts, sb.String())
	}
	return strings.Join(parts, " ")
}

func hasDSMExtraEngineBindMount(prof map[string]any, det dsmContainerDetailed) bool {
	if len(det.Mounts) == 0 {
		return false
	}
	profTargets := make(map[string]bool)
	for _, v := range extractDSMVolumes(prof) {
		if cp := strings.TrimSpace(v.ContainerPath); cp != "" {
			profTargets[cp] = true
		}
	}
	for _, m := range det.Mounts {
		typ := strings.ToLower(strings.TrimSpace(m.Type))
		if typ == "bind" || typ == "" {
			src := strings.TrimSpace(m.Source)
			cp := strings.TrimSpace(m.Destination)
			if src != "" && src != "/etc/localtime" && src != "/etc/timezone" && !profTargets[cp] {
				return true
			}
		}
	}
	return false
}

func isDSMAnonymousHexVolume(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := name[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func mergeDSMStandaloneVolumes(shares []dsmShareEntry, prof map[string]any, det dsmContainerDetailed) []platform.VolumeBinding {
	out := make([]platform.VolumeBinding, 0)
	seenTarget := make(map[string]bool)
	for _, v := range extractDSMVolumes(prof) {
		hp := strings.TrimSpace(v.HostPath)
		cp := strings.TrimSpace(v.ContainerPath)
		if hp == "" || cp == "" {
			continue
		}
		if len(shares) > 0 && !strings.HasPrefix(hp, "/volume") {
			if _, rp, ok := resolveDSMSharePathWithShares(shares, hp); ok && rp != "" && rp != "/" {
				hp = rp
			}
		}
		seenTarget[cp] = true
		out = append(out, platform.VolumeBinding{
			HostPath:      hp,
			ContainerPath: cp,
			Mode:          v.Mode,
		})
	}
	for _, m := range det.Mounts {
		cp := strings.TrimSpace(m.Destination)
		if cp == "" || seenTarget[cp] {
			continue
		}
		mode := "rw"
		if m.RW != nil && !*m.RW {
			mode = "ro"
		}
		switch strings.ToLower(strings.TrimSpace(m.Type)) {
		case "volume":
			vn := strings.TrimSpace(m.Name)
			if vn == "" || isDSMAnonymousHexVolume(vn) {
				continue
			}
			seenTarget[cp] = true
			out = append(out, platform.VolumeBinding{HostPath: vn, ContainerPath: cp, Mode: mode})
		case "bind", "":
			src := strings.TrimSpace(m.Source)
			if src == "" || src == "/etc/localtime" || src == "/etc/timezone" {
				continue
			}
			seenTarget[cp] = true
			out = append(out, platform.VolumeBinding{HostPath: src, ContainerPath: cp, Mode: mode})
		}
	}
	return out
}

func extractDSMDetDevices(hostCfg map[string]any) []platform.DeviceBinding {
	var out []platform.DeviceBinding
	if hostCfg == nil {
		return out
	}
	list, _ := hostCfg["Devices"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		hp := strings.TrimSpace(anyString(m["PathOnHost"]))
		cp := strings.TrimSpace(anyString(m["PathInContainer"]))
		perm := strings.TrimSpace(anyString(m["CgroupPermissions"]))
		if hp == "" && cp == "" {
			continue
		}
		if cp == "" {
			cp = hp
		}
		if hp == "" {
			hp = cp
		}
		if perm == "" {
			perm = "rwm"
		}
		out = append(out, platform.DeviceBinding{
			HostPath:      hp,
			ContainerPath: cp,
			Permissions:   perm,
		})
	}
	return out
}

var dsmDefaultDockerCaps = map[string]bool{
	"AUDIT_WRITE": true, "CHOWN": true, "DAC_OVERRIDE": true, "FOWNER": true,
	"FSETID": true, "KILL": true, "MKNOD": true, "NET_BIND_SERVICE": true,
	"NET_RAW": true, "SETFCAP": true, "SETGID": true, "SETPCAP": true,
	"SETUID": true, "SYS_CHROOT": true,
}

func extractDSMDetStringSlice(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range raw {
		if s := strings.TrimSpace(anyString(item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func extractDSMDetNonDefaultCapAdd(hostCfg map[string]any) []string {
	var out []string
	for _, c := range extractDSMDetStringSlice(hostCfg, "CapAdd") {
		clean := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")
		if clean == "" || dsmDefaultDockerCaps[clean] {
			continue
		}
		out = append(out, clean)
	}
	return out
}

func extractDSMDetCustomHostname(det dsmContainerDetailed) string {
	if det.HostConfig != nil {
		nm := strings.ToLower(strings.TrimSpace(anyString(det.HostConfig["NetworkMode"])))
		if nm == "host" || strings.HasPrefix(nm, "container:") || strings.HasPrefix(nm, "service:") {
			return ""
		}
	}
	hn := strings.TrimSpace(det.Config.Hostname)
	if hn == "" {
		return ""
	}
	cid := strings.TrimPrefix(strings.TrimSpace(det.ID), "sha256:")
	if cid != "" && strings.HasPrefix(cid, hn) {
		return ""
	}
	if strings.TrimSpace(det.Config.Domainname) == "" && len(hn) == 12 {
		isHex := true
		for i := 0; i < 12; i++ {
			c := hn[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				isHex = false
				break
			}
		}
		if isHex {
			return ""
		}
	}
	return hn
}

// UpdateStandaloneConfig 拉取目标镜像并按更新后的环境变量/端口映射重建群晖独立容器，失败时自动恢复原备份 profile（附录 E.4）。
func (a *Adapter) UpdateStandaloneConfig(
	ctx context.Context,
	req platform.StandaloneUpdateRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	if a.dock != nil {
		return a.dock.UpdateStandaloneConfig(ctx, req, onProgress)
	}
	if a.dsmCli == nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}
	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Prechecking standalone container configuration",
		Percent:    0,
		LogChunk:   "Prechecking DSM standalone container configuration...\r\n",
	})

	containers, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return nil, &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}
	upReq := platform.UpdateRequest{
		AppName:         req.AppName,
		ServiceName:     req.ServiceName,
		Source:          platform.SourceStandalone,
		ExpectedImageID: req.ExpectedImageID,
		OldImageRef:     req.OldImageRef,
		TargetImageRef:  req.TargetImageRef,
		LocalImageOnly:  req.LocalImageOnly,
		LocalImageID:    req.LocalImageID,
		RegistryAuthB64: req.RegistryAuthB64,
		StartAfter:      req.StartAfter,
	}
	standalone := findStandaloneContainer(containers, upReq)
	if standalone == nil {
		return nil, &platform.UpdateError{
			Code:    "recreate_failed",
			Message: bi("未在群晖容器列表中找到目标容器 "+req.AppName, "Target container not found in DSM container list: "+req.AppName),
		}
	}
	if standalone.IsPackage || standalone.Label("dkstore.self") == "true" {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管或受保护的容器不可直接修改配置", "This container is managed by Synology Package Center or protected and cannot be modified directly"),
		}
	}
	// NOTE: 修改单容器配置底层会现读最新 GetContainerDetails，不做 ExpectedImageID 乐观锁拦截以免误阻断正常编辑。
	if strings.TrimSpace(standalone.Label("com.docker.compose.project")) != "" {
		return nil, dsmCLIComposeUnsupportedErr()
	}
	repo, tag := splitDSMRepoTag(req.TargetImageRef)
	authUser, authPass := decodeRegistryAuth(req.RegistryAuthB64)
	envCopy := append([]platform.EnvVar(nil), req.Env...)
	portsCopy := append([]platform.PortBinding(nil), req.Ports...)
	return a.recreateStandalone(ctx, upReq, repo, tag, authUser, authPass, standalone, onProgress, emit, &envCopy, &portsCopy, &req)
}

func extractDSMEnv(prof map[string]any) []platform.EnvVar {
	out := []platform.EnvVar{}
	raw, ok := prof["env_variables"].([]any)
	if !ok {
		return out
	}
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		k := strings.TrimSpace(anyString(m["key"]))
		if k == "" {
			continue
		}
		out = append(out, platform.EnvVar{
			Key:   k,
			Value: anyString(m["value"]),
		})
	}
	return out
}

func applyDSMEnvToProfile(prof map[string]any, env []platform.EnvVar) {
	items := make([]map[string]string, 0, len(env))
	for _, e := range env {
		k := strings.TrimSpace(e.Key)
		if k == "" {
			continue
		}
		items = append(items, map[string]string{
			"key":   k,
			"value": e.Value,
		})
	}
	prof["env_variables"] = items
}

func extractDSMPortItems(items []map[string]any) []platform.PortBinding {
	var out []platform.PortBinding
	for _, m := range items {
		hPort := firstNonEmpty(anyString(m["host_port"]), anyString(m["HostPort"]), anyString(m["PublicPort"]))
		cPort := firstNonEmpty(anyString(m["container_port"]), anyString(m["ContainerPort"]), anyString(m["PrivatePort"]))
		proto := firstNonEmpty(anyString(m["type"]), anyString(m["Protocol"]), anyString(m["Type"]))
		hostIP := firstNonEmpty(anyString(m["host_ip"]), anyString(m["HostIp"]), anyString(m["IP"]))
		if hPort == "" {
			continue
		}
		out = append(out, platform.PortBinding{
			HostIP:        hostIP,
			HostPort:      hPort,
			ContainerPort: cPort,
			Protocol:      proto,
		})
	}
	return out
}

func extractDSMPortMap(pbMap map[string]any) []platform.PortBinding {
	var out []platform.PortBinding
	for k, v := range pbMap {
		cPort, proto, hasProto := strings.Cut(k, "/")
		if !hasProto || proto == "" {
			proto = "tcp"
		}
		list, _ := v.([]any)
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = append(out, platform.PortBinding{
				HostIP:        anyString(m["HostIp"]),
				HostPort:      anyString(m["HostPort"]),
				ContainerPort: cPort,
				Protocol:      proto,
			})
		}
	}
	return out
}

func dedupRawPortBindings(raw []platform.PortBinding) []platform.PortBinding {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]platform.PortBinding, 0, len(raw))
	for _, p := range raw {
		hp := strings.TrimSpace(p.HostPort)
		if hp == "" {
			continue
		}
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		if proto == "" {
			proto = "tcp"
		}
		ip := strings.TrimSpace(p.HostIP)
		cp := strings.TrimSpace(p.ContainerPort)
		key := ip + "|" + hp + "|" + cp + "/" + proto
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, platform.PortBinding{
			HostIP:        ip,
			HostPort:      hp,
			ContainerPort: cp,
			Protocol:      proto,
		})
	}
	return out
}

func extractDSMListAllPorts(c dsmContainerListItem) []platform.PortBinding {
	var raw []platform.PortBinding
	raw = append(raw, extractDSMPortItems(c.Ports)...)
	raw = append(raw, extractDSMPortItems(c.PortBindings)...)
	raw = append(raw, extractDSMPortItems(c.DockerPorts)...)
	return dedupRawPortBindings(raw)
}

func extractDSMListWebPorts(c dsmContainerListItem) []platform.PortBinding {
	return platform.FilterAndSortWebPorts(extractDSMListAllPorts(c))
}

func extractDSMDetailedAllPorts(c dsmContainerDetailed, listItem *dsmContainerListItem) []platform.PortBinding {
	var raw []platform.PortBinding
	if len(c.NetworkSettings.Ports) > 0 {
		raw = append(raw, extractDSMPortMap(c.NetworkSettings.Ports)...)
	}
	if hcPB, ok := c.HostConfig["PortBindings"].(map[string]any); ok {
		raw = append(raw, extractDSMPortMap(hcPB)...)
	}
	if listItem != nil {
		raw = append(raw, extractDSMListAllPorts(*listItem)...)
	}
	return dedupRawPortBindings(raw)
}

func extractDSMDetailedWebPorts(c dsmContainerDetailed, listItem *dsmContainerListItem) []platform.PortBinding {
	return platform.FilterAndSortWebPorts(extractDSMDetailedAllPorts(c, listItem))
}

func (a *Adapter) ensureContainerPortsCached(ctx context.Context, containers []dsmContainerListItem) {
	if a.dsmCli == nil || len(containers) == 0 {
		return
	}
	type pending struct {
		id   string
		name string
	}
	liveIDs := make(map[string]bool, len(containers))
	var todo []pending

	a.portsMu.Lock()
	if a.portsByCID == nil {
		a.portsByCID = make(map[string][]platform.PortBinding, len(containers))
	}
	if a.realNameByCID == nil {
		a.realNameByCID = make(map[string]string, len(containers))
	}
	for _, c := range containers {
		if c.ID == "" {
			continue
		}
		liveIDs[c.ID] = true
		if _, ok := a.portsByCID[c.ID]; ok {
			continue
		}
		if inline := extractDSMListAllPorts(c); len(inline) > 0 {
			a.portsByCID[c.ID] = inline
			continue
		}
		cName := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if cName != "" {
			todo = append(todo, pending{id: c.ID, name: cName})
		}
	}
	for k := range a.portsByCID {
		if !liveIDs[k] {
			delete(a.portsByCID, k)
		}
	}
	for k := range a.realNameByCID {
		if !liveIDs[k] {
			delete(a.realNameByCID, k)
		}
	}
	a.portsMu.Unlock()

	if len(todo) == 0 {
		return
	}
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, item := range todo {
		wg.Add(1)
		go func(it pending) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			pts, realName, err := a.dsmCli.GetContainerAllPortsForID(pCtx, it.name, it.id)
			if err != nil {
				return
			}
			if pts == nil {
				pts = []platform.PortBinding{}
			}
			a.portsMu.Lock()
			a.portsByCID[it.id] = pts
			if realName != "" {
				a.realNameByCID[it.id] = realName
			}
			a.portsMu.Unlock()
		}(item)
	}
	wg.Wait()
}

func (a *Adapter) lookupContainerRealName(c dsmContainerListItem) string {
	if c.ID != "" {
		a.portsMu.Lock()
		rn := a.realNameByCID[c.ID]
		a.portsMu.Unlock()
		if rn != "" {
			return rn
		}
	}
	raw := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
	if stripped := stripComposeRecreateHashPrefix(raw); stripped != "" {
		return stripped
	}
	return raw
}

func (a *Adapter) lookupContainerAllPorts(c dsmContainerListItem) []platform.PortBinding {
	if inline := extractDSMListAllPorts(c); len(inline) > 0 {
		return inline
	}
	if c.ID == "" {
		return nil
	}
	a.portsMu.Lock()
	pts := a.portsByCID[c.ID]
	a.portsMu.Unlock()
	if len(pts) == 0 {
		return nil
	}
	return append([]platform.PortBinding(nil), pts...)
}

func (a *Adapter) lookupContainerPorts(c dsmContainerListItem) []platform.PortBinding {
	return platform.FilterAndSortWebPorts(a.lookupContainerAllPorts(c))
}

func pickDSMCustomIcon(labels map[string]string) string {
	for _, k := range []string{"net.unraid.docker.icon", "org.opencontainers.image.icon"} {
		u := strings.TrimSpace(labels[k])
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			return u
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func extractDSMPorts(prof map[string]any) []platform.PortBinding {
	out := []platform.PortBinding{}
	raw, ok := prof["port_bindings"].([]any)
	if !ok {
		return out
	}
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cPort := anyString(m["container_port"])
		hPort := anyString(m["host_port"])
		proto := strings.ToLower(anyString(m["type"]))
		if proto == "" {
			proto = "tcp"
		}
		if cPort == "" {
			continue
		}
		out = append(out, platform.PortBinding{
			HostIP:        anyString(m["host_ip"]),
			HostPort:      hPort,
			ContainerPort: cPort,
			Protocol:      proto,
		})
	}
	return out
}

func applyDSMPortsToProfile(prof map[string]any, ports []platform.PortBinding) {
	items := make([]map[string]any, 0, len(ports))
	for _, p := range ports {
		cPortStr := strings.TrimSpace(p.ContainerPort)
		if cPortStr == "" {
			continue
		}
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		if proto == "" {
			proto = "tcp"
		}
		entry := map[string]any{
			"type": proto,
		}
		if cInt, err := strconv.Atoi(cPortStr); err == nil {
			entry["container_port"] = cInt
		} else {
			entry["container_port"] = cPortStr
		}
		hPortStr := strings.TrimSpace(p.HostPort)
		if hPortStr != "" {
			if hInt, err := strconv.Atoi(hPortStr); err == nil {
				entry["host_port"] = hInt
			} else {
				entry["host_port"] = hPortStr
			}
		} else {
			entry["host_port"] = ""
		}
		if hip := strings.TrimSpace(p.HostIP); hip != "" {
			entry["host_ip"] = hip
		}
		items = append(items, entry)
	}
	prof["port_bindings"] = items
}

func extractDSMVolumes(prof map[string]any) []platform.VolumeBinding {
	out := []platform.VolumeBinding{}
	raw, ok := prof["volume_bindings"].([]any)
	if !ok {
		return out
	}
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		hp := anyString(m["host_volume_file"])
		if hp == "" {
			hp = anyString(m["host_path"])
		}
		cp := anyString(m["mount_point"])
		if cp == "" {
			cp = anyString(m["container_path"])
		}
		mode := strings.ToLower(anyString(m["type"]))
		if mode != "ro" {
			mode = "rw"
		}
		if hp == "" && cp == "" {
			continue
		}
		out = append(out, platform.VolumeBinding{
			HostPath:      hp,
			ContainerPath: cp,
			Mode:          mode,
		})
	}
	return out
}

func dsmDetailedIsRunning(c dsmContainerDetailed) bool {
	st := strings.ToLower(strings.TrimSpace(c.State.Status))
	if st != "" {
		return st == "running" || st == "up" || strings.HasPrefix(st, "up ")
	}
	return c.State.Running
}

func standaloneStateMatches(c dsmContainerListItem, wantRunning bool) bool {
	st := c.NormalizedState()
	if wantRunning {
		if st != "" {
			return st == "running"
		}
		// 若列表项未填充任何状态字段（仅含 id/name/ImageID），视为不阻塞
		return true
	}
	if st != "" {
		return st != "running" && st != "restarting" && st != "paused"
	}
	return !c.IsRunning()
}

func profileLabelValue(profile map[string]any, key string) string {
	if profile == nil {
		return ""
	}
	switch labels := profile["labels"].(type) {
	case map[string]any:
		return anyString(labels[key])
	case map[string]string:
		return strings.TrimSpace(labels[key])
	case []any:
		for _, item := range labels {
			if m, ok := item.(map[string]any); ok && anyString(m["key"]) == key {
				return anyString(m["value"])
			}
		}
	}
	return ""
}

// findProjectServiceContainer 在 Project 详情中查找目标服务的容器（仅一个容器时直接取用）。
func findProjectServiceContainer(detail *dsmProjectDetail, service string) *dsmContainerDetailed {
	if detail == nil {
		return nil
	}
	for i := range detail.Containers {
		if detail.Containers[i].Config.Labels["com.docker.compose.service"] == service {
			return &detail.Containers[i]
		}
	}
	if len(detail.Containers) == 1 {
		return &detail.Containers[0]
	}
	return nil
}

// findStandaloneContainer 按命令行 Compose 标签（优先）或容器名（AppName / ServiceName）查找非 DSM Project 容器。
func findStandaloneContainer(list []dsmContainerListItem, req platform.UpdateRequest) *dsmContainerListItem {
	// 多服务 CLI Compose 项目优先按 project+service 标签精确匹配，避免主服务与项目同名时误命中其他服务容器
	if req.AppName != "" && req.ServiceName != "" && (req.Source == platform.SourceCompose || req.ServiceName != "main") {
		for i := range list {
			if strings.EqualFold(list[i].Label("com.docker.compose.project"), req.AppName) &&
				list[i].Label("com.docker.compose.service") == req.ServiceName {
				return &list[i]
			}
		}
	}
	wants := []string{req.AppName, req.ServiceName}
	if req.Source == platform.SourceCompose && req.ServiceName != "" && req.ServiceName != "main" {
		// 明确指向 Compose 子服务时，不回退仅按项目名 AppName 匹配，防止命中同名主容器
		wants = []string{req.ServiceName}
	}
	for _, want := range wants {
		if want == "" {
			continue
		}
		for i := range list {
			raw := strings.TrimPrefix(strings.TrimSpace(list[i].Name), "/")
			if raw == want || stripComposeRecreateHashPrefix(raw) == want {
				return &list[i]
			}
		}
	}
	return nil
}

func containerImageRef(c dsmContainerListItem) string {
	if c.Image != "" {
		return c.Image
	}
	return c.ImageAlt
}

// normalizeRepo 去掉 Docker Hub 默认前缀，便于比较仓库名。
func normalizeRepo(repo string) string {
	r := strings.ToLower(strings.TrimSpace(repo))
	for _, p := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		r = strings.TrimPrefix(r, p)
	}
	return strings.TrimPrefix(r, "library/")
}

func normalizeDSMDigest(d string) string {
	d = strings.TrimSpace(d)
	if d == "" || strings.Contains(d, ":") {
		return d
	}
	if len(d) == 64 {
		return "sha256:" + strings.ToLower(d)
	}
	return d
}

func normalizeDSMImageID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	return strings.TrimPrefix(id, "sha256:")
}

// GetProjectCompose 读取群晖 DSM 项目（或 SSH/本机 Compose 项目）的当前 compose.yaml 内容。
func (a *Adapter) GetProjectCompose(ctx context.Context, project *platform.ProjectInfo) (string, error) {
	if a.dock != nil {
		if content, err := a.dock.GetProjectCompose(ctx, project); err == nil {
			return content, nil
		} else if a.dsmCli == nil || project == nil || project.DSMProjectID == "" {
			return "", err
		}
	}
	if a.dsmCli == nil {
		return "", i18n.NewHostError("dsm.not_configured", nil)
	}
	if project == nil || strings.TrimSpace(project.DSMProjectID) == "" {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	detail, err := a.dsmCli.GetProject(ctx, project.DSMProjectID)
	if err != nil {
		return "", err
	}
	return detail.Content, nil
}

// InspectProjectComposeServices 返回群晖项目当前的组合生效服务名集合与附加覆盖文件保留服务名集合。
func (a *Adapter) InspectProjectComposeServices(ctx context.Context, project *platform.ProjectInfo) (*platform.ComposeServiceSetSummary, error) {
	if a.dock != nil {
		if sum, err := a.dock.InspectProjectComposeServices(ctx, project); err == nil {
			return sum, nil
		} else if a.dsmCli == nil || project == nil || project.DSMProjectID == "" {
			return nil, err
		}
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	if project == nil || strings.TrimSpace(project.DSMProjectID) == "" {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	detail, err := a.dsmCli.GetProject(ctx, project.DSMProjectID)
	if err != nil {
		return nil, err
	}
	yamlSvcs, _ := docker.ParseComposeServiceNames(detail.Content)
	seen := make(map[string]bool, len(yamlSvcs)+len(detail.Containers))
	var effective []string
	for _, s := range yamlSvcs {
		if s != "" && !seen[s] {
			seen[s] = true
			effective = append(effective, s)
		}
	}
	for _, c := range detail.Containers {
		svc := strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])
		if svc != "" && !seen[svc] {
			seen[svc] = true
			effective = append(effective, svc)
		}
	}
	return &platform.ComposeServiceSetSummary{
		EffectiveServices: effective,
	}, nil
}

// InspectProjectComposeEdit 在群晖 SSH 模式下复用 Docker 适配器的文件权限预检与运行容器反推能力；纯 DSM API 模式直接读取套件 Project 配置。
func (a *Adapter) InspectProjectComposeEdit(ctx context.Context, appName string, project *platform.ProjectInfo) (*platform.ProjectComposeInspection, error) {
	if a.dock != nil {
		if project == nil || strings.TrimSpace(project.DSMProjectID) == "" {
			return a.dock.InspectProjectComposeEdit(ctx, appName, project)
		}
		if res, err := a.dock.InspectProjectComposeEdit(ctx, appName, project); err == nil {
			return res, nil
		}
	}
	content, err := a.GetProjectCompose(ctx, project)
	if err != nil {
		return nil, err
	}
	projName := appName
	composePath := ""
	if project != nil {
		if strings.TrimSpace(project.Name) != "" {
			projName = strings.TrimSpace(project.Name)
		}
		if len(project.ConfigFiles) > 0 {
			composePath = project.ConfigFiles[0]
		} else if project.WorkingDir != "" {
			composePath = strings.TrimRight(project.WorkingDir, "/") + "/compose.yaml"
		}
	}
	var eff []string
	if sum, sErr := a.InspectProjectComposeServices(ctx, project); sErr == nil && sum != nil {
		eff = sum.EffectiveServices
	}
	var envPath, envContent string
	if project != nil && strings.TrimSpace(project.WorkingDir) != "" {
		envPath, envContent = a.resolveDSMProjectEnvFileAndContent(ctx, project.WorkingDir)
	} else if composePath != "" {
		envPath, envContent = a.resolveDSMProjectEnvFileAndContent(ctx, strings.TrimSuffix(composePath, "/"+strings.TrimPrefix(composePath[strings.LastIndex(composePath, "/")+1:], "")))
	}
	return &platform.ProjectComposeInspection{
		ComposePath:       composePath,
		ProjectName:       projName,
		Content:           content,
		EnvPath:           envPath,
		EnvContent:        envContent,
		OrigWritable:      true,
		EffectiveServices: eff,
	}, nil
}

func (a *Adapter) ListComposeHostDirs(ctx context.Context, dirPath string) (*platform.ComposeHostDirList, error) {
	if a.dock != nil {
		return a.dock.ListComposeHostDirs(ctx, dirPath)
	}
	return a.listDSMHostDirsViaFileStation(ctx, dirPath)
}

func (a *Adapter) CreateComposeHostDir(ctx context.Context, parentDir, name string) (string, error) {
	if a.dock != nil {
		return a.dock.CreateComposeHostDir(ctx, parentDir, name)
	}
	return a.createDSMHostDirViaFileStation(ctx, parentDir, name)
}

func (a *Adapter) CheckComposeSaveDir(ctx context.Context, appName string, project *platform.ProjectInfo, dirPath, subFolder string) (*platform.ComposeDirCheckResult, error) {
	if a.dock != nil {
		return a.dock.CheckComposeSaveDir(ctx, appName, project, dirPath, subFolder)
	}
	return a.checkDSMComposeSaveDirViaFileStation(ctx, appName, project, dirPath, subFolder)
}

// UpdateProjectCompose 按新版完整 YAML 更新群晖项目：校验 services、备份原配置、写入新版 YAML 并流式执行 build_stream 拉取与重建；
// 若移除了原有服务但未确认则直接拒绝，失败自动写回原 YAML 并恢复（附录 D.4 / 附录 E.1）。
func (a *Adapter) UpdateProjectCompose(
	ctx context.Context,
	appName string,
	project *platform.ProjectInfo,
	newYAML string,
	onProgress func(platform.PullProgress),
) error {
	return a.UpdateProjectComposeWithOptions(ctx, appName, project, newYAML, platform.ComposeUpdateOptions{}, onProgress)
}

// UpdateProjectComposeWithOptions 支持确认移除旧服务并在构建成功后确保旧容器停止移除及按需清理旧镜像。
func (a *Adapter) UpdateProjectComposeWithOptions(
	ctx context.Context,
	appName string,
	project *platform.ProjectInfo,
	newYAML string,
	opts platform.ComposeUpdateOptions,
	onProgress func(platform.PullProgress),
) error {
	if a.dock != nil {
		err := a.dock.UpdateProjectComposeWithOptions(ctx, appName, project, newYAML, opts, onProgress)
		if err == nil {
			a.invalidateProjectCache()
		}
		return err
	}
	if a.dsmCli == nil {
		return &platform.UpdateError{Code: "recreate_failed", Message: biErr(i18n.NewHostError("dsm.not_configured", nil))}
	}
	if project == nil || strings.TrimSpace(project.DSMProjectID) == "" {
		return i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	if _, err := docker.ValidateComposeYAML(newYAML); err != nil {
		return err
	}
	newSvcs, err := docker.ParseComposeServiceNames(newYAML)
	if err != nil {
		return err
	}

	detail, err := a.dsmCli.GetProject(ctx, project.DSMProjectID)
	if err != nil {
		return &platform.UpdateError{Code: "recreate_failed", Message: biErr(err)}
	}
	if detail.IsPackage || strings.HasPrefix(strings.TrimSpace(detail.Path), "/var/packages/") {
		return &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: bi("群晖套件中心托管的项目受只读保护", "This project is managed by Synology Package Center and is read-only"),
		}
	}
	for _, dc := range detail.Containers {
		if dc.Config.Labels["dkstore.self"] == "true" {
			return &platform.UpdateError{
				Code:    "vendor_managed_readonly",
				Message: bi("包含 DKStore 自身容器的项目受保护，不支持直接覆盖项目配置", "Projects containing the DKStore self container are protected and cannot be overwritten directly"),
			}
		}
	}
	beforeYAML := detail.Content
	beforeRunningSvcs := make(map[string]bool, len(detail.Containers))
	for _, dc := range detail.Containers {
		if dsmDetailedIsRunning(dc) {
			if sn := strings.TrimSpace(dc.Config.Labels["com.docker.compose.service"]); sn != "" {
				beforeRunningSvcs[sn] = true
			}
		}
	}

	beforeSet := make(map[string]bool)
	var effectiveBefore []string
	if origSvcs, pErr := docker.ParseComposeServiceNames(beforeYAML); pErr == nil {
		for _, s := range origSvcs {
			if s != "" && !beforeSet[s] {
				beforeSet[s] = true
				effectiveBefore = append(effectiveBefore, s)
			}
		}
	}
	for _, c := range detail.Containers {
		svc := strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])
		if svc != "" && !beforeSet[svc] {
			beforeSet[svc] = true
			effectiveBefore = append(effectiveBefore, svc)
		}
	}

	newSet := make(map[string]bool, len(newSvcs))
	var addedSvcs []string
	for _, s := range newSvcs {
		newSet[s] = true
		if !beforeSet[s] {
			addedSvcs = append(addedSvcs, s)
		}
	}
	var removedSvcs []string
	removedSet := make(map[string]bool)
	for _, s := range effectiveBefore {
		if !newSet[s] {
			removedSet[s] = true
			removedSvcs = append(removedSvcs, s)
		}
	}
	if len(removedSvcs) > 0 && !opts.ConfirmRemoveServices {
		return &platform.ComposeServicesRemovedError{
			RemovedServices: removedSvcs,
			AddedServices:   addedSvcs,
		}
	}

	var removedImages []string
	var removalPreview *platform.DeleteAppPreview
	preRemovedContainers := make(map[string]bool)
	seenRemovedImg := make(map[string]bool)
	addRemovedImg := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || strings.Contains(ref, "$") || strings.HasSuffix(ref, ":") || strings.HasSuffix(ref, "@") {
			return
		}
		if !seenRemovedImg[ref] {
			seenRemovedImg[ref] = true
			removedImages = append(removedImages, ref)
		}
	}
	if len(removedSvcs) > 0 {
		for _, c := range detail.Containers {
			if removedSet[strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])] {
				addRemovedImg(c.Config.Image)
				if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
					preRemovedContainers[n] = dsmDetailedIsRunning(c)
				}
			}
		}
		var beforeEnv map[string]string
		if strings.TrimSpace(detail.Path) != "" && strings.Contains(beforeYAML, "$") {
			_, beforeEnvStr := a.resolveDSMProjectEnvFileAndContent(ctx, detail.Path)
			if beforeEnvStr != "" {
				beforeEnv = docker.ParseDotEnv([]byte(beforeEnvStr))
			}
		}
		for svc, img := range parseServicesFromComposeYAMLWithEnv(beforeYAML, beforeEnv) {
			if removedSet[svc] {
				addRemovedImg(img)
			}
		}
		if len(opts.DeleteRemovedFileIDs) > 0 {
			removalPreview, _ = a.PreviewComposeServiceRemoval(ctx, platform.ComposeRemovalPreviewRequest{
				AppName:         appName,
				Source:          platform.SourceDSMProject,
				Project:         project,
				NewYAML:         newYAML,
				EnvPath:         opts.EnvPath,
				EnvContent:      opts.EnvContent,
				RemovedServices: removedSvcs,
			})
		}
	}

	emit := func(p platform.PullProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Prechecking DSM project compose update",
		Percent:    0,
		LogChunk:   fmt.Sprintf("==> Preparing DSM Project %s compose configuration update...\r\n", project.Name),
	})

	envBackup, envErr := a.writeDSMProjectEnvWithBackup(ctx, detail.Path, opts.EnvPath, opts.EnvContent)
	if envErr != nil {
		return &platform.UpdateError{Code: "recreate_failed", Message: biErr(envErr)}
	}
	var curEnvBytes []byte
	if opts.EnvContent != nil {
		curEnvBytes = []byte(*opts.EnvContent)
	} else if strings.TrimSpace(detail.Path) != "" {
		_, curEnvStr := a.resolveDSMProjectEnvFileAndContent(ctx, detail.Path)
		curEnvBytes = []byte(curEnvStr)
	}

	parser := platform.NewComposeStreamParserWithSizes(opts.LayerSizes)
	emit(platform.PullProgress{
		Phase:      "pulling",
		StatusText: "Updating DSM project compose.yaml & streaming Docker Compose build",
		Percent:    0,
		LogChunk:   "Writing updated compose.yaml and starting native Docker Compose build_stream...\r\n",
	})
	if len(opts.RegistryAuths) > 0 {
		_ = a.prePullDSMProjectAuthenticatedImages(ctx, newYAML, curEnvBytes, opts.RegistryAuths, onProgress)
	}
	var (
		stopChangedBeforeBuild func()
		stoppedContainers      []string
	)
	if a.dsmProjectImagesAllLocal(ctx, newYAML, curEnvBytes) {
		envChanged := envBackup != nil && envBackup.wrote
		changedSvcs := changedDSMComposeServices(beforeYAML, newYAML, envChanged)
		var toStop []string
		seenStop := make(map[string]bool)
		for _, dc := range detail.Containers {
			if !dsmDetailedIsRunning(dc) {
				continue
			}
			sn := strings.TrimSpace(dc.Config.Labels["com.docker.compose.service"])
			if sn == "" || !changedSvcs[sn] {
				continue
			}
			if cName := strings.TrimPrefix(strings.TrimSpace(dc.Name), "/"); cName != "" && !seenStop[cName] {
				seenStop[cName] = true
				toStop = append(toStop, cName)
			}
		}
		if len(toStop) > 0 {
			stopChangedBeforeBuild = func() {
				for _, cName := range toStop {
					emit(platform.PullProgress{
						Phase:      "recreating",
						StatusText: "Stopping old container gracefully via DSM WebAPI",
						Percent:    88,
						LogChunk:   fmt.Sprintf("Stopping old container %s via DSM WebAPI before rebuild...\r\n", cName),
					})
					if sErr := a.dsmCli.StopContainer(ctx, cName); sErr == nil {
						stoppedContainers = append(stoppedContainers, cName)
					}
				}
			}
		}
	}
	streamChunk := func(chunk string) {
		emit(parser.Feed(chunk))
	}
	buildErr := a.dsmCli.UpdateAndBuildProjectStreamWithBeforeBuild(ctx, project.DSMProjectID, newYAML, stopChangedBeforeBuild, streamChunk)
	if buildErr != nil && len(opts.RegistryAuths) > 0 && isRegistryAuthStreamErr(buildErr) {
		if pErr := a.prePullDSMProjectAuthenticatedImages(ctx, newYAML, curEnvBytes, opts.RegistryAuths, onProgress); pErr == nil {
			buildErr = a.dsmCli.buildProjectWithStream(ctx, project.DSMProjectID, streamChunk)
		}
	}
	if buildErr != nil && isInvalidVolumeMountPathErr(buildErr) && !docker.ComposeHasInvalidVolumeTarget([]byte(newYAML)) {
		if a.removeLegacyInvalidVolumeContainers(ctx, detail, "", emit) {
			buildErr = a.dsmCli.buildProjectWithStream(ctx, project.DSMProjectID, streamChunk)
		}
	}
	// NOTE: build_stream 已成功时不因事后单次 GetProject 元数据延迟或 profiles 空容器触发破坏性回滚。
	if buildErr != nil {
		envCtx, envCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		a.rollbackDSMProjectEnv(envCtx, envBackup)
		envCancel()
		var pbe *ProjectBuildError
		restoreNote := ""
		rebuiltOK := false
		if !errors.As(buildErr, &pbe) || pbe.YAMLWritten {
			restoreNote, rebuiltOK = a.restoreProjectYAMLWithStatus(ctx, project.DSMProjectID, beforeYAML)
			if rebuiltOK {
				a.enforceDSMProjectRunningServices(ctx, project.DSMProjectID, beforeRunningSvcs)
			}
		}
		if !rebuiltOK && len(stoppedContainers) > 0 {
			startCtx, startCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			for _, cName := range stoppedContainers {
				_ = a.dsmCli.StartContainer(startCtx, cName)
			}
			startCancel()
		}
		return &platform.UpdateError{
			Code:    "recreate_failed",
			Message: biErr(buildErr) + restoreNote,
		}
	}
	parser.FlushEmit(emit)

	if opts.StartAfter != nil && !*opts.StartAfter {
		if len(beforeRunningSvcs) == 0 {
			_ = a.dsmCli.StopProject(ctx, project.DSMProjectID)
		} else if afterDet, gErr := a.dsmCli.GetProject(ctx, project.DSMProjectID); gErr == nil && afterDet != nil {
			for _, dc := range afterDet.Containers {
				sn := strings.TrimSpace(dc.Config.Labels["com.docker.compose.service"])
				cName := strings.TrimPrefix(dc.Name, "/")
				nowRun := dsmDetailedIsRunning(dc)
				if cName != "" && nowRun && !beforeRunningSvcs[sn] {
					_ = a.dsmCli.StopContainer(ctx, cName)
				}
			}
		}
	}

	if len(removedSvcs) > 0 && opts.ConfirmRemoveServices {
		projName := strings.TrimSpace(project.Name)
		if projName == "" {
			projName = strings.TrimSpace(detail.Name)
		}
		if projName == "" {
			projName = strings.TrimSpace(appName)
		}
		a.cleanupRemovedDSMProjectContainers(ctx, project.DSMProjectID, projName, removedSet, preRemovedContainers)
		if removalPreview != nil && len(opts.DeleteRemovedFileIDs) > 0 {
			spWork, realWork, ok := a.dsmCli.resolveDSMSharePath(ctx, detail.Path)
			if !ok {
				realWork = platform.NormalizeHostPath(detail.Path)
			}
			a.executeDSMServiceRemovalCleanup(ctx, project.DSMProjectID, projName, spWork, realWork, removalPreview, opts.DeleteRemovedFileIDs)
		}
		if opts.DeleteRemovedImages {
			for _, imgRef := range removedImages {
				_ = a.dsmCli.DeleteImage(ctx, imgRef)
			}
		}
	}
	a.invalidateProjectCache()

	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "Compose project updated",
		Percent:    100,
		LogChunk:   "Compose project build_stream completed.\r\n",
	})
	return nil
}

func (a *Adapter) cleanupRemovedDSMProjectContainers(ctx context.Context, projectID, projName string, removedSet map[string]bool, preCollected map[string]bool) {
	if a.dsmCli == nil || len(removedSet) == 0 {
		return
	}
	targetNames := make(map[string]bool, len(preCollected))
	for k, v := range preCollected {
		if k != "" {
			targetNames[k] = v
		}
	}
	if afterDetail, err := a.dsmCli.GetProject(ctx, projectID); err == nil && afterDetail != nil {
		for _, c := range afterDetail.Containers {
			if removedSet[strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])] {
				if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
					targetNames[n] = c.State.Running || strings.EqualFold(c.State.Status, "running")
				}
			}
		}
	}
	normProj := docker.NormalizeComposeProjectPrefix(projName)
	if list, err := a.dsmCli.ListContainers(ctx); err == nil {
		for _, c := range list {
			if matchesDSMLifecycleProject(strings.TrimSpace(c.Label("com.docker.compose.project")), projName, normProj) &&
				removedSet[strings.TrimSpace(c.Label("com.docker.compose.service"))] {
				if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
					running := c.IsRunning()
					if prev, exists := targetNames[n]; !exists || running {
						targetNames[n] = prev || running
					}
				}
			}
		}
	}
	for cName, running := range targetNames {
		if running {
			_ = a.dsmCli.StopContainer(ctx, cName)
		}
		if err := a.dsmCli.DeleteContainer(ctx, cName); err != nil {
			_ = a.dsmCli.DeleteContainerForce(ctx, cName)
		}
	}
}

// findImageID 在 DSM 镜像列表中查找 repo:tag 对应的镜像 ID（两趟匹配：先严格匹配完整域名，未命中再回退剥离前缀，避免同名 Docker Hub 镜像串号）。
func findImageID(imgs []dsmImageListItem, repo, tag string) string {
	want := normalizeRepo(repo)
	for _, img := range imgs {
		if normalizeRepo(img.Repository) != want {
			continue
		}
		for _, t := range img.Tags {
			if t == tag {
				return img.ID
			}
		}
	}
	_, stripped := splitDSMRegistryAndRepo(repo)
	wantStripped := normalizeRepo(stripped)
	if wantStripped == "" || wantStripped == want {
		return ""
	}
	for _, img := range imgs {
		if normalizeRepo(img.Repository) != wantStripped {
			continue
		}
		for _, t := range img.Tags {
			if t == tag {
				return img.ID
			}
		}
	}
	return ""
}

func sameImageID(a, b string) bool {
	a = strings.TrimPrefix(strings.TrimSpace(a), "sha256:")
	b = strings.TrimPrefix(strings.TrimSpace(b), "sha256:")
	return a != "" && a == b
}

// imageSwitched 判断容器镜像是否已切换为新拉取的镜像：优先与期望镜像 ID 比对，取不到期望值时要求与旧镜像不同。
func imageSwitched(current, expected, old string) bool {
	if current == "" {
		return false
	}
	if expected != "" {
		return sameImageID(current, expected)
	}
	if old == "" {
		return true
	}
	return !sameImageID(current, old)
}

func shortID(id string) string {
	s := strings.TrimPrefix(id, "sha256:")
	if s == "" {
		return "-"
	}
	if len(s) > 12 {
		s = s[:12]
	}
	return s
}

// Probe 探测群晖 DSM 版本、Docker 引擎信息及原生 Project 发现能力。
func (a *Adapter) Probe(ctx context.Context) (*platform.HostInfo, error) {
	if a.dock == nil {
		if a.dsmCli == nil {
			return nil, i18n.NewHostError("dsm.not_configured", nil)
		}
		if _, err := a.dsmCli.currentSID(ctx); err != nil {
			return nil, err
		}
		ver := "DSM (WebAPI)"
		// Arch 取不到时保持为空（未知），不再默认 amd64；下游需按“未知架构”跳过平台级比对。
		arch := ""
		if sysInfo, err := a.dsmCli.GetDSMInfo(ctx); err == nil && sysInfo != nil {
			arch = sysInfo.Arch
			if sysInfo.VersionString != "" {
				ver = sysInfo.VersionString
				if sysInfo.Model != "" {
					ver = fmt.Sprintf("%s (%s)", sysInfo.VersionString, sysInfo.Model)
				}
			}
		}
		if _, err := a.dsmCli.ListProjects(ctx); err != nil {
			var de *DSMError
			if errors.As(err, &de) {
				return nil, i18n.NewHostError("dsm.no_container_mgr", err)
			}
			return nil, err
		}
		dkVer := a.dsmCli.GetDockerVersion(ctx)
		if dkVer == "" {
			dkVer = "Container Manager (DSM WebAPI)"
		}
		return &platform.HostInfo{
			OS:              "linux",
			Arch:            arch,
			DockerVersion:   dkVer,
			PlatformVersion: ver,
			Capabilities: platform.Capabilities{
				Discover:            true,
				CheckUpdate:         true,
				NativeProjects:      true,
				PullImage:           true,
				UpdateSingleService: true,
				UpdateWholeProject:  true,
				NativeManagerSync:   true,
				Rollback:            true,
			},
		}, nil
	}

	info, err := a.dock.Probe(ctx)
	if err != nil {
		return nil, err
	}
	if ver := a.readDSMVersion(ctx); ver != "" {
		info.PlatformVersion = ver
	}
	if projs, err := a.listDSMProjects(ctx); err == nil && projs != nil {
		info.Capabilities.NativeProjects = true
		info.Capabilities.NativeManagerSync = true
	}
	return info, nil
}

func indexDSMProjects(projs []dsmProject) (byPath, byName map[string]dsmProject) {
	byPath = make(map[string]dsmProject, len(projs))
	byName = make(map[string]dsmProject, len(projs))
	for _, p := range projs {
		if p.Path != "" {
			byPath[strings.TrimRight(p.Path, "/")] = p
		}
		if p.Name != "" {
			byName[strings.ToLower(p.Name)] = p
		}
	}
	return byPath, byName
}

func matchDSMProject(byPath, byName map[string]dsmProject, workingDir, name string) *dsmProject {
	if cleanDir := strings.TrimRight(strings.TrimSpace(workingDir), "/"); cleanDir != "" {
		if p, ok := byPath[cleanDir]; ok {
			return &p
		}
	}
	if cleanName := strings.ToLower(strings.TrimSpace(name)); cleanName != "" {
		if p, ok := byName[cleanName]; ok {
			return &p
		}
	}
	return nil
}

// ListApps 列出群晖主机上的所有容器、Compose 项目，并叠加 Container Manager 原生项目与套件归属信息。
func (a *Adapter) ListApps(ctx context.Context) ([]platform.App, error) {
	if a.dock == nil {
		return a.listAppsViaDSMAPI(ctx)
	}

	apps, err := a.dock.ListApps(ctx)
	if err != nil {
		return nil, err
	}

	projs, _ := a.listDSMProjectsCached(ctx)
	byPath, byName := indexDSMProjects(projs)

	for i := range apps {
		app := &apps[i]
		if app.Project != nil && strings.HasPrefix(app.Project.WorkingDir, "/var/packages/") {
			app.Source = platform.SourceVendorManaged
		}
		if app.Source != platform.SourceCompose {
			continue
		}
		var workDir, projName string
		if app.Project != nil {
			workDir = app.Project.WorkingDir
			projName = app.Project.Name
		}
		if projName == "" {
			projName = app.Name
		}
		matched := matchDSMProject(byPath, byName, workDir, projName)
		if matched != nil {
			if matched.IsPackage || strings.HasPrefix(matched.Path, "/var/packages/") {
				app.Source = platform.SourceVendorManaged
			} else {
				app.Source = platform.SourceDSMProject
			}
			if app.Project == nil {
				app.Project = &platform.ProjectInfo{
					Name:       matched.Name,
					WorkingDir: matched.Path,
				}
			}
			app.Project.DSMProjectID = matched.ID
			if app.Project.WorkingDir == "" {
				app.Project.WorkingDir = matched.Path
			}
			// 将 app.Key 升级为 dsm_project 前缀，与实施文档 §2.2 及 ListRuntimeAppsWithOptions 保持一致
			if app.Source == platform.SourceDSMProject {
				oldKey := app.Key
				newKey := fmt.Sprintf("%s/dsm_project/%s", a.hostID, app.Name)
				app.Key = newKey
				for j := range app.Services {
					app.Services[j].Key = strings.Replace(app.Services[j].Key, oldKey+"/", newKey+"/", 1)
				}
			}
		}
	}

	return apps, nil
}

func (a *Adapter) listAppsViaDSMAPI(ctx context.Context) ([]platform.App, error) {
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	projs, err := a.dsmCli.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	containers, err := a.dsmCli.ListContainers(ctx)
	if err != nil {
		return nil, err
	}
	a.ensureContainerPortsCached(ctx, containers)
	images, _ := a.dsmCli.ListImages(ctx)
	digestByRepoTag := make(map[string]string, len(images)*2)
	digestByImageID := make(map[string]string, len(images))
	for _, img := range images {
		normDig := normalizeDSMDigest(img.Digest)
		if normDig == "" {
			continue
		}
		if idKey := normalizeDSMImageID(img.ID); idKey != "" {
			digestByImageID[idKey] = normDig
		}
		if len(img.Tags) == 0 {
			continue
		}
		normImgRepo := normalizeRepo(img.Repository)
		for _, t := range img.Tags {
			t = strings.TrimSpace(t)
			if t == "" || t == "<none>" {
				continue
			}
			digestByRepoTag[strings.ToLower(strings.TrimSpace(img.Repository))+":"+t] = normDig
			if normImgRepo != "" {
				digestByRepoTag[normImgRepo+":"+t] = normDig
			}
		}
	}
	lookupDigests := func(imgRef, imageID string) []string {
		repo, tag := splitDSMRepoTag(imgRef)
		var d string
		if idKey := normalizeDSMImageID(imageID); idKey != "" {
			d = digestByImageID[idKey]
		}
		if d == "" {
			for _, cand := range []string{
				strings.ToLower(strings.TrimSpace(imgRef)),
				strings.ToLower(strings.TrimSpace(repo)) + ":" + tag,
				normalizeRepo(repo) + ":" + tag,
			} {
				if cand != "" {
					if v := digestByRepoTag[cand]; v != "" {
						d = v
						break
					}
				}
			}
		}
		if d == "" {
			return nil
		}
		baseRepo := repo
		if baseRepo == "" {
			baseRepo = imgRef
		}
		return []string{baseRepo + "@" + d}
	}

	claimedContainers := make(map[string]bool)
	markClaimed := func(id, rawName string) {
		if id = strings.TrimSpace(id); id != "" {
			claimedContainers[id] = true
			if sid := shortID(id); sid != "-" {
				claimedContainers[sid] = true
			}
		}
		if n := strings.TrimPrefix(strings.TrimSpace(rawName), "/"); n != "" {
			claimedContainers["name:"+strings.ToLower(n)] = true
			if stripped := stripTwelveHexRebuildPrefix(n); stripped != "" {
				claimedContainers["name:"+strings.ToLower(stripped)] = true
			}
		}
	}
	isClaimed := func(c dsmContainerListItem) bool {
		if c.ID != "" && (claimedContainers[c.ID] || claimedContainers[shortID(c.ID)]) {
			return true
		}
		if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
			if claimedContainers["name:"+strings.ToLower(n)] {
				return true
			}
			if stripped := stripTwelveHexRebuildPrefix(n); stripped != "" && claimedContainers["name:"+strings.ToLower(stripped)] {
				return true
			}
		}
		return false
	}
	listByID := make(map[string]dsmContainerListItem, len(containers)*2)
	listByName := make(map[string]dsmContainerListItem, len(containers)*2)
	for _, c := range containers {
		if c.ID != "" {
			listByID[c.ID] = c
			if sid := shortID(c.ID); sid != "-" {
				listByID[sid] = c
			}
		}
		if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
			listByName[strings.ToLower(n)] = c
			if stripped := stripTwelveHexRebuildPrefix(n); stripped != "" {
				if _, exists := listByName[strings.ToLower(stripped)]; !exists {
					listByName[strings.ToLower(stripped)] = c
				}
			}
		}
	}
	var apps []platform.App

	for _, p := range projs {
		detail, err := a.dsmCli.GetProject(ctx, p.ID)
		if err != nil {
			// NOTE: 真实群晖环境中目录被删除或异常的项目会导致 SYNO.Docker.Project.get 返回 2105，
			// 单项目失败必须跳过，严禁中止整机扫描（否则会把整台群晖误标为离线）。
			continue
		}
		for _, cid := range detail.ContainerIDs {
			markClaimed(cid, "")
		}

		src := platform.SourceDSMProject
		appKeyPrefix := "dsm_project"
		if detail.IsPackage || strings.HasPrefix(detail.Path, "/var/packages/") {
			src = platform.SourceVendorManaged
			appKeyPrefix = "compose"
		}
		appKey := fmt.Sprintf("%s/%s/%s", a.hostID, appKeyPrefix, detail.Name)
		cfgFile := strings.TrimRight(detail.Path, "/") + "/compose.yaml"

		svcMap := make(map[string]*platform.Service)
		var svcOrder []string
		isSelfProject := false
		for _, c := range detail.Containers {
			markClaimed(c.ID, c.Name)
			if c.Config.Labels["dkstore.self"] == "true" {
				isSelfProject = true
			}
			svcName := c.Config.Labels["com.docker.compose.service"]
			if svcName == "" {
				svcName = strings.TrimPrefix(c.Name, "/")
			}
			imgRef := c.Config.Image
			if imgRef == "" {
				imgRef = c.Image
			}
			svc, exists := svcMap[svcName]
			var listPtr *dsmContainerListItem
			if li, ok := listByID[c.ID]; ok {
				listPtr = &li
			} else if li, ok := listByID[shortID(c.ID)]; ok {
				listPtr = &li
			} else if n := strings.TrimPrefix(strings.TrimSpace(c.Name), "/"); n != "" {
				if li, ok := listByName[strings.ToLower(n)]; ok {
					listPtr = &li
				}
			}
			cPorts := extractDSMDetailedWebPorts(c, listPtr)
			if len(cPorts) == 0 && listPtr != nil {
				cPorts = a.lookupContainerPorts(*listPtr)
			}
			cState := strings.ToLower(strings.TrimSpace(c.State.Status))
			if strings.HasPrefix(cState, "up") {
				cState = "running"
			}
			if cState == "" && listPtr != nil {
				cState = listPtr.NormalizedState()
			}
			if cState == "" {
				if c.State.Running {
					cState = "running"
				} else {
					cState = "stopped"
				}
			}
			if !exists {
				digests := lookupDigests(imgRef, c.Image)
				svc = &platform.Service{
					Key:         fmt.Sprintf("%s/%s", appKey, svcName),
					Name:        svcName,
					State:       cState,
					ImageRef:    imgRef,
					ImageID:     c.Image,
					RepoDigests: digests,
					Labels:      c.Config.Labels,
					Ports:       cPorts,
				}
				svcMap[svcName] = svc
				svcOrder = append(svcOrder, svcName)
			} else {
				if cState == "running" {
					svc.State = "running"
				}
				if len(cPorts) > 0 {
					svc.Ports = platform.FilterAndSortWebPorts(append(svc.Ports, cPorts...))
				}
			}
			svc.ContainerIDs = append(svc.ContainerIDs, c.ID)
		}

		// 若某个停止的项目当前没有运行容器，但有内联 compose.yaml，从 YAML（结合项目目录 .env）中解析声明的服务与镜像
		if len(svcOrder) == 0 && detail.Content != "" {
			var stoppedEnv map[string]string
			if strings.TrimSpace(detail.Path) != "" {
				realDir := strings.TrimSpace(detail.Path)
				if _, rp, ok := a.dsmCli.resolveDSMSharePath(ctx, realDir); ok && rp != "" {
					realDir = rp
				}
				stoppedEnv, _, _ = a.inspectDSMProjectEnvFiles(ctx, realDir)
			}
			parsedSvcs := parseServicesFromComposeYAMLWithEnv(detail.Content, stoppedEnv)
			if validImgs, vErr := docker.ValidateComposeYAML(detail.Content); vErr == nil && len(validImgs) > 0 {
				parsedSvcs = make(map[string]string, len(validImgs))
				for sName, rawImg := range validImgs {
					expanded := strings.TrimSpace(docker.ExpandEnv(rawImg, stoppedEnv))
					if expanded != "" && !strings.Contains(expanded, "$") && !strings.HasSuffix(expanded, ":") && !strings.HasSuffix(expanded, "@") {
						parsedSvcs[sName] = expanded
					} else {
						parsedSvcs[sName] = strings.TrimSpace(rawImg)
					}
				}
			}
			for svcName, imgRef := range parsedSvcs {
				svcOrder = append(svcOrder, svcName)
				svcMap[svcName] = &platform.Service{
					Key:         fmt.Sprintf("%s/%s", appKey, svcName),
					Name:        svcName,
					State:       strings.ToLower(detail.Status),
					ImageRef:    imgRef,
					RepoDigests: lookupDigests(imgRef, ""),
				}
			}
			sort.Strings(svcOrder)
		}

		if isSelfProject {
			continue
		}
		services := make([]platform.Service, 0, len(svcOrder))
		for _, name := range svcOrder {
			services = append(services, *svcMap[name])
		}
		apps = append(apps, platform.App{
			Key:    appKey,
			Name:   detail.Name,
			Source: src,
			Project: &platform.ProjectInfo{
				Name:           detail.Name,
				DSMProjectID:   detail.ID,
				WorkingDir:     detail.Path,
				ConfigFiles:    []string{cfgFile},
				SourceReadable: detail.Content != "",
			},
			Services: services,
		})
	}

	// 将不属于任何 DSM Project 的容器归纳为 CLI Compose 项目（SourceCompose）、套件托管（vendor_managed）或普通独立容器（standalone）
	dsmProjNames := make(map[string]bool, len(apps))
	for _, existing := range apps {
		if existing.Project != nil && existing.Project.DSMProjectID != "" {
			dsmProjNames[strings.ToLower(existing.Name)] = true
		}
	}
	cliComposeApps := make(map[string]*platform.App)
	var cliComposeOrder []string
	for _, c := range containers {
		if isClaimed(c) {
			continue
		}
		if c.Label("dkstore.self") == "true" || isDSMBackupContainerName(c.Name) {
			continue
		}
		name := a.lookupContainerRealName(c)
		if name == "" {
			name = c.ID
		}
		imgRef := c.Image
		if imgRef == "" {
			imgRef = c.ImageAlt
		}
		digests := lookupDigests(imgRef, c.ImageID)
		state := c.NormalizedState()
		if state == "" {
			state = "stopped"
		}
		workDir := strings.TrimSpace(c.Label("com.docker.compose.project.working_dir"))
		isPkg := c.IsPackage || strings.HasPrefix(workDir, "/var/packages/")

		if projName := strings.TrimSpace(c.Label("com.docker.compose.project")); projName != "" {
			// 已在 DSM Project 列表中处理过的同名项目跳过（不与独立容器名称混淆）
			if dsmProjNames[strings.ToLower(projName)] {
				continue
			}
			appKey := fmt.Sprintf("%s/compose/%s", a.hostID, projName)
			app, exists := cliComposeApps[appKey]
			if !exists {
				src := platform.SourceCompose
				if isPkg {
					src = platform.SourceVendorManaged
				}
				var cfgFiles []string
				for _, p := range strings.Split(c.Label("com.docker.compose.project.config_files"), ",") {
					if p = strings.TrimSpace(p); p != "" {
						cfgFiles = append(cfgFiles, p)
					}
				}
				app = &platform.App{
					Key:    appKey,
					Name:   projName,
					Source: src,
					Project: &platform.ProjectInfo{
						Name:           projName,
						WorkingDir:     workDir,
						ConfigFiles:    cfgFiles,
						SourceReadable: false,
					},
				}
				cliComposeApps[appKey] = app
				cliComposeOrder = append(cliComposeOrder, appKey)
			}
			svcName := strings.TrimSpace(c.Label("com.docker.compose.service"))
			if svcName == "" {
				svcName = name
			}
			svcKey := fmt.Sprintf("%s/%s", appKey, svcName)
			cPorts := a.lookupContainerPorts(c)
			merged := false
			for i := range app.Services {
				if app.Services[i].Key == svcKey {
					app.Services[i].ContainerIDs = append(app.Services[i].ContainerIDs, c.ID)
					if state == "running" {
						app.Services[i].State = "running"
					}
					if len(cPorts) > 0 {
						app.Services[i].Ports = platform.FilterAndSortWebPorts(append(app.Services[i].Ports, cPorts...))
					}
					merged = true
					break
				}
			}
			if !merged {
				app.Services = append(app.Services, platform.Service{
					Key:          svcKey,
					Name:         svcName,
					ContainerIDs: []string{c.ID},
					State:        state,
					ImageRef:     imgRef,
					ImageID:      c.ImageID,
					RepoDigests:  digests,
					Labels:       c.EffectiveLabels(),
					Ports:        cPorts,
				})
			}
			continue
		}

		src := platform.SourceStandalone
		if isPkg {
			src = platform.SourceVendorManaged
		}
		appKey := fmt.Sprintf("%s/container/%s", a.hostID, name)
		apps = append(apps, platform.App{
			Key:    appKey,
			Name:   name,
			Source: src,
			Services: []platform.Service{
				{
					Key:          appKey + "/main",
					Name:         name,
					ContainerIDs: []string{c.ID},
					State:        state,
					ImageRef:     imgRef,
					ImageID:      c.ImageID,
					RepoDigests:  digests,
					Labels:       c.EffectiveLabels(),
					Ports:        a.lookupContainerPorts(c),
				},
			},
		})
	}
	for _, k := range cliComposeOrder {
		app := cliComposeApps[k]
		sort.Slice(app.Services, func(i, j int) bool {
			return app.Services[i].Name < app.Services[j].Name
		})
		apps = append(apps, *app)
	}

	return apps, nil
}

func computeDSMStat(st dsmContainerStat) (cpuPct float64, memUsage int64, memLimit int64) {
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
	} else if st.CPU > 0 {
		cpuPct = math.Round(st.CPU*100) / 100
	}
	if st.MemoryStats.Usage > 0 {
		inactive := st.MemoryStats.Stats["inactive_file"]
		if st.MemoryStats.Usage > inactive {
			memUsage = int64(st.MemoryStats.Usage - inactive)
		}
		memLimit = int64(st.MemoryStats.Limit)
	} else {
		memUsage = st.Memory
		memLimit = st.MemoryLimit
	}
	return
}

func parseDSMStartedAt(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "0001-") {
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil && t.Year() > 1970 {
			return t.Unix()
		}
	}
	return 0
}

func (a *Adapter) listDSMProjectsCached(ctx context.Context) ([]dsmProject, error) {
	a.projMu.Lock()
	if a.cachedProjs != nil && time.Since(a.cachedProjsAt) <= 30*time.Second {
		cp := append([]dsmProject(nil), a.cachedProjs...)
		a.projMu.Unlock()
		return cp, nil
	}
	a.projMu.Unlock()

	list, err := a.listDSMProjects(ctx)
	if err == nil {
		a.projMu.Lock()
		a.cachedProjs = append([]dsmProject(nil), list...)
		a.cachedProjsAt = time.Now()
		a.projMu.Unlock()
		return list, nil
	}
	a.projMu.Lock()
	if a.cachedProjs != nil {
		cp := append([]dsmProject(nil), a.cachedProjs...)
		a.projMu.Unlock()
		return cp, nil
	}
	a.projMu.Unlock()
	return nil, err
}

func isDSMBackupContainerName(name string) bool {
	return strings.Contains(strings.TrimPrefix(strings.TrimSpace(name), "/"), "-dkstore-bak-")
}

// ListRuntimeApps 采集群晖主机上全部容器与项目的树状实时运行状态与资源占用。
func (a *Adapter) ListRuntimeApps(ctx context.Context) ([]platform.AppRuntimeTree, error) {
	return a.ListRuntimeAppsWithOptions(ctx, true)
}

// ListRuntimeAppsWithOptions 按需采集群晖主机容器与项目运行树（withStats=false 时跳过资源采样以实现首屏秒开）。
func (a *Adapter) ListRuntimeAppsWithOptions(ctx context.Context, withStats bool) ([]platform.AppRuntimeTree, error) {
	if a.dock == nil {
		return a.listRuntimeAppsViaDSMAPI(ctx, withStats)
	}

	var (
		trees []platform.AppRuntimeTree
		err   error
		projs []dsmProject
		wg    sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		trees, err = a.dock.ListRuntimeAppsWithOptions(ctx, withStats)
	}()
	go func() {
		defer wg.Done()
		projs, _ = a.listDSMProjectsCached(ctx)
	}()
	wg.Wait()
	if err != nil {
		return nil, err
	}

	byPath, byName := indexDSMProjects(projs)

	for i := range trees {
		t := &trees[i]
		if strings.HasPrefix(t.WorkingDir, "/var/packages/") {
			t.Source = platform.SourceVendorManaged
		}
		if t.Source != platform.SourceCompose {
			continue
		}
		if p := matchDSMProject(byPath, byName, t.WorkingDir, t.Name); p != nil {
			if p.IsPackage || strings.HasPrefix(p.Path, "/var/packages/") {
				t.Source = platform.SourceVendorManaged
			} else {
				t.Source = platform.SourceDSMProject
				t.Key = fmt.Sprintf("%s/dsm_project/%s", a.hostID, t.Name)
			}
		}
	}
	return trees, nil
}

func (a *Adapter) collectDSMRuntimeStats(ctx context.Context, initial map[string]dsmContainerStat) map[string]dsmContainerStat {
	if len(initial) == 0 {
		return initial
	}
	now := time.Now()
	needSecondPass := false

	a.statsMu.Lock()
	hasWarmPrev := len(a.prevDSMStats) > 0 && now.Sub(a.prevDSMStatAt) <= 60*time.Second
	if hasWarmPrev {
		for k, cur := range initial {
			if cur.PreCPUStats.SystemCPUUsage == 0 && cur.CPU == 0 {
				if prev, ok := a.prevDSMStats[k]; ok && prev.SystemCPUUsage > 0 && cur.CPUStats.SystemCPUUsage > prev.SystemCPUUsage {
					cur.PreCPUStats = prev
					initial[k] = cur
				}
			}
		}
	} else {
		for _, cur := range initial {
			if cur.PreCPUStats.SystemCPUUsage == 0 && cur.CPU == 0 && cur.CPUStats.SystemCPUUsage > 0 {
				needSecondPass = true
				break
			}
		}
	}
	nextPrev := make(map[string]dsmCPUStats, len(initial))
	for k, cur := range initial {
		if cur.CPUStats.SystemCPUUsage > 0 {
			nextPrev[k] = cur.CPUStats
		}
	}
	a.prevDSMStats = nextPrev
	a.prevDSMStatAt = now
	a.statsMu.Unlock()

	if !needSecondPass || ctx.Err() != nil {
		return initial
	}

	select {
	case <-ctx.Done():
		return initial
	case <-time.After(150 * time.Millisecond):
	}
	stats2, err := a.dsmCli.ContainerStats(ctx)
	if err != nil || len(stats2) == 0 {
		return initial
	}
	now2 := time.Now()
	a.statsMu.Lock()
	nextPrev2 := make(map[string]dsmCPUStats, len(stats2))
	for k, cur := range stats2 {
		if cur.PreCPUStats.SystemCPUUsage == 0 {
			if prev, ok := initial[k]; ok {
				cur.PreCPUStats = prev.CPUStats
				stats2[k] = cur
			}
		}
		if cur.CPUStats.SystemCPUUsage > 0 {
			nextPrev2[k] = cur.CPUStats
		}
	}
	a.prevDSMStats = nextPrev2
	a.prevDSMStatAt = now2
	a.statsMu.Unlock()
	return stats2
}

func (a *Adapter) listRuntimeAppsViaDSMAPI(ctx context.Context, withStats bool) ([]platform.AppRuntimeTree, error) {
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	// 先确保已登录（合并并发登录请求，避免下方并发调用各自触发登录）
	if _, err := a.dsmCli.currentSID(ctx); err != nil {
		return nil, err
	}

	var (
		projs      []dsmProject
		projErr    error
		containers []dsmContainerListItem
		contErr    error
		stats1     map[string]dsmContainerStat
		wg         sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		projs, projErr = a.dsmCli.ListProjects(ctx)
	}()
	go func() {
		defer wg.Done()
		containers, contErr = a.dsmCli.ListContainers(ctx)
	}()
	if withStats {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stats1, _ = a.dsmCli.ContainerStats(ctx)
		}()
	}
	wg.Wait()
	if projErr != nil {
		return nil, projErr
	}
	if contErr != nil {
		return nil, contErr
	}
	a.ensureContainerPortsCached(ctx, containers)

	var statsMap map[string]dsmContainerStat
	if withStats {
		statsMap = a.collectDSMRuntimeStats(ctx, stats1)
	}

	byID := make(map[string]dsmContainerListItem, len(containers)*2)
	byName := make(map[string]dsmContainerListItem, len(containers))
	byProjName := make(map[string][]dsmContainerListItem)
	byWorkDir := make(map[string][]dsmContainerListItem)
	for _, c := range containers {
		if c.ID != "" {
			byID[c.ID] = c
			if sid := shortID(c.ID); sid != "-" {
				byID[sid] = c
			}
		}
		n := strings.TrimPrefix(c.Name, "/")
		if n != "" {
			byName[n] = c
		}
		if pn := strings.ToLower(strings.TrimSpace(c.Label("com.docker.compose.project"))); pn != "" {
			byProjName[pn] = append(byProjName[pn], c)
		}
		if wd := strings.TrimRight(strings.TrimSpace(c.Label("com.docker.compose.project.working_dir")), "/"); wd != "" {
			byWorkDir[wd] = append(byWorkDir[wd], c)
		}
	}

	lookupStat := func(id, name string) (float64, int64, int64) {
		if !withStats {
			return 0, 0, 0
		}
		if st, ok := statsMap[name]; ok {
			return computeDSMStat(st)
		}
		if st, ok := statsMap[id]; ok {
			return computeDSMStat(st)
		}
		return 0, 0, 0
	}

	// 优先直接用 ListProjects + ListContainers 内存关联，仅在列表未命中任何容器时才并发回退 GetProject
	projMatched := make([][]dsmContainerListItem, len(projs))
	var needDetailIdx []int
	for i, p := range projs {
		seenC := make(map[string]bool)
		var matched []dsmContainerListItem
		addItem := func(item dsmContainerListItem) {
			key := item.ID
			if key == "" {
				key = strings.TrimPrefix(item.Name, "/")
			}
			if key == "" || seenC[key] {
				return
			}
			seenC[key] = true
			matched = append(matched, item)
		}
		allIDsFound := len(p.ContainerIDs) > 0
		for _, cid := range p.ContainerIDs {
			if item, ok := byID[cid]; ok {
				addItem(item)
			} else if item, ok := byID[shortID(cid)]; ok {
				addItem(item)
			} else {
				allIDsFound = false
			}
		}
		if cleanPath := strings.TrimRight(strings.TrimSpace(p.Path), "/"); cleanPath != "" {
			for _, item := range byWorkDir[cleanPath] {
				addItem(item)
			}
		}
		if p.Name != "" {
			for _, item := range byProjName[strings.ToLower(p.Name)] {
				addItem(item)
			}
		}
		projMatched[i] = matched
		if len(matched) == 0 || !allIDsFound {
			if len(p.ContainerIDs) > 0 || strings.EqualFold(p.Status, "RUNNING") || len(matched) == 0 {
				needDetailIdx = append(needDetailIdx, i)
			}
		}
	}

	details := make([]*dsmProjectDetail, len(projs))
	if len(needDetailIdx) > 0 {
		sem := make(chan struct{}, 6)
		var dwg sync.WaitGroup
		for _, idx := range needDetailIdx {
			dwg.Add(1)
			go func(i int, pid string) {
				defer dwg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				if d, err := a.dsmCli.GetProject(ctx, pid); err == nil {
					details[i] = d
				}
			}(idx, projs[idx].ID)
		}
		dwg.Wait()
	}

	claimed := make(map[string]bool)
	var out []platform.AppRuntimeTree

	buildStatFromListItem := func(c dsmContainerListItem) (platform.ContainerRuntimeStat, string, float64, int64) {
		cName := a.lookupContainerRealName(c)
		if cName == "" {
			cName = shortID(c.ID)
		}
		state := c.NormalizedState()
		if state == "" {
			state = "stopped"
		}
		var cpu float64
		var memU, memL int64
		if state == "running" {
			cpu, memU, memL = lookupStat(c.ID, cName)
		}
		health := strings.ToLower(strings.TrimSpace(c.State.Health.Status))
		hStreak, hCode, hLog := platform.ExtractUnhealthySummary(health, c.State.Health.FailingStreak, c.State.Health.Log)
		return platform.ContainerRuntimeStat{
			ID:                  shortID(c.ID),
			Name:                cName,
			Service:             strings.TrimSpace(c.Label("com.docker.compose.service")),
			Image:               containerImageRef(c),
			CustomIcon:          pickDSMCustomIcon(c.EffectiveLabels()),
			State:               state,
			Health:              health,
			HealthFailingStreak: hStreak,
			HealthExitCode:      hCode,
			HealthLog:           hLog,
			Uptime:              c.UpStatus,
			StartedAt:           parseDSMStartedAt(c.State.StartedAt),
			CPUPercent:          cpu,
			MemUsage:            memU,
			MemLimit:            memL,
			Ports:               a.lookupContainerPorts(c),
		}, state, cpu, memU
	}

	for i, p := range projs {
		for _, cid := range p.ContainerIDs {
			claimed[cid] = true
			if sid := shortID(cid); sid != "-" {
				claimed[sid] = true
			}
		}

		detail := details[i]
		pName := p.Name
		pPath := p.Path
		isPkg := p.IsPackage
		if detail != nil {
			if detail.Name != "" {
				pName = detail.Name
			}
			if detail.Path != "" {
				pPath = detail.Path
			}
			if detail.IsPackage {
				isPkg = true
			}
			for _, cid := range detail.ContainerIDs {
				claimed[cid] = true
			}
		}

		src := platform.SourceDSMProject
		appKeyPrefix := "dsm_project"
		if isPkg || strings.HasPrefix(pPath, "/var/packages/") {
			src = platform.SourceVendorManaged
			appKeyPrefix = "compose"
		}
		appKey := fmt.Sprintf("%s/%s/%s", a.hostID, appKeyPrefix, pName)
		tree := platform.AppRuntimeTree{
			Key:        appKey,
			HostID:     a.hostID,
			Name:       pName,
			Source:     src,
			StatsReady: withStats,
		}

		isSelfProject := false
		if detail != nil && len(detail.Containers) > 0 {
			for _, c := range detail.Containers {
				claimed[c.ID] = true
				if sid := shortID(c.ID); sid != "-" {
					claimed[sid] = true
				}
				cName := strings.TrimPrefix(c.Name, "/")
				if cName == "" {
					cName = shortID(c.ID)
				}
				claimed[cName] = true
				if c.Config.Labels["dkstore.self"] == "true" {
					isSelfProject = true
				}

				listItem, hasList := byID[c.ID]
				if !hasList {
					listItem, hasList = byName[cName]
				}

				state := strings.ToLower(strings.TrimSpace(c.State.Status))
				if state == "up" || strings.HasPrefix(state, "up ") {
					state = "running"
				}
				if state == "" && hasList {
					state = listItem.NormalizedState()
				}
				if state == "" {
					if c.State.Running || (hasList && listItem.State.Running) {
						state = "running"
					} else {
						state = "stopped"
					}
				}

				startedAt := parseDSMStartedAt(c.State.StartedAt)
				if startedAt == 0 && hasList {
					startedAt = parseDSMStartedAt(listItem.State.StartedAt)
				}
				uptime := ""
				if hasList {
					uptime = listItem.UpStatus
				}
				healthSrc := c.State.Health
				health := strings.ToLower(strings.TrimSpace(healthSrc.Status))
				if hasList {
					if health == "" {
						health = strings.ToLower(strings.TrimSpace(listItem.State.Health.Status))
					}
					if healthSrc.FailingStreak == 0 && listItem.State.Health.FailingStreak > 0 {
						healthSrc.FailingStreak = listItem.State.Health.FailingStreak
					}
					if len(healthSrc.Log) == 0 && len(listItem.State.Health.Log) > 0 {
						healthSrc.Log = listItem.State.Health.Log
					}
				}
				hStreak, hCode, hLog := platform.ExtractUnhealthySummary(health, healthSrc.FailingStreak, healthSrc.Log)

				imgRef := c.Config.Image
				if imgRef == "" && hasList {
					imgRef = containerImageRef(listItem)
				}
				if imgRef == "" {
					imgRef = c.Image
				}

				var cpu float64
				var memU, memL int64
				if state == "running" {
					cpu, memU, memL = lookupStat(c.ID, cName)
				}

				var listPtr *dsmContainerListItem
				if hasList {
					listPtr = &listItem
				}
				customIcon := pickDSMCustomIcon(c.Config.Labels)
				if customIcon == "" && hasList {
					customIcon = pickDSMCustomIcon(listItem.EffectiveLabels())
				}
				cPorts := extractDSMDetailedWebPorts(c, listPtr)
				if len(cPorts) == 0 && hasList {
					cPorts = a.lookupContainerPorts(listItem)
				}
				svcLabel := strings.TrimSpace(c.Config.Labels["com.docker.compose.service"])
				if svcLabel == "" && hasList {
					svcLabel = strings.TrimSpace(listItem.Label("com.docker.compose.service"))
				}
				cStat := platform.ContainerRuntimeStat{
					ID:                  shortID(c.ID),
					Name:                cName,
					Service:             svcLabel,
					Image:               imgRef,
					CustomIcon:          customIcon,
					State:               state,
					Health:              health,
					HealthFailingStreak: hStreak,
					HealthExitCode:      hCode,
					HealthLog:           hLog,
					Uptime:              uptime,
					StartedAt:           startedAt,
					CPUPercent:          cpu,
					MemUsage:            memU,
					MemLimit:            memL,
					Ports:               cPorts,
				}
				tree.TotalCount++
				if state == "running" {
					tree.RunningCount++
				}
				tree.CPUPercent = math.Round((tree.CPUPercent+cpu)*100) / 100
				tree.MemUsage += memU
				tree.Containers = append(tree.Containers, cStat)
			}
		} else {
			for _, item := range projMatched[i] {
				if item.ID != "" {
					claimed[item.ID] = true
					if sid := shortID(item.ID); sid != "-" {
						claimed[sid] = true
					}
				}
				cName := strings.TrimPrefix(item.Name, "/")
				if cName != "" {
					claimed[cName] = true
				}
				if item.Label("dkstore.self") == "true" {
					isSelfProject = true
				}
				cStat, state, cpu, memU := buildStatFromListItem(item)
				tree.TotalCount++
				if state == "running" {
					tree.RunningCount++
				}
				tree.CPUPercent = math.Round((tree.CPUPercent+cpu)*100) / 100
				tree.MemUsage += memU
				tree.Containers = append(tree.Containers, cStat)
			}
		}

		if isSelfProject || len(tree.Containers) == 0 {
			continue
		}
		sort.Slice(tree.Containers, func(i, j int) bool {
			return tree.Containers[i].Name < tree.Containers[j].Name
		})
		out = append(out, tree)
	}

	dsmProjNames := make(map[string]bool, len(out))
	for _, existing := range out {
		dsmProjNames[strings.ToLower(existing.Name)] = true
	}
	composeGroups := make(map[string]*platform.AppRuntimeTree)
	for _, c := range containers {
		rawName := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		strippedName := stripTwelveHexRebuildPrefix(rawName)
		if claimed[c.ID] || claimed[shortID(c.ID)] || (rawName != "" && claimed[rawName]) || (strippedName != "" && claimed[strippedName]) {
			continue
		}
		if c.Label("dkstore.self") == "true" || isDSMBackupContainerName(rawName) {
			continue
		}
		cStat, state, cpu, memU := buildStatFromListItem(c)
		cName := cStat.Name
		if cName == "" {
			cName = rawName
		}

		projName := strings.TrimSpace(c.Label("com.docker.compose.project"))
		workDir := strings.TrimSpace(c.Label("com.docker.compose.project.working_dir"))
		if projName != "" {
			if dsmProjNames[strings.ToLower(projName)] {
				continue
			}
			appKey := fmt.Sprintf("%s/compose/%s", a.hostID, projName)
			grp, exists := composeGroups[appKey]
			if !exists {
				src := platform.SourceCompose
				if c.IsPackage || strings.HasPrefix(workDir, "/var/packages/") {
					src = platform.SourceVendorManaged
				}
				grp = &platform.AppRuntimeTree{
					Key:        appKey,
					HostID:     a.hostID,
					Name:       projName,
					Source:     src,
					StatsReady: withStats,
				}
				composeGroups[appKey] = grp
			}
			grp.TotalCount++
			if state == "running" {
				grp.RunningCount++
			}
			grp.CPUPercent = math.Round((grp.CPUPercent+cpu)*100) / 100
			grp.MemUsage += memU
			grp.Containers = append(grp.Containers, cStat)
			continue
		}

		src := platform.SourceStandalone
		if c.IsPackage || strings.HasPrefix(workDir, "/var/packages/") {
			src = platform.SourceVendorManaged
		}
		runCnt := 0
		if state == "running" {
			runCnt = 1
		}
		out = append(out, platform.AppRuntimeTree{
			Key:          fmt.Sprintf("%s/container/%s", a.hostID, cName),
			HostID:       a.hostID,
			Name:         cName,
			Source:       src,
			RunningCount: runCnt,
			TotalCount:   1,
			CPUPercent:   cpu,
			MemUsage:     memU,
			StatsReady:   withStats,
			Containers:   []platform.ContainerRuntimeStat{cStat},
		})
	}

	for _, grp := range composeGroups {
		sort.Slice(grp.Containers, func(i, j int) bool {
			return grp.Containers[i].Name < grp.Containers[j].Name
		})
		out = append(out, *grp)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func parseServicesFromComposeYAML(raw string) map[string]string {
	return parseServicesFromComposeYAMLWithEnv(raw, nil)
}

func parseServicesFromComposeYAMLWithEnv(raw string, env map[string]string) map[string]string {
	out := make(map[string]string)
	lines := strings.Split(raw, "\n")
	inServices := false
	servicesIndent := -1
	curSvc := ""
	svcIndent := -1
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := 0
		for _, r := range line {
			if r == ' ' {
				indent++
			} else if r == '\t' {
				indent += 2
			} else {
				break
			}
		}
		if !inServices {
			if trimmed == "services:" || strings.HasPrefix(trimmed, "services:") {
				inServices = true
				servicesIndent = indent
			}
			continue
		}
		if indent <= servicesIndent {
			inServices = false
			curSvc = ""
			continue
		}
		if curSvc == "" || indent <= svcIndent {
			if strings.HasSuffix(trimmed, ":") && !strings.Contains(trimmed, " ") {
				curSvc = strings.TrimSuffix(trimmed, ":")
				svcIndent = indent
			}
			continue
		}
		if strings.HasPrefix(trimmed, "image:") {
			img := strings.TrimSpace(strings.TrimPrefix(trimmed, "image:"))
			if idx := strings.Index(img, "#"); idx >= 0 {
				img = strings.TrimSpace(img[:idx])
			}
			img = strings.Trim(img, `"'`)
			img = strings.TrimSpace(docker.ExpandEnv(img, env))
			if img != "" && !strings.Contains(img, "$") &&
				!strings.HasPrefix(img, ":") && !strings.HasPrefix(img, "@") &&
				!strings.HasSuffix(img, ":") && !strings.HasSuffix(img, "@") {
				out[curSvc] = img
			}
		}
	}
	return out
}

func splitDSMRepoTag(ref string) (repo, tag string) {
	s := strings.TrimSpace(ref)
	if at := strings.Index(s, "@"); at >= 0 {
		s = s[:at]
	}
	lastSlash := strings.LastIndex(s, "/")
	colon := strings.LastIndex(s, ":")
	if colon > lastSlash {
		return s[:colon], s[colon+1:]
	}
	return s, "latest"
}

func (a *Adapter) readDSMVersion(ctx context.Context) string {
	if a.tr == nil {
		return ""
	}
	b, err := a.tr.ReadFile(ctx, "/etc.defaults/VERSION")
	if err != nil {
		return ""
	}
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
	prod := kv["productversion"]
	if prod == "" {
		return ""
	}
	build := kv["buildnumber"]
	small := kv["smallfixnumber"]
	ver := "DSM " + prod
	if build != "" {
		ver += "-" + build
	}
	if small != "" && small != "0" {
		ver += " Update " + small
	}
	return ver
}

func (a *Adapter) listDSMProjects(ctx context.Context) ([]dsmProject, error) {
	// 1. 优先通过已认证的 SSH 传输层或本机执行只读 synowebapi（无需二次处理 DSM 2FA OTP）
	if a.tr != nil {
		if execTr, ok := a.tr.(synoWebAPIExecutor); ok {
			if raw, err := execTr.ExecSynoWebAPIProjectList(ctx); err == nil {
				if list, err := parseSynoWebAPIProjects(raw); err == nil {
					return list, nil
				}
			}
		} else if a.tr.Mode() == transport.ModeLocal {
			ctxCmd, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctxCmd, "/usr/syno/bin/synowebapi", "--exec", "api=SYNO.Docker.Project", "version=1", "method=list")
			if raw, err := cmd.Output(); err == nil {
				if list, err := parseSynoWebAPIProjects(raw); err == nil {
					return list, nil
				}
			}
		}
	}

	// 2. 若配置了 DSM HTTP WebAPI 客户端，通过 HTTP WebAPI 获取
	if a.dsmCli != nil && a.dsm.Username != "" && a.dsm.Secret != "" {
		return a.dsmCli.ListProjects(ctx)
	}
	return nil, i18n.NewHostError("dsm.not_configured", nil)
}

func parseSynoWebAPIProjects(raw []byte) ([]dsmProject, error) {
	s := strings.TrimSpace(string(raw))
	if idx := strings.Index(s, "\n{"); idx >= 0 {
		s = s[idx+1:]
	} else if idx := strings.Index(s, "{"); idx >= 0 {
		s = s[idx:]
	}
	var resp struct {
		Success bool                  `json:"success"`
		Data    map[string]dsmProject `json:"data"`
	}
	if err := json.Unmarshal([]byte(s), &resp); err != nil {
		return nil, err
	}
	if !resp.Success {
		return nil, i18n.NewHostError("dsm.synowebapi_failed", nil)
	}
	out := make([]dsmProject, 0, len(resp.Data))
	for k, p := range resp.Data {
		if p.ID == "" {
			p.ID = k
		}
		if len(p.ContainerIDs) == 0 && len(p.AltContainerIDs) > 0 {
			p.ContainerIDs = p.AltContainerIDs
		}
		out = append(out, p)
	}
	return out, nil
}

// dsmProjectImagesAllLocal 检查新版 Compose YAML 中所有服务声明的镜像是否均已存在于群晖本地镜像缓存中。
// 仅当全部服务均声明了可解析的 image（不含仅 build: 的服务）且全部镜像均已在本地就绪时返回 true，
// 以便在 build_stream 前安全调用 SYNO.Docker.Container.stop 优雅停旧容器，避免拉取/构建镜像期间造成额外停服。
func (a *Adapter) dsmProjectImagesAllLocal(ctx context.Context, yamlContent string, envBytes []byte) bool {
	if a == nil || a.dsmCli == nil {
		return false
	}
	allSvcs, err := docker.ParseComposeServiceNames(yamlContent)
	if err != nil || len(allSvcs) == 0 {
		return false
	}
	svcImgs, err := docker.ValidateComposeYAML(yamlContent)
	if err != nil || len(svcImgs) != len(allSvcs) {
		return false
	}
	imgs, err := a.dsmCli.ListImages(ctx)
	if err != nil || len(imgs) == 0 {
		return false
	}
	envMap := docker.ParseDotEnv(envBytes)
	for _, rawTpl := range svcImgs {
		resolved := strings.TrimSpace(docker.ExpandEnv(rawTpl, envMap))
		if resolved == "" || strings.Contains(resolved, "$") {
			return false
		}
		repo, tag := splitDSMRepoTag(resolved)
		if findImageID(imgs, repo, tag) == "" {
			return false
		}
	}
	return true
}

// changedDSMComposeServices 按语义对比新旧 Compose YAML（忽略注释、空行、键序与引号风格差异，并展开锚点），
// 返回配置发生变化、被移除或（当 .env 发生修改时）含环境变量/env_file 引用的服务名集合。
func changedDSMComposeServices(beforeYAML, newYAML string, envChanged bool) map[string]bool {
	out := make(map[string]bool)
	parseDoc := func(raw string) (map[string]any, map[string]any) {
		var root map[string]any
		if err := yaml.Unmarshal([]byte(raw), &root); err != nil || root == nil {
			return nil, nil
		}
		svcs, _ := root["services"].(map[string]any)
		top := make(map[string]any)
		for _, k := range []string{"volumes", "networks", "configs", "secrets"} {
			if v, ok := root[k]; ok {
				top[k] = v
			}
		}
		return svcs, top
	}
	oldSvcs, oldTop := parseDoc(beforeYAML)
	newSvcs, newTop := parseDoc(newYAML)
	topChanged := !reflect.DeepEqual(oldTop, newTop)
	for name, oldDef := range oldSvcs {
		newDef, ok := newSvcs[name]
		if !ok || topChanged || !reflect.DeepEqual(oldDef, newDef) {
			out[name] = true
			continue
		}
		if envChanged {
			if m, ok := newDef.(map[string]any); ok {
				if _, hasEnvFile := m["env_file"]; hasEnvFile {
					out[name] = true
					continue
				}
			}
			if b, err := yaml.Marshal(newDef); err == nil && strings.Contains(string(b), "$") {
				out[name] = true
			}
		}
	}
	return out
}
