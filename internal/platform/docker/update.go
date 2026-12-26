package docker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
	"gopkg.in/yaml.v3"
)

// HasLocalImage 检查目标主机本地是否仍保留指定 ImageID 或标签镜像。
func (a *Adapter) HasLocalImage(ctx context.Context, imageIDOrRef string) bool {
	if strings.TrimSpace(imageIDOrRef) == "" {
		return false
	}
	var ii imageInspect
	return a.getJSON(ctx, "/images/"+url.PathEscape(imageIDOrRef)+"/json", &ii) == nil && ii.ID != ""
}

// retagLocalImage 将目标主机本地镜像（按 ImageID）重新打标回指定 repo:tag（不支持 @sha256: 摘要引用）。
func (a *Adapter) retagLocalImage(ctx context.Context, execTr transport.ExecutableTransport, imageID, targetRef string) error {
	if strings.TrimSpace(imageID) == "" || strings.TrimSpace(targetRef) == "" || strings.Contains(targetRef, "@sha256:") {
		return nil
	}
	repo, tag := splitPullImageAndTag(targetRef)
	if repo == "" {
		return nil
	}
	if tag == "" {
		tag = "latest"
	}
	q := url.Values{}
	q.Set("repo", repo)
	q.Set("tag", tag)
	tagPath := fmt.Sprintf("/images/%s/tag?%s", url.PathEscape(imageID), q.Encode())
	resp, err := execTr.RequestDocker(ctx, http.MethodPost, tagPath, nil, nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("docker tag HTTP %d", resp.StatusCode)
	}
	return nil
}

