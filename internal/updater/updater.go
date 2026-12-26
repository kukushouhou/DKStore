// Package updater 编排单服务一键更新、自定义版本切换、分层下载实时进度广播、整项目新版配置更新与有条件回退（立项文档 §7 / §8 / §9 / 附录 D.3 / D.4）。
package updater

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/classify"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/inventory"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
	"github.com/kukushouhou/DKStore/rules"
	"gopkg.in/yaml.v3"
)

// Job 是对外返回与 SSE 广播的更新/回退任务模型。
type Job struct {
	ID                 string                `json:"id"`
	Kind               string                `json:"kind"` // upgrade | rollback
	HostID             string                `json:"hostId"`
	HostName           string                `json:"hostName"`
	AppKey             string                `json:"appKey"`
	AppName            string                `json:"appName"`
	ServiceKey         string                `json:"serviceKey"`
	ServiceName        string                `json:"serviceName"`
	Source             string                `json:"source"`
	Status             string                `json:"status"` // queued | running | succeeded | failed
	Phase              string                `json:"phase"`  // precheck | pulling | recreating | verifying | done
	Progress           platform.PullProgress `json:"progress"`
	OldImageRef        string                `json:"oldImageRef"`
	OldImageID         string                `json:"oldImageId,omitempty"`
	OldRepoDigest      string                `json:"oldRepoDigest,omitempty"`
	OldVersion         string                `json:"oldVersion,omitempty"`
	OldResolvedTag     string                `json:"oldResolvedTag,omitempty"`
	OldMatchedTags     []string              `json:"oldMatchedTags,omitempty"`
	TargetImageRef     string                `json:"targetImageRef"`
	TargetRepoDigest   string                `json:"targetRepoDigest,omitempty"`
	TargetVersion      string                `json:"targetVersion,omitempty"`
	TargetResolvedTag  string                `json:"targetResolvedTag,omitempty"`
	TargetMatchedTags  []string              `json:"targetMatchedTags,omitempty"`
	NewImageID         string                `json:"newImageId,omitempty"`
	NewRepoDigest      string                `json:"newRepoDigest,omitempty"`
	RollbackEligible   bool                  `json:"rollbackEligible"`
	RollbackRef        string                `json:"rollbackRef,omitempty"`
	RollbackReason     string                `json:"rollbackReason,omitempty"`
	RollbackReasonText string                `json:"rollbackReasonText,omitempty"`
	Retryable          bool                  `json:"retryable"`
	ErrorCode          string                `json:"errorCode,omitempty"`
	ErrorMsg           string                `json:"errorMsg,omitempty"`
	ErrorTitle         string                `json:"errorTitle,omitempty"`
	ErrorDetail        string                `json:"errorDetail,omitempty"`
	ErrorAction        string                `json:"errorAction,omitempty"`
	rawErrorMsg        string
	configuredMirrors  []string
	redactSecrets      []string
	startAfter         *bool
	localImageOnly     bool
	localImageID       string
	Logs               string                `json:"logs,omitempty"`
	LogChunk           string                `json:"logChunk,omitempty"`
	LogOffset          int                   `json:"logOffset,omitempty"`
	StartedAt          int64                 `json:"startedAt"`
	FinishedAt         int64                 `json:"finishedAt,omitempty"`
}

// LocalizeFor 按请求语言格式化错误消息、回退不可用说明与目标版本显示。
func (j Job) LocalizeFor(lang i18n.Lang) Job {
	if j.ErrorCode != "" {
		raw := j.rawErrorMsg
		if raw == "" {
			raw = j.ErrorMsg
		}
		j.ErrorMsg = i18n.FormatUpdateError(lang, j.ErrorCode, raw)
		st := i18n.FormatStructuredUpdateError(lang, j.ErrorCode, raw)
		j.ErrorTitle = st.Title
		j.ErrorDetail = st.Detail
		j.ErrorAction = st.Action
	}
	if j.RollbackReason != "" {
		j.RollbackReasonText = i18n.FormatRollbackReason(lang, j.RollbackReason)
	}
	if j.TargetVersion != "" {
		j.TargetVersion = i18n.FormatTargetVersion(lang, j.TargetVersion)
	}
	return j
}

// UpdateItemRequest 是单个服务的更新请求（支持自定义目标版本标签与更新后提醒策略，附录 D.3）。
type UpdateItemRequest struct {
	ServiceKey        string `json:"serviceKey"`
	TargetTag         string `json:"targetTag,omitempty"`
	TargetImageRef    string `json:"targetImageRef,omitempty"`
	PolicyMode        string `json:"policyMode,omitempty"` // "" | "all" | "skip_latest" | "prefix" | "forever"
	PolicyPrefix      string `json:"policyPrefix,omitempty"`
	SkipTargetTag     string `json:"skipTargetTag,omitempty"`
	StartAfter        *bool  `json:"startAfter,omitempty"`
	skipManifestCheck bool
}

// ComposeUpdateRequest 是整项目/单容器 YAML 按新版配置更新的异步任务请求（附录 E.4）。
type ComposeUpdateRequest struct {
	AppKey                string   `json:"appKey"`
	Content               string   `json:"content"`
	TargetComposePath     string   `json:"targetComposePath,omitempty"`
	EnvPath               string   `json:"envPath,omitempty"`
	EnvContent            *string  `json:"envContent,omitempty"`
	ServiceKey            string   `json:"serviceKey,omitempty"`
	PolicyMode            string   `json:"policyMode,omitempty"`
	PolicyPrefix          string   `json:"policyPrefix,omitempty"`
	SkipTargetTag         string   `json:"skipTargetTag,omitempty"`
	ConfirmRemoveServices bool     `json:"confirmRemoveServices,omitempty"`
	DeleteRemovedImages   bool     `json:"deleteRemovedImages,omitempty"`
	DeleteRemovedFileIDs  []string `json:"deleteRemovedFileIds,omitempty"`
	StartAfter            *bool    `json:"startAfter,omitempty"`
}

// StandaloneConfigUpdateRequest 是无 YAML 独立容器按配置（启动参数 + 环境变量 + 端口 + 挂载 + 设备）更新的异步任务请求（附录 E.4）。
type StandaloneConfigUpdateRequest struct {
	ServiceKey     string                    `json:"serviceKey"`
	TargetTag      string                    `json:"targetTag,omitempty"`
	TargetImageRef string                    `json:"targetImageRef,omitempty"`
	PolicyMode     string                    `json:"policyMode,omitempty"`
	PolicyPrefix   string                    `json:"policyPrefix,omitempty"`
	SkipTargetTag  string                    `json:"skipTargetTag,omitempty"`
	StartAfter     *bool                     `json:"startAfter,omitempty"`
	Env            []platform.EnvVar         `json:"env"`
	Ports          []platform.PortBinding    `json:"ports"`
	Volumes        *[]platform.VolumeBinding `json:"volumes,omitempty"`
	Devices        *[]platform.DeviceBinding `json:"devices,omitempty"`
	NetworkMode    *string                   `json:"networkMode,omitempty"`
	RestartPolicy  *string                   `json:"restartPolicy,omitempty"`
	User           *string                   `json:"user,omitempty"`
	Privileged     *bool                     `json:"privileged,omitempty"`
	CapAdd         *[]string                 `json:"capAdd,omitempty"`
	Hostname       *string                   `json:"hostname,omitempty"`
	ExtraHosts     *[]string                 `json:"extraHosts,omitempty"`
	Cmd            *[]string                 `json:"cmd,omitempty"`
}

// ComposeInfo 是 GET /api/v1/apps/compose 的返回体（附录 D.4）。
type ComposeInfo struct {
	Key               string                         `json:"key"`
	HostID            string                         `json:"hostId,omitempty"`
	HostName          string                         `json:"hostName,omitempty"`
	Name              string                         `json:"name,omitempty"`
	ProjectName       string                         `json:"projectName,omitempty"`
	Source            string                         `json:"source,omitempty"`
	ComposePath       string                         `json:"composePath,omitempty"`
	Editable          bool                           `json:"editable"`
	PathMissing       bool                           `json:"pathMissing,omitempty"`
	PathReadOnly      bool                           `json:"pathReadOnly,omitempty"`
	OrigWritable      bool                           `json:"origWritable"`
	SuggestedDirs     []platform.SuggestedComposeDir `json:"suggestedDirs,omitempty"`
	Content           string                         `json:"content"`
	EnvPath           string                         `json:"envPath,omitempty"`
	EnvContent        string                         `json:"envContent,omitempty"`
	Reason            string                         `json:"reason,omitempty"`
	EffectiveServices []string                       `json:"effectiveServices,omitempty"`
	ExtraFileServices []string                       `json:"extraFileServices,omitempty"`
}

// finalizeTimeout 是更新任务收尾写库使用的独立超时（审计 M6）。
const finalizeTimeout = 5 * time.Second

// Service 管理更新任务与历史回退。
type Service struct {
	log   *slog.Logger
	st    *store.Store
	hosts *host.Registry
	inv           *inventory.Service
	reg           *registry.Client
	ign           *ignore.Service
	box           *secret.Box
	onHostUpdated func(hostID string)

	repairedSvcKeys []string

	mu          sync.Mutex
	activeJobs  map[string]Job // key: serviceKey -> running Job (含实时累积 Logs 与 LogOffset)
	subscribers map[chan Job]struct{}
	appLocks    sync.Map // key: appKey -> *sync.Mutex（按 Compose 项目串行化更新，审计 M4）
}

// New 创建 Updater 服务，并将上次异常退出残留的 running/queued 任务标记为 failed（审计 M6）。
func New(
	log *slog.Logger,
	st *store.Store,
	hosts *host.Registry,
	inv *inventory.Service,
	reg *registry.Client,
) *Service {
	s := &Service{
		log:         log,
		st:          st,
		hosts:       hosts,
		inv:         inv,
		reg:         reg,
		activeJobs:  make(map[string]Job),
		subscribers: make(map[chan Job]struct{}),
	}
	s.recoverInterruptedJobs()
	s.runStartupBackfillOnce()
	return s
}

func (s *Service) runStartupBackfillOnce() {
	const settingKey = "job_backfill_v1_done"
	if s == nil || s.st == nil || s.st.DB == nil {
		return
	}
	var done string
	if err := s.st.DB.QueryRow(`SELECT v FROM setting WHERE k=?`, settingKey).Scan(&done); err == nil && done == "1" {
		return
	}
	s.backfillLegacyResolvedTags()
	s.backfillJobDigestTagCache()
	s.compactLegacyJobLogs()
	_, _ = s.st.DB.Exec(`
		INSERT INTO setting(k, v) VALUES (?, '1')
		ON CONFLICT(k) DO UPDATE SET v='1'`,
		settingKey,
	)
}

// RepairedServiceKeys 返回启动时通过历史成功升级记录补齐了镜像标签反查缓存的活跃服务键列表（供 Checker 本地重算）。
func (s *Service) RepairedServiceKeys() []string {
	if s == nil || len(s.repairedSvcKeys) == 0 {
		return nil
	}
	return append([]string(nil), s.repairedSvcKeys...)
}

// SetIgnore 注入忽略/版本锁定服务，用于在发起更新时一并应用用户的提醒策略。
func (s *Service) SetIgnore(ign *ignore.Service) {
	s.ign = ign
}

// SetCipher 注入系统主密钥盒（用于新建任务重试载荷 AES-256-GCM 密文落库）。
func (s *Service) SetCipher(box *secret.Box) {
	if s != nil {
		s.box = box
	}
}

const encPayloadPrefix = "enc:v1:"

// EnsureMigrated 启动时静默把历史遗留的明文 create_payload_json 升级为密文存储。
func (s *Service) EnsureMigrated(ctx context.Context) {
	if s == nil || s.box == nil || s.st == nil || s.st.DB == nil {
		return
	}
	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, create_payload_json
		FROM update_job
		WHERE create_payload_json IS NOT NULL
		  AND create_payload_json <> ''
		  AND create_payload_json NOT LIKE 'enc:v1:%'`)
	if err != nil {
		return
	}
	type item struct {
		id, plain string
	}
	var pending []item
	for rows.Next() {
		var id, plain string
		if rows.Scan(&id, &plain) == nil && strings.TrimSpace(plain) != "" {
			pending = append(pending, item{id: id, plain: plain})
		}
	}
	rows.Close()
	for _, it := range pending {
		enc := s.encryptCreatePayload(it.plain)
		if strings.HasPrefix(enc, encPayloadPrefix) {
			_, _ = s.st.DB.ExecContext(ctx, `UPDATE update_job SET create_payload_json=? WHERE id=?`, enc, it.id)
		}
	}
}

func (s *Service) encryptCreatePayload(plain string) string {
	if plain == "" || strings.HasPrefix(plain, encPayloadPrefix) || s == nil || s.box == nil {
		return plain
	}
	nonce, sealed, err := s.box.Seal([]byte(plain))
	if err != nil {
		if s.log != nil {
			s.log.Warn("加密任务载荷失败，已拒绝明文落库", "err", err)
		}
		return ""
	}
	return encPayloadPrefix + base64.StdEncoding.EncodeToString(nonce) + ":" + base64.StdEncoding.EncodeToString(sealed)
}

func (s *Service) decryptCreatePayload(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, encPayloadPrefix) {
		return raw, nil
	}
	if s == nil || s.box == nil {
		return "", errors.New("secret cipher unavailable")
	}
	rest := strings.TrimPrefix(trimmed, encPayloadPrefix)
	nonceB64, cipherB64, ok := strings.Cut(rest, ":")
	if !ok {
		return "", errors.New("corrupted encrypted payload")
	}
	nonce, err := base64.StdEncoding.DecodeString(nonceB64)
	if err != nil {
		return "", err
	}
	sealed, err := base64.StdEncoding.DecodeString(cipherB64)
	if err != nil {
		return "", err
	}
	plain, err := s.box.Open(nonce, sealed)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func redactJobText(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	out := text
	for _, sec := range secrets {
		if sec != "" && strings.Contains(out, sec) {
			out = strings.ReplaceAll(out, sec, "******")
		}
	}
	return out
}

func collectEnvVarSecrets(envs []platform.EnvVar) []string {
	pairs := make([]struct{ Key, Value string }, 0, len(envs))
	for _, ev := range envs {
		pairs = append(pairs, struct{ Key, Value string }{Key: ev.Key, Value: ev.Value})
	}
	return docker.CollectSensitiveValues("", pairs)
}

func collectComposeAndDotEnvSecrets(rawYAML string, envContent *string, envMap map[string]string) []string {
	var dotEnv string
	if envContent != nil {
		dotEnv = *envContent
	}
	var pairs []struct{ Key, Value string }
	for k, v := range envMap {
		pairs = append(pairs, struct{ Key, Value string }{Key: k, Value: v})
	}
	var doc struct {
		Services map[string]struct {
			Environment any `yaml:"environment"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal([]byte(rawYAML), &doc) == nil {
		for _, svc := range doc.Services {
			switch ev := svc.Environment.(type) {
			case []any:
				for _, item := range ev {
					if s, ok := item.(string); ok {
						if k, val, has := strings.Cut(s, "="); has {
							expVal := docker.ExpandEnv(val, envMap)
							pairs = append(pairs, struct{ Key, Value string }{Key: k, Value: expVal})
						}
					}
				}
			case map[string]any:
				for k, rawV := range ev {
					if rawV != nil {
						expVal := docker.ExpandEnv(fmt.Sprint(rawV), envMap)
						pairs = append(pairs, struct{ Key, Value string }{Key: k, Value: expVal})
					}
				}
			}
		}
	}
	return docker.CollectSensitiveValues(dotEnv, pairs)
}

// SetOnHostUpdated 注入宿主机配置重建完成后的回调（用于异步任务完成后触发后台重检）。
func (s *Service) SetOnHostUpdated(fn func(hostID string)) {
	s.onHostUpdated = fn
}

// HasActiveJobs 返回当前是否存在正在排队或执行中的容器升级/回退任务。
func (s *Service) HasActiveJobs() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.activeJobs) > 0
}

// HasActiveJobsForHost 返回指定主机当前是否存在正在排队或执行中的更新任务。
func (s *Service) HasActiveJobsForHost(hostID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if hostID == "" {
		return len(s.activeJobs) > 0
	}
	prefix := hostID + "/"
	colonPrefix := hostID + ":"
	for svcKey, j := range s.activeJobs {
		if j.HostID == hostID || strings.HasPrefix(svcKey, prefix) || strings.HasPrefix(svcKey, colonPrefix) {
			return true
		}
	}
	return false
}

func extractHostAndAppFromServiceKey(serviceKey string) (hostID, appKey string) {
	trimmed := strings.TrimSpace(serviceKey)
	if trimmed == "" {
		return "", ""
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) > 0 {
		hostID = parts[0]
	}
	if len(parts) >= 3 {
		appKey = strings.Join(parts[:3], "/")
	}
	return hostID, appKey
}

