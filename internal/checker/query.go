package checker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/classify"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/meta"
	"github.com/kukushouhou/DKStore/internal/notify"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/version"
	"github.com/kukushouhou/DKStore/rules"
)

func (s *Service) isServiceSnapshotCurrent(ctx context.Context, svc svcRow) bool {
	if s == nil || s.st == nil || s.st.DB == nil {
		return false
	}
	var curImgRef, curImgID, curRepoDigest string
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT COALESCE(sv.image_ref,''), COALESCE(sv.image_id,''), COALESCE(sv.repo_digest,'')
		FROM service sv
		JOIN app a ON a.key = sv.app_key
		WHERE sv.key = ? AND sv.gone_at IS NULL AND a.gone_at IS NULL`,
		svc.Key,
	).Scan(&curImgRef, &curImgID, &curRepoDigest)
	if err != nil {
		return false
	}
	return curImgRef == svc.ImageRef && curImgID == svc.ImageID && curRepoDigest == svc.RepoDigest
}

func (s *Service) saveFinding(
	ctx context.Context,
	runID int64,
	svc svcRow,
	out classify.Output,
	errKind, errMsg string,
	curTags []string,
) (isNewUpdate bool) {
	if !s.isServiceSnapshotCurrent(ctx, svc) {
		return false
	}
	now := s.now().Unix()
	if len(curTags) > 0 {
		b, _ := json.Marshal(curTags)
		_, _ = s.st.DB.ExecContext(ctx, `UPDATE service SET current_tags_json=? WHERE key=?`, string(b), svc.Key)
	} else if out.Kind != classify.KindCheckFailed {
		_, _ = s.st.DB.ExecContext(ctx, `UPDATE service SET current_tags_json=NULL WHERE key=?`, svc.Key)
	}

	if out.CurrentVersion == "" {
		out.CurrentVersion = fallbackCurrentVersion(svc.ImageRef, curTags, svc.LabelsJSON)
	}
	if out.CurrentResolvedTag == "" {
		out.CurrentResolvedTag = fallbackCurrentResolvedTag(svc.ImageRef, curTags, svc.LabelsJSON)
	}

	var prevKind, prevTargetDigest, prevTargetVer string
	var firstSeen int64
	var notifiedAt sql.NullInt64
	err := s.st.DB.QueryRowContext(ctx, `
		SELECT kind, COALESCE(target_digest,''), COALESCE(target_version,''), COALESCE(first_seen_at,0), notified_at
		FROM finding WHERE service_key=?`, svc.Key).Scan(
		&prevKind, &prevTargetDigest, &prevTargetVer, &firstSeen, &notifiedAt,
	)

	isUpdate := out.Kind == classify.KindDigestUpdate || out.Kind == classify.KindVersionUpdate
	sameTargetAsPrev := err == nil && prevTargetDigest == out.TargetDigest && prevTargetVer == out.TargetVersion
	targetChanged := err != nil || prevKind != string(out.Kind) || !sameTargetAsPrev

	// 审计 M13：短暂网络抖动（check_failed）保留旧目标版本/摘要与 notified_at，不写入假 resolved；
	// 从 check_failed 恢复时，仅当目标版本与摘要与故障前一致才沿用 notified_at，若期间出现新版本则重新触发通知。
	storedTargetVer := out.TargetVersion
	storedTargetDigest := out.TargetDigest
	if out.Kind == classify.KindCheckFailed && err == nil {
		if firstSeen == 0 {
			firstSeen = now
		}
		if prevTargetVer != "" || prevTargetDigest != "" {
			storedTargetVer = prevTargetVer
			storedTargetDigest = prevTargetDigest
		}
	} else if prevKind == string(classify.KindCheckFailed) && isUpdate && notifiedAt.Valid && sameTargetAsPrev {
		if firstSeen == 0 {
			firstSeen = now
		}
	} else if targetChanged || firstSeen == 0 {
		firstSeen = now
		notifiedAt = sql.NullInt64{}
	}
	if isUpdate && !notifiedAt.Valid {
		isNewUpdate = true
	}

	// Reason 保存 "reason|databaseName|roleKind"，便于查询时按任意语言格式化并还原组件角色
	reasonStored := out.Reason
	if out.DatabaseName != "" {
		reasonStored = out.Reason + "|" + out.DatabaseName
		if out.RoleKind != "" {
			reasonStored += "|" + out.RoleKind
		}
	}
	targetTagsJSON, _ := json.Marshal(out.TargetTags)
	linksJSON, _ := json.Marshal(out.Links)

	_, _ = s.st.DB.ExecContext(ctx, `
		INSERT INTO finding(
			service_key, kind, category, reason, current_version, current_resolved_tag,
			target_version, target_resolved_tag,
			target_ref, target_digest, target_tags_json, hint, error_kind, error_msg,
			links_json, first_seen_at, checked_at, notified_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_key) DO UPDATE SET
			kind=excluded.kind,
			category=excluded.category,
			reason=excluded.reason,
			current_version=excluded.current_version,
			current_resolved_tag=excluded.current_resolved_tag,
			target_version=excluded.target_version,
			target_resolved_tag=excluded.target_resolved_tag,
			target_ref=excluded.target_ref,
			target_digest=excluded.target_digest,
			target_tags_json=excluded.target_tags_json,
			hint=excluded.hint,
			error_kind=excluded.error_kind,
			error_msg=excluded.error_msg,
			links_json=excluded.links_json,
			first_seen_at=excluded.first_seen_at,
			checked_at=excluded.checked_at,
			notified_at=excluded.notified_at`,
		svc.Key, string(out.Kind), string(out.Category), reasonStored,
		out.CurrentVersion, out.CurrentResolvedTag,
		storedTargetVer, out.TargetResolvedTag,
		out.TargetRef, storedTargetDigest,
		string(targetTagsJSON), out.Hint, errKind, errMsg, string(linksJSON),
		firstSeen, now, notifiedAt,
	)

	// 若状态发生变化，记录到 finding_history（排除 check_failed 造成的假 resolved 与同目标恢复）
	if runID > 0 && targetChanged && out.Kind != classify.KindCheckFailed &&
		!(prevKind == string(classify.KindCheckFailed) && notifiedAt.Valid && sameTargetAsPrev) &&
		(isUpdate || prevKind == string(classify.KindDigestUpdate) || prevKind == string(classify.KindVersionUpdate)) {
		change := "appeared"
		if !isUpdate {
			change = "resolved"
		} else if prevKind != "" && prevKind != string(classify.KindNone) && prevKind != string(classify.KindCheckFailed) {
			change = "changed"
		}
		snap, _ := json.Marshal(map[string]any{
			"hostName":       svc.HostName,
			"appName":        svc.AppName,
			"serviceName":    svc.Name,
			"imageRef":       svc.ImageRef,
			"kind":           out.Kind,
			"category":       out.Category,
			"currentVersion": out.CurrentVersion,
			"targetVersion":  out.TargetVersion,
		})
		_, _ = s.st.DB.ExecContext(ctx, `
			INSERT INTO finding_history(check_run_id, service_key, change, snapshot, created_at)
			VALUES (?, ?, ?, ?, ?)`, runID, svc.Key, change, string(snap), now)
	}
	return isNewUpdate
}

// ServiceItem 是前端展示的服务级状态。
type ServiceItem struct {
	Key              string                 `json:"key"`
	MetaKey          string                 `json:"metaKey,omitempty"`
	Name             string                 `json:"name"`
	State            string                 `json:"state"`
	ImageRef         string                 `json:"imageRef"`
	ImageID          string                 `json:"-"`
	Platform         string                 `json:"-"`
	IconURL          string                 `json:"iconUrl,omitempty"`
	RepoDigest       string                 `json:"repoDigest,omitempty"`
	CurrentTags      []string               `json:"currentTags,omitempty"`
	Ports            []platform.PortBinding `json:"ports,omitempty"`
	Meta             *platform.LocalMeta    `json:"meta,omitempty"`
	Kind             string                 `json:"kind"`               // none | digest_update | version_update | check_failed | uncomparable
	Category         string                 `json:"category,omitempty"` // normal | caution
	Reason           string                 `json:"reason,omitempty"`
	IsDatabase       bool                   `json:"isDatabase,omitempty"`
	DatabaseName     string                 `json:"databaseName,omitempty"`
	RoleKind         string                 `json:"roleKind,omitempty"` // database | mq | middleware
	ReasonText       string                 `json:"reasonText,omitempty"`
	CurrentVersion   string                 `json:"currentVersion,omitempty"`
	TargetVersion    string                 `json:"targetVersion,omitempty"`
	CurrentHash      string                 `json:"currentHash,omitempty"`
	TargetHash       string                 `json:"targetHash,omitempty"`
	RawTargetVer     string                 `json:"rawTargetVersion,omitempty"`
	TargetRef        string                 `json:"targetRef,omitempty"`
	TargetDigest     string                 `json:"targetDigest,omitempty"`
	TargetTags       []string               `json:"targetTags,omitempty"`
	CurrentUpdatedAt int64                  `json:"currentUpdatedAt,omitempty"`
	TargetUpdatedAt  int64                  `json:"targetUpdatedAt,omitempty"`
	Hint             string                 `json:"hint,omitempty"`
	ErrorKind        string                 `json:"errorKind,omitempty"`
	ErrorMsg         string                 `json:"errorMsg,omitempty"`
	Links            rules.RepoLink         `json:"links"`
	Ignored          bool                   `json:"ignored"`
	IgnoreMode       string                 `json:"ignoreMode,omitempty"`
	IgnorePrefix     string                 `json:"ignorePrefix,omitempty"`
	IgnoreTargetTag  string                 `json:"ignoreTargetTag,omitempty"`
	PolicyMode       string                 `json:"policyMode,omitempty"`
	IgnoredTags      []string               `json:"ignoredTags,omitempty"`
	IgnoredCount     int                    `json:"ignoredCount,omitempty"`
	CheckedAt        int64                  `json:"checkedAt,omitempty"`
}

// AppCard 是首页三组卡片（可更新 / 需谨慎更新 / 无需更新）及详情抽屉的数据结构（附录 D.2）。
type AppCard struct {
	Key               string              `json:"key"`
	HostID            string              `json:"hostId"`
	HostName          string              `json:"hostName"`
	HostAddress       string              `json:"hostAddress,omitempty"`
	HostStatus        string              `json:"hostStatus"`
	Name              string              `json:"name"`
	AppName           string              `json:"appName"`
	ProjectName       string              `json:"projectName,omitempty"`
	TotalServiceCount int                 `json:"totalServiceCount"`
	Source            string              `json:"source"` // standalone | compose | dsm_project | vendor_managed
	Group             string              `json:"group"`  // normal | caution | no_update
	IconURL           string              `json:"iconUrl,omitempty"`
	Meta              *platform.LocalMeta `json:"meta,omitempty"`
	SummaryCurrent    string              `json:"summaryCurrent,omitempty"`
	SummaryTarget     string              `json:"summaryTarget,omitempty"`
	ReasonText        string              `json:"reasonText,omitempty"`
	IsDatabase        bool                `json:"isDatabase"`
	DatabaseName      string              `json:"databaseName,omitempty"`
	RoleKind          string              `json:"roleKind,omitempty"` // database | mq | middleware
	Links             rules.RepoLink      `json:"links"`
	UpdateSvcKeys     []string            `json:"updateServiceKeys,omitempty"`
	Ignored           bool                `json:"ignored"`
	IgnoreMode        string              `json:"ignoreMode,omitempty"`
	IgnorePrefix      string              `json:"ignorePrefix,omitempty"`
	IgnoreTargetTag   string              `json:"ignoreTargetTag,omitempty"`
	PolicyMode        string              `json:"policyMode,omitempty"`
	IgnoredTags       []string            `json:"ignoredTags,omitempty"`
	IgnoredCount      int                 `json:"ignoredCount,omitempty"`
	ComposeEditable   bool                `json:"composeEditable"`
	Services          []ServiceItem       `json:"services"`
	AllServices       []ServiceItem       `json:"allServices,omitempty"`
}

// FailedItem 汇总无法检查的服务。
type FailedItem struct {
	ServiceKey  string `json:"serviceKey"`
	AppKey      string `json:"appKey"`
	AppName     string `json:"appName"`
	ServiceName string `json:"serviceName"`
	HostID      string `json:"hostId,omitempty"`
	HostName    string `json:"hostName"`
	ImageRef    string `json:"imageRef"`
	Registry    string `json:"registry,omitempty"`
	ErrorKind   string `json:"errorKind"`
	ErrorMsg    string `json:"errorMsg"`
}

// OverviewResponse 是 GET /api/v1/overview 的返回体（附录 D.2 三分组：Normal / Caution / NoUpdate）。
type OverviewResponse struct {
	Hosts         []host.Host  `json:"hosts"`
	Normal        []AppCard    `json:"normal"`
	Caution       []AppCard    `json:"caution"`
	NoUpdate      []AppCard    `json:"noUpdate"`
	Ignored       []AppCard    `json:"ignored"`
	AllTags       []string     `json:"allTags,omitempty"`
	UpToDateCount int          `json:"upToDateCount"`
	TotalAppCount int          `json:"totalAppCount"`
	Failed        []FailedItem `json:"failed"`
	LastCheckedAt int64        `json:"lastCheckedAt,omitempty"`
	Progress      Progress     `json:"progress"`
}

func fallbackCurrentVersion(imageRef string, curTags []string, labelsJSON string) string {
	var labels map[string]string
	if labelsJSON != "" {
		_ = json.Unmarshal([]byte(labelsJSON), &labels)
	}
	labelVer := classify.ExtractVersionLabel(labels)
	pr, err := version.ParseImageRef(imageRef)
	if err != nil {
		if labelVer != "" {
			return labelVer
		}
		return strings.TrimSpace(imageRef)
	}
	if best := version.SelectBestDisplayTag(pr.Tag, curTags); best != "" {
		return best
	}
	if labelVer != "" {
		return labelVer
	}
	if pr.Tag != "" {
		return pr.Tag
	}
	if pr.Digest != "" {
		if len(pr.Digest) > 19 {
			return pr.Digest[:19]
		}
		return pr.Digest
	}
	return imageRef
}

func fallbackCurrentResolvedTag(imageRef string, curTags []string, _ string) string {
	pr, err := version.ParseImageRef(imageRef)
	if err == nil {
		if best := version.SelectBestDisplayTag(pr.Tag, curTags); best != "" && version.ParseTag(best).Scheme != version.SchemeUnknown {
			return best
		}
		if pr.Tag != "" && version.ParseTag(pr.Tag).Scheme != version.SchemeUnknown {
			return pr.Tag
		}
	}
	return ""
}

func resolveServiceRoleAndLinks(svcName, imageRef, labelsJSON, storedReason string, storedLinks rules.RepoLink) (reasonCode, dbName, roleKind string, links rules.RepoLink) {
	parts := strings.Split(storedReason, "|")
	if len(parts) > 0 {
		reasonCode = parts[0]
	}
	if len(parts) > 1 {
		dbName = parts[1]
	}
	if len(parts) > 2 {
		roleKind = parts[2]
	}
	links = storedLinks

	var labels map[string]string
	if labelsJSON != "" {
		_ = json.Unmarshal([]byte(labelsJSON), &labels)
	}

	rs := rules.Default()
	pr, err := version.ParseImageRef(imageRef)
	if err == nil {
		if dbRule, _ := rs.MatchDatabase(pr.Registry, pr.Repository); dbRule != nil {
			if dbName == "" {
				dbName = dbRule.Name
			}
			if roleKind == "" {
				roleKind = dbRule.Kind
			}
			if links.Releases == "" && dbRule.Docs != "" {
				links.Releases = dbRule.Docs
			}
		}
		fresh := rs.ResolveContainerLinks(pr.Registry, pr.Repository, labels, "")
		if fresh.Repo != "" && (links.Repo == "" || isRegistryOnlyURL(links.Repo)) {
			links.Repo = fresh.Repo
		}
		if links.Releases == "" && fresh.Releases != "" {
			links.Releases = fresh.Releases
		}
		if links.Website == "" && fresh.Website != "" {
			links.Website = fresh.Website
		}
		if links.Docs == "" && fresh.Docs != "" {
			links.Docs = fresh.Docs
		}
		if links.RegistryURL == "" && fresh.RegistryURL != "" {
			links.RegistryURL = fresh.RegistryURL
		}
	} else if len(labels) > 0 {
		fresh := rs.ResolveContainerLinks("", "", labels, "")
		if links.Repo == "" {
			links.Repo = fresh.Repo
		}
		if links.Releases == "" {
			links.Releases = fresh.Releases
		}
		if links.Website == "" {
			links.Website = fresh.Website
		}
		if links.Docs == "" {
			links.Docs = fresh.Docs
		}
	}
	if dbName == "" {
		if hName, hKind, ok := classify.InferStatefulRole(svcName); ok {
			dbName = hName
			roleKind = hKind
		}
	}
		if dbName != "" && roleKind == "" {
			roleKind = "database"
		}
		return
}

func normalizeStoredFindingRisk(isUpd bool, fCat, reasonCode, dbName, fHint, curVer, displayTarget string) (normCat, normReason, normHint string) {
	normCat = fCat
	normReason = reasonCode
	normHint = fHint
	if !isUpd {
		return
	}
	normReason = classify.NormalizeBumpReason(normReason, curVer, displayTarget)
	if dbName == "" && normCat == string(classify.CategoryNormal) && normReason == "" {
		if bump := classify.DetectDisplayBumpReason(curVer, displayTarget); bump != "" {
			normCat = string(classify.CategoryCaution)
			normReason = bump
		}
	}
	normHint = classify.NormalizeInSeriesHint(normHint, curVer, displayTarget)
	return
}

func isRegistryOnlyURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "hub.docker.com" || h == "quay.io" || h == "ghcr.io" || h == "lscr.io"
}

func isComposeEditable(appSource, hostTransport, projJSON string) bool {
	if appSource == string(platform.SourceVendorManaged) || appSource == string(platform.SourceStandalone) {
		return false
	}
	var proj platform.ProjectInfo
	if projJSON != "" {
		_ = json.Unmarshal([]byte(projJSON), &proj)
	}
	if appSource == string(platform.SourceDSMProject) && strings.TrimSpace(proj.DSMProjectID) != "" {
		return true
	}
	if appSource == string(platform.SourceCompose) && hostTransport != "dsm_api" {
		return true
	}
	return false
}

func countActiveIgnoredVersions(rule ignore.Rule, curVer, fKind, tgtDigest string) int {
	if rule.ServiceKey == "" || rule.PolicyMode() == ignore.ModeForever {
		return 0
	}
	curConcrete := version.UnwrapDisplayVersion(strings.TrimSpace(curVer))
	if curConcrete == "" {
		curConcrete = strings.TrimSpace(curVer)
	}
	pCur := version.ParseTag(curConcrete)

	count := 0
	for _, ig := range rule.IgnoredTags {
		ig = strings.TrimSpace(ig)
		if ig == "" || ignore.SameVersionTag(ig, curConcrete) {
			continue
		}
		pIg := version.ParseTag(ig)
		if pIg.Scheme != version.SchemeUnknown {
			if pCur.Scheme != version.SchemeUnknown && version.Compare(pIg, pCur) <= 0 {
				continue
			}
			if rule.Prefix != "" && !version.MatchesPrefix(pIg, rule.Prefix) {
				continue
			}
		}
		count++
	}
	if count == 0 && rule.TargetDigest != "" && fKind == string(classify.KindDigestUpdate) && rule.TargetDigest == tgtDigest {
		count = 1
	}
	return count
}

func evaluateServiceIgnoreState(rule ignore.Rule, hasRule bool, fKind, curVer, tgtDigest, tgtVer string) (ignored bool, mode, prefix, targetTag string, ignoredCount int) {
	if !hasRule {
		return false, "", "", "", 0
	}
	ignoredCount = countActiveIgnoredVersions(rule, curVer, fKind, tgtDigest)
	isUpd := fKind == string(classify.KindDigestUpdate) || fKind == string(classify.KindVersionUpdate)
	if isUpd {
		if ignore.Matches(rule, fKind, tgtDigest, tgtVer) {
			tTag := rule.TargetTag
			if tTag == "" {
				tTag = tgtVer
			}
			m := rule.Mode
			if rule.HasIgnoredVersion(tgtVer) && m == ignore.ModePrefix {
				m = ignore.ModeThisVersion
			}
			return true, m, rule.Prefix, tTag, ignoredCount
		}
		return false, "", rule.Prefix, "", ignoredCount
	}
	// 当前无未抑制的新版本时（卡片位于 no_update）：保留用户已配置的永久忽略、前缀锁定或未过期的已忽略版本计数
	switch rule.PolicyMode() {
	case ignore.ModeForever:
		return true, ignore.ModeForever, "", "", 0
	case ignore.ModePrefix:
		return true, ignore.ModePrefix, rule.Prefix, "", ignoredCount
	default:
		if ignoredCount > 0 {
			tTag := ""
			if len(rule.IgnoredTags) > 0 {
				tTag = rule.IgnoredTags[0]
			}
			return true, ignore.ModeThisVersion, "", tTag, ignoredCount
		}
	}
	return false, "", "", "", 0
}

func iconURLForService(svcKey string) string {
	if svcKey == "" {
		return ""
	}
	return "/api/v1/icons?serviceKey=" + url.QueryEscape(svcKey)
}

func shortHash12(d string) string {
	s := strings.ToLower(strings.TrimSpace(d))
	if _, hexPart, ok := strings.Cut(s, ":"); ok {
		s = strings.TrimSpace(hexPart)
	}
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (s *Service) resolveComparisonHashes(
	ctx context.Context,
	mfCfgCache map[string]string,
	imageRef, svcPlat, imageID, repoDigest, tgtDigest string,
) (curHash, tgtHash string) {
	if repoDigest != "" {
		curHash = shortHash12(repoDigest)
		tgtHash = shortHash12(tgtDigest)
		if curHash != "" && tgtHash != "" && curHash != tgtHash {
			return curHash, tgtHash
		}
	}
	curHash = shortHash12(imageID)
	if curHash == "" {
		curHash = shortHash12(repoDigest)
	}
	if imageRef != "" && s.st != nil && s.st.DB != nil {
		if pr, err := version.ParseImageRef(imageRef); err == nil && !pr.IsPinnedDigest() {
			effRepoKey := pr.Registry + "/" + pr.Repository
			if s.reg != nil {
				effRepoKey = s.reg.EffectiveRepoKey(ctx, pr)
			}
			mfKey := "manifest:" + effRepoKey + ":" + pr.Tag + "@" + svcPlat
			cfgDig, seen := mfCfgCache[mfKey]
			if !seen {
				var blob []byte
				if s.st.DB.QueryRowContext(ctx, `SELECT v FROM registry_cache WHERE k=? AND expires_at > ?`, mfKey, time.Now().Unix()).Scan(&blob) == nil && len(blob) > 0 {
					var mf registry.ManifestResult
					if json.Unmarshal(blob, &mf) == nil && mf.ConfigDigest != "" {
						cfgDig = shortHash12(mf.ConfigDigest)
					}
				}
				mfCfgCache[mfKey] = cfgDig
			}
			if cfgDig != "" && cfgDig != curHash {
				return curHash, cfgDig
			}
		}
	}
	tgtHash = shortHash12(tgtDigest)
	return curHash, tgtHash
}

func (s *Service) lookupTagTimestamps(ctx context.Context, cache map[string]map[string]int64, imageRef, curVer, tgtVer string) (curTS, tgtTS int64) {
	if s.reg == nil || imageRef == "" {
		return 0, 0
	}
	pr, err := version.ParseImageRef(imageRef)
	if err != nil {
		return 0, 0
	}
	repoKey := s.reg.EffectiveRepoKey(ctx, pr)
	tsByTag, ok := cache[repoKey]
	if !ok {
		tsByTag = make(map[string]int64)
		if raw, hit := s.reg.GetCache(ctx, "tags:"+repoKey); hit {
			var entries []registry.TagDigestEntry
			if json.Unmarshal(raw, &entries) == nil {
				for _, e := range entries {
					if e.UpdatedAt > 0 && e.Name != "" {
						tsByTag[e.Name] = e.UpdatedAt
					}
				}
			}
		}
		cache[repoKey] = tsByTag
	}
	lookupTS := func(v string) int64 {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0
		}
		if unwrapped := version.UnwrapDisplayVersion(trimmed); unwrapped != "" {
			if ts := tsByTag[unwrapped]; ts > 0 {
				return ts
			}
		}
		if base, _, has := strings.Cut(trimmed, " ("); has {
			if ts := tsByTag[strings.TrimSpace(base)]; ts > 0 {
				return ts
			}
		}
		return tsByTag[trimmed]
	}
	curTS = lookupTS(curVer)
	if curTS == 0 && pr.Tag != "" {
		curTS = tsByTag[pr.Tag]
	}
	tgtTS = lookupTS(tgtVer)
	return
}

func normalizeStoredVersions(imageRef, fKind, curVer, tgtVer, repoDigest, tgtDigest string, curTags, tgtTags []string) (string, string) {
	pr, err := version.ParseImageRef(imageRef)
	if err != nil || pr.IsPinnedDigest() {
		return curVer, tgtVer
	}
	bestCur := version.SelectBestDisplayTag(pr.Tag, curTags)
	bestTgt := version.SelectBestDisplayTag(pr.Tag, tgtTags)
	pCfg := version.ParseTag(pr.Tag)

	// 同版本号重推（如 8.4 (8.4.13.1) -> 8.4 (8.4.13.1) 或固定标签 7.4.2 -> 7.4.2）：保持纯净版本号，不回填短哈希
	if fKind == string(classify.KindDigestUpdate) {
		if bestCur != "" && bestTgt != "" && strings.EqualFold(bestCur, bestTgt) && !strings.EqualFold(bestCur, pr.Tag) {
			v := version.FormatTagVersionDisplay(pr.Tag, bestCur, "")
			return v, v
		}
		if pCfg.Scheme != version.SchemeUnknown && pCfg.Precision >= 3 &&
			(bestTgt == "" || strings.EqualFold(bestTgt, pr.Tag)) &&
			(curVer == "" || strings.EqualFold(curVer, pr.Tag)) &&
			(tgtVer == "" || strings.EqualFold(tgtVer, pr.Tag)) {
			return pr.Tag, pr.Tag
		}
		if curVer != "" && tgtVer != "" && strings.EqualFold(strings.TrimSpace(curVer), strings.TrimSpace(tgtVer)) {
			v := version.FormatTagVersionDisplay(pr.Tag, curVer, "")
			return v, v
		}
	}

	fbCur := ""
	if fKind == string(classify.KindDigestUpdate) {
		fbCur = repoDigest
	}
	if curVer != "" {
		if bestCur != "" && (strings.EqualFold(curVer, pr.Tag) || strings.HasPrefix(curVer, pr.Tag+" (")) {
			curVer = version.FormatTagVersionDisplay(pr.Tag, bestCur, fbCur)
		} else {
			curVer = version.FormatTagVersionDisplay(pr.Tag, curVer, fbCur)
		}
	}
	if fKind == string(classify.KindDigestUpdate) && tgtVer != "" && !strings.HasSuffix(tgtVer, "@republished") {
		if bestTgt != "" && (strings.EqualFold(tgtVer, pr.Tag) || strings.HasPrefix(tgtVer, pr.Tag+" (")) {
			tgtVer = version.FormatTagVersionDisplay(pr.Tag, bestTgt, tgtDigest)
		} else {
			tgtVer = version.FormatTagVersionDisplay(pr.Tag, tgtVer, tgtDigest)
		}
	}
	return curVer, tgtVer
}

// Overview 按请求语言生成首页三组卡片数据（Normal / Caution / NoUpdate）。
func (s *Service) Overview(ctx context.Context, hostIDFilter string, lang i18n.Lang) (*OverviewResponse, error) {
	hosts, err := s.hosts.List(ctx)
	if err != nil {
		return nil, err
	}
	hostMap := make(map[string]host.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}
	ignoreRules, _ := s.ign.ListAll(ctx)
	metaMap, allTags, _ := meta.ListAll(ctx, s.st)

	q := `
		SELECT a.key, a.host_id, a.name, a.source, COALESCE(a.project_json,''),
		       s.key, s.name, COALESCE(s.state,''), COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''), COALESCE(s.platform,''), COALESCE(s.current_tags_json,''), COALESCE(s.labels_json,''), COALESCE(s.ports_json,''),
		       COALESCE(f.kind,'none'), COALESCE(f.category,''), COALESCE(f.reason,''),
		       COALESCE(f.current_version,''), COALESCE(f.target_version,''), COALESCE(f.target_ref,''),
		       COALESCE(f.target_digest,''), COALESCE(f.target_tags_json,''), COALESCE(f.hint,''),
		       COALESCE(f.error_kind,''), COALESCE(f.error_msg,''), COALESCE(f.links_json,''), COALESCE(f.checked_at,0)
		FROM app a
		JOIN service s ON s.app_key = a.key
		LEFT JOIN finding f ON f.service_key = s.key
		WHERE a.gone_at IS NULL AND s.gone_at IS NULL`
	var args []any
	if hostIDFilter != "" {
		q += ` AND a.host_id = ?`
		args = append(args, hostIDFilter)
	}
	q += ` ORDER BY a.name ASC, s.name ASC`

	rows, err := s.st.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	appOrder := []string{}
	appMap := make(map[string]*AppCard)
	failedList := []FailedItem{}
	var maxChecked int64

	for rows.Next() {
		var (
			appKey, hostID, appName, appSource, projJSON                                                 string
			svcKey, svcName, state, imageRef, imageID, repoDigest, svcPlat, curTagsJ, labelsJSON, portsJ string
			fKind, fCat, fReason, curVer, tgtVer, tgtRef                                                 string
			tgtDigest, tgtTagsJ, fHint, errKind, errMsg, linksJ                                          string
			checkedAt                                                                                    int64
		)
		if err := rows.Scan(
			&appKey, &hostID, &appName, &appSource, &projJSON,
			&svcKey, &svcName, &state, &imageRef, &imageID, &repoDigest, &svcPlat, &curTagsJ, &labelsJSON, &portsJ,
			&fKind, &fCat, &fReason, &curVer, &tgtVer, &tgtRef,
			&tgtDigest, &tgtTagsJ, &fHint, &errKind, &errMsg, &linksJ, &checkedAt,
		); err != nil {
			continue
		}
		if checkedAt > maxChecked {
			maxChecked = checkedAt
		}
		h := hostMap[hostID]
		card, exists := appMap[appKey]
		if !exists {
			card = &AppCard{
				Key:             appKey,
				HostID:          hostID,
				HostName:        h.Name,
				HostAddress:     host.EffectiveWebHost(h),
				HostStatus:      h.Status,
				Name:            appName,
				AppName:         appName,
				Source:          appSource,
				Meta:            metaMap[appKey],
				ComposeEditable: isComposeEditable(appSource, h.Transport, projJSON),
			}
			appMap[appKey] = card
			appOrder = append(appOrder, appKey)
		}

		var curTags, tgtTags []string
		_ = json.Unmarshal([]byte(curTagsJ), &curTags)
		_ = json.Unmarshal([]byte(tgtTagsJ), &tgtTags)
		var storedLinks rules.RepoLink
		_ = json.Unmarshal([]byte(linksJ), &storedLinks)
		var svcPorts []platform.PortBinding
		if portsJ != "" {
			_ = json.Unmarshal([]byte(portsJ), &svcPorts)
			svcPorts = platform.FilterAndSortWebPorts(svcPorts)
		}

		if curVer == "" {
			curVer = fallbackCurrentVersion(imageRef, curTags, labelsJSON)
		}
		curVer, tgtVer = normalizeStoredVersions(imageRef, fKind, curVer, tgtVer, repoDigest, tgtDigest, curTags, tgtTags)
		reasonCode, dbName, roleKind, links := resolveServiceRoleAndLinks(svcName, imageRef, labelsJSON, fReason, storedLinks)
		isUpd := fKind == string(classify.KindDigestUpdate) || fKind == string(classify.KindVersionUpdate)
		displayTarget := ""
		if isUpd {
			displayTarget = i18n.FormatTargetVersion(lang, tgtVer)
		}
		fCat, reasonCode, fHint = normalizeStoredFindingRisk(isUpd, fCat, reasonCode, dbName, fHint, curVer, displayTarget)
		reasonText := i18n.FormatReasonWithRole(lang, reasonCode, dbName, roleKind, curVer, displayTarget)
		hintText := i18n.FormatHint(lang, fHint)
		localErrMsg := i18n.FormatRegistryError(lang, errKind, errMsg)

		rule, hasRule := ignoreRules[svcKey]
		isIgnored, ignMode, ignPrefix, ignTargetTag, ignCount := evaluateServiceIgnoreState(rule, hasRule, fKind, curVer, tgtDigest, tgtVer)
		policyMode := rule.PolicyMode()

		svcMetaKey := platform.ContainerMetaKey(appKey, svcName, svcName)
		var svcMeta *platform.LocalMeta
		if svcMetaKey == appKey {
			svcMeta = card.Meta
		} else {
			svcMeta = metaMap[svcMetaKey]
		}

		rawTargetVer := ""
		targetDigest := ""
		if isUpd {
			rawTargetVer = tgtVer
			targetDigest = tgtDigest
		}

		item := ServiceItem{
			Key:             svcKey,
			MetaKey:         svcMetaKey,
			Name:            svcName,
			State:           state,
			ImageRef:        imageRef,
			ImageID:         imageID,
			Platform:        svcPlat,
			IconURL:         iconURLForService(svcKey),
			RepoDigest:      repoDigest,
			CurrentTags:     curTags,
			Ports:           svcPorts,
			Meta:            svcMeta,
			Kind:            fKind,
			Category:        fCat,
			Reason:          reasonCode,
			IsDatabase:      dbName != "",
			DatabaseName:    dbName,
			RoleKind:        roleKind,
			ReasonText:      reasonText,
			CurrentVersion:  curVer,
			TargetVersion:   displayTarget,
			RawTargetVer:    rawTargetVer,
			TargetRef:       tgtRef,
			TargetDigest:    targetDigest,
			TargetTags:      tgtTags,
			Hint:            hintText,
			ErrorKind:       errKind,
			ErrorMsg:        localErrMsg,
			Links:           links,
			Ignored:         isIgnored,
			IgnoreMode:      ignMode,
			IgnorePrefix:    ignPrefix,
			IgnoreTargetTag: ignTargetTag,
			PolicyMode:      policyMode,
			IgnoredTags:     rule.IgnoredTags,
			IgnoredCount:    ignCount,
			CheckedAt:       checkedAt,
		}
		card.Services = append(card.Services, item)

		if fKind == string(classify.KindCheckFailed) && rule.PolicyMode() != ignore.ModeForever {
			var failedReg string
			if pr, pErr := version.ParseImageRef(imageRef); pErr == nil {
				failedReg = pr.Registry
			}
			failedList = append(failedList, FailedItem{
				ServiceKey:  svcKey,
				AppKey:      appKey,
				AppName:     appName,
				ServiceName: svcName,
				HostID:      h.ID,
				HostName:    h.Name,
				ImageRef:    imageRef,
				Registry:    failedReg,
				ErrorKind:   errKind,
				ErrorMsg:    localErrMsg,
			})
		}
	}

	rows.Close()

	tagTSCache := make(map[string]map[string]int64)
	mfCfgCache := make(map[string]string)
	for _, key := range appOrder {
		card := appMap[key]
		for i := range card.Services {
			sv := &card.Services[i]
			sv.CurrentUpdatedAt, sv.TargetUpdatedAt = s.lookupTagTimestamps(ctx, tagTSCache, sv.ImageRef, sv.CurrentVersion, sv.RawTargetVer)
			if sv.Kind == string(classify.KindDigestUpdate) || sv.Kind == string(classify.KindVersionUpdate) {
				sv.CurrentHash, sv.TargetHash = s.resolveComparisonHashes(ctx, mfCfgCache, sv.ImageRef, sv.Platform, sv.ImageID, sv.RepoDigest, sv.TargetDigest)
			}
		}
	}

	resp := &OverviewResponse{
		Hosts:         host.LocalizeHosts(lang, hosts),
		Normal:        []AppCard{},
		Caution:       []AppCard{},
		NoUpdate:      []AppCard{},
		Ignored:       []AppCard{},
		AllTags:       allTags,
		Failed:        failedList,
		LastCheckedAt: maxChecked,
		Progress:      s.CurrentProgress(),
	}

	for _, key := range appOrder {
		card := appMap[key]
		resp.TotalAppCount++
		normalCards, cautionCards, noUpdateCards, isUpToDate := splitAppCards(card)
		if isUpToDate {
			resp.UpToDateCount++
		}
		if len(normalCards) > 0 {
			resp.Normal = append(resp.Normal, normalCards...)
		}
		if len(cautionCards) > 0 {
			resp.Caution = append(resp.Caution, cautionCards...)
		}
		if len(noUpdateCards) > 0 {
			resp.NoUpdate = append(resp.NoUpdate, noUpdateCards...)
		}
	}
	return resp, nil
}

// GetApp 按请求语言返回单个 App 的完整详情（含所有服务，即使应用已是最新或被拆分为多张卡片，审计 L7）。
func (s *Service) GetApp(ctx context.Context, appKey string, lang i18n.Lang) (*AppCard, error) {
	hosts, err := s.hosts.List(ctx)
	if err != nil {
		return nil, err
	}
	hostMap := make(map[string]host.Host, len(hosts))
	for _, h := range hosts {
		hostMap[h.ID] = h
	}
	ignoreRules, _ := s.ign.ListAll(ctx)
	metaMap, _, _ := meta.ListAll(ctx, s.st)

	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT a.key, a.host_id, a.name, a.source, COALESCE(a.project_json,''),
		       s.key, s.name, COALESCE(s.state,''), COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''), COALESCE(s.platform,''), COALESCE(s.current_tags_json,''), COALESCE(s.labels_json,''), COALESCE(s.ports_json,''),
		       COALESCE(f.kind,'none'), COALESCE(f.category,''), COALESCE(f.reason,''),
		       COALESCE(f.current_version,''), COALESCE(f.target_version,''), COALESCE(f.target_ref,''),
		       COALESCE(f.target_digest,''), COALESCE(f.target_tags_json,''), COALESCE(f.hint,''),
		       COALESCE(f.error_kind,''), COALESCE(f.error_msg,''), COALESCE(f.links_json,''), COALESCE(f.checked_at,0)
		FROM app a
		JOIN service s ON s.app_key = a.key
		LEFT JOIN finding f ON f.service_key = s.key
		WHERE a.key = ? AND a.gone_at IS NULL AND s.gone_at IS NULL
		ORDER BY s.name ASC`, appKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var card *AppCard
	for rows.Next() {
		var (
			aKey, hostID, appName, appSource, projJSON                                                   string
			svcKey, svcName, state, imageRef, imageID, repoDigest, svcPlat, curTagsJ, labelsJSON, portsJ string
			fKind, fCat, fReason, curVer, tgtVer, tgtRef                                                 string
			tgtDigest, tgtTagsJ, fHint, errKind, errMsg, linksJ                                          string
			checkedAt                                                                                    int64
		)
		if err := rows.Scan(
			&aKey, &hostID, &appName, &appSource, &projJSON,
			&svcKey, &svcName, &state, &imageRef, &imageID, &repoDigest, &svcPlat, &curTagsJ, &labelsJSON, &portsJ,
			&fKind, &fCat, &fReason, &curVer, &tgtVer, &tgtRef,
			&tgtDigest, &tgtTagsJ, &fHint, &errKind, &errMsg, &linksJ, &checkedAt,
		); err != nil {
			continue
		}
		h := hostMap[hostID]
		if card == nil {
			card = &AppCard{
				Key:             aKey,
				HostID:          hostID,
				HostName:        h.Name,
				HostAddress:     host.EffectiveWebHost(h),
				HostStatus:      h.Status,
				Name:            appName,
				AppName:         appName,
				Source:          appSource,
				Group:           "no_update",
				Meta:            metaMap[aKey],
				ComposeEditable: isComposeEditable(appSource, h.Transport, projJSON),
			}
		}

		var curTags, tgtTags []string
		_ = json.Unmarshal([]byte(curTagsJ), &curTags)
		_ = json.Unmarshal([]byte(tgtTagsJ), &tgtTags)
		var storedLinks rules.RepoLink
		_ = json.Unmarshal([]byte(linksJ), &storedLinks)
		var svcPorts []platform.PortBinding
		if portsJ != "" {
			_ = json.Unmarshal([]byte(portsJ), &svcPorts)
			svcPorts = platform.FilterAndSortWebPorts(svcPorts)
		}

		if curVer == "" {
			curVer = fallbackCurrentVersion(imageRef, curTags, labelsJSON)
		}
		curVer, tgtVer = normalizeStoredVersions(imageRef, fKind, curVer, tgtVer, repoDigest, tgtDigest, curTags, tgtTags)
		reasonCode, dbName, roleKind, links := resolveServiceRoleAndLinks(svcName, imageRef, labelsJSON, fReason, storedLinks)
		isUpd := fKind == string(classify.KindDigestUpdate) || fKind == string(classify.KindVersionUpdate)
		displayTarget := ""
		if isUpd {
			displayTarget = i18n.FormatTargetVersion(lang, tgtVer)
		}
		fCat, reasonCode, fHint = normalizeStoredFindingRisk(isUpd, fCat, reasonCode, dbName, fHint, curVer, displayTarget)
		reasonText := i18n.FormatReasonWithRole(lang, reasonCode, dbName, roleKind, curVer, displayTarget)
		hintText := i18n.FormatHint(lang, fHint)
		localErrMsg := i18n.FormatRegistryError(lang, errKind, errMsg)

		rule, hasRule := ignoreRules[svcKey]
		isIgnored, ignMode, ignPrefix, ignTargetTag, ignCount := evaluateServiceIgnoreState(rule, hasRule, fKind, curVer, tgtDigest, tgtVer)
		policyMode := rule.PolicyMode()

		svcMetaKey := platform.ContainerMetaKey(aKey, svcName, svcName)
		var svcMeta *platform.LocalMeta
		if svcMetaKey == aKey {
			svcMeta = card.Meta
		} else {
			svcMeta = metaMap[svcMetaKey]
		}

		rawTargetVer := ""
		targetDigest := ""
		if isUpd {
			rawTargetVer = tgtVer
			targetDigest = tgtDigest
		}

		item := ServiceItem{
			Key:             svcKey,
			MetaKey:         svcMetaKey,
			Name:            svcName,
			State:           state,
			ImageRef:        imageRef,
			ImageID:         imageID,
			Platform:        svcPlat,
			IconURL:         iconURLForService(svcKey),
			RepoDigest:      repoDigest,
			CurrentTags:     curTags,
			Ports:           svcPorts,
			Meta:            svcMeta,
			Kind:            fKind,
			Category:        fCat,
			Reason:          reasonCode,
			IsDatabase:      dbName != "",
			DatabaseName:    dbName,
			RoleKind:        roleKind,
			ReasonText:      reasonText,
			CurrentVersion:  curVer,
			TargetVersion:   displayTarget,
			RawTargetVer:    rawTargetVer,
			TargetRef:       tgtRef,
			TargetDigest:    targetDigest,
			TargetTags:      tgtTags,
			Hint:            hintText,
			ErrorKind:       errKind,
			ErrorMsg:        localErrMsg,
			Links:           links,
			Ignored:         isIgnored,
			IgnoreMode:      ignMode,
			IgnorePrefix:    ignPrefix,
			IgnoreTargetTag: ignTargetTag,
			PolicyMode:      policyMode,
			IgnoredTags:     rule.IgnoredTags,
			IgnoredCount:    ignCount,
			CheckedAt:       checkedAt,
		}
		card.Services = append(card.Services, item)
	}
	rows.Close()
	if card == nil {
		return nil, nil
	}

	tagTSCache := make(map[string]map[string]int64)
	mfCfgCache := make(map[string]string)
	for i := range card.Services {
		sv := &card.Services[i]
		sv.CurrentUpdatedAt, sv.TargetUpdatedAt = s.lookupTagTimestamps(ctx, tagTSCache, sv.ImageRef, sv.CurrentVersion, sv.RawTargetVer)
		if sv.Kind == string(classify.KindDigestUpdate) || sv.Kind == string(classify.KindVersionUpdate) {
			sv.CurrentHash, sv.TargetHash = s.resolveComparisonHashes(ctx, mfCfgCache, sv.ImageRef, sv.Platform, sv.ImageID, sv.RepoDigest, sv.TargetDigest)
		}
	}

	card.TotalServiceCount = len(card.Services)
	card.AllServices = append([]ServiceItem(nil), card.Services...)
	if len(card.Services) > 1 {
		card.ProjectName = card.AppName
	}

	normalCards, cautionCards, noUpdateCards, _ := splitAppCards(card)
	switch {
	case len(cautionCards) > 0:
		c0 := cautionCards[0]
		card.Group = "caution"
		card.IconURL = c0.IconURL
		card.SummaryCurrent = c0.SummaryCurrent
		card.SummaryTarget = c0.SummaryTarget
		card.ReasonText = c0.ReasonText
		card.IsDatabase = c0.IsDatabase
		card.DatabaseName = c0.DatabaseName
		card.RoleKind = c0.RoleKind
		card.Links = c0.Links
		card.Ignored = c0.Ignored
		card.IgnoreMode = c0.IgnoreMode
		card.IgnorePrefix = c0.IgnorePrefix
		card.IgnoreTargetTag = c0.IgnoreTargetTag
		card.PolicyMode = c0.PolicyMode
		card.IgnoredTags = c0.IgnoredTags
		card.IgnoredCount = c0.IgnoredCount
	case len(normalCards) > 0:
		n0 := normalCards[0]
		card.Group = "normal"
		card.IconURL = n0.IconURL
		card.SummaryCurrent = n0.SummaryCurrent
		card.SummaryTarget = n0.SummaryTarget
		card.ReasonText = n0.ReasonText
		card.Links = n0.Links
		card.Ignored = n0.Ignored
		card.IgnoreMode = n0.IgnoreMode
		card.IgnorePrefix = n0.IgnorePrefix
		card.IgnoreTargetTag = n0.IgnoreTargetTag
		card.PolicyMode = n0.PolicyMode
		card.IgnoredTags = n0.IgnoredTags
		card.IgnoredCount = n0.IgnoredCount
	case len(noUpdateCards) > 0:
		nc := noUpdateCards[0]
		if len(noUpdateCards) > 1 {
			primarySvc := pickPrimaryServiceItem(card.Name, card.Services)
			for _, cand := range noUpdateCards {
				if len(cand.Services) == 1 && cand.Services[0].Key == primarySvc.Key {
					nc = cand
					break
				}
			}
		}
		card.Group = "no_update"
		card.IconURL = nc.IconURL
		card.Ignored = nc.Ignored
		card.IgnoreMode = nc.IgnoreMode
		card.IgnorePrefix = nc.IgnorePrefix
		card.IgnoreTargetTag = nc.IgnoreTargetTag
		card.PolicyMode = nc.PolicyMode
		card.IgnoredTags = nc.IgnoredTags
		card.IgnoredCount = nc.IgnoredCount
		card.SummaryCurrent = nc.SummaryCurrent
		card.SummaryTarget = nc.SummaryTarget
		card.ReasonText = nc.ReasonText
		card.IsDatabase = nc.IsDatabase
		card.DatabaseName = nc.DatabaseName
		card.RoleKind = nc.RoleKind
		card.Links = nc.Links
	}
	for _, nc := range normalCards {
		card.UpdateSvcKeys = append(card.UpdateSvcKeys, nc.UpdateSvcKeys...)
	}
	for _, cc := range cautionCards {
		card.UpdateSvcKeys = append(card.UpdateSvcKeys, cc.UpdateSvcKeys...)
	}
	return card, nil
}