// UpdateService 执行单服务镜像拉取、冲突检测、按原配置重建与状态核验（立项文档 §7 / §8 / §9）。
// 返回的 UpdateError.Message 为 i18n.EngineDetail 编码，由上层按请求语言渲染（审计 I1）。
func (a *Adapter) UpdateService(
	ctx context.Context,
	req platform.UpdateRequest,
	onProgress func(platform.PullProgress),
) (*platform.UpdateResult, error) {
	if req.Source == platform.SourceVendorManaged {
		return nil, &platform.UpdateError{
			Code:    "vendor_managed_readonly",
			Message: i18n.EngineDetail(i18n.MsgDockerVendorReadonly),
		}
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

	// 1. Pre-check & 冲突检测（立项文档 §7.1 / §7.2 / A15）
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Checking target container & configuration for conflicts",
		Percent:    0,
		LogChunk:   "Checking target container & configuration for conflicts...\r\n",
	})
	targetContainerID, rawInspect, wasRunning, err := a.findTargetContainer(ctx, req)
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

	// 若为 Compose / DSM 项目，提前记录 Compose YAML 的原始内容与 SHA256，用于冲突保护与失败回写
	var (
		composePath      string
		composeBytes     []byte
		origComposeSHA   string // 更新前的 SHA256（L11：old_compose_sha256 记录的是更新前的值）
		writtenSHA       string // 写入新内容后的 SHA256（为空表示未改写文件）
		composeRewritten bool
		svcEnvPath       string
		svcOrigEnvBytes  []byte
		svcEnvExisted    bool
		svcEnvReadErr    error
		svcEnvRewritten  bool
	)
	if (req.Source == platform.SourceCompose || req.Source == platform.SourceDSMProject) &&
		req.Project != nil && len(req.Project.ConfigFiles) > 0 {
		var fallbackPath string
		var fallbackBytes []byte
		type readableCF struct {
			full string
			raw  []byte
		}
		var readableList []readableCF
		for _, cf := range req.Project.ConfigFiles {
			full := resolvePath(req.Project.WorkingDir, cf)
			b, err := a.tr.ReadFile(ctx, full)
			if err != nil {
				// NOTE: 读阶段遇权限或缺失错误降级跳过，不阻断无需改写文件的 :latest 同标签更新。
				continue
			}
			if len(b) > 0 {
				if fallbackPath == "" {
					fallbackPath = full
					fallbackBytes = b
				}
				readableList = append(readableList, readableCF{full: full, raw: b})
			}
		}
		svcEnvPath, _, _ = a.resolveProjectEnvFileAndContent(ctx, req.Project, fallbackPath)
		if svcEnvPath != "" {
			if eb, eErr := a.tr.ReadFile(ctx, svcEnvPath); eErr == nil {
				svcOrigEnvBytes = eb
				svcEnvExisted = true
			} else if !transport.IsNotExistError(eErr) {
				svcEnvReadErr = eErr
			}
		}
		envForLookup := ParseDotEnv(svcOrigEnvBytes)
		for i := len(readableList) - 1; i >= 0; i-- {
			// 先按原始结构查找（不因变量为空漏选 override 文件），再用 .env 兜底
			rawImgs, _ := ValidateComposeYAML(string(readableList[i].raw))
			if strings.TrimSpace(rawImgs[req.ServiceName]) != "" {
				composePath = readableList[i].full
				composeBytes = readableList[i].raw
				break
			}
			imgs := parseComposeImages(readableList[i].raw, envForLookup)
			if strings.TrimSpace(imgs[req.ServiceName]) != "" {
				composePath = readableList[i].full
				composeBytes = readableList[i].raw
				break
			}
		}
		if composePath == "" && fallbackPath != "" {
			composePath = fallbackPath
			composeBytes = fallbackBytes
		}
		if len(composeBytes) > 0 {
			sum := sha256.Sum256(composeBytes)
			origComposeSHA = hex.EncodeToString(sum[:])
		}
	}

	// restoreComposeAndService 在 Compose 文件或 .env 已改写、或 Compose 重建/校验失败时写回原配置，
	// 并在需要时按原配置与原运行状态重新执行 docker compose 恢复服务。
	restoreComposeAndService := func(detail string, rebuildService bool, pulledImageID string) string {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		defer cancel()

		filesRestored := false
		if svcEnvRewritten && svcEnvPath != "" {
			if svcEnvExisted {
				if err := a.WriteHostFile(rctx, svcEnvPath, svcOrigEnvBytes, 0o600); err != nil {
					addLog("restore env file %s failed: %v", svcEnvPath, err)
					return i18n.EngineDetail(i18n.MsgDockerComposeRestoreErr, detail, err.Error())
				}
			} else if cleanTr, ok := execTr.(transport.CleanupTransport); ok {
				if rmErr := cleanTr.RemoveHostPaths(rctx, []string{svcEnvPath}); rmErr != nil {
					addLog("remove newly created env file %s failed: %v", svcEnvPath, rmErr)
					return i18n.EngineDetail(i18n.MsgDockerComposeRestoreErr, detail, rmErr.Error())
				}
			}
			svcEnvRewritten = false
			filesRestored = true
		}
		if composeRewritten {
			if err := execTr.WriteFileAtomic(rctx, composePath, composeBytes, writtenSHA); err != nil {
				addLog("restore compose file %s failed: %v", composePath, err)
				return i18n.EngineDetail(i18n.MsgDockerComposeRestoreErr, detail, err.Error())
			}
			composeRewritten = false
			filesRestored = true
			addLog("restored original compose file %s", composePath)
		}

		retagRestored := false
		// 若为浮动标签（如 :latest 或省略 :latest / 带 docker.io/ 前缀）更新，拉取阶段已覆盖本地标签，先将旧镜像重新打回原标签
		if req.OldImageRef != "" && req.TargetImageRef != "" &&
			sameNormalizedImageRef(req.OldImageRef, req.TargetImageRef) &&
			curImageID != "" && curImageID != pulledImageID {
			if err := a.retagLocalImage(rctx, execTr, curImageID, req.OldImageRef); err != nil {
				addLog("retag previous image %s -> %s skipped/failed: %v", shortID(curImageID), req.OldImageRef, err)
			} else {
				retagRestored = true
				addLog("retagged previous image %s -> %s for rollback", shortID(curImageID), req.OldImageRef)
			}
		}
		if rebuildService && composePath != "" && req.Project != nil {
			rbWorkDir := strings.TrimSpace(req.Project.WorkingDir)
			if rbWorkDir == "" {
				rbWorkDir = posixDirOf(composePath)
			}
			if _, rbErr := execTr.ExecComposeService(
				rctx,
				rbWorkDir,
				req.Project.ConfigFiles,
				req.Project.EnvFiles,
				req.Project.Name,
				req.ServiceName,
				wasRunning,
			); rbErr != nil {
				addLog("restore compose service %s failed: %v", req.ServiceName, rbErr)
				return i18n.EngineDetail(i18n.MsgDockerComposeRebuildErr, detail, rbErr.Error())
			}
			addLog("restored compose service %s (wasRunning=%v)", req.ServiceName, wasRunning)
		}

		if filesRestored || (retagRestored && rebuildService) {
			return i18n.EngineDetail(i18n.MsgDockerComposeRestored, detail)
		}
		return detail
	}

	// 2. 拉取目标镜像并流式解析分层进度（或回退时直接复用宿主机本地旧镜像）
	var newImageID, newRepoDigest string
	if req.LocalImageOnly && strings.TrimSpace(req.LocalImageID) != "" {
		if !a.HasLocalImage(ctx, req.LocalImageID) {
			return nil, &platform.UpdateError{
				Code:    "pull_failed",
				Message: i18n.EngineDetail(i18n.MsgDockerInspectPulled, "local rollback image missing: "+shortID(req.LocalImageID)),
			}
		}
		if tagErr := a.retagLocalImage(ctx, execTr, req.LocalImageID, req.TargetImageRef); tagErr != nil {
			return nil, &platform.UpdateError{Code: "pull_failed", Message: tagErr.Error()}
		}
		newImageID = req.LocalImageID
		var ii imageInspect
		if a.getJSON(ctx, "/images/"+url.PathEscape(req.LocalImageID)+"/json", &ii) == nil {
			if ii.ID != "" {
				newImageID = ii.ID
			}
			fromImg, _ := splitPullImageAndTag(req.TargetImageRef)
			newRepoDigest = pickDigestForRepo(fromImg, ii.RepoDigests)
		}
		emit(platform.PullProgress{
			Phase:      "pulling",
			StatusText: "Using local cached image " + shortID(newImageID),
			Percent:    85,
			LogChunk:   fmt.Sprintf("Using local image %s -> %s (skipping remote pull)\r\n", shortID(newImageID), req.TargetImageRef),
		})
		addLog("using local image for rollback: id=%s digest=%s", shortID(newImageID), newRepoDigest)
	} else {
		emit(platform.PullProgress{
			Phase:      "pulling",
			StatusText: "Pulling image " + req.TargetImageRef,
			Percent:    0,
			LogChunk:   fmt.Sprintf("Pulling image %s ...\r\n", req.TargetImageRef),
		})
		addLog("pulling image: %s", req.TargetImageRef)
		newImageID, newRepoDigest, err = a.pullImageWithMirrorPairsAndAuth(ctx, execTr, req.TargetImageRef, req.RegistryAuthB64, req.MirrorAuths, req.LayerSizes, req.MirrorPairs, emit, req.TargetRepoDigest)
		if err != nil {
			return nil, &platform.UpdateError{Code: "pull_failed", Message: i18n.DetailOf(err)}
		}
		addLog("image pulled: id=%s digest=%s", shortID(newImageID), newRepoDigest)
	}

	// 3. 重建指定服务（立项文档 §7.1 / §7.2 / A13）
	emit(platform.PullProgress{
		Phase:      "recreating",
		StatusText: "Recreating service " + req.ServiceName,
		Percent:    88,
		LogChunk:   fmt.Sprintf("Recreating service %s ...\r\n", req.ServiceName),
	})

	usedComposeCLI := false
	if (req.Source == platform.SourceCompose || req.Source == platform.SourceDSMProject) &&
		composePath != "" && req.Project != nil {
		// 若镜像引用发生变化（如版本标签升级或回退），优先检查标签是否由 .env 变量控制，否则原子更新 YAML 中对应服务的 image 行
		if req.OldImageRef != "" && req.TargetImageRef != "" && !sameNormalizedImageRef(req.OldImageRef, req.TargetImageRef) {
			updatedYAML, yamlChanged, updatedEnv, envVarName, ok := UpdateServiceImageOrEnv(composeBytes, svcOrigEnvBytes, req.ServiceName, req.TargetImageRef)
			if !ok {
				return nil, &platform.UpdateError{
					Code:    "recreate_failed",
					Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, "failed to update image field for service "+req.ServiceName),
				}
			}
			if envVarName != "" && svcEnvPath != "" {
				if svcEnvReadErr != nil {
					return nil, &platform.UpdateError{
						Code:    "recreate_failed",
						Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, svcEnvPath, svcEnvReadErr.Error()),
					}
				}
				if err := a.WriteHostFile(ctx, svcEnvPath, updatedEnv, 0o600); err != nil {
					return nil, &platform.UpdateError{
						Code:    "recreate_failed",
						Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, svcEnvPath, err.Error()),
					}
				}
				svcEnvRewritten = true
				addLog("updated %s in env file %s", envVarName, svcEnvPath)
			} else if ok && yamlChanged {
				if err := execTr.WriteFileAtomic(ctx, composePath, updatedYAML, origComposeSHA); err != nil {
					if errors.Is(err, transport.ErrFileConflict) {
						return nil, &platform.UpdateError{
							Code:    "external_conflict",
							Message: i18n.EngineDetail(i18n.MsgDockerComposeChanged),
						}
					}
					return nil, &platform.UpdateError{
						Code:    "recreate_failed",
						Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, err.Error()),
					}
				}
				sum := sha256.Sum256(updatedYAML)
				writtenSHA = hex.EncodeToString(sum[:])
				composeRewritten = true
				addLog("updated compose file %s (sha256=%s)", composePath, writtenSHA[:12])
			}
		}

		composeWorkDir := strings.TrimSpace(req.Project.WorkingDir)
		if composeWorkDir == "" {
			composeWorkDir = posixDirOf(composePath)
		}
		var out string
		var cErr error
		if streamTr, ok := execTr.(transport.StreamingComposeTransport); ok {
			out, cErr = streamTr.ExecComposeServiceStream(
				ctx,
				composeWorkDir,
				req.Project.ConfigFiles,
				req.Project.EnvFiles,
				req.Project.Name,
				req.ServiceName,
				wantRunning,
				func(chunk string) {
					emit(platform.PullProgress{
						Phase:      "recreating",
						StatusText: "Recreating service " + req.ServiceName,
						Percent:    88,
						LogChunk:   chunk,
					})
				},
			)
		} else {
			out, cErr = execTr.ExecComposeService(
				ctx,
				composeWorkDir,
				req.Project.ConfigFiles,
				req.Project.EnvFiles,
				req.Project.Name,
				req.ServiceName,
				wantRunning,
			)
			if out != "" {
				emit(platform.PullProgress{
					Phase:      "recreating",
					StatusText: "Recreating service " + req.ServiceName,
					Percent:    88,
					LogChunk:   out + "\r\n",
				})
			}
		}
		if cErr == nil {
			usedComposeCLI = true
			if out != "" {
				addLog("docker compose output: %s", out)
			}
		} else if errors.Is(cErr, transport.ErrComposeUnavailable) {
			addLog("docker compose cli unavailable, fallback to engine api (%v)", cErr)
		} else {
			addLog("docker compose service recreate failed: %v", cErr)
			return nil, &platform.UpdateError{
				Code:    "recreate_failed",
				Message: restoreComposeAndService(i18n.DetailOf(cErr), true, newImageID),
			}
		}
	}

	var commitEngineCleanup func()
	var rollbackEngineOld func() error
	if !usedComposeCLI {
		var newCID string
		var err error
		newCID, commitEngineCleanup, rollbackEngineOld, err = a.recreateContainerViaEngineDeferred(ctx, execTr, targetContainerID, rawInspect, req.TargetImageRef, wasRunning, wantRunning, nil)
		if err != nil {
			return nil, &platform.UpdateError{Code: "recreate_failed", Message: restoreComposeAndService(i18n.DetailOf(err), false, newImageID)}
		}
		addLog("recreated container via Engine API: %s", shortID(newCID))
		emit(platform.PullProgress{
			Phase:      "recreating",
			StatusText: "Container recreated: " + shortID(newCID),
			Percent:    90,
			LogChunk:   fmt.Sprintf("Container recreated via Docker Engine API (%s)\r\n", shortID(newCID)),
		})
	}

	// 4. 校验运行状态与实际运行镜像切换（立项文档 §4.1 / §7.1 / §7.2 / A03）
	emit(platform.PullProgress{
		Phase:      "verifying",
		StatusText: "Verifying container state & switched image",
		Percent:    95,
		LogChunk:   "Verifying container state & switched image...\r\n",
	})
	res, err := a.verifyUpdatedService(ctx, req, newImageID, newRepoDigest, wantRunning)
	if err != nil {
		detail := i18n.DetailOf(err)
		if rollbackEngineOld != nil {
			if rbErr := rollbackEngineOld(); rbErr != nil {
				addLog("verify failed, rollback to previous backup container %s FAILED: %v", shortID(targetContainerID), rbErr)
				detail = i18n.EngineDetail(i18n.MsgDockerRollbackFailed, detail, rbErr.Error())
			} else {
				addLog("verify failed, rolled back to previous backup container %s", shortID(targetContainerID))
			}
		}
		return nil, &platform.UpdateError{
			Code:    "verify_failed",
			Message: restoreComposeAndService(detail, usedComposeCLI, newImageID),
		}
	}
	if commitEngineCleanup != nil {
		commitEngineCleanup()
	}
	res.ComposePath = composePath
	res.ComposeSHA256 = origComposeSHA
	addLog("verified ok: container=%s state=%s health=%s image=%s",
		shortID(res.NewContainerID), res.ContainerState, res.HealthStatus, shortID(res.NewImageID))
	res.Logs = logs

	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "Update completed",
		Percent:    100,
	})
	return res, nil
}

type layerStat struct {
	id         string
	status     string // waiting | downloading | downloaded | extracting | done
	lastRawSt  string
	cached     bool  // 本地已缓存层（Already exists），无需网络下载
	sizeBytes  int64 // 固有压缩包大小（含本地缓存层，供前端分档分配格宽）
	dlCurrent  int64 // 已下载压缩字节数
	dlTotal    int64 // 真实压缩总体积（来自 Manifest 预读或 Downloading 事件）
	current    int64 // 单层当前阶段展示字节数
	total      int64 // 单层当前阶段展示总字节数
	pct        int
	done       bool
}

