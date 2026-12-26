// Package checker 编排主机应用发现、镜像更新检测、SSE 逐项进度广播与增量通知推送（实施文档 §5 / §8 / 附录 D.2）。
package checker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/classify"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/inventory"
	"github.com/kukushouhou/DKStore/internal/notify"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
	"github.com/kukushouhou/DKStore/rules"
)

// Progress 表示当前检查任务的实时状态（含逐个服务流式检查进度，附录 D.2）。
type Progress struct {
	Running              bool     `json:"running"`
	RunID                int64    `json:"runId,omitempty"`
	Phase                string   `json:"phase,omitempty"` // idle | discovering | checking | done
	HostID               string   `json:"hostId,omitempty"`
	HostName             string   `json:"hostName,omitempty"`
	CurrentServiceKey    string   `json:"currentServiceKey,omitempty"`
	CurrentAppName       string   `json:"currentAppName,omitempty"`
	CompletedServiceKeys []string `json:"completedServiceKeys,omitempty"`
	Completed            int      `json:"completed"`
	Total                int      `json:"total"`
	StartedAt            int64    `json:"startedAt,omitempty"`
}

// Service 负责执行检查任务与查询检测结果。
type Service struct {
	log   *slog.Logger
	st    *store.Store
	hosts *host.Registry
	inv   *inventory.Service
	reg   *registry.Client
	ign   *ignore.Service
	ntf   *notify.Service

	mu            sync.Mutex
	notifyMu      sync.Mutex
	notifyBackoff map[string]notifyRetryState
	progress      Progress
	subscribers   map[chan Progress]struct{}
	pending       *pendingRun // 运行期间收到的 Trigger，当前任务结束后补跑一次（审计 L9）

	// runFn 与 nowFn 仅供单元测试替换实际检查逻辑与时钟。
	runFn func(ctx context.Context, trigger, hostID string, bypassCache bool)
	nowFn func() time.Time
}

type notifyRetryState struct {
	targetFingerprint string
	failures          int
	nextRetryAt       time.Time
}

func notifyTargetFingerprint(kind, targetVersion, targetDigest string) string {
	return kind + "\x00" + targetVersion + "\x00" + targetDigest
}

func notifyRetryDelay(failures int) time.Duration {
	switch {
	case failures <= 1:
		return 5 * time.Minute
	case failures == 2:
		return 15 * time.Minute
	case failures == 3:
		return 1 * time.Hour
	default:
		return 6 * time.Hour
	}
}

type pendingRun struct {
	trigger     string
	hostID      string
	bypassCache bool
}

// finalizeTimeout 是检查收尾写库使用的独立超时（审计 M6）。
const (
	finalizeTimeout             = 5 * time.Second
	maxGlobalCheckConcurrency   = 10
	maxPerRegistryConcurrency   = 4
	maxHostDiscoveryConcurrency = 4
	staleGoneRetentionSeconds   = 30 * 24 * 3600
)

// New 创建检查服务，并把上次进程异常退出时残留的 running 检查记录标记为 failed（审计 M6）。
func New(
	log *slog.Logger,
	st *store.Store,
	hosts *host.Registry,
	inv *inventory.Service,
	reg *registry.Client,
	ign *ignore.Service,
	ntf *notify.Service,
) *Service {
	s := &Service{
		log:           log,
		st:            st,
		hosts:         hosts,
		inv:           inv,
		reg:           reg,
		ign:           ign,
		ntf:           ntf,
		notifyBackoff: make(map[string]notifyRetryState),
		progress:      Progress{Phase: "idle"},
		subscribers:   make(map[chan Progress]struct{}),
	}
	s.runFn = s.runCheck
	s.recoverInterruptedRuns()
	return s
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *Service) recordNotifyFailureLocked(keys, fps []string, now time.Time) {
	if s.notifyBackoff == nil {
		s.notifyBackoff = make(map[string]notifyRetryState)
	}
	for i, sk := range keys {
		var fp string
		if i < len(fps) {
			fp = fps[i]
		}
		prev := s.notifyBackoff[sk]
		failures := 1
		if prev.targetFingerprint == fp {
			failures = prev.failures + 1
		}
		s.notifyBackoff[sk] = notifyRetryState{
			targetFingerprint: fp,
			failures:          failures,
			nextRetryAt:       now.Add(notifyRetryDelay(failures)),
		}
	}
}

func (s *Service) clearNotifyBackoffLocked(keys []string) {
	if len(s.notifyBackoff) == 0 {
		return
	}
	for _, sk := range keys {
		delete(s.notifyBackoff, sk)
	}
}

// recoverInterruptedRuns 把库中残留的 running 状态 check_run 标记为 failed。
func (s *Service) recoverInterruptedRuns() {
	if s.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()
	res, err := s.st.DB.ExecContext(ctx, `
		UPDATE check_run SET status='failed', finished_at=COALESCE(finished_at, ?)
		WHERE status='running'`, time.Now().Unix())
	if err != nil {
		if s.log != nil {
			s.log.Warn("标记残留检查记录失败", "err", err)
		}
		return
	}
	if n, _ := res.RowsAffected(); n > 0 && s.log != nil {
		s.log.Info("已将残留的进行中检查记录标记为失败", "count", n)
	}
}

// CurrentProgress 返回当前任务进度快照。
func (s *Service) CurrentProgress() Progress {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.progress
	if len(s.progress.CompletedServiceKeys) > 0 {
		cp.CompletedServiceKeys = append([]string(nil), s.progress.CompletedServiceKeys...)
	}
	return cp
}

