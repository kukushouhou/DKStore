package updater

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/version"
)

// RollbackVerifyResult 是 GET /api/v1/updates/{id}/rollback-check 的返回体。
type RollbackVerifyResult struct {
	Eligible      bool   `json:"eligible"`
	RollbackRef   string `json:"rollbackRef,omitempty"`
	OldVersion    string `json:"oldVersion,omitempty"`
	OldDigest     string `json:"oldDigest,omitempty"`
	UseLocalImage bool   `json:"useLocalImage,omitempty"`
	ReasonCode    string `json:"reasonCode,omitempty"`
	ReasonText    string `json:"reasonText,omitempty"`
	DataWarning   string `json:"dataWarning,omitempty"`
}

// ListJobs 查询更新与回退任务历史（按语言本地化错误消息与回退原因，立项文档 §8.1）。
func (s *Service) ListJobs(ctx context.Context, limit int, lang i18n.Lang) ([]Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
		       status, phase, COALESCE(progress_json,''),
		       old_image_ref, COALESCE(old_image_id,''), COALESCE(old_repo_digest,''), COALESCE(old_version,''), COALESCE(old_resolved_tag,''), COALESCE(old_matched_tags_json,''),
		       target_image_ref, COALESCE(target_repo_digest,''), COALESCE(target_version,''), COALESCE(target_resolved_tag,''), COALESCE(target_matched_tags_json,''),
		       COALESCE(new_image_id,''), COALESCE(new_repo_digest,''),
		       rollback_eligible, COALESCE(rollback_ref,''), COALESCE(rollback_reason,''),
		       COALESCE(error_code,''), COALESCE(error_msg,''), COALESCE(logs_text,''),
		       started_at, COALESCE(finished_at,0)
		FROM update_job
		ORDER BY started_at DESC, rowid DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Job
	for rows.Next() {
		j, err := scanJobRow(rows, lang)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 若任务仍在运行中，叠加内存态的最新实时分层进度与日志偏移量，并按项目/服务计算唯一可重试状态
	activeSvc := make(map[string]bool)
	activeWholeApp := make(map[string]bool)
	activeAnySvcInApp := make(map[string]bool)
	s.mu.Lock()
	if len(s.activeJobs) > 0 {
		byID := make(map[string]Job, len(s.activeJobs))
		for _, aj := range s.activeJobs {
			if aj.ID != "" {
				byID[aj.ID] = aj
			}
			if aj.Status == "running" || aj.Status == "queued" {
				sk := aj.ServiceKey
				if sk == "" {
					sk = aj.AppKey
				}
				ak := aj.AppKey
				if ak == "" {
					ak = sk
				}
				if sk != "" {
					activeSvc[sk] = true
				}
				if ak != "" {
					activeAnySvcInApp[ak] = true
					if aj.ServiceKey == "" || aj.ServiceKey == aj.AppKey {
						activeWholeApp[ak] = true
					}
				}
			}
		}
		for i := range out {
			if live, ok := byID[out[i].ID]; ok {
				out[i].Status = live.Status
				out[i].Phase = live.Phase
				out[i].Progress = live.Progress
				out[i].Logs = live.Logs
				if live.LogOffset > 0 {
					out[i].LogOffset = live.LogOffset
				} else {
					out[i].LogOffset = len(live.Logs)
				}
			}
		}
	}
	s.mu.Unlock()

	seenSvc := make(map[string]bool, len(out))
	seenWholeApp := make(map[string]bool, len(out))
	seenAnySvcInApp := make(map[string]bool, len(out))
	for i := range out {
		sk := out[i].ServiceKey
		if sk == "" {
			sk = out[i].AppKey
		}
		ak := out[i].AppKey
		if ak == "" {
			ak = sk
		}
		isWholeApp := out[i].ServiceKey == "" || out[i].ServiceKey == out[i].AppKey
		superseded := seenSvc[sk] || seenWholeApp[ak] || activeSvc[sk] || activeWholeApp[ak]
		if isWholeApp && (seenAnySvcInApp[ak] || activeAnySvcInApp[ak]) {
			superseded = true
		}
		out[i].Retryable = !superseded &&
			out[i].Status == "failed" &&
			out[i].Source != string(platform.SourceVendorManaged)

		if sk != "" {
			seenSvc[sk] = true
		}
		if ak != "" {
			seenAnySvcInApp[ak] = true
			if isWholeApp {
				seenWholeApp[ak] = true
			}
		}
	}
	return out, nil
}

// GetJob 查询单个更新任务详情（运行中任务直接返回实时累积内存态 Logs 与 LogOffset，附录 E.3）。
func (s *Service) GetJob(ctx context.Context, id string, lang i18n.Lang) (*Job, error) {
	s.mu.Lock()
	for _, active := range s.activeJobs {
		if active.ID != "" && active.ID == id {
			cp := active
			s.mu.Unlock()
			cp.LogChunk = ""
			if cp.LogOffset <= 0 {
				cp.LogOffset = len(cp.Logs)
			}
			if cp.RollbackReason != "" {
				cp.RollbackReasonText = i18n.FormatRollbackReason(lang, cp.RollbackReason)
			}
			if cp.TargetVersion != "" {
				cp.TargetVersion = i18n.FormatTargetVersion(lang, cp.TargetVersion)
			}
			return &cp, nil
		}
	}
	s.mu.Unlock()

	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
		       status, phase, COALESCE(progress_json,''),
		       old_image_ref, COALESCE(old_image_id,''), COALESCE(old_repo_digest,''), COALESCE(old_version,''), COALESCE(old_resolved_tag,''), COALESCE(old_matched_tags_json,''),
		       target_image_ref, COALESCE(target_repo_digest,''), COALESCE(target_version,''), COALESCE(target_resolved_tag,''), COALESCE(target_matched_tags_json,''),
		       COALESCE(new_image_id,''), COALESCE(new_repo_digest,''),
		       rollback_eligible, COALESCE(rollback_ref,''), COALESCE(rollback_reason,''),
		       COALESCE(error_code,''), COALESCE(error_msg,''), COALESCE(logs_text,''),
		       started_at, COALESCE(finished_at,0)
		FROM update_job
		WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, id)
	}
	j, err := scanJobRow(rows, lang)
	if err != nil {
		return nil, err
	}
	rows.Close()
	j.Retryable = s.computeSingleJobRetryable(ctx, j)
	return &j, nil
}