func formatBytesShort(b int64) string {
	switch {
	case b >= 1024*1024*1024:
		return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
	case b >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(b)/(1024*1024))
	case b >= 1024:
		return fmt.Sprintf("%.1f kB", float64(b)/1024)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

const maxPullStreamAttempts = 3

var pullRetryBaseDelay = 2 * time.Second

func isTransientPullError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(i18n.DetailOf(err)))
	for _, perm := range []string{
		"unauthorized", "authentication required", "access denied", "insufficient_scope",
		"toomanyrequests", "rate limit", "http 429", "status code 429",
		"manifest unknown", "not found", "http 404", "status code 404",
		"no matching manifest", "no space left", "disk quota", "read-only file system",
		"invalid tar header", "zstd",
	} {
		if strings.Contains(lower, perm) {
			return false
		}
	}
	if lower == "eof" || strings.Contains(lower, "unexpected eof") || strings.Contains(lower, "early eof") {
		return true
	}
	for _, suf := range []string{": eof", "— eof", "- eof", "(eof)", "\"eof\""} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	for _, tr := range []string{
		"connection reset", "broken pipe", "server sent goaway", "stream error",
		"tls: bad record mac", "i/o timeout", "tls handshake timeout", "client.timeout",
		"context deadline exceeded", "bad gateway", "service unavailable", "gateway timeout",
		"http 502", "http 503", "http 504",
	} {
		if strings.Contains(lower, tr) {
			return true
		}
	}
	return false
}

func (a *Adapter) pullImageStream(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	targetRef string,
	registryAuthB64 string,
	emit func(platform.PullProgress),
) (imageID, repoDigest string, err error) {
	return a.pullImageStreamWithSizes(ctx, execTr, targetRef, registryAuthB64, nil, emit)
}

func (a *Adapter) pullImageStreamWithSizes(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	targetRef string,
	registryAuthB64 string,
	layerSizes map[string]int64,
	emit func(platform.PullProgress),
) (imageID, repoDigest string, err error) {
	var layerOrder []string
	layers := make(map[string]*layerStat)
	gate := platform.NewPullLayerGate(layerSizes)
	var lastProg platform.PullProgress
	wrappedEmit := func(p platform.PullProgress) {
		if p.Percent > lastProg.Percent {
			lastProg.Percent = p.Percent
		}
		if p.TotalLayers > 0 {
			lastProg.TotalLayers = p.TotalLayers
			lastProg.CompletedLayers = p.CompletedLayers
		}
		if p.DownloadedBytes > lastProg.DownloadedBytes {
			lastProg.DownloadedBytes = p.DownloadedBytes
		}
		if p.TotalBytes > 0 {
			lastProg.TotalBytes = p.TotalBytes
		}
		if p.MaxLayerBytes > lastProg.MaxLayerBytes {
			lastProg.MaxLayerBytes = p.MaxLayerBytes
		}
		if len(p.Layers) > 0 {
			lastProg.Layers = p.Layers
		}
		if emit != nil {
			emit(p)
		}
	}
	for attempt := 1; attempt <= maxPullStreamAttempts; attempt++ {
		imageID, repoDigest, err = a.pullImageStreamOnce(ctx, execTr, targetRef, registryAuthB64, layerSizes, &layerOrder, layers, &gate, wrappedEmit)
		if err == nil {
			return imageID, repoDigest, nil
		}
		if ctx.Err() != nil || attempt >= maxPullStreamAttempts || !isTransientPullError(err) {
			return "", "", err
		}
		delay := pullRetryBaseDelay * time.Duration(attempt)
		retryLog := fmt.Sprintf("\r\n\x1b[33m↻ 网络连接中断，正在自动接着下载剩余镜像层（第 %d/%d 次）...\x1b[0m\r\n", attempt+1, maxPullStreamAttempts)
		if len(layers) == 0 {
			retryLog = fmt.Sprintf("\r\n\x1b[33m↻ 连接镜像源失败，正在重试（第 %d/%d 次）...\x1b[0m\r\n", attempt+1, maxPullStreamAttempts)
		}
		wrappedEmit(platform.PullProgress{
			Phase:           "pulling",
			StatusText:      fmt.Sprintf("Retrying image download (%d/%d)", attempt+1, maxPullStreamAttempts),
			TotalLayers:     lastProg.TotalLayers,
			CompletedLayers: lastProg.CompletedLayers,
			DownloadedBytes: lastProg.DownloadedBytes,
			TotalBytes:      lastProg.TotalBytes,
			MaxLayerBytes:   lastProg.MaxLayerBytes,
			Percent:         lastProg.Percent,
			Layers:          lastProg.Layers,
			LogChunk:        retryLog,
		})
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", "", err
		case <-timer.C:
		}
	}
	return "", "", err
}