// Subscribe 订阅进度变化事件（用于 SSE）。
func (s *Service) Subscribe() (ch chan Progress, unsubscribe func()) {
	ch = make(chan Progress, 32)
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	ch <- s.progress
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subscribers, ch)
		close(ch)
		s.mu.Unlock()
	}
}

func (s *Service) broadcast(p Progress) {
	if len(p.CompletedServiceKeys) > 0 {
		p.CompletedServiceKeys = append([]string(nil), p.CompletedServiceKeys...)
	}
	s.mu.Lock()
	s.progress = p
	for ch := range s.subscribers {
		select {
		case ch <- p:
		default:
		}
	}
	s.mu.Unlock()
}

// Trigger 异步启动一次检查任务（若已有任务在跑则挂起合并，当前任务结束后补跑一次，审计 L9）。
func (s *Service) Trigger(trigger, hostID string, bypassCache bool) Progress {
	s.mu.Lock()
	if s.progress.Running {
		if s.pending == nil {
			s.pending = &pendingRun{
				trigger:     trigger,
				hostID:      hostID,
				bypassCache: bypassCache,
			}
		} else {
			if s.pending.hostID == "" || hostID == "" || s.pending.hostID != hostID {
				s.pending.hostID = ""
			}
			s.pending.bypassCache = s.pending.bypassCache || bypassCache
			if trigger != "" {
				s.pending.trigger = trigger
			}
		}
		p := s.progress
		s.mu.Unlock()
		return p
	}
	now := time.Now().Unix()
	s.progress = Progress{
		Running:   true,
		Phase:     "discovering",
		HostID:    hostID,
		StartedAt: now,
	}
	p := s.progress
	s.mu.Unlock()

	s.launchRun(trigger, hostID, bypassCache)
	return p
}

func (s *Service) launchRun(trigger, hostID string, bypassCache bool) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		fn := s.runFn
		if fn == nil {
			fn = s.runCheck
		}
		fn(ctx, trigger, hostID, bypassCache)
	}()
}

type svcRow struct {
	Key           string
	AppKey        string
	AppName       string
	AppSource     string
	HostID        string
	HostName      string
	HostTransport string
	Name          string
	ImageRef      string
	ImageID       string
	RepoDigest    string
	Platform      string
	LabelsJSON    string
	LockedPrefix  string
	IgnoredTags   []string
}

type checkTask struct {
	origIdx   int
	regDomain string
	svc       svcRow
}

type svcCheckResult struct {
	out   classify.Output
	isNew bool
	done  bool
	stale bool
}

func serviceRegistryDomain(svc svcRow) string {
	if svc.AppSource == "vendor_managed" || strings.HasPrefix(svc.ImageRef, "sha256:") {
		return "_local_"
	}
	ref, err := version.ParseImageRef(svc.ImageRef)
	if err != nil || strings.TrimSpace(ref.Registry) == "" {
		return "_local_"
	}
	return strings.ToLower(strings.TrimSpace(ref.Registry))
}