func (s *Service) findActiveJobLocked(serviceKey, appKey string) (Job, bool) {
	if serviceKey != "" {
		if active, ok := s.activeJobs[serviceKey]; ok && (active.Status == "running" || active.Status == "queued") {
			return active, true
		}
	}
	if appKey != "" {
		if active, ok := s.activeJobs[appKey]; ok && (active.Status == "running" || active.Status == "queued") {
			return active, true
		}
		for _, aj := range s.activeJobs {
			if aj.Status != "running" && aj.Status != "queued" {
				continue
			}
			// 若同一应用正在跑整项目 Compose 更新（ServiceKey==AppKey 或 Kind=="create"），阻塞同应用单服务并发任务
			if aj.AppKey == appKey && (serviceKey == appKey || aj.ServiceKey == appKey || aj.Kind == "create") {
				return aj, true
			}
		}
	}
	return Job{}, false
}

func (s *Service) resolveMirrorAuths(ctx context.Context, mirrorPairs []platform.MirrorPair) map[string]string {
	if s == nil || s.reg == nil || len(mirrorPairs) == 0 {
		return nil
	}
	var out map[string]string
	for _, mp := range mirrorPairs {
		for _, rawURL := range mp.URLs {
			mClean := docker.NormalizeMirrorURL(rawURL)
			if mClean == "" {
				continue
			}
			hostWithPath := strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(mClean, "https://"), "http://"), "/")
			hostPart, _, _ := strings.Cut(hostWithPath, "/")
			hostPart = strings.ToLower(strings.TrimSpace(hostPart))
			if hostPart == "" {
				continue
			}
			auth := ""
			if hostWithPath != "" {
				auth = s.reg.DockerAuthHeaderForImageRef(ctx, strings.ToLower(hostWithPath)+"/probe:latest")
			}
			if auth == "" {
				auth = s.reg.DockerAuthHeaderForImageRef(ctx, hostPart+"/probe:latest")
			}
			if auth != "" {
				if out == nil {
					out = make(map[string]string)
				}
				out[hostPart] = auth
				out[mClean] = auth
			}
		}
	}
	return out
}

func (s *Service) recoverInterruptedJobs() {
	if s.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()
	res, err := s.st.DB.ExecContext(ctx, `
		UPDATE update_job
		SET status='failed', phase='done', error_code='interrupted', error_msg=?, finished_at=COALESCE(finished_at, ?)
		WHERE status IN ('running', 'queued')`,
		i18n.EngineDetail(i18n.MsgUpdateInterrupted), time.Now().Unix(),
	)
	if err != nil {
		if s.log != nil {
			s.log.Warn("标记残留更新任务失败", "err", err)
		}
		return
	}
	if n, _ := res.RowsAffected(); n > 0 && s.log != nil {
		s.log.Info("已将残留的进行中更新任务标记为失败", "count", n)
	}
}

func (s *Service) lockApp(appKey string) func() {
	if appKey == "" {
		return func() {}
	}
	v, _ := s.appLocks.LoadOrStore(appKey, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func activeOpBusyErr(lang i18n.Lang) error {
	if lang == i18n.EnUS {
		return errors.New("Another operation is currently running for this app; please wait until it finishes")
	}
	return errors.New("当前应用正在执行其他操作，请等待完成后重试")
}

// Subscribe 订阅实时更新任务进度事件（SSE）。
func (s *Service) Subscribe() (<-chan Job, func()) {
	ch := make(chan Job, 256)
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	for _, j := range s.activeJobs {
		if j.ID == "" {
			continue
		}
		snap := j
		snap.Logs = ""
		snap.LogChunk = ""
		select {
		case ch <- snap:
		default:
		}
	}
	s.mu.Unlock()
	cancel := func() {
		s.mu.Lock()
		delete(s.subscribers, ch)
		close(ch)
		s.mu.Unlock()
	}
	return ch, cancel
}

func (s *Service) broadcast(j Job) {
	s.mu.Lock()
	if j.Status == "running" || j.Status == "queued" {
		stored := j
		stored.LogChunk = ""
		s.activeJobs[j.ServiceKey] = stored
	} else {
		delete(s.activeJobs, j.ServiceKey)
	}
	for ch := range s.subscribers {
		select {
		case ch <- j:
		default:
		}
	}
	s.mu.Unlock()
}

// StartUpdates 为用户指定的 1 个或多个服务启动升级任务（兼容旧签名）。
func (s *Service) StartUpdates(ctx context.Context, serviceKeys []string, lang i18n.Lang) ([]Job, error) {
	items := make([]UpdateItemRequest, 0, len(serviceKeys))
	for _, sk := range serviceKeys {
		if sk = strings.TrimSpace(sk); sk != "" {
			items = append(items, UpdateItemRequest{ServiceKey: sk})
		}
	}
	return s.StartUpdatesWithItems(ctx, items, lang)
}

// StartUpdatesWithItems 支持按服务指定自定义目标标签（校验仓库存在性）并应用更新后提醒策略（附录 D.3）。
func (s *Service) StartUpdatesWithItems(ctx context.Context, items []UpdateItemRequest, lang i18n.Lang) ([]Job, error) {
	var cleaned []UpdateItemRequest
	for _, it := range items {
		it.ServiceKey = strings.TrimSpace(it.ServiceKey)
		it.TargetTag = strings.TrimSpace(it.TargetTag)
		it.PolicyMode = strings.TrimSpace(it.PolicyMode)
		it.PolicyPrefix = strings.TrimSpace(it.PolicyPrefix)
		it.SkipTargetTag = strings.TrimSpace(it.SkipTargetTag)
		if it.ServiceKey != "" {
			cleaned = append(cleaned, it)
		}
	}
	if len(cleaned) == 0 {
		return nil, i18n.NewEngineError(i18n.MsgUpdateNoService)
	}

	type preparedJob struct {
		job            Job
		alreadyRunning bool
	}
	prepared := make([]preparedJob, 0, len(cleaned))
	for _, item := range cleaned {
		j, alreadyRunning, _, err := s.prepareUpgradeJob(ctx, item, lang)
		if err != nil {
			// 批量预检中途失败时回滚已登记但尚未启动的新任务，避免接口报错却静默升级前置服务（使用独立上下文避免请求 ctx 已取消导致删库失败）
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), finalizeTimeout)
			for _, p := range prepared {
				if p.alreadyRunning {
					continue
				}
				s.mu.Lock()
				if cur, ok := s.activeJobs[p.job.ServiceKey]; ok && cur.ID == p.job.ID {
					delete(s.activeJobs, p.job.ServiceKey)
				}
				s.mu.Unlock()
				if s.st != nil && s.st.DB != nil {
					_, _ = s.st.DB.ExecContext(cleanCtx, `DELETE FROM update_job WHERE id=?`, p.job.ID)
				}
			}
			cleanCancel()
			return nil, err
		}
		prepared = append(prepared, preparedJob{job: j, alreadyRunning: alreadyRunning})
	}

	jobs := make([]Job, 0, len(prepared))
	for _, p := range prepared {
		if !p.alreadyRunning {
			s.broadcast(p.job)
			go s.executeJob(p.job)
		}
		jobs = append(jobs, p.job.LocalizeFor(lang))
	}
	return jobs, nil
}