func (a *Adapter) pullImageStreamOnce(
	ctx context.Context,
	execTr transport.ExecutableTransport,
	targetRef string,
	registryAuthB64 string,
	layerSizes map[string]int64,
	layerOrder *[]string,
	layers map[string]*layerStat,
	gate *platform.PullLayerGate,
	emit func(platform.PullProgress),
) (imageID, repoDigest string, err error) {
	fromImg, tag := splitPullImageAndTag(targetRef)
	q := url.Values{}
	q.Set("fromImage", fromImg)
	if tag != "" {
		q.Set("tag", tag)
	}
	headers := map[string]string{}
	if registryAuthB64 != "" {
		headers["X-Registry-Auth"] = registryAuthB64
	}
	resp, err := execTr.RequestDocker(ctx, http.MethodPost, "/images/create?"+q.Encode(), nil, headers)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", "", i18n.NewEngineError(i18n.MsgDockerPullFailed, dockerHTTPErr(resp.StatusCode, strings.TrimSpace(string(body))))
	}

	prevWasOverwrite := false
	eventCount := 0
	sawTerminalStatus := false
	sawCompletionSignal := false
	attemptLayers := make(map[string]bool)
	dec := json.NewDecoder(resp.Body)
	for {
		var ev struct {
			ID             string `json:"id"`
			Status         string `json:"status"`
			Error          string `json:"error"`
			ProgressDetail struct {
				Current int64 `json:"current"`
				Total   int64 `json:"total"`
			} `json:"progressDetail"`
		}
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", "", err
		}
		eventCount++
		if ev.Error != "" {
			return "", "", errors.New(ev.Error)
		}

		stLower := strings.ToLower(ev.Status)
		if strings.HasPrefix(stLower, "status:") {
			sawTerminalStatus = true
			sawCompletionSignal = true
		} else if strings.HasPrefix(stLower, "digest:") ||
			strings.Contains(stLower, "pull complete") ||
			strings.Contains(stLower, "downloaded newer image") ||
			strings.Contains(stLower, "image is up to date") {
			sawCompletionSignal = true
		}
		isLayerEv := ev.ID != "" && len(ev.ID) <= 16 && !strings.Contains(ev.ID, ":") &&
			(strings.Contains(stLower, "waiting") ||
				strings.Contains(stLower, "pulling fs layer") ||
				strings.Contains(stLower, "downloading") ||
				strings.Contains(stLower, "extracting") ||
				strings.Contains(stLower, "verifying") ||
				strings.Contains(stLower, "download complete") ||
				strings.Contains(stLower, "pull complete") ||
				strings.Contains(stLower, "already exists") ||
				strings.Contains(stLower, "retrying in"))

		var logChunk string
		if isLayerEv {
			attemptLayers[ev.ID] = true
			ls, ok := layers[ev.ID]
			if !ok {
				knownSz := platform.LookupLayerSize(layerSizes, ev.ID)
				ls = &layerStat{
					id:        ev.ID,
					status:    "waiting",
					sizeBytes: knownSz,
					dlTotal:   knownSz,
					total:     knownSz,
				}
				layers[ev.ID] = ls
				*layerOrder = append(*layerOrder, ev.ID)
				gate.OnNewLayer(time.Now())
			}
			if !strings.Contains(stLower, "already exists") && !strings.Contains(stLower, "pulling fs layer") {
				gate.MarkPhase2()
			}

			switch {
			case strings.Contains(stLower, "already exists"):
				ls.status = "done"
				ls.done = true
				ls.cached = true
				ls.dlCurrent = 0
				ls.dlTotal = 0
				ls.current = 0
				ls.total = 0
				ls.pct = 100
				prefix := ""
				if prevWasOverwrite {
					prefix = "\r\x1b[2K"
					prevWasOverwrite = false
				}
				if ls.lastRawSt != ev.Status {
					logChunk = fmt.Sprintf("%s\x1b[32m✔\x1b[0m \x1b[36m%s\x1b[0m: %s\r\n", prefix, ev.ID, ev.Status)
				}
			case strings.Contains(stLower, "pull complete"):
				ls.status = "done"
				ls.done = true
				if ls.dlTotal > 0 {
					ls.dlCurrent = ls.dlTotal
					ls.total = ls.dlTotal
					ls.current = ls.dlTotal
				} else if ls.total > 0 {
					ls.current = ls.total
				}
				ls.pct = 100
				prefix := ""
				if prevWasOverwrite {
					prefix = "\r\x1b[2K"
					prevWasOverwrite = false
				}
				if ls.lastRawSt != ev.Status {
					logChunk = fmt.Sprintf("%s\x1b[32m✔\x1b[0m \x1b[36m%s\x1b[0m: %s\r\n", prefix, ev.ID, ev.Status)
				}
			case strings.Contains(stLower, "retrying in"):
				if !ls.done {
					logChunk = fmt.Sprintf("\r\x1b[2K\x1b[33m%s\x1b[0m: %s", ev.ID, ev.Status)
					prevWasOverwrite = true
				}
			case strings.Contains(stLower, "extracting"):
				if !ls.done {
					prevSt := ls.status
					ls.status = "extracting"
					if ls.dlTotal > 0 {
						ls.dlCurrent = ls.dlTotal
					}
					if ev.ProgressDetail.Total > 0 {
						ls.current = ev.ProgressDetail.Current
						ls.total = ev.ProgressDetail.Total
						p := int(ev.ProgressDetail.Current * 100 / ev.ProgressDetail.Total)
						if p > 99 {
							p = 99
						}
						ls.pct = p
						logChunk = fmt.Sprintf("\r\x1b[2K\x1b[36m%s\x1b[0m: Extracting %s / %s (%d%%)", ev.ID, formatBytesShort(ev.ProgressDetail.Current), formatBytesShort(ev.ProgressDetail.Total), p)
						prevWasOverwrite = true
					} else if prevSt != "extracting" {
						ls.current = 0
						ls.total = 0
						ls.pct = 0
					}
				}
			case strings.Contains(stLower, "download complete") || strings.Contains(stLower, "verifying"):
				if !ls.done && ls.status != "extracting" {
					ls.status = "downloaded"
					if ev.ProgressDetail.Total > ls.dlTotal {
						ls.dlTotal = ev.ProgressDetail.Total
					}
					if ls.dlTotal > ls.sizeBytes {
						ls.sizeBytes = ls.dlTotal
					}
					if ls.dlTotal > 0 {
						ls.dlCurrent = ls.dlTotal
						ls.total = ls.dlTotal
						ls.current = ls.dlTotal
					}
					ls.pct = 100
					if ls.lastRawSt != ev.Status {
						prefix := ""
						if prevWasOverwrite {
							prefix = "\r\x1b[2K"
							prevWasOverwrite = false
						}
						logChunk = fmt.Sprintf("%s\x1b[36m%s\x1b[0m: %s\r\n", prefix, ev.ID, ev.Status)
					}
				}
			case strings.Contains(stLower, "downloading"):
				if !ls.done && ls.status != "extracting" && ls.status != "downloaded" {
					ls.status = "downloading"
					if ev.ProgressDetail.Total > ls.dlTotal {
						ls.dlTotal = ev.ProgressDetail.Total
					}
					if ls.dlTotal > ls.sizeBytes {
						ls.sizeBytes = ls.dlTotal
					}
					if ev.ProgressDetail.Current > ls.dlCurrent {
						ls.dlCurrent = ev.ProgressDetail.Current
					}
					ls.total = ls.dlTotal
					ls.current = ls.dlCurrent
					if ls.dlTotal > 0 {
						p := int(ls.dlCurrent * 100 / ls.dlTotal)
						if p > 99 {
							p = 99
						}
						if p > ls.pct {
							ls.pct = p
						}
						logChunk = fmt.Sprintf("\r\x1b[2K\x1b[36m%s\x1b[0m: Downloading %s / %s (%d%%)", ev.ID, formatBytesShort(ls.dlCurrent), formatBytesShort(ls.dlTotal), ls.pct)
						prevWasOverwrite = true
					}
				}
			default:
				if ls.lastRawSt != ev.Status {
					prefix := ""
					if prevWasOverwrite {
						prefix = "\r\x1b[2K"
						prevWasOverwrite = false
					}
					logChunk = fmt.Sprintf("%s\x1b[36m%s\x1b[0m: %s\r\n", prefix, ev.ID, ev.Status)
				}
			}
			ls.lastRawSt = ev.Status
		} else if ev.Status != "" {
			if strings.HasPrefix(stLower, "digest:") || strings.HasPrefix(stLower, "status:") {
				gate.OnStreamEnd()
			}
			prefix := ""
			if prevWasOverwrite {
				prefix = "\r\x1b[2K"
				prevWasOverwrite = false
			}
			if ev.ID != "" {
				logChunk = fmt.Sprintf("%s%s: %s\r\n", prefix, ev.ID, ev.Status)
			} else {
				logChunk = fmt.Sprintf("%s%s\r\n", prefix, ev.Status)
			}
		}

		rawCount := len(*layerOrder)
		fullLayers := make([]platform.LayerProgress, 0, rawCount)
		inputs := make([]platform.WeightedLayerInput, 0, rawCount)
		for _, id := range *layerOrder {
			l := layers[id]
			fullLayers = append(fullLayers, platform.LayerProgress{
				ID:        l.id,
				Status:    l.status,
				Current:   l.current,
				Total:     l.total,
				SizeBytes: l.sizeBytes,
				Percent:   l.pct,
				Cached:    l.cached,
			})
			inputs = append(inputs, platform.WeightedLayerInput{
				Status:    l.status,
				Cached:    l.cached,
				SizeBytes: l.sizeBytes,
				DLCurrent: l.dlCurrent,
				DLTotal:   l.dlTotal,
				StagePct:  l.pct,
			})
		}
		inputs = append(inputs, platform.CollectUnseenLayerInputs(layerSizes, *layerOrder)...)

		visibleLayers, pendingLayers, totalLayers, completedLayers := gate.Filter(time.Now(), "pulling", fullLayers)

		downloadedBytes, totalBytes, pct := platform.ComputeWeightedPullProgress(inputs)
		if strings.HasPrefix(ev.Status, "Status:") && totalLayers > 0 && completedLayers == totalLayers {
			pct = 85
		}
		emit(platform.PullProgress{
			Phase:           "pulling",
			StatusText:      ev.Status,
			TotalLayers:     totalLayers,
			CompletedLayers: completedLayers,
			DownloadedBytes: downloadedBytes,
			TotalBytes:      totalBytes,
			MaxLayerBytes:   platform.ComputeMaxLayerBytes(inputs),
			Percent:         pct,
			Layers:          visibleLayers,
			PendingLayers:   pendingLayers,
			LogChunk:        logChunk,
		})
	}

	if eventCount == 0 {
		return "", "", io.ErrUnexpectedEOF
	}
	if !sawTerminalStatus {
		if !sawCompletionSignal {
			return "", "", io.ErrUnexpectedEOF
		}
		for id := range attemptLayers {
			if ls := layers[id]; ls != nil && !ls.done {
				return "", "", io.ErrUnexpectedEOF
			}
		}
	}

	if !gate.Ready() && len(*layerOrder) > 0 {
		gate.OnStreamEnd()
		rawCount := len(*layerOrder)
		fullLayers := make([]platform.LayerProgress, 0, rawCount)
		inputs := make([]platform.WeightedLayerInput, 0, rawCount)
		for _, id := range *layerOrder {
			l := layers[id]
			fullLayers = append(fullLayers, platform.LayerProgress{
				ID:        l.id,
				Status:    l.status,
				Current:   l.current,
				Total:     l.total,
				SizeBytes: l.sizeBytes,
				Percent:   l.pct,
				Cached:    l.cached,
			})
			inputs = append(inputs, platform.WeightedLayerInput{
				Status:    l.status,
				Cached:    l.cached,
				SizeBytes: l.sizeBytes,
				DLCurrent: l.dlCurrent,
				DLTotal:   l.dlTotal,
				StagePct:  l.pct,
			})
		}
		visibleLayers, _, totalLayers, completedLayers := gate.Filter(time.Now(), "pulling", fullLayers)
		downloadedBytes, totalBytes, pct := platform.ComputeWeightedPullProgress(inputs)
		emit(platform.PullProgress{
			Phase:           "pulling",
			StatusText:      "Pull complete",
			TotalLayers:     totalLayers,
			CompletedLayers: completedLayers,
			DownloadedBytes: downloadedBytes,
			TotalBytes:      totalBytes,
			MaxLayerBytes:   platform.ComputeMaxLayerBytes(inputs),
			Percent:         pct,
			Layers:          visibleLayers,
		})
	}

	var ii imageInspect
	if err := a.getJSON(ctx, "/images/"+url.PathEscape(targetRef)+"/json", &ii); err != nil {
		return "", "", i18n.NewEngineError(i18n.MsgDockerInspectPulled, err.Error())
	}
	return ii.ID, pickDigestForRepo(fromImg, ii.RepoDigests), nil
}

// pickDigestForRepo 优先返回与目标仓库匹配的 RepoDigest，找不到时退回第一个 sha256 摘要。
func pickDigestForRepo(repo string, repoDigests []string) string {
	want := normalizeRepoName(repo)
	first := ""
	for _, rd := range repoDigests {
		name, d, ok := strings.Cut(rd, "@")
		if !ok || !strings.HasPrefix(d, "sha256:") {
			continue
		}
		if first == "" {
			first = d
		}
		if normalizeRepoName(name) == want {
			return d
		}
	}
	return first
}

func normalizeRepoName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, p := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		s = strings.TrimPrefix(s, p)
	}
	s = strings.TrimPrefix(s, "library/")
	return s
}

func sameNormalizedImageRef(a, b string) bool {
	ra, ta := splitPullImageAndTag(a)
	rb, tb := splitPullImageAndTag(b)
	return normalizeRepoName(ra) == normalizeRepoName(rb) && strings.TrimSpace(ta) == strings.TrimSpace(tb)
}

func splitPullImageAndTag(ref string) (fromImage, tag string) {
	s := strings.TrimSpace(ref)
	if at := strings.Index(s, "@"); at >= 0 {
		base := s[:at]
		dig := s[at+1:]
		// 兼容 repo:tag@sha256:... 格式，剥离 base 中的 :tag（保留带端口的 registry:5000/repo）
		lastSlash := strings.LastIndex(base, "/")
		colon := strings.LastIndex(base, ":")
		if colon > lastSlash {
			base = base[:colon]
		}
		return base, dig
	}
	lastSlash := strings.LastIndex(s, "/")
	colon := strings.LastIndex(s, ":")
	if colon > lastSlash {
		return s[:colon], s[colon+1:]
	}
	return s, "latest"
}

