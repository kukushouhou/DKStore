// Package ignore 管理“仅忽略当前版本”、“锁定版本号前缀”与“永久忽略”规则（实施文档 §7 / 附录 D.3）。
package ignore

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/store"
)

const (
	ModeAll         = "all"
	ModeThisVersion = "this_version"
	ModePrefix      = "prefix"
	ModeForever     = "forever"
)

// Rule 表示一条更新提醒策略与已忽略特定版本规则。
type Rule struct {
	ID           int64    `json:"id"`
	ServiceKey   string   `json:"serviceKey"`
	Mode         string   `json:"mode"` // this_version | prefix | forever
	Prefix       string   `json:"prefix,omitempty"`
	TargetDigest string   `json:"targetDigest,omitempty"`
	TargetTag    string   `json:"targetTag,omitempty"`
	IgnoredTags  []string `json:"ignoredTags,omitempty"`
	Note         string   `json:"note,omitempty"`
	CreatedAt    int64    `json:"createdAt"`
}

// PolicyMode 返回容器当前的长期提醒策略（all | prefix | forever）。
func (r Rule) PolicyMode() string {
	if r.Mode == ModeForever {
		return ModeForever
	}
	if r.Prefix != "" {
		return ModePrefix
	}
	return ModeAll
}

// HasIgnoredVersion 判断指定版本标签是否命中已忽略的特定版本集合。
func (r Rule) HasIgnoredVersion(ver string) bool {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return false
	}
	for _, it := range r.IgnoredTags {
		if SameVersionTag(it, ver) {
			return true
		}
	}
	if r.TargetTag != "" && SameVersionTag(r.TargetTag, ver) {
		return true
	}
	return false
}

// SetOptions 是设置忽略或版本前缀锁定规则的参数。
type SetOptions struct {
	ServiceKeys  []string `json:"serviceKeys"`
	Mode         string   `json:"mode"`
	Prefix       string   `json:"prefix,omitempty"`
	TargetTag    string   `json:"targetTag,omitempty"`
	TargetDigest string   `json:"targetDigest,omitempty"`
	Note         string   `json:"note,omitempty"`
}

// Service 提供忽略规则的增删改查与匹配。
type Service struct {
	st *store.Store
}

// New 创建忽略服务。
func New(st *store.Store) *Service {
	return &Service{st: st}
}

// Set 为一组 serviceKey 设置忽略规则（兼容旧签名）。
func (s *Service) Set(ctx context.Context, serviceKeys []string, mode, note string) error {
	return s.SetWithOptions(ctx, SetOptions{
		ServiceKeys: serviceKeys,
		Mode:        mode,
		Note:        note,
	})
}

// PolicyEntry 表示单个服务的长期提醒策略配置项（all | prefix | forever）。
type PolicyEntry struct {
	ServiceKey string `json:"serviceKey"`
	Mode       string `json:"mode"` // all | prefix | forever
	Prefix     string `json:"prefix,omitempty"`
	Note       string `json:"note,omitempty"`
}

func cleanServiceKeys(keys []string) []string {
	var out []string
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k = strings.TrimSpace(k); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func decodeIgnoredTags(rawJSON, legacyTargetTag string) []string {
	var raw []string
	if strings.TrimSpace(rawJSON) != "" {
		_ = json.Unmarshal([]byte(rawJSON), &raw)
	}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || strings.Contains(v, " ") {
			return
		}
		for _, exist := range out {
			if SameVersionTag(exist, v) {
				return
			}
		}
		out = append(out, v)
	}
	for _, item := range raw {
		add(item)
	}
	if legacy := unwrapConcreteTag(legacyTargetTag); legacy != "" {
		add(legacy)
	}
	return out
}

func encodeIgnoredTags(tags []string) (string, string) {
	clean := decodeIgnoredTags("", "")
	for _, t := range tags {
		v := unwrapConcreteTag(t)
		if v == "" {
			continue
		}
		dup := false
		for _, ex := range clean {
			if SameVersionTag(ex, v) {
				dup = true
				break
			}
		}
		if !dup {
			clean = append(clean, v)
		}
	}
	if len(clean) == 0 {
		return "", ""
	}
	b, _ := json.Marshal(clean)
	return string(b), clean[0]
}