func (s *Service) applyPostUpdatePolicy(ctx context.Context, item UpdateItemRequest, prevFindingVer string) error {
	if s.ign == nil || (item.PolicyMode == "" && item.SkipTargetTag == "") {
		return nil
	}
	switch item.PolicyMode {
	case "all":
		if err := s.ign.SetPolicy(ctx, []string{item.ServiceKey}, ignore.ModeAll, "", ""); err != nil {
			return err
		}
	case "skip_latest":
		skipTag := item.SkipTargetTag
		if skipTag == "" {
			skipTag = prevFindingVer
		}
		return s.ign.AddIgnoredVersion(ctx, []string{item.ServiceKey}, skipTag, "", "")
	case "prefix":
		if err := s.ign.SetPolicy(ctx, []string{item.ServiceKey}, ignore.ModePrefix, item.PolicyPrefix, ""); err != nil {
			return err
		}
	case "forever":
		if err := s.ign.SetPolicy(ctx, []string{item.ServiceKey}, ignore.ModeForever, "", ""); err != nil {
			return err
		}
	}
	if item.SkipTargetTag != "" && item.PolicyMode != "skip_latest" && item.PolicyMode != "forever" {
		if err := s.ign.AddIgnoredVersion(ctx, []string{item.ServiceKey}, item.SkipTargetTag, "", ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) prepareUpgradeJob(ctx context.Context, item UpdateItemRequest, lang i18n.Lang) (Job, bool, string, error) {
	serviceKey := item.ServiceKey
	// 审计 M4：在同一次 s.mu.Lock() 内完成 activeJobs 检查与占位写入，消除并发请求的 TOCTOU 竞态
	phHostID, phAppKey := extractHostAndAppFromServiceKey(serviceKey)
	s.mu.Lock()
	if active, ok := s.findActiveJobLocked(serviceKey, phAppKey); ok {
		s.mu.Unlock()
		if active.ID == "" {
			return Job{}, false, "", activeOpBusyErr(lang)
		}
		return active, true, "", nil
	}
	s.activeJobs[serviceKey] = Job{HostID: phHostID, AppKey: phAppKey, ServiceKey: serviceKey, Status: "queued", Phase: "precheck"}
	s.mu.Unlock()

	cleanupPlaceholder := func() {
		s.mu.Lock()
		if cur, ok := s.activeJobs[serviceKey]; ok && cur.ID == "" {
			delete(s.activeJobs, serviceKey)
		}
		s.mu.Unlock()
	}

	var (
		appKey, appName, hostID, hostName, svcName, source      string
		oldImageRef, oldImageID, oldRepoDigest, svcPlat         string
		curTagsRaw, labelsRaw, targetRef, targetDigest          string
		targetVer, targetTagsRaw, curVer                        string
		curResolvedTag, fTargetResolvedTag                      string
	)
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT s.app_key, a.name, a.host_id, h.name, s.name, a.source,
		       COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''), COALESCE(s.platform,''), COALESCE(s.current_tags_json,''), COALESCE(s.labels_json,''),
		       COALESCE(f.current_version,''), COALESCE(f.current_resolved_tag,''),
		       COALESCE(f.target_ref,''), COALESCE(f.target_digest,''), COALESCE(f.target_version,''), COALESCE(f.target_resolved_tag,''), COALESCE(f.target_tags_json,'')
		FROM service s
		JOIN app a ON s.app_key = a.key
		JOIN host h ON a.host_id = h.id
		LEFT JOIN finding f ON f.service_key = s.key
		WHERE s.key = ? AND s.gone_at IS NULL`, serviceKey).Scan(
		&appKey, &appName, &hostID, &hostName, &svcName, &source,
		&oldImageRef, &oldImageID, &oldRepoDigest, &svcPlat, &curTagsRaw, &labelsRaw,
		&curVer, &curResolvedTag,
		&targetRef, &targetDigest, &targetVer, &fTargetResolvedTag, &targetTagsRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		cleanupPlaceholder()
		return Job{}, false, "", i18n.NewEngineError(i18n.MsgUpdateServiceNotFound, serviceKey)
	}
	if err != nil {
		cleanupPlaceholder()
		return Job{}, false, "", err
	}
	if source == string(platform.SourceVendorManaged) {
		cleanupPlaceholder()
		return Job{}, false, "", errors.New(i18n.FormatUpdateError(lang, "vendor_managed_readonly", ""))
	}

	prevFindingVer := targetVer
	var oldMatched, targetMatched []string
	_ = json.Unmarshal([]byte(curTagsRaw), &oldMatched)
	_ = json.Unmarshal([]byte(targetTagsRaw), &targetMatched)

	targetResolvedTag := fTargetResolvedTag

	// 若用户显式更换了镜像或指定了自定义目标标签，基于生效目标仓库校验标签存在性并获取最新摘要
	customImgRef := strings.TrimSpace(item.TargetImageRef)
	if customImgRef != "" {
		parsedCustom, err := version.ParseImageRef(customImgRef)
		if err != nil {
			cleanupPlaceholder()
			return Job{}, false, "", err
		}
		if parsedCustom.IsPinnedDigest() {
			parsedDigestRef := version.ParsedRef{
				Raw:        parsedCustom.Raw,
				Registry:   parsedCustom.Registry,
				Repository: parsedCustom.Repository,
				Digest:     parsedCustom.Digest,
			}
			if s.reg != nil && !item.skipManifestCheck {
				mf, mfErr := s.reg.CheckManifest(ctx, parsedDigestRef, svcPlat, false)
				if mfErr != nil {
					cleanupPlaceholder()
					var re *registry.RegistryError
					if errors.As(mfErr, &re) && re.Kind == registry.ErrNotFound {
						return Job{}, false, "", i18n.NewEngineError(i18n.MsgUpdateTagNotFound, parsedCustom.Digest)
					}
					return Job{}, false, "", errors.New(i18n.LocalizeError(lang, mfErr))
				}
				if mf != nil && mf.RepoDigest != "" {
					targetDigest = mf.RepoDigest
				} else {
					targetDigest = parsedCustom.Digest
				}
			} else {
				targetDigest = parsedCustom.Digest
			}
			targetRef = customImgRef
			if parsedCustom.Tag != "" {
				targetVer = version.FormatTagVersionDisplay(parsedCustom.Tag, "", parsedCustom.Digest)
				if version.ParseTag(parsedCustom.Tag).Scheme != version.SchemeUnknown {
					targetResolvedTag = parsedCustom.Tag
				} else {
					targetResolvedTag = ""
				}
				targetMatched = []string{parsedCustom.Tag}
			} else {
				targetVer = parsedCustom.Digest
				if idx := strings.IndexByte(targetVer, ':'); idx >= 0 && len(targetVer)-(idx+1) > 12 {
					targetVer = targetVer[:idx+1+12]
				}
				targetResolvedTag = ""
				targetMatched = nil
			}
		} else {
			_, explicitRefTag := splitRefAndTag(customImgRef)
			effectiveTag := explicitRefTag
			if effectiveTag == "" {
				effectiveTag = item.TargetTag
			}
			if effectiveTag == "" {
				effectiveTag = parsedCustom.Tag
			}
			if effectiveTag == "" {
				effectiveTag = "latest"
			}
			parsedTargetRef, err := version.ParseImageRef(parsedCustom.WithTag(effectiveTag))
			if err != nil {
				cleanupPlaceholder()
				return Job{}, false, "", err
			}
			if s.reg != nil && !item.skipManifestCheck {
				mf, mfErr := s.reg.CheckManifest(ctx, parsedTargetRef, svcPlat, false)
				if mfErr != nil {
					cleanupPlaceholder()
					var re *registry.RegistryError
					if errors.As(mfErr, &re) && re.Kind == registry.ErrNotFound {
						return Job{}, false, "", i18n.NewEngineError(i18n.MsgUpdateTagNotFound, effectiveTag)
					}
					return Job{}, false, "", errors.New(i18n.LocalizeError(lang, mfErr))
				}
				if mf != nil && mf.RepoDigest != "" {
					targetDigest = mf.RepoDigest
				} else {
					targetDigest = ""
				}
			} else if item.skipManifestCheck {
				targetDigest = oldRepoDigest
			}
			if hasCustomMirrorPrefix(customImgRef) {
				targetRef = replaceRefTag(customImgRef, effectiveTag)
			} else {
				targetRef = parsedCustom.WithTag(effectiveTag)
			}
			targetVer = effectiveTag
			if version.ParseTag(effectiveTag).Scheme != version.SchemeUnknown {
				targetResolvedTag = effectiveTag
			} else if item.skipManifestCheck && strings.TrimSpace(curResolvedTag) != "" {
				targetResolvedTag = strings.TrimSpace(curResolvedTag)
			} else {
				targetResolvedTag = ""
			}
			targetMatched = []string{effectiveTag}
		}
	} else if item.TargetTag != "" {
		parsedCurRef, err := version.ParseImageRef(oldImageRef)
		if err != nil {
			cleanupPlaceholder()
			return Job{}, false, "", err
		}
		customRefStr := parsedCurRef.WithTag(item.TargetTag)
		parsedTargetRef, err := version.ParseImageRef(customRefStr)
		if err != nil {
			cleanupPlaceholder()
			return Job{}, false, "", err
		}
		if s.reg != nil && !item.skipManifestCheck {
			mf, mfErr := s.reg.CheckManifest(ctx, parsedTargetRef, svcPlat, false)
			if mfErr != nil {
				cleanupPlaceholder()
				var re *registry.RegistryError
				if errors.As(mfErr, &re) && re.Kind == registry.ErrNotFound {
					return Job{}, false, "", i18n.NewEngineError(i18n.MsgUpdateTagNotFound, item.TargetTag)
				}
				return Job{}, false, "", errors.New(i18n.LocalizeError(lang, mfErr))
			}
			if mf != nil && mf.RepoDigest != "" {
				targetDigest = mf.RepoDigest
			} else {
				targetDigest = ""
			}
		} else if item.skipManifestCheck {
			targetDigest = oldRepoDigest
		}
		if hasCustomMirrorPrefix(oldImageRef) {
			targetRef = replaceRefTag(oldImageRef, item.TargetTag)
		} else {
			targetRef = customRefStr
		}
		targetVer = item.TargetTag
		if version.ParseTag(item.TargetTag).Scheme != version.SchemeUnknown {
			targetResolvedTag = item.TargetTag
		} else if item.skipManifestCheck && strings.TrimSpace(curResolvedTag) != "" {
			targetResolvedTag = strings.TrimSpace(curResolvedTag)
		} else {
			targetResolvedTag = ""
		}
		targetMatched = []string{item.TargetTag}
	} else if item.skipManifestCheck {
		// 纯配置修改（未传新镜像与标签）：锁定使用当前运行镜像与摘要，严禁继承 finding 中尚未执行的待更新目标
		targetRef = oldImageRef
		targetDigest = oldRepoDigest
		targetVer = curVer
		targetResolvedTag = strings.TrimSpace(curResolvedTag)
		targetMatched = oldMatched
	} else {
		if targetRef == "" {
			targetRef = oldImageRef
		} else if hasCustomMirrorPrefix(oldImageRef) {
			// 若用户原声明镜像使用了加速前缀（如 docker.1ms.run/postgres:17），升级新标签时保留其原有前缀习惯
			if _, newTag := splitRefAndTag(targetRef); newTag != "" {
				targetRef = replaceRefTag(oldImageRef, newTag)
			}
		}
		if targetResolvedTag == "" {
			targetResolvedTag = resolveStructuredExactTag(targetRef, targetMatched, "")
		}
	}

	oldResolvedTag := strings.TrimSpace(curResolvedTag)
	if oldResolvedTag == "" {
		oldResolvedTag = resolveStructuredExactTag(oldImageRef, oldMatched, labelsRaw)
	}

	if curVer == "" {
		if pr, err := version.ParseImageRef(oldImageRef); err == nil {
			if oldResolvedTag != "" {
				curVer = version.FormatTagVersionDisplay(pr.Tag, oldResolvedTag, "")
			} else {
				curVer = version.SelectBestDisplayTag(pr.Tag, oldMatched)
				if curVer == "" && version.ParseTag(pr.Tag).Scheme != version.SchemeUnknown {
					curVer = pr.Tag
				}
			}
		}
	}

	// 直接基于结构化保存的精确旧版本标签判定可回退性（纯配置修改未变更镜像时不可标为版本回退）
	rollbackEligible, rollbackRef, rollbackReason := computeTagRollbackEligibility(
		source, oldImageRef, oldResolvedTag, targetRef, targetResolvedTag,
	)
	if item.skipManifestCheck {
		rollbackEligible = false
		rollbackRef = ""
		rollbackReason = "no_exact_version_tag"
	}

	if err := s.applyPostUpdatePolicy(ctx, item, prevFindingVer); err != nil {
		cleanupPlaceholder()
		return Job{}, false, "", err
	}

	now := time.Now().Unix()
	job := Job{
		ID:                 newJobID(),
		Kind:               "upgrade",
		HostID:             hostID,
		HostName:           hostName,
		AppKey:             appKey,
		AppName:            appName,
		ServiceKey:         serviceKey,
		ServiceName:        svcName,
		Source:             source,
		Status:             "running",
		Phase:              "precheck",
		Progress:           platform.PullProgress{Phase: "precheck", StatusText: "Preparing update", Percent: 0},
		OldImageRef:        oldImageRef,
		OldImageID:         oldImageID,
		OldRepoDigest:      oldRepoDigest,
		OldVersion:         curVer,
		OldResolvedTag:     oldResolvedTag,
		OldMatchedTags:     oldMatched,
		TargetImageRef:     targetRef,
		TargetRepoDigest:   targetDigest,
		TargetVersion:      targetVer,
		TargetResolvedTag:  targetResolvedTag,
		TargetMatchedTags:  targetMatched,
		RollbackEligible:   rollbackEligible,
		RollbackRef:        rollbackRef,
		RollbackReason:     rollbackReason,
		RollbackReasonText: i18n.FormatRollbackReason(lang, rollbackReason),
		startAfter:         item.StartAfter,
		StartedAt:          now,
	}
	initHeader := formatJobHeader(job)
	job.Logs = initHeader
	job.LogChunk = initHeader
	job.LogOffset = len(initHeader)
	if err := s.insertJob(ctx, job); err != nil {
		cleanupPlaceholder()
		return Job{}, false, "", err
	}
	s.mu.Lock()
	s.activeJobs[job.ServiceKey] = job
	s.mu.Unlock()
	return job, false, prevFindingVer, nil
}

// GetAppCompose 读取指定 App（Compose / DSM Project）当前生效的 compose.yaml 内容；若原文件缺失或无权限，返回容器反推配置与保存位置预检结果（附录 D.4）。
func (s *Service) GetAppCompose(ctx context.Context, appKey string, lang i18n.Lang) (*ComposeInfo, error) {
	var hostID, hostName, appName, source, projJSON string
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT a.host_id, COALESCE(h.name,''), a.name, a.source, COALESCE(a.project_json,'')
		FROM app a
		LEFT JOIN host h ON a.host_id = h.id
		WHERE a.key=? AND a.gone_at IS NULL`, strings.TrimSpace(appKey)).Scan(
		&hostID, &hostName, &appName, &source, &projJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	if err != nil {
		return nil, err
	}
	if source == string(platform.SourceVendorManaged) || source == string(platform.SourceStandalone) {
		return &ComposeInfo{
			Key:      appKey,
			HostID:   hostID,
			HostName: hostName,
			Name:     appName,
			Source:   source,
			Editable: false,
			Reason:   i18n.EngineMessage(lang, i18n.MsgComposeNotEditable),
		}, nil
	}

	var proj platform.ProjectInfo
	if projJSON != "" {
		_ = json.Unmarshal([]byte(projJSON), &proj)
	}
	if proj.Name == "" {
		proj.Name = appName
	}

	ad, _, err := s.hosts.OpenAdapter(ctx, hostID)
	if err != nil {
		return &ComposeInfo{
			Key:         appKey,
			HostID:      hostID,
			HostName:    hostName,
			Name:        appName,
			ProjectName: proj.Name,
			Source:      source,
			Editable:    false,
			Reason:      i18n.LocalizeErr(lang, err),
		}, nil
	}
	defer ad.Close()

	dbServices := s.listIndexedProjectServiceNames(ctx, strings.TrimSpace(appKey))

	if locAd, ok := ad.(platform.ComposeLocationAdapter); ok {
		insp, iErr := locAd.InspectProjectComposeEdit(ctx, appName, &proj)
		if iErr == nil && insp != nil {
			eff := mergeUniqueStrings(insp.EffectiveServices, dbServices)
			if len(eff) == 0 {
				if parsed, pErr := docker.ParseComposeServiceNames(insp.Content); pErr == nil {
					eff = mergeUniqueStrings(parsed, dbServices)
				}
			}
			return &ComposeInfo{
				Key:               appKey,
				HostID:            hostID,
				HostName:          hostName,
				Name:              appName,
				ProjectName:       insp.ProjectName,
				Source:            source,
				ComposePath:       insp.ComposePath,
				Editable:          true,
				PathMissing:       insp.PathMissing,
				PathReadOnly:      insp.PathReadOnly,
				OrigWritable:      insp.OrigWritable,
				SuggestedDirs:     insp.SuggestedDirs,
				Content:           insp.Content,
				EnvPath:           insp.EnvPath,
				EnvContent:        insp.EnvContent,
				EffectiveServices: eff,
				ExtraFileServices: insp.ExtraFileServices,
			}, nil
		}
	}

	content, err := ad.GetProjectCompose(ctx, &proj)
	if err != nil {
		return &ComposeInfo{
			Key:         appKey,
			HostID:      hostID,
			HostName:    hostName,
			Name:        appName,
			ProjectName: proj.Name,
			Source:      source,
			Editable:    false,
			Reason:      i18n.LocalizeErr(lang, err),
		}, nil
	}
	composePath := ""
	if len(proj.ConfigFiles) > 0 {
		composePath = proj.ConfigFiles[0]
	} else if proj.WorkingDir != "" {
		composePath = strings.TrimRight(proj.WorkingDir, "/") + "/compose.yaml"
	}

	var effectiveServices, extraFileServices []string
	if cuAd, ok := ad.(platform.ComposeUpdateAdapter); ok {
		if sum, sErr := cuAd.InspectProjectComposeServices(ctx, &proj); sErr == nil && sum != nil {
			effectiveServices = append(effectiveServices, sum.EffectiveServices...)
			extraFileServices = append(extraFileServices, sum.ExtraFileServices...)
		}
	}
	if len(effectiveServices) == 0 {
		if parsed, pErr := docker.ParseComposeServiceNames(content); pErr == nil {
			effectiveServices = append(effectiveServices, parsed...)
		}
	}
	effectiveServices = mergeUniqueStrings(effectiveServices, dbServices)

	var envPath, envContent string
	if composePath != "" {
		envPath = path.Join(path.Dir(strings.ReplaceAll(composePath, "\\", "/")), ".env")
		if fuAd, ok := ad.(platform.HostFileUploadAdapter); ok {
			if b, rErr := fuAd.ReadHostFile(ctx, envPath); rErr == nil {
				envContent = string(b)
			}
		}
	}

	return &ComposeInfo{
		Key:               appKey,
		HostID:            hostID,
		HostName:          hostName,
		Name:              appName,
		ProjectName:       proj.Name,
		Source:            source,
		ComposePath:       composePath,
		Editable:          true,
		OrigWritable:      true,
		Content:           content,
		EnvPath:           envPath,
		EnvContent:        envContent,
		EffectiveServices: effectiveServices,
		ExtraFileServices: extraFileServices,
	}, nil
}

func (s *Service) openComposeLocationAdapter(ctx context.Context, appKey string) (platform.ComposeLocationAdapter, string, platform.ProjectInfo, error) {
	var hostID, appName, source, projJSON string
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT host_id, name, source, COALESCE(project_json,'')
		FROM app WHERE key=? AND gone_at IS NULL`, strings.TrimSpace(appKey)).Scan(
		&hostID, &appName, &source, &projJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", platform.ProjectInfo{}, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	if err != nil {
		return nil, "", platform.ProjectInfo{}, err
	}
	if source == string(platform.SourceVendorManaged) {
		return nil, "", platform.ProjectInfo{}, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	var proj platform.ProjectInfo
	if source == string(platform.SourceStandalone) {
		proj = platform.ProjectInfo{
			Name:                appName,
			MigratingStandalone: true,
		}
	} else {
		if projJSON != "" {
			_ = json.Unmarshal([]byte(projJSON), &proj)
		}
		if proj.Name == "" {
			proj.Name = appName
		}
	}
	ad, _, err := s.hosts.OpenAdapter(ctx, hostID)
	if err != nil {
		return nil, "", platform.ProjectInfo{}, err
	}
	locAd, ok := ad.(platform.ComposeLocationAdapter)
	if !ok {
		_ = ad.Close()
		return nil, "", platform.ProjectInfo{}, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	return locAd, appName, proj, nil
}

// ListAppComposeDirs 列出目标应用所在宿主机指定路径下的子文件夹列表。
func (s *Service) ListAppComposeDirs(ctx context.Context, appKey, dirPath string) (*platform.ComposeHostDirList, error) {
	locAd, _, _, err := s.openComposeLocationAdapter(ctx, appKey)
	if err != nil {
		return nil, err
	}
	defer locAd.Close()
	return locAd.ListComposeHostDirs(ctx, dirPath)
}

// CreateAppComposeDir 在目标应用所在宿主机的指定父目录下创建新文件夹。
func (s *Service) CreateAppComposeDir(ctx context.Context, appKey, parentDir, name string) (string, error) {
	locAd, _, _, err := s.openComposeLocationAdapter(ctx, appKey)
	if err != nil {
		return "", err
	}
	defer locAd.Close()
	return locAd.CreateComposeHostDir(ctx, parentDir, name)
}

// CheckAppComposeDir 核验目标保存文件夹是否可写，以及是否存在同名 compose.yaml 归属与运行冲突。
func (s *Service) CheckAppComposeDir(ctx context.Context, appKey, dirPath, subFolder string) (*platform.ComposeDirCheckResult, error) {
	locAd, appName, proj, err := s.openComposeLocationAdapter(ctx, appKey)
	if err != nil {
		return nil, err
	}
	defer locAd.Close()
	return locAd.CheckComposeSaveDir(ctx, appName, &proj, dirPath, subFolder)
}

func (s *Service) listIndexedProjectServiceNames(ctx context.Context, appKey string) []string {
	if s.st == nil || s.st.DB == nil || appKey == "" {
		return nil
	}
	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT name FROM service WHERE app_key=? AND gone_at IS NULL ORDER BY name ASC`, appKey)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil && strings.TrimSpace(n) != "" {
			out = append(out, strings.TrimSpace(n))
		}
	}
	return out
}