// ReplaceServiceImageInYAML 精确替换 Compose YAML 中指定服务块下的 image: 行，完全保留原文件注释、缩进与其他服务配置。
func ReplaceServiceImageInYAML(raw []byte, serviceName, newImage string) ([]byte, bool) {
	return replaceServiceImageInYAML(raw, serviceName, newImage)
}

// replaceServiceImageInYAML 精确替换 Compose YAML 中指定服务块下的 image: 行，完全保留原文件注释、缩进与其他服务配置。
func replaceServiceImageInYAML(raw []byte, serviceName, newImage string) ([]byte, bool) {
	lines := strings.Split(string(raw), "\n")
	reImg := regexp.MustCompile(`^(\s*image\s*:\s*)("[^"]*"|'[^']*'|[^\s#]+)(.*)$`)

	// 优先使用 yaml.v3 AST 精确定位 services.<serviceName>.image 所在行（自动兼容引号服务名并排除 labels 等子级 image 键）
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err == nil && len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		top := doc.Content[0]
		for i := 0; i+1 < len(top.Content); i += 2 {
			if top.Content[i].Value != "services" || top.Content[i+1].Kind != yaml.MappingNode {
				continue
			}
			svcsMap := top.Content[i+1]
			for j := 0; j+1 < len(svcsMap.Content); j += 2 {
				if svcsMap.Content[j].Value != serviceName || svcsMap.Content[j+1].Kind != yaml.MappingNode {
					continue
				}
				svcBody := svcsMap.Content[j+1]
				for k := 0; k+1 < len(svcBody.Content); k += 2 {
					imgKey := svcBody.Content[k]
					imgVal := svcBody.Content[k+1]
					if imgKey.Value == "image" && imgVal.Kind == yaml.ScalarNode {
						if svcBody.Style&yaml.FlowStyle == 0 && imgKey.Line == imgVal.Line && imgVal.Line >= 1 && imgVal.Line <= len(lines) {
							idx := imgVal.Line - 1
							cr := ""
							lineNoCR := lines[idx]
							if strings.HasSuffix(lineNoCR, "\r") {
								cr = "\r"
								lineNoCR = strings.TrimSuffix(lineNoCR, "\r")
							}
							if m := reImg.FindStringSubmatch(lineNoCR); m != nil {
								replVal := newImage
								if len(m[2]) >= 2 && ((m[2][0] == '"' && m[2][len(m[2])-1] == '"') || (m[2][0] == '\'' && m[2][len(m[2])-1] == '\'')) {
									q := string(m[2][0])
									replVal = q + newImage + q
								}
								lines[idx] = m[1] + replVal + m[3] + cr
								return []byte(strings.Join(lines, "\n")), true
							}
						}
						// 兼容跨行、流式映射或非标准格式：回退使用 AST 节点修改后序列化输出
						imgVal.Value = newImage
						var buf bytes.Buffer
						enc := yaml.NewEncoder(&buf)
						enc.SetIndent(2)
						if encErr := enc.Encode(&doc); encErr == nil {
							_ = enc.Close()
							return buf.Bytes(), true
						}
					}
				}
				// 兼容通过 `<<: *anchor` 继承 image 的服务：在服务映射中显式插入覆写 image 键
				for k := 0; k+1 < len(svcBody.Content); k += 2 {
					if svcBody.Content[k].Value == "<<" {
						svcBody.Content = append(svcBody.Content,
							&yaml.Node{Kind: yaml.ScalarNode, Value: "image"},
							&yaml.Node{Kind: yaml.ScalarNode, Value: newImage},
						)
						var buf bytes.Buffer
						enc := yaml.NewEncoder(&buf)
						enc.SetIndent(2)
						if encErr := enc.Encode(&doc); encErr == nil {
							_ = enc.Close()
							return buf.Bytes(), true
						}
						break
					}
				}
			}
		}
		return raw, false
	}

	inServices := false
	servicesIndent := -1
	inTargetSvc := false
	targetSvcIndent := -1
	svcDirectChildIndent := -1

	for i, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := countLeadingSpaces(line)

		if !inServices {
			if trimmed == "services:" || strings.HasPrefix(trimmed, "services:") {
				inServices = true
				servicesIndent = indent
			}
			continue
		}

		// 若退出了 services: 顶级块
		if indent <= servicesIndent && !strings.HasPrefix(trimmed, "#") {
			inServices = false
			inTargetSvc = false
			continue
		}

		if inTargetSvc && indent <= targetSvcIndent {
			inTargetSvc = false
			svcDirectChildIndent = -1
		}

		if !inTargetSvc {
			for _, prefix := range []string{serviceName + ":", `"` + serviceName + `":`, `'` + serviceName + `':`} {
				if strings.HasPrefix(trimmed, prefix) {
					rest := strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
					if rest == "" || strings.HasPrefix(rest, "#") {
						inTargetSvc = true
						targetSvcIndent = indent
						svcDirectChildIndent = -1
					}
					break
				}
			}
			continue
		}

		if svcDirectChildIndent < 0 {
			svcDirectChildIndent = indent
		}
		if indent != svcDirectChildIndent {
			continue
		}

		// 在目标服务块直接子级查找 image:
		cr := ""
		lineNoCR := line
		if strings.HasSuffix(line, "\r") {
			cr = "\r"
			lineNoCR = strings.TrimSuffix(line, "\r")
		}
		if m := reImg.FindStringSubmatch(lineNoCR); m != nil {
			lines[i] = m[1] + newImage + m[3] + cr
			return []byte(strings.Join(lines, "\n")), true
		}
	}
	return raw, false
}

func countLeadingSpaces(s string) int {
	n := 0
	for _, r := range s {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func readBodyString(r io.Reader) string {
	var b bytes.Buffer
	_, _ = io.Copy(&b, io.LimitReader(r, 4096))
	return strings.TrimSpace(b.String())
}

// ParseComposeServiceNames 按声明顺序解析 Compose YAML 中 services 块下的全部服务名称（兼容仅使用 build 而无 image 的服务）。
func ParseComposeServiceNames(rawYAML string) ([]string, error) {
	if strings.TrimSpace(rawYAML) == "" {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "empty content")
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(rawYAML), &root); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, err.Error())
	}
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing services map")
	}
	top := root.Content[0]
	var svcNode *yaml.Node
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value == "services" {
			svcNode = top.Content[i+1]
			break
		}
	}
	if svcNode == nil || svcNode.Kind != yaml.MappingNode || len(svcNode.Content) == 0 {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing services map")
	}
	names := make([]string, 0, len(svcNode.Content)/2)
	seen := make(map[string]bool, len(svcNode.Content)/2)
	for i := 0; i+1 < len(svcNode.Content); i += 2 {
		name := strings.TrimSpace(svcNode.Content[i].Value)
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing services map")
	}
	return names, nil
}

// ValidateComposeYAML 校验 Compose YAML 语法并提取其中的 services.<name>.image 声明映射。
func ValidateComposeYAML(rawYAML string) (map[string]string, error) {
	if _, err := ParseComposeServiceNames(rawYAML); err != nil {
		return nil, err
	}
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(rawYAML), &doc); err != nil {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, err.Error())
	}
	if len(doc.Services) == 0 {
		return nil, i18n.NewEngineError(i18n.MsgComposeInvalidYAML, "missing services map")
	}
	images := make(map[string]string, len(doc.Services))
	for svcName, svcMap := range doc.Services {
		if svcMap == nil {
			continue
		}
		if img, ok := svcMap["image"].(string); ok && strings.TrimSpace(img) != "" {
			images[svcName] = strings.TrimSpace(img)
		}
	}
	return images, nil
}

// ComposeServiceMountSet 记录单个 Compose 服务引用的宿主机目录与命名卷集合。
type ComposeServiceMountSet struct {
	HostPaths []string
	Volumes   []string
}

func isHostMountSourceSyntax(src string) bool {
	if src == "." || src == ".." || src == "~" {
		return true
	}
	if strings.HasPrefix(src, "/") || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || strings.HasPrefix(src, "~/") || strings.HasPrefix(src, "~\\") {
		return true
	}
	if strings.ContainsAny(src, "/\\") {
		return true
	}
	return len(src) >= 2 && src[1] == ':'
}

func resolveComposeMountHostPath(workDir, src string) string {
	s := strings.TrimSpace(src)
	if s == "" || s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") {
		return ""
	}
	if !strings.HasPrefix(s, "/") && !(len(s) >= 2 && s[1] == ':') {
		if strings.TrimSpace(workDir) == "" {
			return ""
		}
		s = filepath.ToSlash(filepath.Join(workDir, s))
	}
	norm := platform.NormalizeHostPath(s)
	if norm == "/etc/localtime" || norm == "/etc/timezone" {
		return ""
	}
	return norm
}