func (s *Service) runCheck(ctx context.Context, trigger, hostIDFilter string, bypassCache bool) {
	started := s.now().Unix()
	var (
		runID     int64
		total     int
		stateMu   sync.Mutex
		doneKeys  []string
		completed bool
	)
	if s.st != nil {
		res, err := s.st.DB.ExecContext(ctx, `INSERT INTO check_run(trigger, started_at, status) VALUES (?, ?, 'running')`, trigger, started)
		if err != nil {
			if s.log != nil {
				s.log.Warn("创建 check_run 记录失败", "err", err)
			}
		} else if res != nil {
			runID, _ = res.LastInsertId()
		}
	}

	defer func() {
		if r := recover(); r != nil {
			if s.log != nil {
				s.log.Error("检查任务发生 panic", "recover", r)
			}
		}
		if !completed && s.st != nil && runID > 0 {
			fCtx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
			_, _ = s.st.DB.ExecContext(fCtx, `UPDATE check_run SET finished_at=?, status='failed' WHERE id=?`, s.now().Unix(), runID)
			cancel()
		}
		stateMu.Lock()
		dk := append([]string(nil), doneKeys...)
		stateMu.Unlock()
		s.finishRunWithProgress(&Progress{
			Running:              false,
			RunID:                runID,
			Phase:                "done",
			CompletedServiceKeys: dk,
			Completed:            total,
			Total:                total,
			StartedAt:            started,
		})
	}()

	hosts, _ := s.hosts.List(ctx)
	var targetHosts []host.Host
	for _, h := range hosts {
		if hostIDFilter != "" && h.ID != hostIDFilter {
			continue
		}
		targetHosts = append(targetHosts, h)
	}
	if len(targetHosts) == 1 {
		h := targetHosts[0]
		s.broadcast(Progress{
			Running:   true,
			RunID:     runID,
			Phase:     "discovering",
			HostID:    hostIDFilter,
			HostName:  h.Name,
			StartedAt: started,
		})
		if _, _, err := s.inv.SyncHost(ctx, h.ID); err != nil && s.log != nil {
			s.log.Warn("同步主机应用失败", "host", h.Name, "err", err)
		}
	} else if len(targetHosts) > 1 {
		s.broadcast(Progress{
			Running:   true,
			RunID:     runID,
			Phase:     "discovering",
			HostID:    hostIDFilter,
			HostName:  targetHosts[0].Name,
			StartedAt: started,
		})
		hostSem := make(chan struct{}, maxHostDiscoveryConcurrency)
		var hostWG sync.WaitGroup
		for _, h := range targetHosts {
			if ctx.Err() != nil {
				break
			}
			acquired := false
			select {
			case hostSem <- struct{}{}:
				acquired = true
			case <-ctx.Done():
			}
			if !acquired {
				break
			}
			hostWG.Add(1)
			go func(th host.Host) {
				defer hostWG.Done()
				defer func() { <-hostSem }()
				if _, _, err := s.inv.SyncHost(ctx, th.ID); err != nil && s.log != nil {
					s.log.Warn("同步主机应用失败", "host", th.Name, "err", err)
				}
			}(h)
		}
		hostWG.Wait()
	}

	// 读取待检查的活跃服务
	query := `
		SELECT s.key, s.app_key, a.name, COALESCE(a.source,'standalone'), a.host_id, h.name, COALESCE(h.transport,'local'), s.name,
		       COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''), COALESCE(s.platform,''), COALESCE(s.labels_json,'')
		FROM service s
		JOIN app a ON s.app_key = a.key
		JOIN host h ON a.host_id = h.id
		WHERE s.gone_at IS NULL AND a.gone_at IS NULL`
	var args []any
	if hostIDFilter != "" {
		query += ` AND a.host_id = ?`
		args = append(args, hostIDFilter)
	}
	rows, err := s.st.DB.QueryContext(ctx, query, args...)
	var services []svcRow
	if err != nil {
		if s.log != nil {
			s.log.Warn("查询活跃服务列表失败", "err", err)
		}
	} else {
		for rows.Next() {
			var r svcRow
			if rows.Scan(&r.Key, &r.AppKey, &r.AppName, &r.AppSource, &r.HostID, &r.HostName, &r.HostTransport, &r.Name, &r.ImageRef, &r.ImageID, &r.RepoDigest, &r.Platform, &r.LabelsJSON) == nil {
				services = append(services, r)
			}
		}
		if err := rows.Err(); err != nil && s.log != nil {
			s.log.Warn("遍历活跃服务列表出错", "err", err)
		}
		rows.Close()
	}

	total = len(services)
	doneKeys = make([]string, 0, total)
	s.broadcast(Progress{
		Running:              true,
		RunID:                runID,
		Phase:                "checking",
		HostID:               hostIDFilter,
		CompletedServiceKeys: doneKeys,
		Completed:            0,
		Total:                total,
		StartedAt:            started,
	})

	ignoreRules, _ := s.ign.ListAll(ctx)
	for i := range services {
		if r, ok := ignoreRules[services[i].Key]; ok {
			if r.Mode != ignore.ModeForever {
				services[i].LockedPrefix = r.Prefix
			}
			services[i].IgnoredTags = r.IgnoredTags
		}
	}
	runCtx := registry.WithCheckSession(ctx)
	results := make([]svcCheckResult, total)

	if total > 0 {
		var domainOrder []string
		buckets := make(map[string][]checkTask)
		for i, svc := range services {
			dom := serviceRegistryDomain(svc)
			if _, exists := buckets[dom]; !exists {
				domainOrder = append(domainOrder, dom)
			}
			buckets[dom] = append(buckets[dom], checkTask{
				origIdx:   i,
				regDomain: dom,
				svc:       svc,
			})
		}

		taskChans := make(map[string]chan checkTask, len(domainOrder))
		workerLimits := make(map[string]int, len(domainOrder))
		maxWorkersInAnyDomain := 0
		for _, dom := range domainOrder {
			b := buckets[dom]
			ch := make(chan checkTask, len(b))
			for _, t := range b {
				ch <- t
			}
			close(ch)
			taskChans[dom] = ch

			w := len(b)
			if dom != "_local_" && w > maxPerRegistryConcurrency {
				w = maxPerRegistryConcurrency
			}
			if dom == "_local_" && w > 2 {
				w = 2
			}
			workerLimits[dom] = w
			if w > maxWorkersInAnyDomain {
				maxWorkersInAnyDomain = w
			}
		}

		globalSem := make(chan struct{}, maxGlobalCheckConcurrency)
		completedCount := 0

		checkRemote := func(task checkTask) (out classify.Output, errKind, errMsg string, curTags []string) {
			if task.regDomain != "_local_" {
				select {
				case globalSem <- struct{}{}:
					defer func() { <-globalSem }()
				case <-runCtx.Done():
					return classify.Output{Kind: classify.KindCheckFailed}, string(registry.ErrNetwork), runCtx.Err().Error(), nil
				}
			}
			return s.checkSingleService(runCtx, task.svc, bypassCache)
		}

		runSingleTask := func(task checkTask) {
			var (
				out             classify.Output
				errKind, errMsg string
				curTags         []string
				isNew           bool
				stale           bool
			)
			defer func() {
				if r := recover(); r != nil {
					if s.log != nil {
						s.log.Error("单服务检查发生 panic", "service", task.svc.Key, "recover", r)
					}
					out = classify.Output{Kind: classify.KindCheckFailed}
				}
				results[task.origIdx] = svcCheckResult{
					out:   out,
					isNew: isNew,
					done:  true,
					stale: stale,
				}
				stateMu.Lock()
				doneKeys = append(doneKeys, task.svc.Key)
				completedCount++
				snapDone := append([]string(nil), doneKeys...)
				snapCount := completedCount
				stateMu.Unlock()

				s.broadcast(Progress{
					Running:              true,
					RunID:                runID,
					Phase:                "checking",
					HostID:               hostIDFilter,
					HostName:             task.svc.HostName,
					CurrentServiceKey:    task.svc.Key,
					CurrentAppName:       task.svc.AppName,
					CompletedServiceKeys: snapDone,
					Completed:            snapCount,
					Total:                total,
					StartedAt:            started,
				})
			}()

			out, errKind, errMsg, curTags = checkRemote(task)
			if ctx.Err() != nil {
				return
			}
			if !s.isServiceSnapshotCurrent(ctx, task.svc) {
				stale = true
				return
			}
			isNew = s.saveFinding(ctx, runID, task.svc, out, errKind, errMsg, curTags)
		}

		var wg sync.WaitGroup
		// 按轮次交错启动不同 Registry 的 worker，使各独立仓库在第一时间同时并行发起请求
		for w := 0; w < maxWorkersInAnyDomain; w++ {
			for _, dom := range domainOrder {
				if w >= workerLimits[dom] {
					continue
				}
				ch := taskChans[dom]
				wg.Add(1)
				go func(c <-chan checkTask) {
					defer wg.Done()
					for task := range c {
						if runCtx.Err() != nil {
							return
						}
						runSingleTask(task)
					}
				}(ch)
			}
		}
		wg.Wait()
	}

	if ctx.Err() != nil {
		return
	}

	// 重新拉取最新忽略规则快照，避免检查耗时期间用户修改忽略策略被旧快照覆盖
	if freshRules, rErr := s.ign.ListAll(ctx); rErr == nil {
		ignoreRules = freshRules
	}

	type notifyTarget struct {
		key       string
		tgtDigest string
		tgtVer    string
	}
	var (
		newNotifyItems      []i18n.NotifyItem
		notifiedServiceKeys []string
		notifiedTargets     []notifyTarget
		notifiedFPs         []string
		normalCount         int
		cautionCount        int
		failedCount         int
	)
	for idx, svc := range services {
		res := results[idx]
		if !res.done || res.stale {
			continue
		}
		out := res.out
		switch out.Kind {
		case classify.KindDigestUpdate, classify.KindVersionUpdate:
			if out.Category == classify.CategoryCaution {
				cautionCount++
			} else {
				normalCount++
			}
			rule := ignoreRules[svc.Key]
			if res.isNew && !ignore.Matches(rule, string(out.Kind), out.TargetDigest, out.TargetVersion) && s.isServiceSnapshotCurrent(ctx, svc) {
				newNotifyItems = append(newNotifyItems, i18n.NotifyItem{
					HostName:       svc.HostName,
					AppName:        svc.AppName,
					ServiceName:    svc.Name,
					Category:       string(out.Category),
					CurrentVersion: out.CurrentVersion,
					TargetVersion:  out.TargetVersion,
					Reason:         out.Reason,
					DatabaseName:   out.DatabaseName,
					RoleKind:       out.RoleKind,
				})
				notifiedServiceKeys = append(notifiedServiceKeys, svc.Key)
				notifiedTargets = append(notifiedTargets, notifyTarget{
					key:       svc.Key,
					tgtDigest: out.TargetDigest,
					tgtVer:    out.TargetVersion,
				})
				notifiedFPs = append(notifiedFPs, notifyTargetFingerprint(string(out.Kind), out.TargetVersion, out.TargetDigest))
			}
		case classify.KindCheckFailed:
			if ignoreRules[svc.Key].Mode != ignore.ModeForever {
				failedCount++
			}
		}
	}

	if len(newNotifyItems) > 0 && s.ntf != nil {
		s.notifyMu.Lock()
		// 若免打扰时段结束的后台补发（FlushPendingNotifications）刚在锁内完成推送并写入 notified_at，过滤掉已推送项以防并发重复通知
		if s.st != nil && s.st.DB != nil {
			filteredItems := make([]i18n.NotifyItem, 0, len(newNotifyItems))
			filteredKeys := make([]string, 0, len(notifiedServiceKeys))
			filteredTargets := make([]notifyTarget, 0, len(notifiedTargets))
			filteredFPs := make([]string, 0, len(notifiedFPs))
			qCtx, qCancel := context.WithTimeout(context.Background(), finalizeTimeout)
			for idx, st := range notifiedTargets {
				var pending int
				if err := s.st.DB.QueryRowContext(qCtx, `
					SELECT 1 FROM finding
					WHERE service_key=? AND notified_at IS NULL
					  AND COALESCE(target_digest,'')=? AND COALESCE(target_version,'')=?`,
					st.key, st.tgtDigest, st.tgtVer,
				).Scan(&pending); err == nil && pending == 1 {
					if idx < len(newNotifyItems) {
						filteredItems = append(filteredItems, newNotifyItems[idx])
					}
					filteredKeys = append(filteredKeys, st.key)
					filteredTargets = append(filteredTargets, st)
					if idx < len(notifiedFPs) {
						filteredFPs = append(filteredFPs, notifiedFPs[idx])
					}
				}
			}
			qCancel()
			newNotifyItems = filteredItems
			notifiedServiceKeys = filteredKeys
			notifiedTargets = filteredTargets
			notifiedFPs = filteredFPs
		}
		if len(newNotifyItems) > 0 {
			now := s.now()
			if err := s.ntf.SendUpdates(ctx, newNotifyItems); err != nil {
				if !errors.Is(err, notify.ErrQuietHours) && !errors.Is(err, notify.ErrNoChannel) {
					s.recordNotifyFailureLocked(notifiedServiceKeys, notifiedFPs, now)
					if s.log != nil {
						s.log.Warn("发送更新推送失败", "err", err)
					}
				}
			} else {
				s.clearNotifyBackoffLocked(notifiedServiceKeys)
				nowUnix := now.Unix()
				fCtx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
				for _, st := range notifiedTargets {
					_, _ = s.st.DB.ExecContext(fCtx, `
						UPDATE finding SET notified_at=?
						WHERE service_key=? AND notified_at IS NULL
						  AND COALESCE(target_digest,'')=? AND COALESCE(target_version,'')=?`,
						nowUnix, st.key, st.tgtDigest, st.tgtVer,
					)
				}
				cancel()
			}
		}
		s.notifyMu.Unlock()
	}

	finished := s.now().Unix()
	summaryBytes, _ := json.Marshal(map[string]int{
		"total":   total,
		"normal":  normalCount,
		"caution": cautionCount,
		"failed":  failedCount,
	})
	fCtx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	if s.st != nil {
		_, _ = s.st.DB.ExecContext(fCtx, `UPDATE check_run SET finished_at=?, status='done', summary_json=? WHERE id=?`,
			finished, string(summaryBytes), runID)
	}
	s.pruneStaleData(fCtx, finished)
	cancel()

	completed = true
}