func mergeUniqueStrings(groups ...[]string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, g := range groups {
		for _, raw := range g {
			v := strings.TrimSpace(raw)
			if v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

func computeServiceSetDiff(before, after []string) (removed, added []string) {
	beforeSet := make(map[string]bool, len(before))
	for _, b := range before {
		beforeSet[strings.TrimSpace(b)] = true
	}
	afterSet := make(map[string]bool, len(after))
	for _, a := range after {
		a = strings.TrimSpace(a)
		afterSet[a] = true
		if a != "" && !beforeSet[a] {
			added = append(added, a)
		}
	}
	for _, b := range before {
		b = strings.TrimSpace(b)
		if b != "" && !afterSet[b] {
			removed = append(removed, b)
		}
	}
	return removed, added
}

// StartComposeUpdate 校验新版 Compose YAML 后启动异步跟踪任务（SSE 实时推送分层进度与原始 xterm 终端流，附录 E.4）。
func (s *Service) StartComposeUpdate(ctx context.Context, req ComposeUpdateRequest, lang i18n.Lang) (*Job, error) {
	appKey := strings.TrimSpace(req.AppKey)
	svcKey := strings.TrimSpace(req.ServiceKey)
	req.PolicyMode = strings.TrimSpace(req.PolicyMode)
	req.PolicyPrefix = strings.TrimSpace(req.PolicyPrefix)
	req.SkipTargetTag = strings.TrimSpace(req.SkipTargetTag)

	if _, err := docker.ValidateComposeYAML(req.Content); err != nil {
		return nil, err
	}
	newPrimarySvcs, err := docker.ParseComposeServiceNames(req.Content)
	if err != nil {
		return nil, err
	}

	var hostID, hostName, appName, source, projJSON string
	err = s.st.DB.QueryRowContext(ctx, `
		SELECT a.host_id, h.name, a.name, a.source, COALESCE(a.project_json,'')
		FROM app a
		JOIN host h ON a.host_id = h.id
		WHERE a.key=? AND a.gone_at IS NULL`, appKey).Scan(
		&hostID, &hostName, &appName, &source, &projJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	if err != nil {
		return nil, err
	}
	if source == string(platform.SourceVendorManaged) {
		return nil, errors.New(i18n.FormatUpdateError(lang, "vendor_managed_readonly", ""))
	}
	isStandaloneMigration := source == string(platform.SourceStandalone)
	if isStandaloneMigration && strings.TrimSpace(req.TargetComposePath) == "" {
		return nil, i18n.NewEngineError(i18n.MsgCreateMissingPath)
	}

	var proj platform.ProjectInfo
	if projJSON != "" {
		_ = json.Unmarshal([]byte(projJSON), &proj)
	}
	if proj.Name == "" {
		proj.Name = appName
	}

	var envMap map[string]string
	if req.EnvContent != nil {
		envMap = docker.ParseDotEnv([]byte(*req.EnvContent))
	} else if s.hosts != nil {
		envCandidate := strings.TrimSpace(req.EnvPath)
		if envCandidate == "" {
			baseCompose := strings.TrimSpace(req.TargetComposePath)
			if baseCompose == "" && len(proj.ConfigFiles) > 0 {
				baseCompose = proj.ConfigFiles[0]
			}
			if baseCompose != "" {
				normC := strings.ReplaceAll(baseCompose, "\\", "/")
				if strings.HasSuffix(strings.ToLower(normC), ".yaml") || strings.HasSuffix(strings.ToLower(normC), ".yml") {
					envCandidate = path.Join(path.Dir(normC), ".env")
				} else {
					envCandidate = path.Join(normC, ".env")
				}
			} else if proj.WorkingDir != "" {
				envCandidate = path.Join(strings.ReplaceAll(proj.WorkingDir, "\\", "/"), ".env")
			}
		}
		if envCandidate != "" {
			if ad, _, adErr := s.hosts.OpenAdapter(ctx, hostID); adErr == nil && ad != nil {
				if fuAd, ok := ad.(platform.HostFileUploadAdapter); ok {
					if b, rErr := fuAd.ReadHostFile(ctx, envCandidate); rErr == nil && len(b) > 0 {
						envMap = docker.ParseDotEnv(b)
					}
				}
				_ = ad.Close()
			}
		}
	}

	svcImages, missingReq, err := docker.ValidateComposeInterpolated(req.Content, envMap)
	if err != nil {
		return nil, err
	}
	if len(missingReq) > 0 {
		return nil, i18n.NewEngineError(i18n.MsgComposeMissingRequired, docker.FormatMissingRequiredVars(missingReq))
	}

	// 启动异步任务前同步核对组合生效服务集合：若移除了原有服务但未显式确认，直接拒绝修改（独立单容器原位迁移为 Compose 项目时跳过）
	if !isStandaloneMigration && !req.ConfirmRemoveServices {
		dbServices := s.listIndexedProjectServiceNames(ctx, appKey)
		var liveEffective, extraServices []string
		if s.hosts != nil {
			if ad, _, adErr := s.hosts.OpenAdapter(ctx, hostID); adErr == nil && ad != nil {
				if cuAd, ok := ad.(platform.ComposeUpdateAdapter); ok {
					if sum, sErr := cuAd.InspectProjectComposeServices(ctx, &proj); sErr == nil && sum != nil {
						liveEffective = sum.EffectiveServices
						extraServices = sum.ExtraFileServices
					}
				}
				_ = ad.Close()
			}
		}
		effectiveBefore := mergeUniqueStrings(liveEffective, dbServices)
		effectiveAfter := mergeUniqueStrings(newPrimarySvcs, extraServices)
		removedSvcs, addedSvcs := computeServiceSetDiff(effectiveBefore, effectiveAfter)
		if len(removedSvcs) > 0 {
			return nil, &platform.ComposeServicesRemovedError{
				RemovedServices: removedSvcs,
				AddedServices:   addedSvcs,
			}
		}
	}

	isWholeApp := strings.TrimSpace(req.ServiceKey) == ""
	// 查询代表服务元数据（若前端指定了 serviceKey 则取该服务，否则取该项目下第一个服务用于展示，但整项目任务的 ServiceKey 始终固定为 appKey）
	var repSvcKey, svcName, oldImageRef, oldImageID, oldRepoDigest, curTagsRaw, labelsRaw, curVer, curResolvedTag, prevFindingVer string
	if svcKey != "" {
		repSvcKey = svcKey
		_ = s.st.DB.QueryRowContext(ctx, `
			SELECT s.name, COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''),
			       COALESCE(s.current_tags_json,''), COALESCE(s.labels_json,''),
			       COALESCE(f.current_version,''), COALESCE(f.current_resolved_tag,''), COALESCE(f.target_version,'')
			FROM service s
			LEFT JOIN finding f ON f.service_key = s.key
			WHERE s.key=? AND s.app_key=? AND s.gone_at IS NULL`, svcKey, appKey).Scan(
			&svcName, &oldImageRef, &oldImageID, &oldRepoDigest, &curTagsRaw, &labelsRaw, &curVer, &curResolvedTag, &prevFindingVer,
		)
	}
	if svcName == "" {
		_ = s.st.DB.QueryRowContext(ctx, `
			SELECT s.key, s.name, COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''),
			       COALESCE(s.current_tags_json,''), COALESCE(s.labels_json,''),
			       COALESCE(f.current_version,''), COALESCE(f.current_resolved_tag,''), COALESCE(f.target_version,'')
			FROM service s
			LEFT JOIN finding f ON f.service_key = s.key
			WHERE s.app_key=? AND s.gone_at IS NULL
			ORDER BY s.name ASC LIMIT 1`, appKey).Scan(
			&repSvcKey, &svcName, &oldImageRef, &oldImageID, &oldRepoDigest, &curTagsRaw, &labelsRaw, &curVer, &curResolvedTag, &prevFindingVer,
		)
	}
	// NOTE: 刻意不在此处为带 serviceKey 的整项目 Compose 更新引入额外的跨服务全应用互斥锁，
	// 避免并发锁范围扩大引发死锁或误拦正常操作；同应用写操作底层已有串行保护。
	if isWholeApp || svcKey == "" {
		svcKey = appKey
	}
	if svcName == "" {
		svcName = appName
	}
	// NOTE: 前端所有独立容器迁移入口均显式传入 serviceKey，不针对手调原始 API 缺参场景额外补查 service 表。
	_ = repSvcKey

	var oldMatched []string
	_ = json.Unmarshal([]byte(curTagsRaw), &oldMatched)

	targetRef := svcImages[svcName]
	if targetRef == "" {
		for _, img := range svcImages {
			targetRef = img
			break
		}
	}
	if targetRef == "" {
		targetRef = oldImageRef
	}
	_, targetVer := splitRefAndTag(targetRef)
	targetResolvedTag := ""
	if version.ParseTag(targetVer).Scheme != version.SchemeUnknown {
		targetResolvedTag = targetVer
	}

	s.mu.Lock()
	if _, ok := s.findActiveJobLocked(svcKey, appKey); ok {
		s.mu.Unlock()
		if lang == i18n.EnUS {
			return nil, errors.New("An update is already running for this app; please wait until it finishes before saving configuration changes")
		}
		return nil, errors.New("当前应用正在执行更新任务，请等待完成后再提交配置修改")
	}
	s.activeJobs[svcKey] = Job{HostID: hostID, AppKey: appKey, ServiceKey: svcKey, Status: "queued", Phase: "precheck"}
	s.mu.Unlock()

	cleanupPlaceholder := func() {
		s.mu.Lock()
		if cur, ok := s.activeJobs[svcKey]; ok && cur.ID == "" {
			delete(s.activeJobs, svcKey)
		}
		s.mu.Unlock()
	}

	if req.ServiceKey != "" && req.PolicyMode != "" {
		if err := s.applyPostUpdatePolicy(ctx, UpdateItemRequest{
			ServiceKey:    req.ServiceKey,
			PolicyMode:    req.PolicyMode,
			PolicyPrefix:  req.PolicyPrefix,
			SkipTargetTag: req.SkipTargetTag,
		}, prevFindingVer); err != nil {
			cleanupPlaceholder()
			return nil, err
		}
	}

	oldResolvedTag := strings.TrimSpace(curResolvedTag)
	if oldResolvedTag == "" {
		oldResolvedTag = resolveStructuredExactTag(oldImageRef, oldMatched, labelsRaw)
	}
	rollbackEligible := false
	rollbackRef := ""
	rollbackReason := "no_exact_version_tag"
	if source == string(platform.SourceStandalone) {
		rollbackReason = "standalone_migrated"
	} else if len(svcImages) <= 1 {
		rollbackEligible, rollbackRef, rollbackReason = computeTagRollbackEligibility(
			source, oldImageRef, oldResolvedTag, targetRef, targetResolvedTag,
		)
	}

	now := time.Now().Unix()
	job := Job{
		ID:                 newJobID(),
		Kind:               "upgrade",
		HostID:             hostID,
		HostName:           hostName,
		AppKey:             appKey,
		AppName:            appName,
		ServiceKey:         svcKey,
		ServiceName:        svcName,
		Source:             source,
		Status:             "running",
		Phase:              "precheck",
		Progress:           platform.PullProgress{Phase: "precheck", StatusText: "Preparing Compose config update", Percent: 0},
		OldImageRef:        oldImageRef,
		OldImageID:         oldImageID,
		OldRepoDigest:      oldRepoDigest,
		OldVersion:         curVer,
		OldResolvedTag:     oldResolvedTag,
		OldMatchedTags:     oldMatched,
		TargetImageRef:     targetRef,
		TargetVersion:      targetVer,
		TargetResolvedTag:  targetResolvedTag,
		RollbackEligible:   rollbackEligible,
		RollbackRef:        rollbackRef,
		RollbackReason:     rollbackReason,
		RollbackReasonText: i18n.FormatRollbackReason(lang, rollbackReason),
		redactSecrets:      collectComposeAndDotEnvSecrets(req.Content, req.EnvContent, envMap),
		startAfter:         req.StartAfter,
		StartedAt:          now,
	}
	initHeader := formatJobHeader(job)
	job.Logs = initHeader
	job.LogChunk = initHeader
	job.LogOffset = len(initHeader)
	reqCopy := req
	reqCopy.DeleteRemovedFileIDs = append([]string(nil), req.DeleteRemovedFileIDs...)
	if req.EnvContent != nil {
		ec := *req.EnvContent
		reqCopy.EnvContent = &ec
	}
	payloadBytes, _ := json.Marshal(storedCreatePayload{
		Mode:          "compose_update",
		ComposeUpdate: &reqCopy,
	})
	if err := s.insertCreateJob(ctx, job, string(payloadBytes)); err != nil {
		cleanupPlaceholder()
		return nil, err
	}
	s.broadcast(job)
	go s.executeComposeJob(job, proj, req.Content, platform.ComposeUpdateOptions{
		ConfirmRemoveServices: req.ConfirmRemoveServices,
		DeleteRemovedImages:   req.DeleteRemovedImages,
		DeleteRemovedFileIDs:  append([]string(nil), req.DeleteRemovedFileIDs...),
		StartAfter:            req.StartAfter,
		TargetComposePath:     strings.TrimSpace(req.TargetComposePath),
		EnvPath:               strings.TrimSpace(req.EnvPath),
		EnvContent:            req.EnvContent,
	})
	loc := job.LocalizeFor(lang)
	return &loc, nil
}

// GetServiceStandaloneConfig 读取无 YAML 独立容器（source == "standalone"）的当前环境变量、端口映射与挂载目录（附录 E.4）。
func (s *Service) GetServiceStandaloneConfig(ctx context.Context, serviceKey string, lang i18n.Lang) (*platform.StandaloneConfig, error) {
	serviceKey = strings.TrimSpace(serviceKey)
	var hostID, appName, svcName, source, imageRef string
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT a.host_id, a.name, s.name, a.source, COALESCE(s.image_ref,'')
		FROM service s
		JOIN app a ON s.app_key = a.key
		WHERE s.key=? AND s.gone_at IS NULL`, serviceKey).Scan(
		&hostID, &appName, &svcName, &source, &imageRef,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, i18n.NewEngineError(i18n.MsgUpdateServiceNotFound, serviceKey)
	}
	if err != nil {
		return nil, err
	}
	if source != string(platform.SourceStandalone) {
		return &platform.StandaloneConfig{
			Editable: false,
			Reason:   i18n.EngineMessage(lang, i18n.MsgComposeNotEditable),
			ImageRef: imageRef,
			Env:      []platform.EnvVar{},
			Ports:    []platform.PortBinding{},
			Volumes:  []platform.VolumeBinding{},
		}, nil
	}

	ad, _, err := s.hosts.OpenAdapter(ctx, hostID)
	if err != nil {
		return &platform.StandaloneConfig{
			Editable: false,
			Reason:   i18n.LocalizeErr(lang, err),
			ImageRef: imageRef,
			Env:      []platform.EnvVar{},
			Ports:    []platform.PortBinding{},
			Volumes:  []platform.VolumeBinding{},
		}, nil
	}
	defer ad.Close()

	scAd, ok := ad.(platform.StandaloneConfigAdapter)
	if !ok {
		return &platform.StandaloneConfig{
			Editable: false,
			Reason:   i18n.EngineMessage(lang, i18n.MsgUpdateAdapterNoUpdate),
			ImageRef: imageRef,
			Env:      []platform.EnvVar{},
			Ports:    []platform.PortBinding{},
			Volumes:  []platform.VolumeBinding{},
		}, nil
	}
	cfg, err := scAd.GetStandaloneConfig(ctx, appName, svcName)
	if err != nil {
		return &platform.StandaloneConfig{
			Editable: false,
			Reason:   i18n.LocalizeErr(lang, err),
			ImageRef: imageRef,
			Env:      []platform.EnvVar{},
			Ports:    []platform.PortBinding{},
			Volumes:  []platform.VolumeBinding{},
		}, nil
	}
	return cfg, nil
}

// StartStandaloneConfigUpdate 启动独立容器按新版配置（镜像标签 + 环境变量 + 端口映射）重建任务（附录 E.4）。
func (s *Service) StartStandaloneConfigUpdate(ctx context.Context, req StandaloneConfigUpdateRequest, lang i18n.Lang) (*Job, error) {
	svcKey := strings.TrimSpace(req.ServiceKey)
	if svcKey == "" {
		return nil, i18n.NewEngineError(i18n.MsgUpdateNoService)
	}
	var source, curImageRef string
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT a.source, COALESCE(s.image_ref,'')
		FROM service s
		JOIN app a ON s.app_key = a.key
		WHERE s.key=? AND s.gone_at IS NULL`, svcKey).Scan(&source, &curImageRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, i18n.NewEngineError(i18n.MsgUpdateServiceNotFound, svcKey)
	}
	if err != nil {
		return nil, err
	}
	if source == string(platform.SourceVendorManaged) {
		return nil, errors.New(i18n.FormatUpdateError(lang, "vendor_managed_readonly", ""))
	}
	if source != string(platform.SourceStandalone) {
		return nil, i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	targetTag := strings.TrimSpace(req.TargetTag)
	customImgRef := strings.TrimSpace(req.TargetImageRef)
	if customImgRef != "" {
		targetTag = ""
	}
	// 判断是否仅为配置修改（未更换镜像与标签）：不强制直连上游 CheckManifest（支持本地/离线镜像）且保留已解析版本
	// 注意：OCI 镜像标签与摘要严格区分大小写，仅仓库名部分允许忽略大小写比较。
	imageUnchanged := false
	if customImgRef == "" && targetTag == "" {
		imageUnchanged = true
	} else if customImgRef != "" {
		curTrim := strings.TrimSpace(curImageRef)
		if curTrim == customImgRef {
			imageUnchanged = true
		} else {
			curBase, curDigest, curHasAt := strings.Cut(curTrim, "@")
			newBase, newDigest, newHasAt := strings.Cut(customImgRef, "@")
			curRepo, curTag := splitRefAndTag(curBase)
			newRepo, newTag := splitRefAndTag(newBase)
			if curHasAt == newHasAt && curDigest == newDigest &&
				curRepo != "" && strings.EqualFold(curRepo, newRepo) && curTag == newTag {
				imageUnchanged = true
			}
		}
	} else if targetTag != "" && curImageRef != "" {
		if _, curTag := splitRefAndTag(curImageRef); curTag != "" && curTag == targetTag {
			imageUnchanged = true
		}
	}

	reqTargetTag := targetTag
	reqCustomImgRef := customImgRef
	if imageUnchanged {
		// 纯配置修改时清空目标镜像/标签入参，确保 prepareUpgradeJob 统一走 skipManifestCheck 锁定原镜像分支（兼容裸 sha256 摘要与浮动标签）
		reqTargetTag = ""
		reqCustomImgRef = ""
	}
	item := UpdateItemRequest{
		ServiceKey:        svcKey,
		TargetTag:         reqTargetTag,
		TargetImageRef:    reqCustomImgRef,
		PolicyMode:        strings.TrimSpace(req.PolicyMode),
		PolicyPrefix:      strings.TrimSpace(req.PolicyPrefix),
		SkipTargetTag:     strings.TrimSpace(req.SkipTargetTag),
		StartAfter:        req.StartAfter,
		skipManifestCheck: imageUnchanged,
	}
	j, alreadyRunning, _, err := s.prepareUpgradeJob(ctx, item, lang)
	if err != nil {
		return nil, err
	}
	if alreadyRunning {
		if lang == i18n.EnUS {
			return nil, errors.New("An update is already running for this container; please wait until it finishes before saving configuration changes")
		}
		return nil, errors.New("当前容器正在执行更新任务，请等待完成后再提交配置修改")
	}
	reqCopy := cloneStandaloneConfigReq(req)
	payloadBytes, _ := json.Marshal(storedCreatePayload{
		Mode:             "standalone_config",
		StandaloneConfig: &reqCopy,
	})
	s.saveJobPayload(ctx, j.ID, string(payloadBytes))
	j.redactSecrets = collectEnvVarSecrets(reqCopy.Env)
	if imageUnchanged {
		j.localImageOnly = true
		j.localImageID = j.OldImageID
	}
	s.broadcast(j)
	go s.executeStandaloneConfigJob(j, reqCopy)
	loc := j.LocalizeFor(lang)
	return &loc, nil
}

// UpdateAppCompose 执行整项目按新版 Compose 配置同步更新（保留供同步调用方使用，附录 D.4）。
func (s *Service) UpdateAppCompose(ctx context.Context, appKey, newYAML string, lang i18n.Lang) (string, error) {
	appKey = strings.TrimSpace(appKey)
	var hostID, appName, source, projJSON string
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT host_id, name, source, COALESCE(project_json,'')
		FROM app WHERE key=? AND gone_at IS NULL`, appKey).Scan(
		&hostID, &appName, &source, &projJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}
	if err != nil {
		return "", err
	}
	if source == string(platform.SourceVendorManaged) {
		return "", errors.New(i18n.FormatUpdateError(lang, "vendor_managed_readonly", ""))
	}
	if source == string(platform.SourceStandalone) {
		return "", i18n.NewEngineError(i18n.MsgComposeNotEditable)
	}

	var proj platform.ProjectInfo
	if projJSON != "" {
		_ = json.Unmarshal([]byte(projJSON), &proj)
	}
	if proj.Name == "" {
		proj.Name = appName
	}

	unlockApp := s.lockApp(appKey)
	defer unlockApp()

	ad, _, err := s.hosts.OpenAdapter(ctx, hostID)
	if err != nil {
		return "", errors.New(i18n.LocalizeErr(lang, err))
	}
	defer ad.Close()

	if err := ad.UpdateProjectCompose(ctx, appName, &proj, newYAML, nil); err != nil {
		var ue *platform.UpdateError
		if errors.As(err, &ue) {
			return "", errors.New(i18n.FormatUpdateError(lang, ue.Code, ue.Message))
		}
		return "", errors.New(i18n.LocalizeErr(lang, err))
	}

	if s.inv != nil {
		_, _, _ = s.inv.SyncHost(ctx, hostID)
	}
	return hostID, nil
}

// terminalLogBuffer 在内存中按终端同行覆盖语义实时归并日志流：
// 遇到独立回车符 '\r'（非 "\r\n"）或整行擦除序列 "\x1b[2K" / "\x1b[1K" 时原地清空当前未换行内容，
// 从源头只保存每一行的最新状态，避免把成百上千帧中间百分比进度写入内存与 SQLite；
// 同时独立维护单调递增的 streamOffset，保证运行中前端 SSE 终端增量流去重不断流。
type terminalLogBuffer struct {
	committed    strings.Builder
	curLine      []byte
	pendingCR    bool
	streamOffset int
}

func endsWithEraseWholeLine(buf []byte) int {
	n := len(buf)
	if n >= 4 && buf[n-4] == 0x1b && buf[n-3] == '[' && (buf[n-2] == '2' || buf[n-2] == '1') && buf[n-1] == 'K' {
		return 4
	}
	return 0
}

func endsWithEraseToEOL(buf []byte) int {
	n := len(buf)
	if n >= 3 && buf[n-3] == 0x1b && buf[n-2] == '[' && buf[n-1] == 'K' {
		return 3
	}
	if n >= 4 && buf[n-4] == 0x1b && buf[n-3] == '[' && buf[n-2] == '0' && buf[n-1] == 'K' {
		return 4
	}
	return 0
}

func (b *terminalLogBuffer) WriteChunk(chunk string) {
	if chunk == "" {
		return
	}
	b.streamOffset += len(chunk)
	for i := 0; i < len(chunk); i++ {
		ch := chunk[i]
		if b.pendingCR {
			b.pendingCR = false
			if ch == '\n' {
				b.committed.Write(b.curLine)
				b.committed.WriteString("\r\n")
				b.curLine = b.curLine[:0]
				continue
			}
			// 独立 '\r' 后跟非 '\n'：光标回到行首原地覆盖当前未提交行
			b.curLine = b.curLine[:0]
		}
		if ch == '\r' {
			b.pendingCR = true
			continue
		}
		if ch == '\n' {
			b.committed.Write(b.curLine)
			b.committed.WriteString("\r\n")
			b.curLine = b.curLine[:0]
			continue
		}
		b.curLine = append(b.curLine, ch)
		if eraseLen := endsWithEraseWholeLine(b.curLine); eraseLen > 0 {
			b.curLine = b.curLine[:0]
		} else if eolLen := endsWithEraseToEOL(b.curLine); eolLen > 0 && len(b.curLine) == eolLen {
			b.curLine = b.curLine[:0]
		}
	}
}

func (b *terminalLogBuffer) HasUncommittedLine() bool {
	return len(b.curLine) > 0
}

func (b *terminalLogBuffer) Len() int {
	return b.committed.Len() + len(b.curLine)
}

func (b *terminalLogBuffer) StreamOffset() int {
	return b.streamOffset
}

func (b *terminalLogBuffer) String() string {
	if len(b.curLine) == 0 {
		return b.committed.String()
	}
	var out strings.Builder
	out.Grow(b.committed.Len() + len(b.curLine))
	out.WriteString(b.committed.String())
	out.Write(b.curLine)
	return out.String()
}

// CompactTerminalLog 将包含 '\r' 同行覆盖或 "\x1b[2K" 整行擦除的终端日志流归并为仅保留最新行状态的紧凑文本。
func CompactTerminalLog(raw string) string {
	if raw == "" {
		return ""
	}
	var buf terminalLogBuffer
	buf.WriteChunk(raw)
	return buf.String()
}

// jobProgressTracker 维护运行中任务的单调百分比、镜像层状态快照与实时紧凑终端日志缓冲（附录 E.1 / E.3）。
type jobProgressTracker struct {
	mu                  sync.Mutex
	svc                 *Service
	logBuf              terminalLogBuffer
	prevPercent         int
	prevPhase           string
	prevCompletedLayers int
	prevDownloadedBytes int64
	prevTotalBytes      int64
	prevMaxLayerBytes   int64
	prevLayers          []platform.LayerProgress
	pendingLayers       []platform.LayerProgress
	pendingTimer        *time.Timer
	lastSnap            Job
	finished            bool
	lastPersist         time.Time
}

func updatePhaseRank(phase string) int {
	switch phase {
	case "precheck":
		return 1
	case "pulling":
		return 2
	case "recreating":
		return 3
	case "verifying":
		return 4
	case "done":
		return 5
	default:
		return 0
	}
}

func newJobProgressTracker(s *Service, j *Job) *jobProgressTracker {
	t := &jobProgressTracker{
		svc:         s,
		prevPercent: j.Progress.Percent,
		prevPhase:   j.Phase,
	}
	if t.prevPercent < 0 {
		t.prevPercent = 0
		j.Progress.Percent = 0
	}
	if j.Logs != "" {
		t.logBuf.WriteChunk(j.Logs)
		j.Logs = t.logBuf.String()
		j.LogOffset = t.logBuf.StreamOffset()
	} else {
		hdr := formatJobHeader(*j)
		t.logBuf.WriteChunk(hdr)
		j.Logs = t.logBuf.String()
		j.LogOffset = t.logBuf.StreamOffset()
	}
	t.lastSnap = *j
	return t
}

func (t *jobProgressTracker) stopPendingTimerLocked() {
	if t.pendingTimer != nil {
		t.pendingTimer.Stop()
		t.pendingTimer = nil
	}
}

func (t *jobProgressTracker) flushPendingLayers(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pendingTimer = nil
	if t.finished || len(t.prevLayers) > 0 || len(t.pendingLayers) == 0 {
		return
	}
	t.prevLayers = cloneLayerSlice(t.pendingLayers)
	t.pendingLayers = nil
	done := 0
	for _, lp := range t.prevLayers {
		if lp.Status == "done" {
			done++
		}
	}
	if done > t.prevCompletedLayers {
		t.prevCompletedLayers = done
	}
	t.lastSnap.Progress.Layers = cloneLayerSlice(t.prevLayers)
	t.lastSnap.Progress.TotalLayers = len(t.prevLayers)
	t.lastSnap.Progress.CompletedLayers = t.prevCompletedLayers
	t.lastSnap.LogChunk = ""
	if time.Since(t.lastPersist) >= 400*time.Millisecond {
		t.svc.updateJobProgressAndLogs(ctx, t.lastSnap.ID, t.lastSnap.Progress, t.lastSnap.Logs)
		t.lastPersist = time.Now()
	}
	t.svc.broadcast(t.lastSnap)
}

func formatJobHeader(j Job) string {
	if j.Kind == "create" {
		return fmt.Sprintf("\x1b[36m==> [%s] Creating %s (%s)\x1b[0m\r\n",
			time.Now().Format("15:04:05"), j.AppName, j.TargetImageRef)
	}
	oldRef := j.OldImageRef
	if oldRef == "" {
		oldRef = "current"
	}
	tgtRef := j.TargetImageRef
	if tgtRef == "" {
		tgtRef = oldRef
	}
	return fmt.Sprintf("\x1b[36m==> [%s] Preparing update: %s / %s (%s -> %s)\x1b[0m\r\n",
		time.Now().Format("15:04:05"), j.AppName, j.ServiceName, oldRef, tgtRef)
}

func cloneLayerSlice(in []platform.LayerProgress) []platform.LayerProgress {
	if len(in) == 0 {
		return nil
	}
	out := make([]platform.LayerProgress, len(in))
	copy(out, in)
	return out
}

func markLayersDone(in []platform.LayerProgress) []platform.LayerProgress {
	if len(in) == 0 {
		return nil
	}
	out := make([]platform.LayerProgress, len(in))
	for i, lp := range in {
		lp.Status = "done"
		if lp.Total > 0 {
			lp.Current = lp.Total
		}
		lp.Percent = 100
		out[i] = lp
	}
	return out
}

func (t *jobProgressTracker) handleProgress(ctx context.Context, j *Job, p platform.PullProgress) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}

	// 1. 严格保持阶段与总进度百分比单调递增，禁止回退（附录 E.1）
	if updatePhaseRank(p.Phase) < updatePhaseRank(t.prevPhase) {
		p.Phase = t.prevPhase
	}
	if p.Percent < t.prevPercent {
		p.Percent = t.prevPercent
	} else {
		t.prevPercent = p.Percent
	}

	// 2. 维护镜像层状态与字节数单调保护，防止纯文本日志块或重试帧导致数值归零闪烁
	hadExplicitLayers := len(p.Layers) > 0
	if hadExplicitLayers {
		t.stopPendingTimerLocked()
		t.pendingLayers = nil
		t.prevLayers = cloneLayerSlice(p.Layers)
	} else if p.Phase == "recreating" || p.Phase == "verifying" || p.Phase == "done" {
		t.stopPendingTimerLocked()
		if len(t.prevLayers) == 0 && len(t.pendingLayers) > 0 {
			t.prevLayers = cloneLayerSlice(t.pendingLayers)
		}
		t.pendingLayers = nil
		if len(t.prevLayers) > 0 {
			t.prevLayers = markLayersDone(t.prevLayers)
			p.Layers = cloneLayerSlice(t.prevLayers)
			p.TotalLayers = len(t.prevLayers)
			p.CompletedLayers = len(t.prevLayers)
		}
	} else if len(t.prevLayers) > 0 {
		p.Layers = cloneLayerSlice(t.prevLayers)
		if p.TotalLayers == 0 {
			p.TotalLayers = len(t.prevLayers)
		}
		if p.CompletedLayers < t.prevCompletedLayers {
			p.CompletedLayers = t.prevCompletedLayers
		}
	} else if len(p.PendingLayers) > 0 && p.Phase == "pulling" {
		prevCnt := len(t.pendingLayers)
		t.pendingLayers = cloneLayerSlice(p.PendingLayers)
		if t.pendingTimer == nil || len(t.pendingLayers) != prevCnt {
			t.stopPendingTimerLocked()
			t.pendingTimer = time.AfterFunc(platform.LayerRegistrationQuietWindow, func() {
				t.flushPendingLayers(ctx)
			})
		}
	}
	if p.CompletedLayers > t.prevCompletedLayers {
		t.prevCompletedLayers = p.CompletedLayers
	}
	if p.MaxLayerBytes < t.prevMaxLayerBytes {
		p.MaxLayerBytes = t.prevMaxLayerBytes
	} else {
		t.prevMaxLayerBytes = p.MaxLayerBytes
	}
	if p.Phase == "pulling" {
		if p.DownloadedBytes < t.prevDownloadedBytes {
			p.DownloadedBytes = t.prevDownloadedBytes
		} else {
			t.prevDownloadedBytes = p.DownloadedBytes
		}
		if p.TotalBytes > 0 {
			t.prevTotalBytes = p.TotalBytes
		} else if !hadExplicitLayers && t.prevTotalBytes > 0 {
			p.TotalBytes = t.prevTotalBytes
		}
	}

	// 3. 按终端同行覆盖语义更新紧凑日志缓冲并同步 activeJobs 内存态
	if len(j.redactSecrets) > 0 {
		p.StatusText = redactJobText(p.StatusText, j.redactSecrets)
		p.LogChunk = redactJobText(p.LogChunk, j.redactSecrets)
	}
	chunk := p.LogChunk
	if chunk == "" && p.Phase != t.prevPhase && p.StatusText != "" {
		chunk = fmt.Sprintf("\x1b[90m[%s]\x1b[0m %s\r\n", time.Now().Format("15:04:05"), p.StatusText)
	}
	if chunk != "" {
		t.logBuf.WriteChunk(chunk)
	}

	phaseChanged := p.Phase != t.prevPhase
	t.prevPhase = p.Phase

	progForDB := p
	progForDB.LogChunk = ""
	progForDB.PendingLayers = nil
	j.Phase = p.Phase
	j.Progress = progForDB
	j.LogChunk = chunk
	j.Logs = t.logBuf.String()
	j.LogOffset = t.logBuf.StreamOffset()
	t.lastSnap = *j

	if phaseChanged || time.Since(t.lastPersist) >= 400*time.Millisecond {
		t.svc.updateJobProgressAndLogs(ctx, j.ID, progForDB, j.Logs)
		t.lastPersist = time.Now()
	}
	t.svc.broadcast(*j)
}

func (t *jobProgressTracker) fail(j Job, code, msg string) {
	if len(j.redactSecrets) > 0 {
		msg = redactJobText(msg, j.redactSecrets)
	}
	t.mu.Lock()
	t.finished = true
	t.stopPendingTimerLocked()
	if len(t.prevLayers) == 0 && len(t.pendingLayers) > 0 {
		t.prevLayers = cloneLayerSlice(t.pendingLayers)
	}
	t.pendingLayers = nil
	if len(j.Progress.Layers) == 0 && len(t.prevLayers) > 0 {
		j.Progress.Layers = cloneLayerSlice(t.prevLayers)
		j.Progress.TotalLayers = len(t.prevLayers)
		j.Progress.CompletedLayers = t.prevCompletedLayers
	}
	j.Progress.PendingLayers = nil
	hasMirror := len(j.configuredMirrors) > 0
	diagCode := i18n.DiagnoseUpdateError(code, msg, j.Progress.DownloadedBytes, hasMirror)
	displayErr := i18n.FormatUpdateError(i18n.ZhCN, diagCode, msg)
	var extra strings.Builder
	extra.WriteString("\r\n")
	if (code == "pull_failed" || strings.HasPrefix(diagCode, "pull_")) && hasMirror {
		extra.WriteString(fmt.Sprintf("\x1b[33m! 设备已配置镜像源: %s\x1b[0m\r\n", strings.Join(j.configuredMirrors, ", ")))
	}
	if rawPlain := strings.TrimSpace(i18n.LocalizeDetail(i18n.ZhCN, msg)); rawPlain != "" && rawPlain != displayErr {
		extra.WriteString(fmt.Sprintf("\x1b[90m  ↳ %s\x1b[0m\r\n", rawPlain))
	}
	extra.WriteString(fmt.Sprintf("\x1b[31m✖ %s\x1b[0m\r\n", displayErr))
	errChunk := extra.String()
	t.logBuf.WriteChunk(errChunk)
	j.LogChunk = errChunk
	j.Logs = t.logBuf.String()
	j.LogOffset = t.logBuf.StreamOffset()
	t.mu.Unlock()
	t.svc.finishJobFailed(j, diagCode, msg, j.Logs)
}

func (t *jobProgressTracker) succeed(j *Job, extraLogs []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finished = true
	t.stopPendingTimerLocked()
	if len(t.prevLayers) == 0 && len(t.pendingLayers) > 0 {
		t.prevLayers = cloneLayerSlice(t.pendingLayers)
	}
	t.pendingLayers = nil
	if len(extraLogs) > 0 && t.logBuf.Len() == 0 {
		joined := strings.Join(extraLogs, "\r\n") + "\r\n"
		if len(j.redactSecrets) > 0 {
			joined = redactJobText(joined, j.redactSecrets)
		}
		t.logBuf.WriteChunk(joined)
	}
	donePrefix := ""
	if t.logBuf.HasUncommittedLine() {
		donePrefix = "\r\n"
	}
	doneChunk := donePrefix + "\x1b[32m✔ Update completed successfully.\x1b[0m\r\n"
	t.logBuf.WriteChunk(doneChunk)
	doneLayers := markLayersDone(t.prevLayers)

	j.Status = "succeeded"
	j.Phase = "done"
	j.Progress = platform.PullProgress{
		Phase:           "done",
		StatusText:      "Completed",
		Percent:         100,
		TotalLayers:     len(doneLayers),
		CompletedLayers: len(doneLayers),
		MaxLayerBytes:   t.prevMaxLayerBytes,
		Layers:          doneLayers,
	}
	j.LogChunk = doneChunk
	j.Logs = t.logBuf.String()
	j.LogOffset = t.logBuf.StreamOffset()
}

func (s *Service) resolveServicePlatform(ctx context.Context, serviceKey string, h *host.Host) string {
	if s.st != nil && s.st.DB != nil && strings.TrimSpace(serviceKey) != "" {
		var plat string
		if s.st.DB.QueryRowContext(ctx, `SELECT COALESCE(platform,'') FROM service WHERE key=?`, serviceKey).Scan(&plat) == nil {
			plat = strings.TrimSpace(plat)
			if plat != "" {
				return plat
			}
		}
	}
	if h != nil && h.Info != nil && strings.TrimSpace(h.Info.Arch) != "" {
		osName := strings.TrimSpace(h.Info.OS)
		if osName == "" {
			osName = "linux"
		}
		plat := osName + "/" + strings.TrimSpace(h.Info.Arch)
		if v := strings.TrimSpace(h.Info.Variant); v != "" {
			plat += "/" + v
		}
		return plat
	}
	return ""
}

func (s *Service) prefetchLayerSizes(ctx context.Context, serviceKey string, h *host.Host, imageRefs ...string) map[string]int64 {
	if s == nil || s.reg == nil || len(imageRefs) == 0 {
		return nil
	}
	plat := s.resolveServicePlatform(ctx, serviceKey, h)
	pCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	var merged map[string]int64
	seen := make(map[string]bool, len(imageRefs))
	for _, rawRef := range imageRefs {
		rawRef = strings.TrimSpace(rawRef)
		if rawRef == "" || seen[rawRef] {
			continue
		}
		seen[rawRef] = true
		sizes := s.reg.FetchImageLayerSizes(pCtx, rawRef, plat)
		if len(sizes) == 0 {
			continue
		}
		if merged == nil {
			merged = make(map[string]int64, len(sizes))
		}
		for k, v := range sizes {
			merged[k] = v
		}
	}
	return merged
}

func (s *Service) executeJob(j Job) {
	tracker := newJobProgressTracker(s, &j)
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				s.log.Error("更新任务发生 panic", "job", j.ID, "recover", r)
			}
			tracker.fail(j, "recreate_failed", i18n.EngineDetail(i18n.MsgUpdatePanic, fmt.Sprint(r)))
		}
	}()

	// 审计 M4：按 AppKey 串行化同一 Compose 项目的多个服务更新
	unlockApp := s.lockApp(j.AppKey)
	defer unlockApp()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	// 读取 App 的 ProjectInfo
	var projJSON string
	_ = s.st.DB.QueryRowContext(ctx, `SELECT COALESCE(project_json,'') FROM app WHERE key=?`, j.AppKey).Scan(&projJSON)
	var proj *platform.ProjectInfo
	if projJSON != "" {
		var p platform.ProjectInfo
		if json.Unmarshal([]byte(projJSON), &p) == nil {
			proj = &p
		}
	}

	ad, h, err := s.hosts.OpenAdapter(ctx, j.HostID)
	if err != nil {
		tracker.fail(j, "connect_failed", i18n.DetailOf(err))
		return
	}
	defer ad.Close()

	upAd, ok := ad.(platform.UpdateCapableAdapter)
	if !ok {
		tracker.fail(j, "capability_unsupported", i18n.EngineDetail(i18n.MsgUpdateAdapterNoUpdate))
		return
	}

	var regAuth string
	if s.reg != nil && !j.localImageOnly {
		regAuth = s.reg.DockerAuthHeaderForImageRef(ctx, j.TargetImageRef)
	}
	mirrorPairs := s.resolveHostMirrorPairs(ctx, j.HostID, ad)
	mirrorAuths := s.resolveMirrorAuths(ctx, mirrorPairs)
	j.configuredMirrors = matchingMirrorURLsForRef(mirrorPairs, j.TargetImageRef)
	var layerSizes map[string]int64
	if !j.localImageOnly {
		layerSizes = s.prefetchLayerSizes(ctx, j.ServiceKey, h, j.TargetImageRef)
	}

	res, err := upAd.UpdateService(ctx, platform.UpdateRequest{
		AppName:          j.AppName,
		ServiceName:      j.ServiceName,
		Source:           platform.SourceKind(j.Source),
		Project:          proj,
		ExpectedImageID:  j.OldImageID,
		OldImageRef:      j.OldImageRef,
		TargetImageRef:   j.TargetImageRef,
		TargetRepoDigest: j.TargetRepoDigest,
		RegistryAuthB64:  regAuth,
		MirrorAuths:      mirrorAuths,
		LayerSizes:       layerSizes,
		MirrorPairs:      mirrorPairs,
		StartAfter:       j.startAfter,
		LocalImageOnly:   j.localImageOnly,
		LocalImageID:     j.localImageID,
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

	s.finalizeSucceededServiceJob(&j, tracker, res)
}

func (s *Service) executeComposeJob(j Job, proj platform.ProjectInfo, newYAML string, opts platform.ComposeUpdateOptions) {
	tracker := newJobProgressTracker(s, &j)
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				s.log.Error("Compose 配置更新任务发生 panic", "job", j.ID, "recover", r)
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

	opts.MirrorPairs = s.resolveHostMirrorPairs(ctx, j.HostID, ad)
	opts.MirrorAuths = s.resolveMirrorAuths(ctx, opts.MirrorPairs)
	j.configuredMirrors = matchingMirrorURLsForRef(opts.MirrorPairs, j.TargetImageRef)
	var envMap map[string]string
	if opts.EnvContent != nil {
		envMap = docker.ParseDotEnv([]byte(*opts.EnvContent))
	} else if fuAd, ok := ad.(platform.HostFileUploadAdapter); ok {
		envCand := strings.TrimSpace(opts.EnvPath)
		if envCand == "" && proj.WorkingDir != "" {
			envCand = path.Join(strings.ReplaceAll(proj.WorkingDir, "\\", "/"), ".env")
		}
		if envCand != "" {
			if b, rErr := fuAd.ReadHostFile(ctx, envCand); rErr == nil && len(b) > 0 {
				envMap = docker.ParseDotEnv(b)
			}
		}
	}
	var composeImageRefs []string
	if svcImgs, _, vErr := docker.ValidateComposeInterpolated(newYAML, envMap); vErr == nil && len(svcImgs) > 0 {
		composeImageRefs = make([]string, 0, len(svcImgs))
		for _, r := range svcImgs {
			if strings.TrimSpace(r) != "" {
				composeImageRefs = append(composeImageRefs, strings.TrimSpace(r))
			}
		}
		opts.LayerSizes = s.prefetchLayerSizes(ctx, j.ServiceKey, h, composeImageRefs...)
		if s.reg != nil {
			opts.RegistryAuths = s.reg.DockerAuthHeadersForImages(ctx, composeImageRefs)
		}
	}

	var runErr error
	if j.Source == string(platform.SourceStandalone) {
		migAd, ok := ad.(platform.StandaloneToComposeAdapter)
		if !ok {
			tracker.fail(j, "capability_unsupported", i18n.EngineDetail(i18n.MsgUpdateAdapterNoUpdate))
			return
		}
		startAfter := true
		if opts.StartAfter != nil {
			startAfter = *opts.StartAfter
		}
		_, runErr = migAd.MigrateStandaloneToCompose(ctx, j.AppName, platform.CreateProjectRequest{
			ProjectName:   j.AppName,
			ComposePath:   opts.TargetComposePath,
			Content:       newYAML,
			EnvPath:       opts.EnvPath,
			EnvContent:    opts.EnvContent,
			RegistryAuths: opts.RegistryAuths,
			MirrorAuths:   opts.MirrorAuths,
			StartAfter:    startAfter,
			LayerSizes:    opts.LayerSizes,
			MirrorPairs:   opts.MirrorPairs,
		}, func(p platform.PullProgress) {
			tracker.handleProgress(ctx, &j, p)
		})
	} else if cuAd, ok := ad.(platform.ComposeUpdateAdapter); ok {
		runErr = cuAd.UpdateProjectComposeWithOptions(ctx, j.AppName, &proj, newYAML, opts, func(p platform.PullProgress) {
			tracker.handleProgress(ctx, &j, p)
		})
	} else {
		runErr = ad.UpdateProjectCompose(ctx, j.AppName, &proj, newYAML, func(p platform.PullProgress) {
			tracker.handleProgress(ctx, &j, p)
		})
	}
	if runErr != nil {
		var csrErr *platform.ComposeServicesRemovedError
		if errors.As(runErr, &csrErr) {
			tracker.fail(j, "compose_services_removed", i18n.EngineDetail(i18n.MsgComposeServicesRemoved, strings.Join(csrErr.RemovedServices, "、")))
			return
		}
		code := "recreate_failed"
		msg := i18n.DetailOf(runErr)
		var ue *platform.UpdateError
		if errors.As(runErr, &ue) {
			code = ue.Code
			msg = ue.Message
		}
		code, msg = normalizeUpdateError(code, msg, h)
		if matchedRef := matchFailedComposeImageRef(msg, composeImageRefs); matchedRef != "" {
			j.TargetImageRef = matchedRef
			j.configuredMirrors = matchingMirrorURLsForRef(opts.MirrorPairs, matchedRef)
		}
		tracker.fail(j, code, msg)
		return
	}

	if s.inv != nil {
		_, _, _ = s.inv.SyncHost(ctx, j.HostID)
	}
	if j.Source == string(platform.SourceStandalone) {
		mCtx, mCancel := context.WithTimeout(context.Background(), finalizeTimeout)
		s.migrateStandaloneMetaAndIgnoreRules(mCtx, j.HostID, j.AppName, j.AppKey, j.ServiceKey)
		mCancel()
	} else if s.st != nil && s.st.DB != nil && proj.SourceReadable && len(proj.ConfigFiles) > 0 {
		if pj, mErr := json.Marshal(proj); mErr == nil {
			pCtx, pCancel := context.WithTimeout(context.Background(), finalizeTimeout)
			_, _ = s.st.DB.ExecContext(pCtx, `UPDATE app SET project_json=? WHERE key=?`, string(pj), j.AppKey)
			pCancel()
		}
	}
	if opts.ConfirmRemoveServices && s.st != nil && s.st.DB != nil {
		cCtx, cCancel := context.WithTimeout(context.Background(), finalizeTimeout)
		_, _ = s.st.DB.ExecContext(cCtx, `
			DELETE FROM finding WHERE service_key IN (
				SELECT key FROM service WHERE app_key=? AND gone_at IS NOT NULL
			)`, j.AppKey)
		cCancel()
	}

	finished := time.Now().Unix()
	tracker.succeed(&j, nil)
	j.FinishedAt = finished

	fCtx, fCancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer fCancel()
	progBytes, _ := json.Marshal(j.Progress)
	_, _ = s.st.DB.ExecContext(fCtx, `
		UPDATE update_job
		SET status='succeeded', phase='done', progress_json=?, logs_text=?, finished_at=?
		WHERE id=?`,
		string(progBytes), j.Logs, finished, j.ID,
	)
	s.broadcast(j)

	if s.onHostUpdated != nil {
		s.onHostUpdated(j.HostID)
	}
}

// migrateStandaloneMetaAndIgnoreRules 在独立单容器成功原地迁移为 Compose / DSM 项目并完成库存同步后，
// 将原单容器的自定义本地信息（local_meta）及更新忽略规则（ignore_rule）平滑承接至新项目键下，并清理旧键残留。
func (s *Service) migrateStandaloneMetaAndIgnoreRules(ctx context.Context, hostID, appName, oldAppKey, oldServiceKey string) {
	if s == nil || s.st == nil || s.st.DB == nil || hostID == "" || appName == "" || oldAppKey == "" {
		return
	}
	normProjName := docker.NormalizeComposeProjectPrefix(appName)
	if normProjName == "" {
		normProjName = appName
	}
	var newAppKey string
	if err := s.st.DB.QueryRowContext(ctx, `
		SELECT key FROM app
		WHERE host_id=? AND LOWER(name) IN (LOWER(?), LOWER(?)) AND source IN ('compose','dsm_project') AND gone_at IS NULL
		ORDER BY updated_at DESC LIMIT 1`, hostID, appName, normProjName).Scan(&newAppKey); err != nil || newAppKey == "" || newAppKey == oldAppKey {
		return
	}

	type newSvcInfo struct {
		key  string
		name string
	}
	var newSvcs []newSvcInfo
	rows, qErr := s.st.DB.QueryContext(ctx, `SELECT key, name FROM service WHERE app_key=? AND gone_at IS NULL ORDER BY name ASC`, newAppKey)
	if qErr == nil {
		for rows.Next() {
			var info newSvcInfo
			if rows.Scan(&info.key, &info.name) == nil && info.key != "" {
				newSvcs = append(newSvcs, info)
			}
		}
		_ = rows.Close()
	}

	_, _ = s.st.DB.ExecContext(ctx, `
		INSERT OR IGNORE INTO local_meta(target_key, host_id, alias, tags_json, access_mode, scheme, fixed_port, custom_url, note, updated_at)
		SELECT ?, host_id, alias, tags_json, access_mode, scheme, fixed_port, custom_url, note, updated_at
		FROM local_meta WHERE target_key=?`, newAppKey, oldAppKey)
	if len(newSvcs) == 1 {
		newContainerMetaKey := platform.ContainerMetaKey(newAppKey, newSvcs[0].name, newSvcs[0].name)
		if newContainerMetaKey != "" && newContainerMetaKey != newAppKey {
			_, _ = s.st.DB.ExecContext(ctx, `
				INSERT OR IGNORE INTO local_meta(target_key, host_id, alias, tags_json, access_mode, scheme, fixed_port, custom_url, note, updated_at)
				SELECT ?, host_id, alias, tags_json, access_mode, scheme, fixed_port, custom_url, note, updated_at
				FROM local_meta WHERE target_key=?`, newContainerMetaKey, oldAppKey)
			if oldServiceKey != "" && oldServiceKey != oldAppKey {
				_, _ = s.st.DB.ExecContext(ctx, `
					INSERT OR IGNORE INTO local_meta(target_key, host_id, alias, tags_json, access_mode, scheme, fixed_port, custom_url, note, updated_at)
					SELECT ?, host_id, alias, tags_json, access_mode, scheme, fixed_port, custom_url, note, updated_at
					FROM local_meta WHERE target_key=?`, newContainerMetaKey, oldServiceKey)
			}
		}
	}
	_, _ = s.st.DB.ExecContext(ctx, `DELETE FROM local_meta WHERE target_key=?`, oldAppKey)

	if oldServiceKey != "" && oldServiceKey != oldAppKey {
		_, _ = s.st.DB.ExecContext(ctx, `DELETE FROM local_meta WHERE target_key=?`, oldServiceKey)
	}

	if oldServiceKey != "" {
		if len(newSvcs) == 1 && newSvcs[0].key != oldServiceKey {
			_, _ = s.st.DB.ExecContext(ctx, `
				INSERT OR IGNORE INTO ignore_rule(service_key, mode, target_digest, target_tag, note, created_at, prefix, ignored_tags_json)
				SELECT ?, mode, target_digest, target_tag, note, created_at, prefix, ignored_tags_json
				FROM ignore_rule WHERE service_key=?`, newSvcs[0].key, oldServiceKey)
		}
		_, _ = s.st.DB.ExecContext(ctx, `DELETE FROM ignore_rule WHERE service_key=?`, oldServiceKey)
		_, _ = s.st.DB.ExecContext(ctx, `DELETE FROM finding WHERE service_key=?`, oldServiceKey)
	}
}

func cloneStandaloneConfigReq(in StandaloneConfigUpdateRequest) StandaloneConfigUpdateRequest {
	out := in
	out.Env = append([]platform.EnvVar(nil), in.Env...)
	out.Ports = append([]platform.PortBinding(nil), in.Ports...)
	if in.Volumes != nil {
		cp := append([]platform.VolumeBinding(nil), (*in.Volumes)...)
		out.Volumes = &cp
	}
	if in.Devices != nil {
		cp := append([]platform.DeviceBinding(nil), (*in.Devices)...)
		out.Devices = &cp
	}
	if in.NetworkMode != nil {
		v := *in.NetworkMode
		out.NetworkMode = &v
	}
	if in.RestartPolicy != nil {
		v := *in.RestartPolicy
		out.RestartPolicy = &v
	}
	if in.User != nil {
		v := *in.User
		out.User = &v
	}
	if in.Privileged != nil {
		v := *in.Privileged
		out.Privileged = &v
	}
	if in.CapAdd != nil {
		cp := append([]string(nil), (*in.CapAdd)...)
		out.CapAdd = &cp
	}
	if in.Hostname != nil {
		v := *in.Hostname
		out.Hostname = &v
	}
	if in.ExtraHosts != nil {
		cp := append([]string(nil), (*in.ExtraHosts)...)
		out.ExtraHosts = &cp
	}
	if in.Cmd != nil {
		cp := append([]string(nil), (*in.Cmd)...)
		out.Cmd = &cp
	}
	return out
}

func (s *Service) executeStandaloneConfigJob(j Job, cfgReq StandaloneConfigUpdateRequest) {
	tracker := newJobProgressTracker(s, &j)
	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				s.log.Error("独立容器配置更新任务发生 panic", "job", j.ID, "recover", r)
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

	scAd, ok := ad.(platform.StandaloneConfigAdapter)
	if !ok {
		tracker.fail(j, "capability_unsupported", i18n.EngineDetail(i18n.MsgUpdateAdapterNoUpdate))
		return
	}

	var (
		regAuth     string
		mirrorPairs []platform.MirrorPair
		mirrorAuths map[string]string
		layerSizes  map[string]int64
	)
	if !j.localImageOnly {
		if s.reg != nil {
			regAuth = s.reg.DockerAuthHeaderForImageRef(ctx, j.TargetImageRef)
		}
		mirrorPairs = s.resolveHostMirrorPairs(ctx, j.HostID, ad)
		mirrorAuths = s.resolveMirrorAuths(ctx, mirrorPairs)
		j.configuredMirrors = matchingMirrorURLsForRef(mirrorPairs, j.TargetImageRef)
		layerSizes = s.prefetchLayerSizes(ctx, j.ServiceKey, h, j.TargetImageRef)
	}

	res, err := scAd.UpdateStandaloneConfig(ctx, platform.StandaloneUpdateRequest{
		AppName:         j.AppName,
		ServiceName:     j.ServiceName,
		ExpectedImageID: j.OldImageID,
		OldImageRef:     j.OldImageRef,
		TargetImageRef:  j.TargetImageRef,
		LocalImageOnly:  j.localImageOnly,
		LocalImageID:    j.localImageID,
		RegistryAuthB64: regAuth,
		MirrorAuths:     mirrorAuths,
		LayerSizes:      layerSizes,
		MirrorPairs:     mirrorPairs,
		StartAfter:      j.startAfter,
		Env:             cfgReq.Env,
		Ports:           cfgReq.Ports,
		Volumes:         cfgReq.Volumes,
		Devices:         cfgReq.Devices,
		NetworkMode:     cfgReq.NetworkMode,
		RestartPolicy:   cfgReq.RestartPolicy,
		User:            cfgReq.User,
		Privileged:      cfgReq.Privileged,
		CapAdd:          cfgReq.CapAdd,
		Hostname:        cfgReq.Hostname,
		ExtraHosts:      cfgReq.ExtraHosts,
		Cmd:             cfgReq.Cmd,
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

	s.finalizeSucceededServiceJob(&j, tracker, res)
	if s.onHostUpdated != nil {
		s.onHostUpdated(j.HostID)
	}
}

func (s *Service) finalizeSucceededServiceJob(j *Job, tracker *jobProgressTracker, res *platform.UpdateResult) {
	finished := time.Now().Unix()
	tracker.succeed(j, res.Logs)
	j.NewImageID = res.NewImageID
	if res.NewRepoDigest != "" {
		j.NewRepoDigest = res.NewRepoDigest
	} else {
		j.NewRepoDigest = j.TargetRepoDigest
	}
	j.FinishedAt = finished

	// 审计 M6：收尾写库使用独立超时上下文，避免 15 分钟执行超时后写库失败导致任务卡死
	fCtx, fCancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer fCancel()

	progBytes, _ := json.Marshal(j.Progress)
	_, _ = s.st.DB.ExecContext(fCtx, `
		UPDATE update_job
		SET status='succeeded', phase='done', progress_json=?,
		    new_image_id=?, new_repo_digest=?,
		    old_compose_path=?, old_compose_sha256=?,
		    logs_text=?, finished_at=?
		WHERE id=?`,
		string(progBytes), j.NewImageID, j.NewRepoDigest,
		res.ComposePath, res.ComposeSHA256, j.Logs, finished, j.ID,
	)

	// 同步更新库存与 finding 状态为已是最新（resolved），保留真实解析标签供后续升级回退直接使用
	_, cfgTag := splitRefAndTag(j.TargetImageRef)
	newResolvedTag := j.TargetResolvedTag
	if newResolvedTag == "" {
		newResolvedTag = resolveStructuredExactTag(j.TargetImageRef, j.TargetMatchedTags, "")
	}
	newDisplayVer := j.TargetVersion
	if newDisplayVer == "" || newDisplayVer == "@new_digest" {
		newDisplayVer = version.FormatTagVersionDisplay(cfgTag, newResolvedTag, "")
	}
	mergedTargetTags := append([]string(nil), j.TargetMatchedTags...)
	if newResolvedTag != "" {
		hasResolved := false
		for _, t := range mergedTargetTags {
			if strings.EqualFold(strings.TrimSpace(t), newResolvedTag) {
				hasResolved = true
				break
			}
		}
		if !hasResolved {
			mergedTargetTags = append(mergedTargetTags, newResolvedTag)
		}
	}
	s.recordImageRefTags(fCtx, j.TargetImageRef, []string{j.NewImageID, j.NewRepoDigest, j.TargetRepoDigest}, mergedTargetTags, newResolvedTag)

	imageChanged := 0
	if j.NewImageID != "" && j.NewImageID != j.OldImageID {
		imageChanged = 1
	}
	targetTagsJSON, _ := json.Marshal(mergedTargetTags)
	_, _ = s.st.DB.ExecContext(fCtx, `UPDATE app SET gone_at=NULL, updated_at=? WHERE key=?`, finished, j.AppKey)
	_, _ = s.st.DB.ExecContext(fCtx, `
		UPDATE service
		SET image_ref=?, image_id=?, repo_digest=CASE WHEN ?<>'' THEN ? WHEN ?=1 THEN '' ELSE repo_digest END,
		    state=CASE WHEN ?<>'' THEN ? ELSE state END,
		    current_tags_json=?, gone_at=NULL, updated_at=?
		WHERE key=?`,
		j.TargetImageRef, j.NewImageID, j.NewRepoDigest, j.NewRepoDigest, imageChanged,
		res.ContainerState, res.ContainerState,
		string(targetTagsJSON), finished, j.ServiceKey,
	)
	if !(j.localImageOnly && imageChanged == 0) {
		_, _ = s.st.DB.ExecContext(fCtx, `
			UPDATE finding
			SET kind='none', category='', reason='',
			    current_version=?, current_resolved_tag=?,
			    target_version='', target_resolved_tag='', target_ref='', target_digest='',
			    target_tags_json=NULL, hint='', error_kind='', error_msg='', checked_at=?
			WHERE service_key=?`,
			newDisplayVer, newResolvedTag, finished, j.ServiceKey,
		)
	}
	if s.hosts != nil {
		s.hosts.RefreshRuntimeAsync(j.HostID)
	}
	s.broadcast(*j)
}

func (s *Service) finishJobFailed(j Job, code, msg, logs string) {
	finished := time.Now().Unix()
	code = i18n.DiagnoseUpdateError(code, msg, j.Progress.DownloadedBytes, len(j.configuredMirrors) > 0)
	j.Status = "failed"
	j.Phase = "done"
	j.Retryable = j.Source != string(platform.SourceVendorManaged)
	j.ErrorCode = code
	j.rawErrorMsg = msg
	j.ErrorMsg = i18n.FormatUpdateError(i18n.ZhCN, code, msg)
	st := i18n.FormatStructuredUpdateError(i18n.ZhCN, code, msg)
	j.ErrorTitle = st.Title
	j.ErrorDetail = st.Detail
	j.ErrorAction = st.Action
	if logs == "" {
		errChunk := fmt.Sprintf("\r\n\x1b[31m✖ %s\x1b[0m\r\n", j.ErrorMsg)
		logs = CompactTerminalLog(j.Logs + errChunk)
		j.LogChunk = errChunk
		if j.LogOffset == 0 {
			j.LogOffset = len(j.Logs)
		}
		j.LogOffset += len(errChunk)
	} else {
		logs = CompactTerminalLog(logs)
		if j.LogOffset < len(logs) {
			j.LogOffset = len(logs)
		}
	}
	j.Logs = logs
	j.FinishedAt = finished
	progBytes, _ := json.Marshal(j.Progress)

	fCtx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()
	_, _ = s.st.DB.ExecContext(fCtx, `
		UPDATE update_job
		SET status='failed', phase='done', progress_json=?, target_image_ref=?, error_code=?, error_msg=?, logs_text=?, finished_at=?
		WHERE id=?`,
		string(progBytes), j.TargetImageRef, code, msg, logs, finished, j.ID,
	)
	s.broadcast(j)
}

func hasTokenWithBoundary(haystack, needle string) bool {
	if needle == "" {
		return false
	}
	isBoundary := func(b byte) bool {
		switch b {
		case ':', '@', '/', ' ', '\t', '\r', '\n', '"', '\'', ',', ';', ')', ']', '}':
			return true
		default:
			return false
		}
	}
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needle)
		leftOK := pos == 0 || isBoundary(haystack[pos-1])
		rightOK := end == len(haystack) || isBoundary(haystack[end])
		if leftOK && rightOK {
			return true
		}
		offset = pos + 1
	}
}

func matchFailedComposeImageRef(errMsg string, candidateRefs []string) string {
	low := strings.ToLower(strings.TrimSpace(errMsg))
	if low == "" || len(candidateRefs) == 0 {
		return ""
	}
	seen := make(map[string]bool, len(candidateRefs))
	sorted := make([]string, 0, len(candidateRefs))
	for _, ref := range candidateRefs {
		clean := strings.TrimSpace(ref)
		if clean != "" && !seen[clean] {
			seen[clean] = true
			sorted = append(sorted, clean)
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i]) != len(sorted[j]) {
			return len(sorted[i]) > len(sorted[j])
		}
		return sorted[i] < sorted[j]
	})
	for _, clean := range sorted {
		if hasTokenWithBoundary(low, strings.ToLower(clean)) {
			return clean
		}
	}
	for _, clean := range sorted {
		pr, err := version.ParseImageRef(clean)
		if err != nil {
			continue
		}
		fullRepo := strings.ToLower(pr.Registry + "/" + pr.Repository)
		shortRepo := strings.ToLower(strings.TrimPrefix(pr.Repository, "library/"))
		if hasTokenWithBoundary(low, fullRepo) ||
			(shortRepo != "" && strings.Contains(low, "repository/"+shortRepo+"/")) ||
			(shortRepo != "" && hasTokenWithBoundary(low, "pull access denied for "+shortRepo)) ||
			(shortRepo != "" && strings.Contains(low, "for "+shortRepo+":")) {
			return clean
		}
	}
	return ""
}

func (s *Service) insertJob(ctx context.Context, j Job) error {
	progForDB := j.Progress
	progForDB.LogChunk = ""
	progBytes, _ := json.Marshal(progForDB)
	oldTags, _ := json.Marshal(j.OldMatchedTags)
	tgtTags, _ := json.Marshal(j.TargetMatchedTags)
	eligibleInt := 0
	if j.RollbackEligible {
		eligibleInt = 1
	}
	_, err := s.st.DB.ExecContext(ctx, `
		INSERT INTO update_job(
			id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
			status, phase, progress_json,
			old_image_ref, old_image_id, old_repo_digest, old_version, old_resolved_tag, old_matched_tags_json,
			target_image_ref, target_repo_digest, target_version, target_resolved_tag, target_matched_tags_json,
			rollback_eligible, rollback_ref, rollback_reason, logs_text, started_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Kind, j.HostID, j.HostName, j.AppKey, j.AppName, j.ServiceKey, j.ServiceName, j.Source,
		j.Status, j.Phase, string(progBytes),
		j.OldImageRef, j.OldImageID, j.OldRepoDigest, j.OldVersion, j.OldResolvedTag, string(oldTags),
		j.TargetImageRef, j.TargetRepoDigest, j.TargetVersion, j.TargetResolvedTag, string(tgtTags),
		eligibleInt, j.RollbackRef, j.RollbackReason, j.Logs, j.StartedAt,
	)
	return err
}

func computeTagRollbackEligibility(source, oldImageRef, oldResolvedTag, targetImageRef, targetResolvedTag string) (eligible bool, rollbackRef, reason string) {
	if source == string(platform.SourceVendorManaged) {
		return false, "", "vendor_managed"
	}
	oldImageRef = strings.TrimSpace(oldImageRef)
	oldResolvedTag = strings.TrimSpace(oldResolvedTag)
	targetImageRef = strings.TrimSpace(targetImageRef)
	targetResolvedTag = strings.TrimSpace(targetResolvedTag)
	if oldImageRef == "" || oldResolvedTag == "" {
		return false, "", "no_exact_version_tag"
	}
	pOld := version.ParseTag(oldResolvedTag)
	if pOld.Scheme == version.SchemeUnknown {
		return false, "", "no_exact_version_tag"
	}
	_, origCfgTag := splitRefAndTag(oldImageRef)
	if strings.EqualFold(strings.TrimSpace(origCfgTag), oldResolvedTag) {
		if pOld.Precision <= 1 {
			return false, "", "no_exact_version_tag"
		}
		if pOld.Precision == 2 {
			if pr, err := version.ParseImageRef(oldImageRef); err == nil {
				if dbRule, _ := rules.Default().MatchDatabase(pr.Registry, pr.Repository); dbRule != nil && dbRule.Series == "minor" {
					return false, "", "no_exact_version_tag"
				}
			}
		}
	}
	candRef := replaceRefTag(oldImageRef, oldResolvedTag)
	if targetImageRef != "" && strings.EqualFold(strings.TrimSpace(candRef), targetImageRef) {
		if pOld.Precision >= 3 {
			return false, "", "tag_overwritten"
		}
		return false, "", "no_exact_version_tag"
	}
	if targetResolvedTag != "" && strings.EqualFold(oldResolvedTag, targetResolvedTag) {
		return false, "", "tag_overwritten"
	}
	return true, candRef, ""
}

func (s *Service) recordImageRefTags(ctx context.Context, imageRef string, digests []string, matchedTags []string, resolvedTag string) {
	if s == nil || s.reg == nil || strings.TrimSpace(imageRef) == "" {
		return
	}
	pr, err := version.ParseImageRef(imageRef)
	if err != nil {
		return
	}
	tags := make([]string, 0, len(matchedTags)+1)
	tags = append(tags, matchedTags...)
	if rt := strings.TrimSpace(resolvedTag); rt != "" {
		tags = append(tags, rt)
	}
	if len(tags) == 0 {
		return
	}
	s.reg.RecordImageTags(ctx, pr, digests, tags)
}

func resolveStructuredExactTag(imageRef string, matchedTags []string, labelsJSON string) string {
	pr, err := version.ParseImageRef(imageRef)
	if err == nil {
		if best := version.SelectBestDisplayTag(pr.Tag, matchedTags); best != "" && version.ParseTag(best).Scheme != version.SchemeUnknown {
			return best
		}
	}
	if labelsJSON != "" {
		var labels map[string]string
		if json.Unmarshal([]byte(labelsJSON), &labels) == nil {
			if lv := classify.ExtractVersionLabel(labels); lv != "" && version.ParseTag(lv).Scheme != version.SchemeUnknown {
				return lv
			}
		}
	}
	if err == nil && pr.Tag != "" && version.ParseTag(pr.Tag).Scheme != version.SchemeUnknown {
		return pr.Tag
	}
	return ""
}

// backfillLegacyResolvedTags 在升级到 0006 迁移后一次性补齐旧库中尚未写入 resolved_tag 列的记录，
// 修复此前浮动标签已识别具体版本号（如 latest (3.8.3)）却被标记为不可回退的历史数据。
func (s *Service) backfillLegacyResolvedTags() {
	if s.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()

	fRows, err := s.st.DB.QueryContext(ctx, `
		SELECT f.service_key, COALESCE(f.kind,''), COALESCE(s.image_ref,''), COALESCE(s.current_tags_json,''), COALESCE(s.labels_json,''),
		       COALESCE(f.current_version,''), COALESCE(f.target_version,''), COALESCE(f.target_ref,''), COALESCE(f.target_tags_json,'')
		FROM finding f
		LEFT JOIN service s ON s.key = f.service_key
		WHERE f.current_resolved_tag IS NULL`)
	if err == nil {
		type fPatch struct {
			key, curTag, tgtTag string
		}
		var patches []fPatch
		for fRows.Next() {
			var svcKey, fKind, imgRef, curTagsRaw, labelsRaw, curVer, tgtVer, tgtRef, tgtTagsRaw string
			if fRows.Scan(&svcKey, &fKind, &imgRef, &curTagsRaw, &labelsRaw, &curVer, &tgtVer, &tgtRef, &tgtTagsRaw) == nil {
				var curMatched, tgtMatched []string
				_ = json.Unmarshal([]byte(curTagsRaw), &curMatched)
				_ = json.Unmarshal([]byte(tgtTagsRaw), &tgtMatched)
				curTag := resolveStructuredExactTag(imgRef, curMatched, labelsRaw)
				if curTag == "" {
					if uw := version.UnwrapDisplayVersion(curVer); uw != "" && version.ParseTag(uw).Scheme != version.SchemeUnknown {
						curTag = uw
					}
				}
				tgtTag := ""
				if fKind == "digest_update" || fKind == "version_update" {
					refForTgt := tgtRef
					if refForTgt == "" {
						refForTgt = imgRef
					}
					tgtTag = resolveStructuredExactTag(refForTgt, tgtMatched, "")
					if tgtTag == "" {
						if uw := version.UnwrapDisplayVersion(tgtVer); uw != "" && version.ParseTag(uw).Scheme != version.SchemeUnknown {
							tgtTag = uw
						}
					}
				}
				patches = append(patches, fPatch{key: svcKey, curTag: curTag, tgtTag: tgtTag})
			}
		}
		fRows.Close()
		for _, p := range patches {
			_, _ = s.st.DB.ExecContext(ctx, `
				UPDATE finding SET current_resolved_tag=?, target_resolved_tag=? WHERE service_key=?`,
				p.curTag, p.tgtTag, p.key)
		}
	}

	jRows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, source, old_image_ref, COALESCE(old_version,''), COALESCE(old_matched_tags_json,''),
		       target_image_ref, COALESCE(target_version,''), COALESCE(target_matched_tags_json,''),
		       rollback_eligible, COALESCE(rollback_ref,''), COALESCE(rollback_reason,'')
		FROM update_job
		WHERE kind='upgrade' AND old_resolved_tag IS NULL`)
	if err != nil {
		return
	}
	type jPatch struct {
		id, oldTag, tgtTag, rbRef, rbReason string
		eligible                            int
	}
	var jPatches []jPatch
	for jRows.Next() {
		var (
			id, source, oldRef, oldVer, oldTagsRaw string
			tgtRef, tgtVer, tgtTagsRaw             string
			eligible                               int
			rbRef, rbReason                        string
		)
		if jRows.Scan(&id, &source, &oldRef, &oldVer, &oldTagsRaw, &tgtRef, &tgtVer, &tgtTagsRaw, &eligible, &rbRef, &rbReason) != nil {
			continue
		}
		var oldMatched, tgtMatched []string
		_ = json.Unmarshal([]byte(oldTagsRaw), &oldMatched)
		_ = json.Unmarshal([]byte(tgtTagsRaw), &tgtMatched)

		oldTag := resolveStructuredExactTag(oldRef, oldMatched, "")
		if oldTag == "" {
			if uw := version.UnwrapDisplayVersion(oldVer); uw != "" && version.ParseTag(uw).Scheme != version.SchemeUnknown {
				oldTag = uw
			}
		}
		tgtTag := resolveStructuredExactTag(tgtRef, tgtMatched, "")
		if tgtTag == "" {
			if uw := version.UnwrapDisplayVersion(tgtVer); uw != "" && version.ParseTag(uw).Scheme != version.SchemeUnknown {
				tgtTag = uw
			}
		}
		if oldTag != "" && source != string(platform.SourceVendorManaged) && eligible == 0 && (rbReason == "" || rbReason == "no_exact_version_tag") {
			if ok, calcRef, calcReason := computeTagRollbackEligibility(source, oldRef, oldTag, tgtRef, tgtTag); ok {
				eligible = 1
				rbRef = calcRef
				rbReason = ""
			} else if calcReason != "" {
				rbReason = calcReason
			}
		} else if eligible == 1 {
			if ok, _, calcReason := computeTagRollbackEligibility(source, oldRef, oldTag, tgtRef, tgtTag); !ok {
				eligible = 0
				rbRef = ""
				rbReason = calcReason
			}
		}
		jPatches = append(jPatches, jPatch{
			id:       id,
			oldTag:   oldTag,
			tgtTag:   tgtTag,
			eligible: eligible,
			rbRef:    rbRef,
			rbReason: rbReason,
		})
	}
	jRows.Close()
	for _, p := range jPatches {
		_, _ = s.st.DB.ExecContext(ctx, `
			UPDATE update_job
			SET old_resolved_tag=?, target_resolved_tag=?, rollback_eligible=?, rollback_ref=?, rollback_reason=?
			WHERE id=?`,
			p.oldTag, p.tgtTag, p.eligible, p.rbRef, p.rbReason, p.id)
	}

	// 修正历史遗留中已写入 old_resolved_tag 但误把同标签浮动引用（如 mysql:8.4 -> mysql:8.4）标记为可按标签回退的记录
	fixRows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, source, old_image_ref, COALESCE(old_resolved_tag,''), target_image_ref, COALESCE(target_resolved_tag,'')
		FROM update_job
		WHERE kind='upgrade' AND rollback_eligible=1`)
	if err == nil {
		type rbFix struct {
			id, reason string
		}
		var fixes []rbFix
		for fixRows.Next() {
			var id, source, oldRef, oldTag, tgtRef, tgtTag string
			if fixRows.Scan(&id, &source, &oldRef, &oldTag, &tgtRef, &tgtTag) == nil {
				if ok, _, reason := computeTagRollbackEligibility(source, oldRef, oldTag, tgtRef, tgtTag); !ok {
					fixes = append(fixes, rbFix{id: id, reason: reason})
				}
			}
		}
		fixRows.Close()
		for _, fx := range fixes {
			_, _ = s.st.DB.ExecContext(ctx, `
				UPDATE update_job SET rollback_eligible=0, rollback_ref='', rollback_reason=? WHERE id=?`,
				fx.reason, fx.id)
		}
	}
}

// backfillJobDigestTagCache 启动时从历史成功升级任务自愈补齐 ImageID / RepoDigest -> 具体版本标签缓存，
// 修复免 SSH（dsm_api）等无本地 RepoDigest 场景下远端重推镜像后本地已升级版本号丢失退化为短哈希的问题。
func (s *Service) backfillJobDigestTagCache() {
	if s == nil || s.st == nil || s.st.DB == nil || s.reg == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()

	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT service_key,
		       COALESCE(old_image_ref,''), COALESCE(old_image_id,''), COALESCE(old_repo_digest,''), COALESCE(old_resolved_tag,''), COALESCE(old_matched_tags_json,''),
		       COALESCE(target_image_ref,''), COALESCE(target_repo_digest,''), COALESCE(target_resolved_tag,''), COALESCE(target_matched_tags_json,''),
		       COALESCE(new_image_id,''), COALESCE(new_repo_digest,'')
		FROM update_job
		WHERE status='succeeded'`)
	if err != nil {
		return
	}
	type jobSnap struct {
		svcKey                                             string
		oldRef, oldImgID, oldDigest, oldResolved, oldTagsJ string
		tgtRef, tgtDigest, tgtResolved, tgtTagsJ           string
		newImgID, newDigest                                string
	}
	var snaps []jobSnap
	for rows.Next() {
		var js jobSnap
		if rows.Scan(
			&js.svcKey,
			&js.oldRef, &js.oldImgID, &js.oldDigest, &js.oldResolved, &js.oldTagsJ,
			&js.tgtRef, &js.tgtDigest, &js.tgtResolved, &js.tgtTagsJ,
			&js.newImgID, &js.newDigest,
		) == nil {
			snaps = append(snaps, js)
		}
	}
	rows.Close()
	if len(snaps) == 0 {
		return
	}

	candSvcSet := make(map[string]bool)
	for _, js := range snaps {
		var oldMatched, tgtMatched []string
		if js.oldTagsJ != "" {
			_ = json.Unmarshal([]byte(js.oldTagsJ), &oldMatched)
		}
		if js.tgtTagsJ != "" {
			_ = json.Unmarshal([]byte(js.tgtTagsJ), &tgtMatched)
		}
		s.recordImageRefTags(ctx, js.oldRef, []string{js.oldImgID, js.oldDigest}, oldMatched, js.oldResolved)
		s.recordImageRefTags(ctx, js.tgtRef, []string{js.newImgID, js.newDigest, js.tgtDigest}, tgtMatched, js.tgtResolved)
		if strings.TrimSpace(js.svcKey) != "" {
			candSvcSet[strings.TrimSpace(js.svcKey)] = true
		}
	}

	var repaired []string
	for sk := range candSvcSet {
		var imgRef, imgID, repoDig, curTagsJ, plat string
		if s.st.DB.QueryRowContext(ctx, `
			SELECT COALESCE(image_ref,''), COALESCE(image_id,''), COALESCE(repo_digest,''), COALESCE(current_tags_json,''), COALESCE(platform,'')
			FROM service WHERE key=? AND gone_at IS NULL`, sk).Scan(&imgRef, &imgID, &repoDig, &curTagsJ, &plat) != nil {
			continue
		}
		ref, pErr := version.ParseImageRef(imgRef)
		if pErr != nil {
			continue
		}
		looked := s.reg.LookupTagsByDigestOrConfig(ctx, ref, repoDig, "", imgID, plat, nil)
		if len(looked) == 0 {
			continue
		}
		var curTags []string
		if curTagsJ != "" {
			_ = json.Unmarshal([]byte(curTagsJ), &curTags)
		}
		seen := make(map[string]bool, len(curTags)+len(looked))
		var merged []string
		for _, t := range append(looked, curTags...) {
			t = strings.TrimSpace(t)
			if t != "" && !seen[t] {
				seen[t] = true
				merged = append(merged, t)
			}
		}
		if len(merged) > len(curTags) {
			if b, mErr := json.Marshal(merged); mErr == nil {
				_, _ = s.st.DB.ExecContext(ctx, `UPDATE service SET current_tags_json=? WHERE key=?`, string(b), sk)
			}
			repaired = append(repaired, sk)
		} else if version.SelectBestDisplayTag(ref.Tag, merged) != "" {
			repaired = append(repaired, sk)
		}
	}
	s.repairedSvcKeys = repaired
}

// compactLegacyJobLogs 启动时一次性归并清理历史 update_job.logs_text 中遗留的同行覆盖进度废帧。
func (s *Service) compactLegacyJobLogs() {
	if s.st == nil || s.st.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()

	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, COALESCE(logs_text,'')
		FROM update_job
		WHERE status NOT IN ('running', 'queued') AND logs_text <> ''`)
	if err != nil {
		return
	}
	type logPatch struct {
		id, cleaned string
	}
	var patches []logPatch
	for rows.Next() {
		var id, raw string
		if rows.Scan(&id, &raw) != nil || raw == "" {
			continue
		}
		// 仅当存在整行擦除控制序列或独立 '\r' 覆盖符时执行归并更新
		if !strings.Contains(raw, "\x1b[2K") && !strings.Contains(raw, "\x1b[1K") {
			hasStandaloneCR := false
			for i := 0; i < len(raw); i++ {
				if raw[i] == '\r' && (i+1 >= len(raw) || raw[i+1] != '\n') {
					hasStandaloneCR = true
					break
				}
			}
			if !hasStandaloneCR {
				continue
			}
		}
		cleaned := CompactTerminalLog(raw)
		if cleaned != raw {
			patches = append(patches, logPatch{id: id, cleaned: cleaned})
		}
	}
	rows.Close()

	for _, p := range patches {
		_, _ = s.st.DB.ExecContext(ctx, `UPDATE update_job SET logs_text=? WHERE id=?`, p.cleaned, p.id)
	}
	if len(patches) > 0 && s.log != nil {
		s.log.Info("已归并清理旧历史更新日志中的冗余过程帧", "count", len(patches))
	}
}

func (s *Service) updateJobProgressAndLogs(ctx context.Context, id string, p platform.PullProgress, logs string) {
	b, _ := json.Marshal(p)
	_, _ = s.st.DB.ExecContext(ctx, `UPDATE update_job SET phase=?, progress_json=?, logs_text=? WHERE id=?`, p.Phase, string(b), logs, id)
}

func newJobID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "up_" + hex.EncodeToString(b)
}

func hasCustomMirrorPrefix(ref string) bool {
	first, _, ok := strings.Cut(strings.TrimSpace(ref), "/")
	if !ok {
		return false
	}
	switch strings.ToLower(first) {
	case "docker.1ms.run", "docker.3ms.run", "docker.m.daocloud.io", "dockerproxy.com",
		"docker.nju.edu.cn", "hub-mirror.c.163.com", "mirror.baidubce.com", "docker.fnnas.com",
		"ghcr.nju.edu.cn", "ghcr.m.daocloud.io", "ghcr-proxy.com":
		return true
	default:
		return false
	}
}

func splitRefAndTag(ref string) (repo, tag string) {
	s := strings.TrimSpace(ref)
	if at := strings.Index(s, "@"); at >= 0 {
		s = s[:at]
	}
	lastSlash := strings.LastIndex(s, "/")
	colon := strings.LastIndex(s, ":")
	if colon > lastSlash {
		return s[:colon], s[colon+1:]
	}
	return s, ""
}

func replaceRefTag(origRef, newTag string) string {
	base, _ := splitRefAndTag(origRef)
	return base + ":" + newTag
}

// normalizeUpdateError 识别旧版 Docker Engine (< 20.10.10) 拉取 zstd 压缩层触发的 invalid tar header 错误，转为直观可操作提示。
func normalizeUpdateError(code, msg string, h *host.Host) (string, string) {
	if code != "pull_failed" && code != "recreate_failed" {
		return code, msg
	}
	raw := i18n.LocalizeDetail(i18n.ZhCN, msg)
	lower := strings.ToLower(raw)
	isZstdUnpackErr := (strings.Contains(raw, "ApplyLayer") && strings.Contains(raw, "archive/tar: invalid tar header")) ||
		(strings.Contains(lower, "zstd") && (strings.Contains(lower, "unhandled") || strings.Contains(lower, "unsupported")))
	if !isZstdUnpackErr {
		return code, msg
	}
	if h != nil && h.Info != nil && isDockerBeforeZstd(h.Info.DockerVersion) {
		return "docker_old_zstd", i18n.EngineDetail(i18n.MsgDockerPullOldZstdVer, strings.TrimSpace(h.Info.DockerVersion))
	}
	if strings.Contains(raw, "ApplyLayer") && strings.Contains(raw, "archive/tar: invalid tar header") {
		return "docker_old_zstd", i18n.EngineDetail(i18n.MsgDockerPullOldZstd)
	}
	return code, msg
}

// isDockerBeforeZstd 判断 Docker Engine 版本号是否早于原生支持 zstd OCI 层解压的 20.10.10。
func isDockerBeforeZstd(ver string) bool {
	s := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	if idx := strings.IndexAny(s, "-+ "); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	patch := 0
	if len(parts) >= 3 {
		if p, err := strconv.Atoi(parts[2]); err == nil {
			patch = p
		}
	}
	if maj < 20 {
		return true
	}
	if maj > 20 {
		return false
	}
	if min < 10 {
		return true
	}
	if min > 10 {
		return false
	}
	return patch < 10
}

func (s *Service) resolveHostMirrorPairs(ctx context.Context, hostID string, ad platform.Adapter) []platform.MirrorPair {
	var cached []platform.MirrorPair
	if s.hosts != nil {
		cached = s.hosts.LoadCachedHostMirrors(ctx, hostID)
	}
	if len(cached) == 0 && ad != nil {
		if mAd, ok := ad.(platform.MirrorAdapter); ok {
			pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			if urls, err := mAd.GetDockerHubMirrors(pCtx); err == nil && len(urls) > 0 {
				cached = []platform.MirrorPair{{Source: "docker.io", URLs: urls}}
			}
			cancel()
		}
	}
	return cached
}

func matchingMirrorURLsForRef(pairs []platform.MirrorPair, imageRef string) []string {
	if len(pairs) == 0 {
		return nil
	}
	regHost := "docker.io"
	if pr, err := version.ParseImageRef(strings.TrimSpace(imageRef)); err == nil && pr.Registry != "" {
		regHost = docker.NormalizeRegistrySource(pr.Registry)
	}
	var out []string
	for _, p := range pairs {
		if docker.NormalizeRegistrySource(p.Source) == regHost {
			out = append(out, p.URLs...)
		}
	}
	return out
}