// ParseComposeServiceMounts 提取 Compose YAML 中每个服务声明引用的宿主机挂载目录与命名数据卷。
func ParseComposeServiceMounts(yamlBytes []byte, workDir, projectName string, env map[string]string) map[string]ComposeServiceMountSet {
	var doc struct {
		Services map[string]struct {
			Volumes []any `yaml:"volumes"`
		} `yaml:"services"`
		Volumes map[string]any `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil || len(doc.Services) == 0 {
		return nil
	}

	topVolNames := make(map[string]string)
	for volKey, rawVal := range doc.Volumes {
		if m, ok := rawVal.(map[string]any); ok {
			if custom, ok := m["name"].(string); ok {
				expanded := strings.TrimSpace(expandEnv(custom, env))
				if expanded != "" {
					topVolNames[volKey] = expanded
				}
			}
		}
	}

	out := make(map[string]ComposeServiceMountSet, len(doc.Services))
	rawProjPrefix := strings.TrimSpace(projectName)
	normProjPrefix := NormalizeComposeProjectPrefix(projectName)
	for svcName, svcBody := range doc.Services {
		var paths []string
		var vols []string
		seenP := make(map[string]bool)
		seenV := make(map[string]bool)
		addPath := func(p string) {
			if p != "" && !seenP[p] {
				seenP[p] = true
				paths = append(paths, p)
			}
		}
		addVol := func(v string) {
			v = strings.TrimSpace(v)
			if v == "" {
				return
			}
			for _, cand := range []string{v, topVolNames[v], func() string {
				if normProjPrefix != "" {
					return normProjPrefix + "_" + v
				}
				return ""
			}(), func() string {
				if rawProjPrefix != "" {
					return rawProjPrefix + "_" + v
				}
				return ""
			}()} {
				if cand != "" && !seenV[cand] {
					seenV[cand] = true
					vols = append(vols, cand)
				}
			}
		}

		for _, entry := range svcBody.Volumes {
			switch v := entry.(type) {
			case string:
				expanded := strings.TrimSpace(expandEnv(v, env))
				if expanded == "" {
					continue
				}
				fields := SplitComposeColonFields(expanded)
				if len(fields) < 2 {
					continue
				}
				src := strings.TrimSpace(fields[0])
				if src == "" {
					continue
				}
				if isHostMountSourceSyntax(src) {
					addPath(resolveComposeMountHostPath(workDir, src))
				} else {
					addVol(src)
				}
			case map[string]any:
				typ, _ := v["type"].(string)
				typ = strings.ToLower(strings.TrimSpace(typ))
				srcRaw, _ := v["source"].(string)
				src := strings.TrimSpace(expandEnv(srcRaw, env))
				if src == "" {
					continue
				}
				if typ == "bind" || (typ == "" && isHostMountSourceSyntax(src)) {
					addPath(resolveComposeMountHostPath(workDir, src))
				} else if typ == "volume" || typ == "" {
					addVol(src)
				}
			}
		}
		out[svcName] = ComposeServiceMountSet{
			HostPaths: paths,
			Volumes:   vols,
		}
	}
	return out
}

// ComposeHasInvalidVolumeTarget 检查 Compose YAML 自身是否显式声明了非绝对路径的非法容器挂载目标。
func ComposeHasInvalidVolumeTarget(yamlBytes []byte) bool {
	var doc struct {
		Services map[string]struct {
			Volumes []any `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil || len(doc.Services) == 0 {
		return false
	}
	checkTarget := func(tgt string) bool {
		t := strings.TrimSpace(tgt)
		if t == "" || strings.HasPrefix(t, "$") {
			return false
		}
		return !IsValidContainerMountPath(t)
	}
	for _, svc := range doc.Services {
		for _, entry := range svc.Volumes {
			switch v := entry.(type) {
			case string:
				s := strings.TrimSpace(v)
				if s == "" {
					continue
				}
				fields := SplitComposeColonFields(s)
				if len(fields) == 1 {
					if checkTarget(fields[0]) {
						return true
					}
					continue
				}
				if len(fields) >= 2 && checkTarget(fields[1]) {
					return true
				}
			case map[string]any:
				if tgt, ok := v["target"].(string); ok && checkTarget(tgt) {
					return true
				}
			}
		}
	}
	return false
}

func unionOrderedStrings(groups ...[]string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, g := range groups {
		for _, item := range g {
			s := strings.TrimSpace(item)
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func diffOrderedStrings(before, after []string) []string {
	afterSet := make(map[string]bool, len(after))
	for _, s := range after {
		afterSet[strings.TrimSpace(s)] = true
	}
	var removed []string
	seen := make(map[string]bool)
	for _, s := range before {
		s = strings.TrimSpace(s)
		if s != "" && !afterSet[s] && !seen[s] {
			seen[s] = true
			removed = append(removed, s)
		}
	}
	return removed
}

func resolvePrimaryComposeFile(project *platform.ProjectInfo) string {
	if project == nil {
		return ""
	}
	if len(project.ConfigFiles) > 0 && strings.TrimSpace(project.ConfigFiles[0]) != "" {
		return resolvePath(project.WorkingDir, strings.TrimSpace(project.ConfigFiles[0]))
	}
	if strings.TrimSpace(project.WorkingDir) != "" {
		return resolvePath(project.WorkingDir, "compose.yaml")
	}
	return ""
}

func (a *Adapter) readPrimaryComposeBytes(ctx context.Context, project *platform.ProjectInfo) (string, []byte, error) {
	p := resolvePrimaryComposeFile(project)
	if p == "" {
		return "", nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	b, err := a.tr.ReadFile(ctx, p)
	if err != nil && len(project.ConfigFiles) == 0 && project.WorkingDir != "" {
		for _, alt := range []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
			altPath := resolvePath(project.WorkingDir, alt)
			if b2, err2 := a.tr.ReadFile(ctx, altPath); err2 == nil {
				return altPath, b2, nil
			}
		}
	}
	if err != nil {
		return "", nil, err
	}
	return p, b, nil
}

func (a *Adapter) readExtraComposeServiceNames(ctx context.Context, project *platform.ProjectInfo) []string {
	if project == nil || len(project.ConfigFiles) <= 1 {
		return nil
	}
	var extra []string
	for _, cf := range project.ConfigFiles[1:] {
		cf = strings.TrimSpace(cf)
		if cf == "" {
			continue
		}
		if b, err := a.tr.ReadFile(ctx, resolvePath(project.WorkingDir, cf)); err == nil {
			if svcs, pErr := ParseComposeServiceNames(string(b)); pErr == nil {
				extra = append(extra, svcs...)
			}
		}
	}
	return unionOrderedStrings(extra)
}

func (a *Adapter) listLiveComposeServiceNames(ctx context.Context, projName string) []string {
	projName = strings.TrimSpace(projName)
	if projName == "" || a == nil || a.tr == nil {
		return nil
	}
	var list []containerSummary
	if err := a.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return nil
	}
	var names []string
	for _, cs := range list {
		if cs.Labels["dkstore.self"] == "true" || isDKStoreBackupContainer(cs.Names, "") {
			continue
		}
		if cs.Labels["com.docker.compose.project"] == projName {
			if svc := strings.TrimSpace(cs.Labels["com.docker.compose.service"]); svc != "" {
				names = append(names, svc)
			}
		}
	}
	return unionOrderedStrings(names)
}

// InspectProjectComposeServices 返回当前 Compose 项目的组合生效服务集合与附加文件保留服务集合。
func (a *Adapter) InspectProjectComposeServices(ctx context.Context, project *platform.ProjectInfo) (*platform.ComposeServiceSetSummary, error) {
	var primarySvcs []string
	if _, origBytes, err := a.readPrimaryComposeBytes(ctx, project); err == nil {
		primarySvcs, _ = ParseComposeServiceNames(string(origBytes))
	}
	extraSvcs := a.readExtraComposeServiceNames(ctx, project)
	var projName string
	if project != nil {
		projName = project.Name
	}
	liveSvcs := a.listLiveComposeServiceNames(ctx, projName)
	eff := unionOrderedStrings(primarySvcs, extraSvcs, liveSvcs)
	if len(eff) == 0 {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	return &platform.ComposeServiceSetSummary{
		EffectiveServices: eff,
		ExtraFileServices: extraSvcs,
	}, nil
}

// GetProjectCompose 读取 Compose 项目的当前主 YAML 文件内容。
func (a *Adapter) GetProjectCompose(ctx context.Context, project *platform.ProjectInfo) (string, error) {
	_, b, err := a.readPrimaryComposeBytes(ctx, project)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// UpdateProjectCompose 备份原 Compose 文件、写入新版 YAML 并执行拉取与重建；若未确认移除旧服务则拒绝改写，失败时自动写回原文件并恢复原容器（附录 D.4）。
func (a *Adapter) UpdateProjectCompose(
	ctx context.Context,
	appName string,
	project *platform.ProjectInfo,
	newYAML string,
	onProgress func(platform.PullProgress),
) error {
	return a.UpdateProjectComposeWithOptions(ctx, appName, project, newYAML, platform.ComposeUpdateOptions{}, onProgress)
}

// UpdateProjectComposeWithOptions 支持在核验多文件有效服务集合后执行受控更新，并在成功后按用户确认清理被移除服务的关联镜像与文件/卷。
func (a *Adapter) UpdateProjectComposeWithOptions(
	ctx context.Context,
	appName string,
	project *platform.ProjectInfo,
	newYAML string,
	opts platform.ComposeUpdateOptions,
	onProgress func(platform.PullProgress),
) error {
	if _, err := ValidateComposeYAML(newYAML); err != nil {
		return err
	}
	newPrimarySvcs, err := ParseComposeServiceNames(newYAML)
	if err != nil {
		return err
	}
	execTr, ok := a.tr.(transport.ExecutableTransport)
	if !ok {
		return &platform.UpdateError{
			Code:    "capability_unsupported",
			Message: i18n.EngineDetail(i18n.MsgDockerNoExec),
		}
	}
	if project == nil {
		return i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	projName := project.Name
	if projName == "" {
		projName = appName
	}

	origComposePath, origBytes, origReadErr := a.readPrimaryComposeBytes(ctx, project)
	customTarget := strings.TrimSpace(opts.TargetComposePath)
	relocated := false
	composePath := origComposePath

	if customTarget != "" {
		cleanTarget, vErr := transport.ValidateFullWriteFilePath(customTarget)
		if vErr != nil {
			return vErr
		}
		normTarget := normalizeComposePosixPath(cleanTarget)
		if normTarget == "" || normTarget == "/" || platform.IsProtectedHostPath(posixDirOf(normTarget)) {
			return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
		if origComposePath == "" || normTarget != normalizeComposePosixPath(origComposePath) {
			relocated = true
		}
		composePath = normTarget
		// 服务端二次校验：严禁覆盖其他正在运行中容器使用的配置目录（失败关闭）
		if _, hasFS := a.tr.(transport.HostFSTransport); hasFS {
			chk, cErr := a.CheckComposeSaveDir(ctx, appName, project, posixDirOf(normTarget), "")
			if cErr != nil {
				return cErr
			}
			if chk != nil && chk.ExistKind == "other_running" {
				return &platform.UpdateError{
					Code:    "external_conflict",
					Message: i18n.EngineDetail(i18n.MsgComposeTargetInUse, chk.Owner),
				}
			}
		}
	} else if composePath == "" {
		composePath = resolvePrimaryComposeFile(project)
	}
	if composePath == "" {
		return i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	effectiveWorkDir := project.WorkingDir
	if relocated || strings.TrimSpace(effectiveWorkDir) == "" || origReadErr != nil {
		effectiveWorkDir = posixDirOf(composePath)
	}
	if relocated && strings.TrimSpace(project.WorkingDir) != "" {
		newYAML = RelocateComposeRelativePaths(newYAML, project.WorkingDir, effectiveWorkDir)
	}

	var origPrimarySvcs []string
	if origReadErr == nil {
		origPrimarySvcs, _ = ParseComposeServiceNames(string(origBytes))
	}
	var extraSvcs []string
	if !relocated {
		extraSvcs = a.readExtraComposeServiceNames(ctx, project)
	}
	liveSvcs := a.listLiveComposeServiceNames(ctx, projName)
	effectiveBefore := unionOrderedStrings(origPrimarySvcs, extraSvcs, liveSvcs)
	effectiveAfter := unionOrderedStrings(newPrimarySvcs, extraSvcs)
	removedSvcs := diffOrderedStrings(effectiveBefore, effectiveAfter)
	addedSvcs := diffOrderedStrings(effectiveAfter, effectiveBefore)
	if len(removedSvcs) > 0 && !opts.ConfirmRemoveServices {
		return &platform.ComposeServicesRemovedError{
			RemovedServices: removedSvcs,
			AddedServices:   addedSvcs,
		}
	}

	var removalPlan *inspectedDeletePlan
	if len(removedSvcs) > 0 && (opts.DeleteRemovedImages || len(opts.DeleteRemovedFileIDs) > 0) {
		removalPlan, _ = a.inspectComposeServiceRemovalPlan(ctx, appName, project, newYAML, opts.EnvPath, opts.EnvContent, removedSvcs)
	}

	// 检查实际写入目标文件在本次写入前的状态，用于冲突保护或失败回滚还原
	var prevTargetBytes []byte
	targetExistedBefore := false
	expectedSHA := ""
	if !relocated && origReadErr == nil {
		prevTargetBytes = origBytes
		targetExistedBefore = true
		origSum := sha256.Sum256(origBytes)
		expectedSHA = hex.EncodeToString(origSum[:])
	} else if b, rErr := a.tr.ReadFile(ctx, composePath); rErr == nil {
		prevTargetBytes = b
		targetExistedBefore = true
	} else if !transport.IsNotExistError(rErr) {
		return &platform.UpdateError{
			Code:    "recreate_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, rErr.Error()),
		}
	}

	lastPhase := "precheck"
	emit := func(p platform.PullProgress) {
		if p.Phase != "" {
			lastPhase = p.Phase
		}
		if onProgress != nil {
			onProgress(p)
		}
	}
	emit(platform.PullProgress{
		Phase:      "precheck",
		StatusText: "Writing updated compose configuration",
		Percent:    0,
		LogChunk:   fmt.Sprintf("Writing updated Compose configuration to %s ...\r\n", composePath),
	})

	defaultEnvPath := effectiveWorkDir + "/.env"
	targetEnvPath := defaultEnvPath
	if strings.TrimSpace(opts.EnvPath) != "" {
		cleanEnv, vErr := transport.ValidateFullWriteFilePath(opts.EnvPath)
		if vErr != nil {
			return vErr
		}
		// 另存至新目录时，若传入的仍是原项目同目录的 .env，自动重定位至新目录避免写回只读/已删旧目录
		if relocated && strings.TrimSpace(project.WorkingDir) != "" {
			oldDefaultEnv := normalizeComposePosixPath(project.WorkingDir) + "/.env"
			if normalizeComposePosixPath(cleanEnv) == oldDefaultEnv {
				cleanEnv = defaultEnvPath
			}
		}
		targetEnvPath = cleanEnv
	} else if len(project.EnvFiles) > 0 && strings.TrimSpace(project.EnvFiles[0]) != "" && !relocated {
		targetEnvPath = resolvePath(effectiveWorkDir, strings.TrimSpace(project.EnvFiles[0]))
	}
	var (
		wroteEnvFile     bool
		envExistedBefore bool
		prevEnvBytes     []byte
		curEnvBytes      []byte
		envReadErr       error
	)
	if oldEnv, rErr := a.tr.ReadFile(ctx, targetEnvPath); rErr == nil {
		envExistedBefore = true
		prevEnvBytes = oldEnv
		curEnvBytes = oldEnv
	} else if !transport.IsNotExistError(rErr) {
		// NOTE: 未修改 .env 时（opts.EnvContent == nil）允许延迟忽略 .env 读权限错误（如 root:root 0600），
		// 仅在确实需要改写 .env 时才拦截，避免阻断仅改 compose.yaml 的更新流程。
		envReadErr = rErr
	}
	if opts.EnvContent != nil {
		if envReadErr != nil {
			return &platform.UpdateError{
				Code:    "recreate_failed",
				Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, targetEnvPath, envReadErr.Error()),
			}
		}
		curEnvBytes = []byte(*opts.EnvContent)
		if envExistedBefore || strings.TrimSpace(*opts.EnvContent) != "" || targetEnvPath != defaultEnvPath {
			if err := a.WriteHostFile(ctx, targetEnvPath, curEnvBytes, 0o600); err != nil {
				return &platform.UpdateError{
					Code:    "recreate_failed",
					Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, targetEnvPath, err.Error()),
				}
			}
			wroteEnvFile = true
		}
	}
	rollbackEnv := func(rctx context.Context) {
		// NOTE: .env 回滚属尽力而为清理，不对“更新失败且磁盘二次写回再失败”的双重故障叠加额外报错分支。
		if !wroteEnvFile {
			return
		}
		if envExistedBefore {
			_ = a.WriteHostFile(rctx, targetEnvPath, prevEnvBytes, 0o600)
		} else if cleanTr, ok := execTr.(transport.CleanupTransport); ok {
			_ = cleanTr.RemoveHostPaths(rctx, []string{targetEnvPath})
		}
	}

	newBytes := []byte(newYAML)
	if err := execTr.WriteFileAtomic(ctx, composePath, newBytes, expectedSHA); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
		rollbackEnv(rctx)
		cancel()
		if errors.Is(err, transport.ErrFileConflict) {
			return &platform.UpdateError{
				Code:    "external_conflict",
				Message: i18n.EngineDetail(i18n.MsgDockerComposeChanged),
			}
		}
		return &platform.UpdateError{
			Code:    "recreate_failed",
			Message: i18n.EngineDetail(i18n.MsgDockerComposeWrite, composePath, err.Error()),
		}
	}
	writtenSum := sha256.Sum256(newBytes)
	writtenSHA := hex.EncodeToString(writtenSum[:])

	cfgFiles := project.ConfigFiles
	envFiles := project.EnvFiles
	if relocated || origReadErr != nil || len(cfgFiles) == 0 {
		cfgFiles = []string{composePath}
		if relocated {
			oldDefaultEnv := ""
			if strings.TrimSpace(project.WorkingDir) != "" {
				oldDefaultEnv = normalizeComposePosixPath(project.WorkingDir) + "/.env"
			}
			var validEnv []string
			for _, ef := range envFiles {
				fullEnv := resolvePath(project.WorkingDir, ef)
				if (wroteEnvFile || envExistedBefore) && oldDefaultEnv != "" && normalizeComposePosixPath(fullEnv) == oldDefaultEnv {
					// 新目录已有或刚写入目标 .env 时跳过旧目录默认 .env，避免显式 --env-file 覆盖新目录重定位后的 .env
					continue
				}
				if _, eErr := a.tr.ReadFile(ctx, fullEnv); eErr == nil {
					validEnv = append(validEnv, fullEnv)
				}
			}
			envFiles = validEnv
		} else {
			envFiles = nil
		}
	}
	if (targetEnvPath != defaultEnvPath || len(envFiles) > 0) && (wroteEnvFile || envExistedBefore) {
		hasTargetEnv := false
		for _, ef := range envFiles {
			if resolvePath(effectiveWorkDir, ef) == targetEnvPath {
				hasTargetEnv = true
				break
			}
		}
		if !hasTargetEnv {
			if wroteEnvFile {
				envFiles = append(envFiles, targetEnvPath)
			} else {
				envFiles = append([]string{targetEnvPath}, envFiles...)
			}
		}
	}

	wantRemoveServices := len(removedSvcs) > 0 && opts.ConfirmRemoveServices
	removeOrphans := wantRemoveServices
	if removeOrphans {
		var curProjList []containerSummary
		if err := a.getJSON(ctx, "/containers/json?all=1", &curProjList); err != nil {
			// 容器列表查询失败时失败关闭，禁用 --remove-orphans 交由后续定向清理逻辑处理，防止误删 dkstore.self
			removeOrphans = false
		} else {
			for _, cs := range curProjList {
				if cs.Labels["dkstore.self"] == "true" && strings.EqualFold(strings.TrimSpace(cs.Labels["com.docker.compose.project"]), projName) {
					// 同项目内包含 DKStore 自身容器时禁用 --remove-orphans，防止自删，交由定向清理跳过自身容器
					removeOrphans = false
					break
				}
			}
		}
	}
	preserveStopped := opts.StartAfter != nil && !*opts.StartAfter
	allBeforeRunningSvcs := a.listRunningComposeServiceNames(ctx, projName, effectiveBefore)
	var beforeRunningSvcs []string
	if preserveStopped {
		beforeRunningSvcs = a.listRunningComposeServiceNames(ctx, projName, effectiveAfter)
	}
	cmdDesc := "Running docker compose pull & up -d ...\r\n"
	if preserveStopped {
		cmdDesc = "Running docker compose pull & up --no-start ...\r\n"
	} else if removeOrphans {
		cmdDesc = "Running docker compose pull & up -d --remove-orphans ...\r\n"
	}

	parser := platform.NewComposeStreamParserWithSizes(opts.LayerSizes)
	emit(platform.PullProgress{
		Phase:      "pulling",
		StatusText: "Pulling images and recreating Compose project",
		Percent:    0,
		LogChunk:   cmdDesc,
	})

	var runErr error
	pullViaCompose := true
	if svcImgs, vErr := ValidateComposeYAML(newYAML); vErr == nil && len(svcImgs) > 0 {
		collectBuildSvcs := func(raw string, dst map[string]bool) {
			var doc struct {
				Services map[string]struct {
					Build any `yaml:"build"`
				} `yaml:"services"`
			}
			if yaml.Unmarshal([]byte(raw), &doc) == nil {
				for sName, svc := range doc.Services {
					if svc.Build != nil {
						dst[sName] = true
					}
				}
			}
		}
		buildSvcs := make(map[string]bool)
		collectBuildSvcs(newYAML, buildSvcs)
		// 合并 cfgFiles[1:] 覆盖文件的镜像定义，避免多文件 Compose 预拉取遗漏覆盖镜像
		if !relocated && len(cfgFiles) > 1 {
			for _, extraCF := range cfgFiles[1:] {
				fullExtra := resolvePath(effectiveWorkDir, extraCF)
				if eb, eErr := a.tr.ReadFile(ctx, fullExtra); eErr == nil && len(eb) > 0 {
					collectBuildSvcs(string(eb), buildSvcs)
					if extraImgs, evErr := ValidateComposeYAML(string(eb)); evErr == nil {
						for sName, sImg := range extraImgs {
							if strings.TrimSpace(sImg) != "" {
								svcImgs[sName] = sImg
							}
						}
					}
				}
			}
		}
		envMap := ParseDotEnv(curEnvBytes)
		resolvedRefs := make([]string, 0, len(svcImgs))
		hasAuthOrMirror := false
		allConcrete := true
		for sName, rawRef := range svcImgs {
			if buildSvcs[sName] {
				// 声明了 build 的本地构建服务不强行从远端拉取镜像
				continue
			}
			ref := strings.TrimSpace(ExpandEnv(rawRef, envMap))
			if ref == "" {
				continue
			}
			// 含未展开变量或展开后出现悬挂冒号（如 `${TAG}` 未赋值变成 `nginx:`）时交回 compose pull
			if strings.Contains(ref, "$") || strings.HasSuffix(ref, ":") || strings.HasSuffix(ref, "@") {
				allConcrete = false
				break
			}
			resolvedRefs = append(resolvedRefs, ref)
			if opts.RegistryAuths[ref] != "" {
				hasAuthOrMirror = true
			}
			regHost, _, _ := splitImageRegistryAndRepoPath(ref)
			if regHost != "" && regHost != "docker.io" {
				for _, mp := range opts.MirrorPairs {
					if NormalizeRegistrySource(mp.Source) == regHost && len(mp.URLs) > 0 {
						hasAuthOrMirror = true
						break
					}
				}
			}
		}
		if hasAuthOrMirror && allConcrete && len(resolvedRefs) > 0 {
			prePullOK := true
			seenRef := make(map[string]bool)
			for _, ref := range resolvedRefs {
				if seenRef[ref] {
					continue
				}
				seenRef[ref] = true
				if _, _, pErr := a.pullImageWithMirrorPairsAndAuth(ctx, execTr, ref, opts.RegistryAuths[ref], opts.MirrorAuths, opts.LayerSizes, opts.MirrorPairs, emit); pErr != nil {
					prePullOK = false
					runErr = fmt.Errorf("compose pull: %w", pErr)
					break
				}
			}
			if prePullOK {
				pullViaCompose = false
			}
		}
	}

	handledNoStart := false
	if runErr == nil && preserveStopped {
		if lcTr, ok := execTr.(transport.ComposeLifecycleTransport); ok {
			handledNoStart = true
			_, runErr = lcTr.ExecComposeProjectNoStart(ctx, effectiveWorkDir, cfgFiles, envFiles, projName, pullViaCompose, removeOrphans, beforeRunningSvcs, func(chunk string) {
				emit(parser.Feed(chunk))
			})
			if runErr == nil {
				parser.FlushEmit(emit)
			} else {
				parser.Flush()
			}
		}
	}
	if runErr == nil && !handledNoStart {
		if optsTr, ok := execTr.(transport.ComposeProjectOptionsTransport); ok {
			_, runErr = optsTr.ExecComposeProjectWithOptions(ctx, effectiveWorkDir, cfgFiles, envFiles, projName, pullViaCompose, removeOrphans, func(chunk string) {
				emit(parser.Feed(chunk))
			})
			if runErr == nil {
				parser.FlushEmit(emit)
			} else {
				parser.Flush()
			}
		} else if streamTr, ok := execTr.(transport.StreamingComposeTransport); ok {
			_, runErr = streamTr.ExecComposeProjectStream(ctx, effectiveWorkDir, cfgFiles, envFiles, projName, removeOrphans, func(chunk string) {
				emit(parser.Feed(chunk))
			})
			if runErr == nil {
				parser.FlushEmit(emit)
			} else {
				parser.Flush()
			}
		} else {
			var out string
			out, runErr = execTr.ExecComposeProject(ctx, effectiveWorkDir, cfgFiles, envFiles, projName, pullViaCompose)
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
		defer cancel()
		errCode := "recreate_failed"
		if lastPhase == "pulling" || strings.Contains(strings.ToLower(runErr.Error()), "compose pull:") {
			errCode = "pull_failed"
		}

		rollbackEnv(rctx)
		if targetExistedBefore {
			if rErr := execTr.WriteFileAtomic(rctx, composePath, prevTargetBytes, writtenSHA); rErr != nil {
				return &platform.UpdateError{
					Code:    "recreate_failed",
					Message: i18n.EngineDetail(i18n.MsgDockerComposeRestoreErr, runErr.Error(), rErr.Error()),
				}
			}
		} else if cleanTr, ok := execTr.(transport.CleanupTransport); ok {
			_ = cleanTr.RemoveHostPaths(rctx, []string{composePath})
		}

		if len(addedSvcs) > 0 {
			a.ensureRemovedComposeServicesDeleted(rctx, execTr, projName, addedSvcs)
		}
		if origReadErr == nil {
			rbWorkDir := strings.TrimSpace(project.WorkingDir)
			if rbWorkDir == "" {
				rbWorkDir = posixDirOf(origComposePath)
			}
			rbCfgFiles := project.ConfigFiles
			if len(rbCfgFiles) == 0 {
				rbCfgFiles = []string{origComposePath}
			}
			var rbErr error
			if lcTr, ok := execTr.(transport.ComposeLifecycleTransport); ok {
				// 回滚严格按更新前真实运行集合 allBeforeRunningSvcs 还原启停态，不强启原本已停止的服务
				_, rbErr = lcTr.ExecComposeProjectNoStart(rctx, rbWorkDir, rbCfgFiles, project.EnvFiles, projName, false, false, allBeforeRunningSvcs, nil)
			} else {
				_, rbErr = execTr.ExecComposeProject(rctx, rbWorkDir, rbCfgFiles, project.EnvFiles, projName, false)
			}
			if rbErr != nil {
				return &platform.UpdateError{
					Code:    "recreate_failed",
					Message: i18n.EngineDetail(i18n.MsgDockerComposeRebuildErr, runErr.Error(), rbErr.Error()),
				}
			}
			return &platform.UpdateError{
				Code:    errCode,
				Message: i18n.EngineDetail(i18n.MsgDockerComposeRestored, runErr.Error()),
			}
		}
		return &platform.UpdateError{
			Code:    errCode,
			Message: runErr.Error(),
		}
	}

	project.WorkingDir = effectiveWorkDir
	project.ConfigFiles = cfgFiles
	project.EnvFiles = envFiles
	project.SourceReadable = true

	if wantRemoveServices {
		a.ensureRemovedComposeServicesDeleted(ctx, execTr, projName, removedSvcs)
		if removalPlan != nil {
			a.executeComposeRemovalCleanup(ctx, execTr, removalPlan, opts.DeleteRemovedImages, opts.DeleteRemovedFileIDs)
		}
	}

	emit(platform.PullProgress{
		Phase:      "done",
		StatusText: "Compose project updated",
		Percent:    100,
		LogChunk:   "Compose project update completed.\r\n",
	})
	return nil
}