func (s *Service) pruneStaleData(ctx context.Context, nowUnix int64) {
	if s == nil || s.st == nil || s.st.DB == nil {
		return
	}
	_, _ = s.st.DB.ExecContext(ctx, `DELETE FROM registry_cache WHERE expires_at > 0 AND expires_at < ?`, nowUnix)

	cutoff := nowUnix - staleGoneRetentionSeconds
	_, _ = s.st.DB.ExecContext(ctx, `
		DELETE FROM finding
		WHERE service_key IN (SELECT key FROM service WHERE gone_at IS NOT NULL AND gone_at < ?)`, cutoff)
	_, _ = s.st.DB.ExecContext(ctx, `
		DELETE FROM ignore_rule
		WHERE service_key IN (SELECT key FROM service WHERE gone_at IS NOT NULL AND gone_at < ?)`, cutoff)
	_, _ = s.st.DB.ExecContext(ctx, `
		DELETE FROM service
		WHERE gone_at IS NOT NULL AND gone_at < ?`, cutoff)
	_, _ = s.st.DB.ExecContext(ctx, `
		DELETE FROM app
		WHERE gone_at IS NOT NULL AND gone_at < ?
		  AND NOT EXISTS (SELECT 1 FROM service sv WHERE sv.app_key = app.key)`, cutoff)
}