func loadRuleTx(ctx context.Context, tx *sql.Tx, sk string) (Rule, bool) {
	var r Rule
	var tagsJSON string
	err := tx.QueryRowContext(ctx, `
		SELECT id, service_key, mode, COALESCE(prefix,''), COALESCE(target_digest,''), COALESCE(target_tag,''), COALESCE(ignored_tags_json,''), COALESCE(note,''), created_at
		FROM ignore_rule WHERE service_key=?`, sk).Scan(
		&r.ID, &r.ServiceKey, &r.Mode, &r.Prefix, &r.TargetDigest, &r.TargetTag, &tagsJSON, &r.Note, &r.CreatedAt,
	)
	if err != nil {
		// NOTE: 本机 SQLite 事务内读单行规则保持简洁返回 false，不额外向上层 4 处调用透传非 ErrNoRows 错误分支。
		return Rule{}, false
	}
	r.IgnoredTags = decodeIgnoredTags(tagsJSON, r.TargetTag)
	if len(r.IgnoredTags) > 0 && r.TargetTag == "" {
		r.TargetTag = r.IgnoredTags[0]
	}
	return r, true
}

func saveOrDeleteRuleTx(ctx context.Context, tx *sql.Tx, sk, mode, prefix, targetDigest string, ignoredTags []string, note string, now int64) error {
	tagsJSON, firstTag := encodeIgnoredTags(ignoredTags)
	targetDigest = strings.TrimSpace(targetDigest)
	prefix = strings.TrimSpace(prefix)

	effectiveMode := mode
	switch {
	case mode == ModeForever:
		effectiveMode = ModeForever
		prefix = ""
	case prefix != "":
		effectiveMode = ModePrefix
	case tagsJSON != "" || targetDigest != "":
		effectiveMode = ModeThisVersion
	default:
		_, err := tx.ExecContext(ctx, `DELETE FROM ignore_rule WHERE service_key=?`, sk)
		return err
	}

	_, err := tx.ExecContext(ctx, `
		INSERT INTO ignore_rule(service_key, mode, prefix, target_digest, target_tag, ignored_tags_json, note, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_key) DO UPDATE SET
			mode=excluded.mode,
			prefix=excluded.prefix,
			target_digest=excluded.target_digest,
			target_tag=excluded.target_tag,
			ignored_tags_json=excluded.ignored_tags_json,
			note=excluded.note,
			created_at=excluded.created_at`,
		sk, effectiveMode, prefix, targetDigest, firstTag, tagsJSON, note, now,
	)
	return err
}

type normPolicyEntry struct {
	sk     string
	mode   string
	prefix string
	note   string
}

func validateAndNormalizePolicies(entries []PolicyEntry) ([]normPolicyEntry, error) {
	cleaned := make([]normPolicyEntry, 0, len(entries))
	for _, e := range entries {
		sk := strings.TrimSpace(e.ServiceKey)
		if sk == "" {
			continue
		}
		m := strings.ToLower(strings.TrimSpace(e.Mode))
		if m == "" {
			m = ModeAll
		}
		if m != ModeAll && m != ModePrefix && m != ModeForever {
			return nil, i18n.NewEngineError(i18n.MsgIgnoreInvalidMode)
		}
		normPref := ""
		if m == ModePrefix {
			var ok bool
			normPref, ok = normalizeNumericPrefix(e.Prefix)
			if !ok {
				return nil, i18n.NewEngineError(i18n.MsgIgnoreInvalidMode)
			}
		}
		cleaned = append(cleaned, normPolicyEntry{sk: sk, mode: m, prefix: normPref, note: strings.TrimSpace(e.Note)})
	}
	return cleaned, nil
}

// ValidatePoliciesBatch 校验一组长期提醒策略参数是否合法（与 SetPoliciesBatch 口径完全一致）。
func ValidatePoliciesBatch(entries []PolicyEntry) error {
	_, err := validateAndNormalizePolicies(entries)
	return err
}