func pickPrimaryServiceItem(projName string, svcs []ServiceItem) ServiceItem {
	if len(svcs) <= 1 {
		return svcs[0]
	}
	bestIdx := 0
	bestScore := 1 << 20
	projLower := strings.ToLower(strings.TrimSpace(projName))
	for i, s := range svcs {
		score := i
		if s.IsDatabase || s.RoleKind == "database" || s.RoleKind == "mq" || s.RoleKind == "middleware" {
			score += 100
		}
		nLower := strings.ToLower(strings.TrimSpace(s.Name))
		if nLower == projLower || nLower == "app" || nLower == "web" || nLower == "server" ||
			strings.HasPrefix(nLower, projLower+"-") || strings.HasPrefix(nLower, projLower+"_") {
			score -= 30
		}
		if len(s.Ports) > 0 {
			score -= 15
		}
		if score < bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	return svcs[bestIdx]
}

// splitAppCards 将一个 App 下的服务按 (normal / caution / no_update) 切分为对应分组的卡片（附录 D.2）。
// 单容器项目始终保留项目名（避免显示内部 compose service 名如 app/web）；多容器项目下所有分组的每个服务均独立成卡并标明所属项目。
func splitAppCards(base *AppCard) (normalCards, cautionCards, noUpdateCards []AppCard, upToDate bool) {
	isMultiSvcApp := len(base.Services) > 1

	makeCard := func(group string, svcs []ServiceItem) AppCard {
		primary := pickPrimaryServiceItem(base.Name, svcs)
		c := *base
		c.AppName = base.Name
		c.TotalServiceCount = len(base.Services)
		c.AllServices = append([]ServiceItem(nil), base.Services...)
		c.Services = append([]ServiceItem(nil), svcs...)
		if isMultiSvcApp && len(svcs) == 1 && svcs[0].Name != "" {
			c.Name = svcs[0].Name
			c.ProjectName = base.Name
		} else {
			c.Name = base.Name
			if isMultiSvcApp {
				c.ProjectName = base.Name
			} else {
				c.ProjectName = ""
			}
		}
		c.Group = group
		c.IconURL = primary.IconURL
		c.SummaryCurrent = primary.CurrentVersion
		c.SummaryTarget = primary.TargetVersion
		c.ReasonText = primary.ReasonText
		c.DatabaseName = primary.DatabaseName
		c.RoleKind = primary.RoleKind
		c.IsDatabase = primary.DatabaseName != ""
		c.Links = primary.Links
		c.PolicyMode = primary.PolicyMode
		c.IgnorePrefix = primary.IgnorePrefix
		c.IgnoredTags = primary.IgnoredTags
		c.IgnoredCount = primary.IgnoredCount
		c.UpdateSvcKeys = nil
		return c
	}

	hasIgnored := false
	hasFailed := false
	for _, svc := range base.Services {
		if svc.Kind == string(classify.KindCheckFailed) || svc.Kind == string(classify.KindUncomparable) {
			hasFailed = true
		}
		isUpd := svc.Kind == string(classify.KindDigestUpdate) || svc.Kind == string(classify.KindVersionUpdate)
		if !svc.Ignored && isUpd {
			if svc.Category == string(classify.CategoryCaution) {
				c := makeCard("caution", []ServiceItem{svc})
				c.UpdateSvcKeys = []string{svc.Key}
				cautionCards = append(cautionCards, c)
			} else {
				c := makeCard("normal", []ServiceItem{svc})
				c.UpdateSvcKeys = []string{svc.Key}
				normalCards = append(normalCards, c)
			}
			continue
		}

		c := makeCard("no_update", []ServiceItem{svc})
		if svc.Ignored {
			hasIgnored = true
			c.Ignored = true
			c.IgnoreMode = svc.IgnoreMode
			c.IgnorePrefix = svc.IgnorePrefix
			c.IgnoreTargetTag = svc.IgnoreTargetTag
		}
		if !isUpd {
			c.SummaryTarget = ""
		}
		noUpdateCards = append(noUpdateCards, c)
	}

	noActiveUpdates := len(normalCards) == 0 && len(cautionCards) == 0 && !hasIgnored
	upToDate = len(base.Services) > 0 && noActiveUpdates && !hasFailed
	return
}

// CheckRunItem 是检测历史记录。
type CheckRunItem struct {
	ID         int64            `json:"id"`
	Trigger    string           `json:"trigger"`
	StartedAt  int64            `json:"startedAt"`
	FinishedAt int64            `json:"finishedAt"`
	Status     string           `json:"status"`
	Summary    map[string]int   `json:"summary"`
	Changes    []map[string]any `json:"changes"`
}

// ListCheckRuns 返回最近的检测历史（实施文档 §10.1）。
func (s *Service) ListCheckRuns(ctx context.Context, limit int) ([]CheckRunItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, trigger, started_at, COALESCE(finished_at,0), status, COALESCE(summary_json,'{}')
		FROM check_run ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var runs []CheckRunItem
	for rows.Next() {
		var r CheckRunItem
		var sumStr string
		if err := rows.Scan(&r.ID, &r.Trigger, &r.StartedAt, &r.FinishedAt, &r.Status, &sumStr); err != nil {
			continue
		}
		_ = json.Unmarshal([]byte(sumStr), &r.Summary)
		runs = append(runs, r)
	}
	rows.Close()

	for i := range runs {
		cRows, err := s.st.DB.QueryContext(ctx, `
			SELECT change, snapshot FROM finding_history WHERE check_run_id=? ORDER BY id ASC`, runs[i].ID)
		if err != nil {
			continue
		}
		for cRows.Next() {
			var chg, snapStr string
			if cRows.Scan(&chg, &snapStr) == nil {
				var snap map[string]any
				if json.Unmarshal([]byte(snapStr), &snap) == nil {
					snap["change"] = chg
					runs[i].Changes = append(runs[i].Changes, snap)
				}
			}
		}
		cRows.Close()
	}
	return runs, nil
}

// FlushPendingNotifications 补发因免打扰时段或尚未配置通知渠道而积压的未推送更新（notified_at IS NULL）。
func (s *Service) FlushPendingNotifications(ctx context.Context) {
	if s == nil || s.st == nil || s.st.DB == nil || s.ntf == nil {
		return
	}
	if !s.ntf.HasEnabledChannels(ctx) {
		return
	}
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()

	var ignoreRules map[string]ignore.Rule
	if s.ign != nil {
		ignoreRules, _ = s.ign.ListAll(ctx)
	}

	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT f.service_key, f.kind, COALESCE(f.category,'normal'),
		       COALESCE(f.current_version,''), COALESCE(f.target_version,''), COALESCE(f.target_digest,''),
		       COALESCE(f.reason,''), COALESCE(sv.image_ref,''), COALESCE(sv.labels_json,''),
		       COALESCE(h.name,''), COALESCE(a.name,''), COALESCE(sv.name,'')
		FROM finding f
		JOIN service sv ON sv.key = f.service_key AND sv.gone_at IS NULL
		JOIN app a ON a.key = sv.app_key AND a.gone_at IS NULL
		JOIN host h ON h.id = a.host_id
		WHERE f.notified_at IS NULL AND f.kind IN ('digest_update', 'version_update')
		ORDER BY f.checked_at ASC`)
	if err != nil {
		if ctx.Err() == nil && s.log != nil {
			s.log.Warn("查询待补发更新通知失败", "err", err)
		}
		return
	}
	now := s.now()
	activePending := make(map[string]struct{})
	type sentTarget struct {
		key       string
		tgtDigest string
		tgtVer    string
	}
	var (
		items       []i18n.NotifyItem
		keys        []string
		fps         []string
		sentTargets []sentTarget
	)
	for rows.Next() {
		var (
			sk, kind, cat, curVer, tgtVer, tgtDigest, rawReason string
			imageRef, labelsJSON, hostName, appName, svcName    string
		)
		if rows.Scan(&sk, &kind, &cat, &curVer, &tgtVer, &tgtDigest, &rawReason, &imageRef, &labelsJSON, &hostName, &appName, &svcName) != nil {
			continue
		}
		if ignore.Matches(ignoreRules[sk], kind, tgtDigest, tgtVer) {
			continue
		}
		activePending[sk] = struct{}{}
		fp := notifyTargetFingerprint(kind, tgtVer, tgtDigest)
		if st, exists := s.notifyBackoff[sk]; exists {
			if st.targetFingerprint != fp {
				delete(s.notifyBackoff, sk)
			} else if now.Before(st.nextRetryAt) {
				continue
			}
		}
		reasonCode, dbName, roleKind, _ := resolveServiceRoleAndLinks(svcName, imageRef, labelsJSON, rawReason, rules.RepoLink{})
		normCat, normReason, _ := normalizeStoredFindingRisk(true, cat, reasonCode, dbName, "", curVer, tgtVer)
		items = append(items, i18n.NotifyItem{
			HostName:       hostName,
			AppName:        appName,
			ServiceName:    svcName,
			Category:       normCat,
			CurrentVersion: curVer,
			TargetVersion:  tgtVer,
			Reason:         normReason,
			DatabaseName:   dbName,
			RoleKind:       roleKind,
		})
		keys = append(keys, sk)
		fps = append(fps, fp)
		sentTargets = append(sentTargets, sentTarget{key: sk, tgtDigest: tgtDigest, tgtVer: tgtVer})
	}
	rows.Close()

	for sk := range s.notifyBackoff {
		if _, ok := activePending[sk]; !ok {
			delete(s.notifyBackoff, sk)
		}
	}

	if len(items) == 0 {
		return
	}
	if err := s.ntf.SendUpdates(ctx, items); err != nil {
		if errors.Is(err, notify.ErrQuietHours) || errors.Is(err, notify.ErrNoChannel) {
			return
		}
		s.recordNotifyFailureLocked(keys, fps, now)
		if s.log != nil {
			s.log.Warn("补发待推送更新通知失败", "err", err)
		}
		return
	}
	s.clearNotifyBackoffLocked(keys)
	nowUnix := now.Unix()
	fCtx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	for _, st := range sentTargets {
		_, _ = s.st.DB.ExecContext(fCtx, `
			UPDATE finding SET notified_at=?
			WHERE service_key=? AND notified_at IS NULL
			  AND COALESCE(target_digest,'')=? AND COALESCE(target_version,'')=?`,
			nowUnix, st.key, st.tgtDigest, st.tgtVer,
		)
	}
	cancel()
}

// StartScheduler 启动后台周期检查协程。
func (s *Service) StartScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !s.CurrentProgress().Running {
					s.FlushPendingNotifications(ctx)
				}
				cfg := s.ntf.LoadConfig(ctx)
				if cfg.CheckIntervalHours <= 0 {
					continue
				}
				var lastStart int64
				if err := s.st.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(started_at),0) FROM check_run`).Scan(&lastStart); err != nil {
					continue
				}
				if time.Since(time.Unix(lastStart, 0)) >= time.Duration(cfg.CheckIntervalHours)*time.Hour {
					s.Trigger("schedule", "", false)
				}
			}
		}
	}()
}