func (s *Service) finishOrRunPending() {
	s.finishRunWithProgress(nil)
}

func (s *Service) finishRunWithProgress(doneProg *Progress) {
	s.mu.Lock()
	next := s.pending
	s.pending = nil
	if next == nil {
		if doneProg != nil {
			p := *doneProg
			if len(p.CompletedServiceKeys) > 0 {
				p.CompletedServiceKeys = append([]string(nil), p.CompletedServiceKeys...)
			}
			p.Running = false
			s.progress = p
		} else {
			s.progress.Running = false
			s.progress.Phase = "done"
		}
		snap := s.progress
		for ch := range s.subscribers {
			select {
			case ch <- snap:
			default:
			}
		}
		s.mu.Unlock()
		return
	}
	s.progress = Progress{
		Running:   true,
		Phase:     "discovering",
		HostID:    next.hostID,
		StartedAt: s.now().Unix(),
	}
	snap := s.progress
	for ch := range s.subscribers {
		select {
		case ch <- snap:
		default:
		}
	}
	s.mu.Unlock()
	s.launchRun(next.trigger, next.hostID, next.bypassCache)
}

func (s *Service) checkSingleService(ctx context.Context, svc svcRow, bypassCache bool) (out classify.Output, errKind, errMsg string, curMatched []string) {
	var labels map[string]string
	if svc.LabelsJSON != "" {
		_ = json.Unmarshal([]byte(svc.LabelsJSON), &labels)
	}
	localVerLabel := classify.ExtractVersionLabel(labels)

	if svc.AppSource == "vendor_managed" {
		curVer := localVerLabel
		if curVer == "" {
			if pr, err := version.ParseImageRef(svc.ImageRef); err == nil && pr.Tag != "" {
				curVer = pr.Tag
			}
		}
		return classify.Output{Kind: classify.KindUncomparable, CurrentVersion: curVer}, "", "", nil
	}
	ref, err := version.ParseImageRef(svc.ImageRef)
	if err != nil || strings.HasPrefix(svc.ImageRef, "sha256:") || (svc.RepoDigest == "" && svc.ImageID == "" && !ref.IsPinnedDigest()) {
		curVer := localVerLabel
		if curVer == "" && err == nil && ref.Tag != "" {
			curVer = ref.Tag
		}
		return classify.Output{Kind: classify.KindUncomparable, CurrentVersion: curVer}, "", "", nil
	}

	isDSMAPI := svc.HostTransport == "dsm_api"
	resolvedLinks := rules.Default().ResolveContainerLinks(ref.Registry, ref.Repository, labels, "")
	mf, err := s.reg.CheckManifestEx(ctx, ref, registry.ManifestCheckOptions{
		HostPlatform:    svc.Platform,
		BypassCache:     bypassCache,
		LocalRepoDigest: svc.RepoDigest,
		NeedConfig:      isDSMAPI && svc.RepoDigest == "",
		SourceURL:       resolvedLinks.Repo,
	})
	if err != nil {
		var re *registry.RegistryError
		if errors.As(err, &re) {
			// 仅当远端明确返回 404 且非已确证上游仓库下架、本地无 RepoDigest（如本地构建/导入镜像）时，才归为 uncomparable（审计 M3）
			if re.Kind == registry.ErrNotFound && !re.UpstreamRemoved && svc.RepoDigest == "" && !ref.IsPinnedDigest() {
				curVer := localVerLabel
				if curVer == "" && ref.Tag != "" {
					curVer = ref.Tag
				}
				return classify.Output{Kind: classify.KindUncomparable, CurrentVersion: curVer}, "", "", nil
			}
			errKind = string(re.Kind)
			errMsg = re.Message
		} else {
			errKind = string(registry.ErrRegistry)
			errMsg = err.Error()
		}
		curVer := localVerLabel
		if curVer == "" && ref.Tag != "" {
			curVer = ref.Tag
		}
		return classify.Output{
			Kind:           classify.KindCheckFailed,
			CurrentVersion: curVer,
			Links:          resolvedLinks,
		}, errKind, errMsg, nil
	}

	// 获取有限窗口候选标签（用于版本发现与 Digest/ConfigDigest 反查）
	recentTags, _ := s.reg.FetchRecentTags(ctx, ref, 3, bypassCache)
	localCfgForLookup := ""
	if svc.RepoDigest == "" && isDSMAPI {
		localCfgForLookup = svc.ImageID
	}
	if svc.RepoDigest != "" || localCfgForLookup != "" {
		curMatched = s.reg.LookupTagsByDigestOrConfig(ctx, ref, svc.RepoDigest, "", localCfgForLookup, svc.Platform, recentTags)
	}
	var remMatched []string
	mergedLabels := labels
	if mf != nil {
		remMatched = s.reg.LookupTagsByDigestOrConfig(ctx, ref, mf.RepoDigest, mf.PlatformDigest, mf.ConfigDigest, svc.Platform, recentTags)
		if len(mf.Annotations) > 0 {
			mergedLabels = make(map[string]string, len(labels)+len(mf.Annotations))
			for k, v := range mf.Annotations {
				mergedLabels[k] = v
			}
			for k, v := range labels {
				mergedLabels[k] = v
			}
		}
	}

	remoteVerLabel := ""
	if mf != nil {
		remoteVerLabel = mf.VersionLabel
	}

	out = classify.Evaluate(classify.Input{
		Ref:                 ref,
		ServiceName:         svc.Name,
		LocalRepoDigest:     svc.RepoDigest,
		LocalImageID:        svc.ImageID,
		Labels:              mergedLabels,
		LocalVersionLabel:   localVerLabel,
		RemoteVersionLabel:  remoteVerLabel,
		RemoteManifest:      mf,
		CurrentMatchedTags:  curMatched,
		RemoteMatchedTags:   remMatched,
		CandidateTags:       recentTags,
		HostPlatform:        svc.Platform,
		AllowImageIDCompare: isDSMAPI,
		LockedPrefix:        svc.LockedPrefix,
		IgnoredTags:         svc.IgnoredTags,
	})
	if s.reg != nil {
		appendTagUnique := func(dst []string, tag string) []string {
			for _, existing := range dst {
				if strings.EqualFold(strings.TrimSpace(existing), tag) {
					return dst
				}
			}
			return append(dst, tag)
		}
		if mf != nil && out.Kind == classify.KindDigestUpdate && out.TargetResolvedTag != "" && !strings.EqualFold(out.TargetResolvedTag, ref.Tag) {
			remTagsToSave := appendTagUnique(append([]string(nil), remMatched...), out.TargetResolvedTag)
			s.reg.RecordImageTags(ctx, ref, []string{mf.RepoDigest, mf.PlatformDigest, mf.ConfigDigest}, remTagsToSave)
			remMatched = s.reg.LookupTagsByDigestOrConfig(ctx, ref, mf.RepoDigest, mf.PlatformDigest, mf.ConfigDigest, svc.Platform, nil)
			if len(out.TargetTags) == 0 && len(remMatched) > 0 && out.Kind == classify.KindDigestUpdate {
				out.TargetTags = remMatched
			}
		}
		if out.CurrentResolvedTag != "" && !strings.EqualFold(out.CurrentResolvedTag, ref.Tag) && (svc.RepoDigest != "" || localCfgForLookup != "") {
			curTagsToSave := appendTagUnique(append([]string(nil), curMatched...), out.CurrentResolvedTag)
			s.reg.RecordImageTags(ctx, ref, []string{svc.RepoDigest, localCfgForLookup}, curTagsToSave)
			curMatched = curTagsToSave
		}
	}
	return out, "", "", curMatched
}