func (s *Service) computeSingleJobRetryable(ctx context.Context, j Job) bool {
	if j.Status != "failed" || j.Source == string(platform.SourceVendorManaged) {
		return false
	}
	sk := j.ServiceKey
	if sk == "" {
		sk = j.AppKey
	}
	ak := j.AppKey
	if ak == "" {
		ak = sk
	}
	isWholeApp := j.ServiceKey == "" || j.ServiceKey == j.AppKey

	s.mu.Lock()
	for _, aj := range s.activeJobs {
		if aj.Status != "running" && aj.Status != "queued" {
			continue
		}
		if (sk != "" && aj.ServiceKey == sk) ||
			(ak != "" && (aj.ServiceKey == ak || aj.ServiceKey == "") && aj.AppKey == ak) ||
			(isWholeApp && ak != "" && aj.AppKey == ak) {
			s.mu.Unlock()
			return false
		}
	}
	s.mu.Unlock()

	var latestID string
	var err error
	if isWholeApp {
		err = s.st.DB.QueryRowContext(ctx, `
			SELECT id FROM update_job
			WHERE app_key = ?
			ORDER BY started_at DESC, rowid DESC
			LIMIT 1`, ak).Scan(&latestID)
	} else {
		err = s.st.DB.QueryRowContext(ctx, `
			SELECT id FROM update_job
			WHERE service_key = ? OR (app_key = ? AND (service_key = app_key OR service_key = ''))
			ORDER BY started_at DESC, rowid DESC
			LIMIT 1`, sk, ak).Scan(&latestID)
	}
	if err != nil {
		return false
	}
	return latestID == j.ID
}