// SetPoliciesBatch 在单事务内批量更新多个服务的长期提醒策略（all | prefix | forever），保留各服务已忽略的特定版本集合。
func (s *Service) SetPoliciesBatch(ctx context.Context, entries []PolicyEntry) error {
	if len(entries) == 0 {
		return nil
	}
	cleaned, err := validateAndNormalizePolicies(entries)
	if err != nil {
		return err
	}
	if len(cleaned) == 0 {
		return nil
	}

	now := time.Now().Unix()
	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, it := range cleaned {
		prev, _ := loadRuleTx(ctx, tx, it.sk)
		finalNote := prev.Note
		if it.note != "" {
			finalNote = it.note
		}
		if err := saveOrDeleteRuleTx(ctx, tx, it.sk, it.mode, it.prefix, prev.TargetDigest, prev.IgnoredTags, finalNote, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetPolicy 设置一组服务的长期提醒策略（all | prefix | forever），保留已忽略的特定版本。
func (s *Service) SetPolicy(ctx context.Context, serviceKeys []string, mode, prefix, note string) error {
	cleanKeys := cleanServiceKeys(serviceKeys)
	if len(cleanKeys) == 0 {
		return i18n.NewEngineError(i18n.MsgIgnoreNoService)
	}
	entries := make([]PolicyEntry, 0, len(cleanKeys))
	for _, sk := range cleanKeys {
		entries = append(entries, PolicyEntry{ServiceKey: sk, Mode: mode, Prefix: prefix, Note: note})
	}
	return s.SetPoliciesBatch(ctx, entries)
}

// AddIgnoredVersion 为一组服务追加忽略特定版本标签（或纯摘要），完整保留原有的版本号前缀锁定或永久静音设置。
func (s *Service) AddIgnoredVersion(ctx context.Context, serviceKeys []string, targetTag, targetDigest, note string) error {
	cleanKeys := cleanServiceKeys(serviceKeys)
	if len(cleanKeys) == 0 {
		return i18n.NewEngineError(i18n.MsgIgnoreNoService)
	}

	now := time.Now().Unix()
	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, sk := range cleanKeys {
		prev, _ := loadRuleTx(ctx, tx, sk)
		tDigest := strings.TrimSpace(targetDigest)
		tTag := unwrapConcreteTag(targetTag)

		var fKind, fDigest, fCurVer, fCurResolved, fVer, fResolved string
		_ = tx.QueryRowContext(ctx, `
			SELECT COALESCE(kind,''), COALESCE(target_digest,''), COALESCE(current_version,''), COALESCE(current_resolved_tag,''), COALESCE(target_version,''), COALESCE(target_resolved_tag,'')
			FROM finding WHERE service_key=?`, sk).Scan(&fKind, &fDigest, &fCurVer, &fCurResolved, &fVer, &fResolved)

		// 同版本号重新发布（digest_update 且目标版本与当前运行版本相同）：仅按本次 targetDigest 忽略这一版构建，不将当前运行版本号写入 IgnoredTags
		// 若调用方显式指定了与当前运行版本不同的 tTag，不得因 finding 恰好是同版本 digest_update 而丢弃 tTag。
		isSameVerRebuild := fKind == "digest_update" && ((tTag != "" && ((fCurVer != "" && SameVersionTag(tTag, fCurVer)) || (fCurResolved != "" && SameVersionTag(tTag, fCurResolved)))) ||
			(tTag == "" && ((fVer != "" && fCurVer != "" && SameVersionTag(fVer, fCurVer)) || (fResolved != "" && fCurResolved != "" && SameVersionTag(fResolved, fCurResolved)))))
		if isSameVerRebuild {
			tTag = ""
			if tDigest == "" {
				tDigest = strings.TrimSpace(fDigest)
			}
		} else if tTag == "" && tDigest == "" {
			if fResolved != "" {
				tTag = unwrapConcreteTag(fResolved)
			} else if fKind == "version_update" {
				tTag = unwrapConcreteTag(fVer)
			} else if inner := unwrapInnerConcrete(fVer); inner != "" {
				tTag = inner
			}
			if tTag == "" {
				tDigest = strings.TrimSpace(fDigest)
			}
		}

		nextTags := append([]string(nil), prev.IgnoredTags...)
		nextDigest := prev.TargetDigest
		if tTag != "" {
			nextTags = append(nextTags, tTag)
			// 按具体版本标签忽略时不同时写入 TargetDigest，避免取消忽略该标签后旧摘要残留继续屏蔽更新
		} else if tDigest != "" {
			nextDigest = tDigest
		}
		nextNote := prev.Note
		if strings.TrimSpace(note) != "" {
			nextNote = strings.TrimSpace(note)
		}
		keepMode := prev.PolicyMode()
		if err := saveOrDeleteRuleTx(ctx, tx, sk, keepMode, prev.Prefix, nextDigest, nextTags, nextNote, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RemoveIgnoredVersion 从指定服务中移除单个已忽略的版本标签，保留长期提醒策略及其他已忽略版本。
func (s *Service) RemoveIgnoredVersion(ctx context.Context, serviceKey, tag string) error {
	sk := strings.TrimSpace(serviceKey)
	tag = strings.TrimSpace(tag)
	if sk == "" || tag == "" {
		return nil
	}
	now := time.Now().Unix()
	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	prev, ok := loadRuleTx(ctx, tx, sk)
	if !ok {
		return nil
	}
	var kept []string
	removed := false
	for _, it := range prev.IgnoredTags {
		if SameVersionTag(it, tag) {
			removed = true
			continue
		}
		kept = append(kept, it)
	}
	nextDigest := prev.TargetDigest
	if removed && len(kept) == 0 {
		// 同步清理旧版残留的并发 target_digest，避免取消最后一个已忽略标签后仍被旧摘要屏蔽
		nextDigest = ""
	}
	if err := saveOrDeleteRuleTx(ctx, tx, sk, prev.PolicyMode(), prev.Prefix, nextDigest, kept, prev.Note, now); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearIgnoredVersions 清空指定服务全部已忽略的特定版本与摘要，完整保留版本号前缀锁定或永久静音设置。
func (s *Service) ClearIgnoredVersions(ctx context.Context, serviceKey string) error {
	sk := strings.TrimSpace(serviceKey)
	if sk == "" {
		return nil
	}
	now := time.Now().Unix()
	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	prev, ok := loadRuleTx(ctx, tx, sk)
	if !ok {
		return nil
	}
	if err := saveOrDeleteRuleTx(ctx, tx, sk, prev.PolicyMode(), prev.Prefix, "", nil, prev.Note, now); err != nil {
		return err
	}
	return tx.Commit()
}

// SetWithOptions 为一组 serviceKey 设置忽略或版本前缀锁定规则。
// - mode == "this_version"：追加忽略特定版本，保留原有前缀锁定；
// - mode == "all" | "prefix" | "forever"：更新长期提醒策略，保留已忽略的特定版本集合。
func (s *Service) SetWithOptions(ctx context.Context, opt SetOptions) error {
	cleanKeys := cleanServiceKeys(opt.ServiceKeys)
	if len(cleanKeys) == 0 {
		return i18n.NewEngineError(i18n.MsgIgnoreNoService)
	}
	switch opt.Mode {
	case ModeThisVersion:
		return s.AddIgnoredVersion(ctx, cleanKeys, opt.TargetTag, opt.TargetDigest, opt.Note)
	case ModeAll, ModePrefix, ModeForever:
		return s.SetPolicy(ctx, cleanKeys, opt.Mode, opt.Prefix, opt.Note)
	default:
		return i18n.NewEngineError(i18n.MsgIgnoreInvalidMode)
	}
}

// Remove 取消指定 serviceKey 的全部忽略规则（恢复提醒）。
func (s *Service) Remove(ctx context.Context, serviceKey string) error {
	_, err := s.st.DB.ExecContext(ctx, `DELETE FROM ignore_rule WHERE service_key=?`, serviceKey)
	return err
}

// RemoveByApp 取消某个 App 下所有 Service 的忽略规则。
func (s *Service) RemoveByApp(ctx context.Context, appKey string) error {
	_, err := s.st.DB.ExecContext(ctx, `
		DELETE FROM ignore_rule WHERE service_key IN (
			SELECT key FROM service WHERE app_key=?
		)`, appKey)
	return err
}

// ListAll 返回全部忽略规则（按 serviceKey 索引）。
func (s *Service) ListAll(ctx context.Context) (map[string]Rule, error) {
	rows, err := s.st.DB.QueryContext(ctx, `
		SELECT id, service_key, mode, COALESCE(prefix,''), COALESCE(target_digest,''), COALESCE(target_tag,''), COALESCE(ignored_tags_json,''), COALESCE(note,''), created_at
		FROM ignore_rule`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]Rule)
	for rows.Next() {
		var r Rule
		var tagsJSON string
		if err := rows.Scan(&r.ID, &r.ServiceKey, &r.Mode, &r.Prefix, &r.TargetDigest, &r.TargetTag, &tagsJSON, &r.Note, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.IgnoredTags = decodeIgnoredTags(tagsJSON, r.TargetTag)
		if len(r.IgnoredTags) > 0 && r.TargetTag == "" {
			r.TargetTag = r.IgnoredTags[0]
		}
		out[r.ServiceKey] = r
	}
	return out, rows.Err()
}

// Matches 判断一条规则是否对当前检测到的 (findingKind, targetDigest, targetVersion) 生效（返回 true 表示过滤/抑制提醒）。
func Matches(r Rule, findingKind, targetDigest, targetVersion string) bool {
	if r.ServiceKey == "" {
		return false
	}
	if r.Mode == ModeForever {
		return true
	}
	if r.Prefix != "" {
		if normPref, ok := normalizeNumericPrefix(r.Prefix); ok {
			tvCore, tvOK := extractNumericCore(targetVersion)
			if !tvOK {
				if findingKind != "digest_update" {
					return true
				}
			} else if tvCore != normPref && !strings.HasPrefix(tvCore, normPref+".") {
				return true
			}
		}
	}
	if targetVersion != "" && r.HasIgnoredVersion(targetVersion) {
		return true
	}
	if r.TargetDigest != "" && targetDigest != "" && r.TargetDigest == targetDigest {
		return true
	}
	return false
}

func unwrapInnerConcrete(raw string) string {
	s := strings.TrimSpace(raw)
	if _, rest, ok := strings.Cut(s, " ("); ok && strings.HasSuffix(rest, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if inner != "" && !isShortHexHash(inner) && !strings.Contains(inner, " ") {
			return inner
		}
	}
	return ""
}

func unwrapConcreteTag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if inner := unwrapInnerConcrete(s); inner != "" {
		return inner
	}
	if strings.Contains(s, " ") {
		return ""
	}
	return s
}

func unwrapVersionToken(raw string) string {
	s := strings.TrimSpace(raw)
	if base, rest, ok := strings.Cut(s, " ("); ok && strings.HasSuffix(rest, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if inner != "" && !isShortHexHash(inner) {
			return inner
		}
		return strings.TrimSpace(base)
	}
	return s
}

func isShortHexHash(s string) bool {
	if len(s) != 6 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// SameVersionTag 判断两个版本标签是否指代同一具体版本（兼容 v 前缀及展示后缀）。
func SameVersionTag(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return true
	}
	ua := unwrapVersionToken(a)
	ub := unwrapVersionToken(b)
	if ua != "" && ua == ub {
		return true
	}
	av := strings.TrimPrefix(strings.TrimPrefix(ua, "v"), "V")
	bv := strings.TrimPrefix(strings.TrimPrefix(ub, "v"), "V")
	return av != "" && av == bv
}

func normalizeNumericPrefix(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	s = strings.Trim(s, ".")
	if s == "" {
		return "", false
	}
	parts := strings.Split(s, ".")
	norm := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			return "", false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return "", false
		}
		norm = append(norm, strconv.Itoa(n))
	}
	return strings.Join(norm, "."), true
}

func extractNumericCore(targetVersion string) (string, bool) {
	s := strings.TrimSpace(targetVersion)
	if base, rest, ok := strings.Cut(s, " ("); ok && strings.HasSuffix(rest, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if inner != "" && !isShortHexHash(inner) {
			if normInner, okInner := cleanAndNormalizeCore(inner); okInner {
				return normInner, true
			}
		}
		s = strings.TrimSpace(base)
	}
	return cleanAndNormalizeCore(s)
}

func cleanAndNormalizeCore(s string) (string, bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "@republished")
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if idx := strings.IndexAny(s, "-+_"); idx >= 0 {
		s = s[:idx]
	}
	// 兼容 LinuxServer 等镜像的 .ls123 构建号后缀（如 1.2.3.ls45 -> 1.2.3）
	if lsIdx := strings.Index(strings.ToLower(s), ".ls"); lsIdx > 0 {
		rest := s[lsIdx+3:]
		allDigits := len(rest) > 0
		for i := 0; i < len(rest); i++ {
			if rest[i] < '0' || rest[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			s = s[:lsIdx]
		}
	}
	return normalizeNumericPrefix(s)
}