// ReevaluateLocalServices 基于本地 SQLite 已缓存的标签列表与最新忽略/前缀锁定规则，毫秒级重算指定服务的待更新结论（零远程请求）。
func (s *Service) ReevaluateLocalServices(ctx context.Context, serviceKeys []string) {
	if s == nil || s.st == nil || s.st.DB == nil || len(serviceKeys) == 0 {
		return
	}
	ignoreRules, _ := s.ign.ListAll(ctx)
	now := s.now().Unix()

	seen := make(map[string]bool, len(serviceKeys))
	for _, rawKey := range serviceKeys {
		sk := strings.TrimSpace(rawKey)
		if sk == "" || seen[sk] {
			continue
		}
		seen[sk] = true

		var (
			svcName, imageRef, imageID, repoDigest, svcPlat, labelsJSON, curTagsJ   string
			appSource, hostTransport                                                string
			fKind, prevTargetDigest, prevTargetVer, prevTargetRef, prevTargetTagsJ string
		)
		err := s.st.DB.QueryRowContext(ctx, `
			SELECT s.name, COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''),
			       COALESCE(s.platform,''), COALESCE(s.labels_json,''), COALESCE(s.current_tags_json,''),
			       COALESCE(a.source,'standalone'), COALESCE(h.transport,'local'),
			       COALESCE(f.kind,''), COALESCE(f.target_digest,''), COALESCE(f.target_version,''),
			       COALESCE(f.target_ref,''), COALESCE(f.target_tags_json,'')
			FROM service s
			JOIN app a ON a.key = s.app_key
			JOIN host h ON h.id = a.host_id
			LEFT JOIN finding f ON f.service_key = s.key
			WHERE s.key=? AND s.gone_at IS NULL AND a.gone_at IS NULL`, sk).Scan(
			&svcName, &imageRef, &imageID, &repoDigest,
			&svcPlat, &labelsJSON, &curTagsJ,
			&appSource, &hostTransport,
			&fKind, &prevTargetDigest, &prevTargetVer,
			&prevTargetRef, &prevTargetTagsJ,
		)
		if err != nil || appSource == "vendor_managed" || fKind == string(classify.KindCheckFailed) || fKind == string(classify.KindUncomparable) {
			continue
		}
		ref, err := version.ParseImageRef(imageRef)
		if err != nil || ref.IsPinnedDigest() {
			continue
		}

		nowUnix := now
		effRepoKey := ref.Registry + "/" + ref.Repository
		if s.reg != nil {
			effRepoKey = s.reg.EffectiveRepoKey(ctx, ref)
		}
		cacheKey := "tags:" + effRepoKey
		var cachedBlob []byte
		if err := s.st.DB.QueryRowContext(ctx, `SELECT v FROM registry_cache WHERE k=? AND expires_at > ?`, cacheKey, nowUnix).Scan(&cachedBlob); err != nil || len(cachedBlob) == 0 {
			continue
		}
		var cachedEntries []registry.TagDigestEntry
		if json.Unmarshal(cachedBlob, &cachedEntries) != nil || len(cachedEntries) == 0 {
			continue
		}

		curParsed := version.ParseTag(ref.Tag)
		var mf *registry.ManifestResult
		var remMatched []string

		mfCacheKey := "manifest:" + effRepoKey + ":" + ref.Tag + "@" + svcPlat
		var mfBlob []byte
		if err := s.st.DB.QueryRowContext(ctx, `SELECT v FROM registry_cache WHERE k=? AND expires_at > ?`, mfCacheKey, nowUnix).Scan(&mfBlob); err == nil && len(mfBlob) > 0 {
			var cachedMf registry.ManifestResult
			if json.Unmarshal(mfBlob, &cachedMf) == nil && (cachedMf.RepoDigest != "" || cachedMf.ConfigDigest != "") {
				mf = &cachedMf
			}
		}

		if mf == nil {
			for i := range cachedEntries {
				if cachedEntries[i].Name == ref.Tag {
					platDigest := registry.LookupPlatformDigest(cachedEntries[i].PlatformDigests, svcPlat)
					if cachedEntries[i].RepoDigest != "" || cachedEntries[i].ConfigDigest != "" || platDigest != "" {
						mf = &registry.ManifestResult{
							RepoDigest:     cachedEntries[i].RepoDigest,
							PlatformDigest: platDigest,
							ConfigDigest:   cachedEntries[i].ConfigDigest,
						}
					}
					break
				}
			}
		}

		if mf == nil {
			// Manifest 30 分钟缓存已过期且 tags 缓存未附带该标签 Digest 时：
			// 若原 finding 已记录了该标签不同于本地摘要的有效远端 target_digest（如 digest_update / 同版本重推），保留该远端摘要参与重算，防止误抹成 up_to_date。
			hasPrevRemoteTagDigest := prevTargetDigest != "" &&
				(fKind == string(classify.KindDigestUpdate) || (prevTargetRef != "" && prevTargetRef == ref.WithTag(ref.Tag)))
			if hasPrevRemoteTagDigest {
				if repoDigest != "" && registry.NormalizeDigest(prevTargetDigest) != registry.NormalizeDigest(repoDigest) {
					mf = &registry.ManifestResult{RepoDigest: prevTargetDigest}
				} else if hostTransport == "dsm_api" && repoDigest == "" && imageID != "" &&
					registry.NormalizeDigest(prevTargetDigest) != registry.NormalizeDigest(imageID) {
					mf = &registry.ManifestResult{
						RepoDigest:   prevTargetDigest,
						ConfigDigest: prevTargetDigest,
					}
				}
			}
		}

		if curParsed.Scheme == version.SchemeUnknown {
			if mf == nil {
				continue
			}
		} else {
			if mf == nil {
				mf = &registry.ManifestResult{RepoDigest: repoDigest}
			}
			// dsm_api 模式无本地 RepoDigest（仅靠 ImageID 与 ConfigDigest 比对）：
			// 若 Manifest 缓存已过期且并非已知远端摘要更新，复用本地 ImageID 让纯版本号候选重算正常进行
			if hostTransport == "dsm_api" && repoDigest == "" && imageID != "" && mf.ConfigDigest == "" && fKind != string(classify.KindDigestUpdate) {
				mf.ConfigDigest = imageID
			}
		}

		if mf != nil {
			if s.reg != nil {
				remMatched = s.reg.LookupCachedTagsByDigestOrConfig(ctx, ref, mf.RepoDigest, mf.PlatformDigest, mf.ConfigDigest, svcPlat, cachedEntries)
			} else {
				for _, ce := range cachedEntries {
					if ce.Name == "" {
						continue
					}
					if (mf.RepoDigest != "" && ce.RepoDigest == mf.RepoDigest) ||
						(mf.ConfigDigest != "" && ce.ConfigDigest == mf.ConfigDigest) {
						remMatched = append(remMatched, ce.Name)
					}
				}
			}
			if len(remMatched) == 0 && prevTargetDigest != "" && mf.RepoDigest == prevTargetDigest && prevTargetTagsJ != "" {
				var prevTags []string
				if json.Unmarshal([]byte(prevTargetTagsJ), &prevTags) == nil && len(prevTags) > 0 {
					remMatched = prevTags
				}
			}
		}

		var labels map[string]string
		if labelsJSON != "" {
			_ = json.Unmarshal([]byte(labelsJSON), &labels)
		}
		var curMatched []string
		if curTagsJ != "" {
			_ = json.Unmarshal([]byte(curTagsJ), &curMatched)
		}
		if s.reg != nil {
			localCfg := ""
			if repoDigest == "" && hostTransport == "dsm_api" {
				localCfg = imageID
			}
			if repoDigest != "" || localCfg != "" {
				if lookedUp := s.reg.LookupCachedTagsByDigestOrConfig(ctx, ref, repoDigest, "", localCfg, svcPlat, cachedEntries); len(lookedUp) > 0 {
					seenCur := make(map[string]bool, len(curMatched)+len(lookedUp))
					var mergedCur []string
					for _, t := range append(lookedUp, curMatched...) {
						t = strings.TrimSpace(t)
						if t != "" && !seenCur[t] {
							seenCur[t] = true
							mergedCur = append(mergedCur, t)
						}
					}
					if len(mergedCur) > len(curMatched) {
						curMatched = mergedCur
						if b, mErr := json.Marshal(curMatched); mErr == nil {
							_, _ = s.st.DB.ExecContext(ctx, `UPDATE service SET current_tags_json=? WHERE key=?`, string(b), sk)
						}
					}
				}
			}
		}

		rule := ignoreRules[sk]
		lockedPref := ""
		if rule.Mode != ignore.ModeForever {
			lockedPref = rule.Prefix
		}

		var remoteVerLabel string
		if mf != nil {
			remoteVerLabel = mf.VersionLabel
		}
		out := classify.Evaluate(classify.Input{
			Ref:                 ref,
			ServiceName:         svcName,
			LocalRepoDigest:     repoDigest,
			LocalImageID:        imageID,
			Labels:              labels,
			LocalVersionLabel:   classify.ExtractVersionLabel(labels),
			RemoteVersionLabel:  remoteVerLabel,
			RemoteManifest:      mf,
			CurrentMatchedTags:  curMatched,
			RemoteMatchedTags:   remMatched,
			CandidateTags:       cachedEntries,
			HostPlatform:        svcPlat,
			AllowImageIDCompare: hostTransport == "dsm_api",
			LockedPrefix:        lockedPref,
			IgnoredTags:         rule.IgnoredTags,
		})
		if out.Kind == classify.KindUncomparable {
			continue
		}

		reasonStored := out.Reason
		if out.DatabaseName != "" {
			reasonStored = out.Reason + "|" + out.DatabaseName
			if out.RoleKind != "" {
				reasonStored += "|" + out.RoleKind
			}
		}
		targetTagsJSON, _ := json.Marshal(out.TargetTags)
		linksJSON, _ := json.Marshal(out.Links)

		isUpd := out.Kind == classify.KindDigestUpdate || out.Kind == classify.KindVersionUpdate
		wasUpd := fKind == string(classify.KindDigestUpdate) || fKind == string(classify.KindVersionUpdate)
		resetNotified := 0
		if !isUpd || !wasUpd || prevTargetVer != out.TargetVersion || prevTargetDigest != out.TargetDigest {
			resetNotified = 1
		}
		if resetNotified == 1 && isUpd {
			s.notifyMu.Lock()
			s.clearNotifyBackoffLocked([]string{sk})
			s.notifyMu.Unlock()
		}

		// NOTE: 本地重算策略时不跨缓存强合并旧 links_json，避免缓存陈旧留下脏链接；下次正常检查会自动补齐远端 Annotations 链接。
		_, _ = s.st.DB.ExecContext(ctx, `
			UPDATE finding SET
				kind=?,
				category=?,
				reason=?,
				current_version=CASE WHEN ? != '' THEN ? ELSE current_version END,
				current_resolved_tag=CASE WHEN ? != '' THEN ? ELSE current_resolved_tag END,
				target_version=?,
				target_resolved_tag=?,
				target_ref=?,
				target_digest=?,
				target_tags_json=?,
				hint=?,
				links_json=CASE WHEN ? != '{}' THEN ? ELSE links_json END,
				checked_at=CASE WHEN checked_at > 0 THEN checked_at ELSE ? END,
				notified_at=CASE WHEN ?=1 THEN NULL ELSE notified_at END
			WHERE service_key=?`,
			string(out.Kind), string(out.Category), reasonStored,
			out.CurrentVersion, out.CurrentVersion,
			out.CurrentResolvedTag, out.CurrentResolvedTag,
			out.TargetVersion, out.TargetResolvedTag,
			out.TargetRef, out.TargetDigest,
			string(targetTagsJSON), out.Hint,
			string(linksJSON), string(linksJSON),
			now, resetNotified, sk,
		)
	}
}