// VerifyRollback 动态核验一条历史升级记录当前是否仍可安全无歧义回退（立项文档 §8.2 / A10 / A12）。
func (s *Service) VerifyRollback(ctx context.Context, jobID string, lang i18n.Lang) (*RollbackVerifyResult, error) {
	j, err := s.GetJob(ctx, jobID, lang)
	if err != nil {
		return nil, err
	}
	warn := "提示：回退只会恢复软件版本，不会还原已修改的数据文件。"
	if lang == i18n.EnUS {
		warn = "Note: Rolling back restores the app version only and does not revert modified data files."
	}

	if j.Kind != "upgrade" || j.Status != "succeeded" {
		return &RollbackVerifyResult{
			Eligible:   false,
			ReasonCode: "no_exact_version_tag",
			ReasonText: i18n.FormatRollbackReason(lang, "no_exact_version_tag"),
		}, nil
	}
	if !j.RollbackEligible || j.RollbackRef == "" {
		code := j.RollbackReason
		if code == "" {
			code = "no_exact_version_tag"
		}
		return &RollbackVerifyResult{
			Eligible:   false,
			ReasonCode: code,
			ReasonText: i18n.FormatRollbackReason(lang, code),
		}, nil
	}

	// 检查目标服务是否已被标记卸载删除（gone_at IS NOT NULL 时拒绝回退）
	// 0. 查询服务与宿主平台信息（若整项目单服务记录的 ServiceKey 存为 appKey，按 app_key + name 解析真实 service.key）
	lookupSvcKey := j.ServiceKey
	if lookupSvcKey == j.AppKey && j.AppKey != "" {
		var realKey string
		if j.ServiceName != "" {
			_ = s.st.DB.QueryRowContext(ctx, `SELECT key FROM service WHERE app_key=? AND name=? AND gone_at IS NULL LIMIT 1`, j.AppKey, j.ServiceName).Scan(&realKey)
		}
		if realKey == "" {
			_ = s.st.DB.QueryRowContext(ctx, `SELECT key FROM service WHERE app_key=? AND gone_at IS NULL LIMIT 1`, j.AppKey).Scan(&realKey)
		}
		if realKey != "" {
			lookupSvcKey = realKey
		}
	}
	var plat string
	var svcGone, appGone sql.NullInt64
	svcErr := s.st.DB.QueryRowContext(ctx, `
		SELECT COALESCE(s.platform,''), s.gone_at, a.gone_at
		FROM service s
		LEFT JOIN app a ON s.app_key = a.key
		WHERE s.key=?`, lookupSvcKey).Scan(&plat, &svcGone, &appGone)
	isGone := svcErr == nil && (svcGone.Valid || appGone.Valid)
	if errors.Is(svcErr, sql.ErrNoRows) && j.AppKey != "" {
		if s.st.DB.QueryRowContext(ctx, `SELECT gone_at FROM app WHERE key=?`, j.AppKey).Scan(&appGone) == nil && appGone.Valid {
			isGone = true
		}
	}
	if isGone {
		msg := "该容器已被删除，无法回退"
		if lang == i18n.EnUS {
			msg = "This container has been deleted and cannot be rolled back."
		}
		return &RollbackVerifyResult{
			Eligible:   false,
			ReasonCode: "service_deleted",
			ReasonText: msg,
		}, nil
	}
	if plat == "" && j.HostID != "" {
		var infoJSON string
		if s.st.DB.QueryRowContext(ctx, `SELECT COALESCE(info_json,'') FROM host WHERE id=?`, j.HostID).Scan(&infoJSON) == nil && infoJSON != "" {
			var hi platform.HostInfo
			if json.Unmarshal([]byte(infoJSON), &hi) == nil && hi.Arch != "" && hi.Arch != "unknown" {
				osName := strings.ToLower(strings.TrimSpace(hi.OS))
				if osName == "" {
					osName = "linux"
				}
				plat = osName + "/" + strings.ToLower(strings.TrimSpace(hi.Arch))
			}
		}
	}

	// 1. 先检查远端仓库中该精确版本标签是否仍指向历史旧 Digest / 旧 ImageID（审计 M12）
	ref, err := version.ParseImageRef(j.RollbackRef)
	if err != nil {
		return &RollbackVerifyResult{
			Eligible:   false,
			ReasonCode: "no_exact_version_tag",
			ReasonText: i18n.FormatRollbackReason(lang, "no_exact_version_tag"),
		}, nil
	}

	oldDigest := registry.NormalizeDigest(j.OldRepoDigest)
	oldImgID := registry.NormalizeDigest(j.OldImageID)
	needCfg := oldDigest == "" && oldImgID != ""

	checkCandidateRef := func(candRef version.ParsedRef) (bool, error) {
		mf, mfErr := s.reg.CheckManifestEx(ctx, candRef, registry.ManifestCheckOptions{
			HostPlatform: plat,
			BypassCache:  true,
			NeedConfig:   needCfg,
		})
		if mfErr != nil || mf == nil {
			return false, mfErr
		}
		remDigest := registry.NormalizeDigest(mf.RepoDigest)
		remPlatDigest := registry.NormalizeDigest(mf.PlatformDigest)
		remCfgDigest := registry.NormalizeDigest(mf.ConfigDigest)
		if oldDigest != "" {
			if remDigest == oldDigest || (remPlatDigest != "" && remPlatDigest == oldDigest) {
				return true, nil
			}
		} else if oldImgID != "" && remCfgDigest != "" && remCfgDigest == oldImgID {
			return true, nil
		}
		return false, nil
	}

	remoteMatches, mfErr := checkCandidateRef(ref)
	verifiedRollbackRef := j.RollbackRef

	// 若 OCI 标签与仓库 Tag 仅相差 v 前缀（如 3.8.3 vs v3.8.3）导致 404，自动核验一次切换 v 前缀的候选标签
	if !remoteMatches {
		var re *registry.RegistryError
		if errors.As(mfErr, &re) && re.Kind == registry.ErrNotFound && ref.Tag != "" {
			altTag := "v" + ref.Tag
			if strings.HasPrefix(ref.Tag, "v") || strings.HasPrefix(ref.Tag, "V") {
				altTag = ref.Tag[1:]
			}
			if altParsed, pErr := version.ParseImageRef(ref.WithTag(altTag)); pErr == nil {
				if ok, altErr := checkCandidateRef(altParsed); ok {
					remoteMatches = true
					mfErr = nil
					verifiedRollbackRef = replaceRefTag(j.OldImageRef, altTag)
					_, _ = s.st.DB.ExecContext(ctx, `UPDATE update_job SET rollback_ref=?, old_resolved_tag=? WHERE id=?`, verifiedRollbackRef, altTag, j.ID)
				} else if altErr == nil {
					mfErr = nil
				}
			}
		}
	}

	// 2. 若远端标签不可达或被覆盖，仅当回退引用与升级目标引用不同（即并非同浮动标签升级）时，才允许回退至宿主机本地仍保留的旧镜像 ID
	localMatches := false
	sameAsTargetRef := strings.TrimSpace(j.TargetImageRef) != "" &&
		strings.EqualFold(strings.TrimSpace(verifiedRollbackRef), strings.TrimSpace(j.TargetImageRef))
	if !remoteMatches && !sameAsTargetRef && j.OldImageID != "" {
		if ad, _, err := s.hosts.OpenAdapter(ctx, j.HostID); err == nil {
			if upAd, ok := ad.(platform.UpdateCapableAdapter); ok {
				localMatches = upAd.HasLocalImage(ctx, j.OldImageID)
			}
			_ = ad.Close()
		}
	}

	if !remoteMatches && !localMatches {
		code := "tag_overwritten"
		if mfErr != nil {
			code = "target_unreachable"
		}
		// 仅确定性标签被覆盖（tag_overwritten）时永久写死 rollback_eligible=0；临时网络不可达（target_unreachable）允许后续重试
		if code == "tag_overwritten" {
			_, _ = s.st.DB.ExecContext(ctx, `UPDATE update_job SET rollback_eligible=0, rollback_reason=? WHERE id=?`, code, j.ID)
		}
		return &RollbackVerifyResult{
			Eligible:   false,
			ReasonCode: code,
			ReasonText: i18n.FormatRollbackReason(lang, code),
		}, nil
	}

	return &RollbackVerifyResult{
		Eligible:      true,
		RollbackRef:   verifiedRollbackRef,
		OldVersion:    j.OldVersion,
		OldDigest:     j.OldRepoDigest,
		UseLocalImage: localMatches && !remoteMatches,
		DataWarning:   warn,
	}, nil
}

// ExecuteRollback 在动态验证通过后启动回退任务（立项文档 §8.2 / A12）。
func (s *Service) ExecuteRollback(ctx context.Context, jobID string, lang i18n.Lang) (*Job, error) {
	ver, err := s.VerifyRollback(ctx, jobID, lang)
	if err != nil {
		return nil, err
	}
	if !ver.Eligible {
		return nil, errors.New(ver.ReasonText)
	}
	orig, err := s.GetJob(ctx, jobID, lang)
	if err != nil {
		return nil, err
	}

	// 审计 M4：在同一次 s.mu.Lock() 内检查并占位写入 activeJobs
	// 若原记录为单服务整项目 Compose 更新（ServiceKey == AppKey），解析真实 service.key 供回退写回 service/finding
	effectiveSvcKey := orig.ServiceKey
	if effectiveSvcKey == orig.AppKey && orig.AppKey != "" {
		var realKey string
		if orig.ServiceName != "" {
			_ = s.st.DB.QueryRowContext(ctx, `SELECT key FROM service WHERE app_key=? AND name=? AND gone_at IS NULL LIMIT 1`, orig.AppKey, orig.ServiceName).Scan(&realKey)
		}
		if realKey == "" {
			_ = s.st.DB.QueryRowContext(ctx, `SELECT key FROM service WHERE app_key=? AND gone_at IS NULL LIMIT 1`, orig.AppKey).Scan(&realKey)
		}
		if realKey != "" {
			effectiveSvcKey = realKey
		}
	}

	s.mu.Lock()
	if active, ok := s.findActiveJobLocked(effectiveSvcKey, orig.AppKey); ok {
		s.mu.Unlock()
		if active.ID == "" {
			return nil, activeOpBusyErr(lang)
		}
		loc := active.LocalizeFor(lang)
		return &loc, nil
	}
	s.activeJobs[effectiveSvcKey] = Job{HostID: orig.HostID, AppKey: orig.AppKey, ServiceKey: effectiveSvcKey, Status: "queued", Phase: "precheck"}
	s.mu.Unlock()

	cleanupPlaceholder := func() {
		s.mu.Lock()
		if cur, ok := s.activeJobs[effectiveSvcKey]; ok && cur.ID == "" {
			delete(s.activeJobs, effectiveSvcKey)
		}
		s.mu.Unlock()
	}

	var curImageRef, curImageID, curRepoDigest string
	_ = s.st.DB.QueryRowContext(ctx, `
		SELECT COALESCE(image_ref,''), COALESCE(image_id,''), COALESCE(repo_digest,'')
		FROM service WHERE key=?`, effectiveSvcKey).Scan(&curImageRef, &curImageID, &curRepoDigest)

	// 读取原任务未本地化的 raw target_version，避免将当前请求语言的提示文案固化写入 update_job.old_version
	rawOrigTargetVer := orig.TargetVersion
	_ = s.st.DB.QueryRowContext(ctx, `SELECT COALESCE(target_version,'') FROM update_job WHERE id=?`, orig.ID).Scan(&rawOrigTargetVer)

	now := time.Now().Unix()
	targetRef := ver.RollbackRef
	if targetRef == "" {
		targetRef = orig.RollbackRef
	}
	rbJob := Job{
		ID:                 newJobID(),
		Kind:               "rollback",
		HostID:             orig.HostID,
		HostName:           orig.HostName,
		AppKey:             orig.AppKey,
		AppName:            orig.AppName,
		ServiceKey:         effectiveSvcKey,
		ServiceName:        orig.ServiceName,
		Source:             orig.Source,
		Status:             "running",
		Phase:              "precheck",
		Progress:           platform.PullProgress{Phase: "precheck", StatusText: "Preparing rollback", Percent: 0},
		OldImageRef:        curImageRef,
		OldImageID:         curImageID,
		OldRepoDigest:      curRepoDigest,
		OldVersion:         rawOrigTargetVer,
		OldResolvedTag:     orig.TargetResolvedTag,
		TargetImageRef:     targetRef,
		TargetRepoDigest:   orig.OldRepoDigest,
		TargetVersion:      orig.OldVersion,
		TargetResolvedTag:  orig.OldResolvedTag,
		TargetMatchedTags:  orig.OldMatchedTags,
		RollbackEligible:   false,
		RollbackReason:     "no_exact_version_tag",
		RollbackReasonText: i18n.FormatRollbackReason(lang, "no_exact_version_tag"),
		localImageOnly:     ver.UseLocalImage,
		localImageID:       orig.OldImageID,
		StartedAt:          now,
	}
	initHeader := formatJobHeader(rbJob)
	rbJob.Logs = initHeader
	rbJob.LogChunk = initHeader
	rbJob.LogOffset = len(initHeader)
	if err := s.insertJob(ctx, rbJob); err != nil {
		cleanupPlaceholder()
		return nil, err
	}
	if payloadBytes, mErr := json.Marshal(storedCreatePayload{
		Mode:                "rollback",
		RollbackSourceJobID: orig.ID,
	}); mErr == nil {
		s.saveJobPayload(ctx, rbJob.ID, string(payloadBytes))
	}
	s.broadcast(rbJob)
	go s.executeJob(rbJob)
	loc := rbJob.LocalizeFor(lang)
	return &loc, nil
}

// RetryJob 按原失败任务的目标镜像与类型重新发起更新或回退任务。
func (s *Service) RetryJob(ctx context.Context, jobID string, lang i18n.Lang) (*Job, error) {
	jobID = strings.TrimSpace(jobID)
	var (
		orig                     Job
		oldTagsJSON, tgtTagsJSON string
		createPayloadJSON        string
		eligibleInt              int
	)
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
		       status, old_image_ref, COALESCE(old_image_id,''), COALESCE(old_repo_digest,''), COALESCE(old_version,''), COALESCE(old_resolved_tag,''), COALESCE(old_matched_tags_json,''),
		       target_image_ref, COALESCE(target_repo_digest,''), COALESCE(target_version,''), COALESCE(target_resolved_tag,''), COALESCE(target_matched_tags_json,''),
		       rollback_eligible, COALESCE(rollback_ref,''), COALESCE(rollback_reason,''), COALESCE(create_payload_json,'')
		FROM update_job WHERE id=?`, jobID).Scan(
		&orig.ID, &orig.Kind, &orig.HostID, &orig.HostName, &orig.AppKey, &orig.AppName, &orig.ServiceKey, &orig.ServiceName, &orig.Source,
		&orig.Status, &orig.OldImageRef, &orig.OldImageID, &orig.OldRepoDigest, &orig.OldVersion, &orig.OldResolvedTag, &oldTagsJSON,
		&orig.TargetImageRef, &orig.TargetRepoDigest, &orig.TargetVersion, &orig.TargetResolvedTag, &tgtTagsJSON,
		&eligibleInt, &orig.RollbackRef, &orig.RollbackReason, &createPayloadJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, i18n.NewEngineError(i18n.MsgUpdateJobNotFound, jobID)
	}
	if err != nil {
		return nil, err
	}
	if orig.Status != "failed" || !s.computeSingleJobRetryable(ctx, orig) {
		msg := "该任务不是当前最新可重试的失败记录"
		if lang == i18n.EnUS {
			msg = "This task is not the latest retryable failed job."
		}
		return nil, errors.New(msg)
	}
	if orig.Kind == "create" || strings.TrimSpace(createPayloadJSON) != "" {
		return s.retryCreateJob(ctx, orig, createPayloadJSON, lang)
	}
	orig.RollbackEligible = eligibleInt == 1
	if oldTagsJSON != "" {
		_ = json.Unmarshal([]byte(oldTagsJSON), &orig.OldMatchedTags)
	}
	if tgtTagsJSON != "" {
		_ = json.Unmarshal([]byte(tgtTagsJSON), &orig.TargetMatchedTags)
	}

	s.mu.Lock()
	if active, ok := s.findActiveJobLocked(orig.ServiceKey, orig.AppKey); ok {
		s.mu.Unlock()
		if active.ID == "" {
			return nil, activeOpBusyErr(lang)
		}
		loc := active.LocalizeFor(lang)
		return &loc, nil
	}
	s.activeJobs[orig.ServiceKey] = Job{HostID: orig.HostID, AppKey: orig.AppKey, ServiceKey: orig.ServiceKey, Status: "queued", Phase: "precheck"}
	s.mu.Unlock()

	cleanupPlaceholder := func() {
		s.mu.Lock()
		if cur, ok := s.activeJobs[orig.ServiceKey]; ok && cur.ID == "" {
			delete(s.activeJobs, orig.ServiceKey)
		}
		s.mu.Unlock()
	}

	var hostID, hostName, appName, svcName, source, curImageRef, curImageID, curRepoDigest string
	err = s.st.DB.QueryRowContext(ctx, `
		SELECT a.host_id, h.name, a.name, s.name, a.source,
		       COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,'')
		FROM service s
		JOIN app a ON s.app_key = a.key
		JOIN host h ON a.host_id = h.id
		WHERE s.key=? AND s.gone_at IS NULL`, orig.ServiceKey).Scan(
		&hostID, &hostName, &appName, &svcName, &source,
		&curImageRef, &curImageID, &curRepoDigest,
	)
	if errors.Is(err, sql.ErrNoRows) {
		cleanupPlaceholder()
		return nil, i18n.NewEngineError(i18n.MsgUpdateServiceNotFound, orig.ServiceKey)
	}
	if err != nil {
		cleanupPlaceholder()
		return nil, err
	}
	if source == string(platform.SourceVendorManaged) {
		cleanupPlaceholder()
		return nil, errors.New(i18n.FormatUpdateError(lang, "vendor_managed_readonly", ""))
	}

	if curImageRef == "" {
		curImageRef = orig.OldImageRef
	}
	targetRef := orig.TargetImageRef
	if targetRef == "" {
		targetRef = curImageRef
	}

	now := time.Now().Unix()
	kind := orig.Kind
	if kind == "" {
		kind = "upgrade"
	}
	retryJob := Job{
		ID:                 newJobID(),
		Kind:               kind,
		HostID:             hostID,
		HostName:           hostName,
		AppKey:             orig.AppKey,
		AppName:            appName,
		ServiceKey:         orig.ServiceKey,
		ServiceName:        svcName,
		Source:             source,
		Status:             "running",
		Phase:              "precheck",
		Progress:           platform.PullProgress{Phase: "precheck", StatusText: "Preparing update", Percent: 0},
		OldImageRef:        curImageRef,
		OldImageID:         curImageID,
		OldRepoDigest:      curRepoDigest,
		OldVersion:         orig.OldVersion,
		OldResolvedTag:     orig.OldResolvedTag,
		OldMatchedTags:     orig.OldMatchedTags,
		TargetImageRef:     targetRef,
		TargetRepoDigest:   orig.TargetRepoDigest,
		TargetVersion:      orig.TargetVersion,
		TargetResolvedTag:  orig.TargetResolvedTag,
		TargetMatchedTags:  orig.TargetMatchedTags,
		RollbackEligible:   orig.RollbackEligible,
		RollbackRef:        orig.RollbackRef,
		RollbackReason:     orig.RollbackReason,
		RollbackReasonText: i18n.FormatRollbackReason(lang, orig.RollbackReason),
		StartedAt:          now,
	}
	initHeader := formatJobHeader(retryJob)
	retryJob.Logs = initHeader
	retryJob.LogChunk = initHeader
	retryJob.LogOffset = len(initHeader)
	if err := s.insertJob(ctx, retryJob); err != nil {
		cleanupPlaceholder()
		return nil, err
	}
	s.broadcast(retryJob)
	go s.executeJob(retryJob)
	loc := retryJob.LocalizeFor(lang)
	return &loc, nil
}

// ClearJobs 按范围清理历史更新/回退记录（scope: "failed" 仅清理失败记录；"all" 清理全部非执行中记录）。
func (s *Service) ClearJobs(ctx context.Context, scope string) (int64, error) {
	var (
		res sql.Result
		err error
	)
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "failed":
		res, err = s.st.DB.ExecContext(ctx, `DELETE FROM update_job WHERE status = 'failed'`)
	case "all":
		res, err = s.st.DB.ExecContext(ctx, `DELETE FROM update_job WHERE status NOT IN ('running', 'queued')`)
	default:
		return 0, errors.New("invalid scope")
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func scanJobRow(rows *sql.Rows, lang i18n.Lang) (Job, error) {
	var (
		j                        Job
		progJSON                 string
		oldTagsJSON, tgtTagsJSON string
		eligibleInt              int
	)
	err := rows.Scan(
		&j.ID, &j.Kind, &j.HostID, &j.HostName, &j.AppKey, &j.AppName, &j.ServiceKey, &j.ServiceName, &j.Source,
		&j.Status, &j.Phase, &progJSON,
		&j.OldImageRef, &j.OldImageID, &j.OldRepoDigest, &j.OldVersion, &j.OldResolvedTag, &oldTagsJSON,
		&j.TargetImageRef, &j.TargetRepoDigest, &j.TargetVersion, &j.TargetResolvedTag, &tgtTagsJSON,
		&j.NewImageID, &j.NewRepoDigest,
		&eligibleInt, &j.RollbackRef, &j.RollbackReason,
		&j.ErrorCode, &j.ErrorMsg, &j.Logs,
		&j.StartedAt, &j.FinishedAt,
	)
	if err != nil {
		return Job{}, err
	}
	j.RollbackEligible = eligibleInt == 1
	if progJSON != "" {
		_ = json.Unmarshal([]byte(progJSON), &j.Progress)
	}
	if oldTagsJSON != "" {
		_ = json.Unmarshal([]byte(oldTagsJSON), &j.OldMatchedTags)
	}
	if tgtTagsJSON != "" {
		_ = json.Unmarshal([]byte(tgtTagsJSON), &j.TargetMatchedTags)
	}
	if j.RollbackReason != "" {
		j.RollbackReasonText = i18n.FormatRollbackReason(lang, j.RollbackReason)
	}
	if j.ErrorCode != "" {
		j.rawErrorMsg = j.ErrorMsg
		j.ErrorMsg = i18n.FormatUpdateError(lang, j.ErrorCode, j.rawErrorMsg)
		st := i18n.FormatStructuredUpdateError(lang, j.ErrorCode, j.rawErrorMsg)
		j.ErrorTitle = st.Title
		j.ErrorDetail = st.Detail
		j.ErrorAction = st.Action
		if j.Status == "failed" && j.Logs != "" {
			if idx := strings.LastIndex(j.Logs, "\x1b[31m✖ "); idx >= 0 {
				j.Logs = j.Logs[:idx] + "\x1b[31m✖ " + j.ErrorMsg + "\x1b[0m\r\n"
			}
		}
	}
	if j.TargetVersion != "" {
		j.TargetVersion = i18n.FormatTargetVersion(lang, j.TargetVersion)
	}
	j.LogOffset = len(j.Logs)
	return j, nil
}
