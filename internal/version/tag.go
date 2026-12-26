package version

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/kukushouhou/DKStore/rules"
)

// Scheme 表示版本编号规则类别。
type Scheme string

const (
	SchemeUnknown Scheme = "unknown"
	SchemeSemVer  Scheme = "semver"
	SchemeCalVer  Scheme = "calver"
)

// ParsedTag 是对镜像标签的结构化解析结果（实施文档 §5.2 / §5.6 / 附录 D.1）。
type ParsedTag struct {
	Raw        string
	Scheme     Scheme
	HasVPrefix bool
	Segments   []int  // 任意 N 段点分数字版本号，如 [2]、[16,4]、[8,3,2]、[131,0,6778,85]
	Major      int    // 第 1 段（向后兼容）
	Minor      int    // 第 2 段（向后兼容）
	Patch      int    // 第 3 段（向后兼容）
	Build      int    // 如 linuxserver 的 -ls123
	Precision  int    // len(Segments)：1="8", 2="8.0", 3="8.0.40", 4="131.0.6778.85"
	Variant    string // 归一化的非预发布变体后缀，如 "alpine"、"alpine3.20"、"slim-rootless"，不含前置 "-"
	Prerelease bool   // 是否包含 alpha/beta/rc 等预发布标记
	PreStage   int    // 预发布阶段权重：1=dev/nightly/canary/snapshot/test, 2=alpha/preview, 3=beta, 4=rc
	PreNums    []int  // 预发布序号段，如 beta.1 -> [1], rc2 -> [2], beta.1.2 -> [1,2]
}

var (
	// linuxserver 格式：支持任意 >=2 段数字版本带 [.-]ls123，如 1.2.3-ls45、v131.0.6778.85-ls12、2024.10.1-ls12
	reLinuxServer = regexp.MustCompile(`^(?i)(v)?(\d+(?:\.\d+)+)[.-]ls(\d+)$`)
	// 通用 N 段数字版本前缀：v?N(.N)*(-suffix)?
	reVersion = regexp.MustCompile(`^(?i)(v)?(\d+(?:\.\d+)*)(?:[-+_](.+))?$`)
)

func parseNumericSegments(dotStr string) ([]int, bool) {
	parts := strings.Split(dotStr, ".")
	if len(parts) == 0 {
		return nil, false
	}
	segs := make([]int, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		segs = append(segs, n)
	}
	return segs, true
}

func populateLegacyFields(pt *ParsedTag) {
	pt.Precision = len(pt.Segments)
	if len(pt.Segments) >= 1 {
		pt.Major = pt.Segments[0]
	}
	if len(pt.Segments) >= 2 {
		pt.Minor = pt.Segments[1]
	}
	if len(pt.Segments) >= 3 {
		pt.Patch = pt.Segments[2]
	}
}

func segmentsOf(t ParsedTag) []int {
	if len(t.Segments) > 0 {
		return t.Segments
	}
	switch {
	case t.Precision >= 3:
		return []int{t.Major, t.Minor, t.Patch}
	case t.Precision == 2:
		return []int{t.Major, t.Minor}
	case t.Precision == 1:
		return []int{t.Major}
	default:
		return nil
	}
}

// ParseTag 解析标签字符串，支持任意多段数字版本号（1..N 段）及 -ls 构建号。
func ParseTag(tag string) ParsedTag {
	raw := strings.TrimSpace(tag)
	if raw == "" {
		return ParsedTag{Raw: raw, Scheme: SchemeUnknown}
	}
	if rules.Default().IsRollingTag(raw) {
		return ParsedTag{Raw: raw, Scheme: SchemeUnknown}
	}

	if m := reLinuxServer.FindStringSubmatch(raw); m != nil {
		segs, ok := parseNumericSegments(m[2])
		bld, bErr := strconv.Atoi(m[3])
		if ok && bErr == nil {
			pt := ParsedTag{
				Raw:        raw,
				Scheme:     SchemeSemVer,
				HasVPrefix: m[1] != "",
				Segments:   segs,
				Build:      bld,
				Variant:    "ls",
			}
			populateLegacyFields(&pt)
			if pt.Precision >= 2 && isCalVer(pt.Major, pt.Minor) {
				pt.Scheme = SchemeCalVer
			}
			return pt
		}
	}

	m := reVersion.FindStringSubmatch(raw)
	if m == nil {
		return ParsedTag{Raw: raw, Scheme: SchemeUnknown}
	}
	segs, ok := parseNumericSegments(m[2])
	if !ok {
		return ParsedTag{Raw: raw, Scheme: SchemeUnknown}
	}
	// 单纯一个超大整数（如日期戳 20241001、20261110-3 或短 git sha 纯数字）不当作 SemVer 主版本，保留给别名标签逻辑处理
	if len(segs) == 1 && segs[0] > 1000 {
		return ParsedTag{Raw: raw, Scheme: SchemeUnknown}
	}

	suffix := strings.ToLower(m[3])
	prerelease, preStage, preNums, variant := classifySuffix(suffix)

	pt := ParsedTag{
		Raw:        raw,
		Scheme:     SchemeSemVer,
		HasVPrefix: m[1] != "",
		Segments:   segs,
		Variant:    variant,
		Prerelease: prerelease,
		PreStage:   preStage,
		PreNums:    preNums,
	}
	populateLegacyFields(&pt)
	if pt.Precision >= 2 && isCalVer(pt.Major, pt.Minor) {
		pt.Scheme = SchemeCalVer
	}
	return pt
}

func isCalVer(major, minor int) bool {
	return major >= 2015 && major <= 2099 && minor >= 1 && minor <= 12
}

var (
	rePrereleasePart = regexp.MustCompile(`^(?i)(alpha|beta|rc|dev|preview|snapshot|nightly|canary|test)(?:[.]?(\d+(?:\.\d+)*))?$`)
	rePureDigits     = regexp.MustCompile(`^\d+(?:\.\d+)*$`)
	reNightlyChannel = regexp.MustCompile(`^(?i)(alpha|beta|rc|dev|devel|develop|next|preview|snapshot|nightly|canary|edge|testing)\d*$`)
	rePinnedFlavor   = regexp.MustCompile(`(?i)(?:^|[-_])(alpine|debian|ubuntu|oracle|ubi|centos|rocky|alma|fedora|openssl)[-_.]?\d+(?:\.\d+)*`)
)

// HasFlavorVersionPin 判断变体后缀是否显式锁定了基础发行版或运行时版本号（如 alpine3.20、debian12、ubuntu22.04）。
func HasFlavorVersionPin(variant string) bool {
	v := strings.TrimSpace(variant)
	if v == "" {
		return false
	}
	return rePinnedFlavor.MatchString(v)
}

func prereleaseStageWeight(kw string) int {
	switch strings.ToLower(kw) {
	case "rc":
		return 4
	case "beta":
		return 3
	case "alpha", "preview":
		return 2
	default:
		return 1
	}
}

func classifySuffix(suffix string) (prerelease bool, preStage int, preNums []int, variant string) {
	if suffix == "" {
		return false, 0, nil, ""
	}
	parts := strings.FieldsFunc(suffix, func(r rune) bool {
		return r == '-' || r == '_'
	})
	var rem []string
	for i := 0; i < len(parts); i++ {
		tok := parts[i]
		if !prerelease {
			if pm := rePrereleasePart.FindStringSubmatch(tok); pm != nil {
				prerelease = true
				preStage = prereleaseStageWeight(pm[1])
				numStr := pm[2]
				if numStr == "" && i+1 < len(parts) && rePureDigits.MatchString(parts[i+1]) {
					numStr = parts[i+1]
					i++
				}
				if numStr != "" {
					if nums, ok := parseNumericSegments(numStr); ok {
						preNums = nums
					}
				}
				continue
			}
		}
		rem = append(rem, tok)
	}
	return prerelease, preStage, preNums, strings.Join(rem, "-")
}

// ExtractPrereleaseChannel 判断非数字版本标签是否属于预发布滚动通道（如 beta、rc、next、nightly、beta-slim），
// 并拆出基础通道名与剩余变体后缀。
func ExtractPrereleaseChannel(raw string) (channel, variant string, ok bool) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || s == "latest" || s == "stable" || s == "release" || s == "prod" || s == "production" || s == "main" || s == "master" {
		return "", "", false
	}
	if ParseTag(s).Scheme != SchemeUnknown {
		return "", "", false
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '-' || r == '_'
	})
	if len(parts) == 0 || !reNightlyChannel.MatchString(parts[0]) {
		return "", "", false
	}
	// 排除带 git commit 短哈希（如 dev-8a3f1c2 / nightly-20261101）的非纯通道标签，保留给别名逻辑
	for _, p := range parts[1:] {
		if len(p) >= 6 && containsDigit(p) && !strings.HasPrefix(p, "alpine") && !strings.HasPrefix(p, "debian") && !strings.HasPrefix(p, "ubuntu") && !strings.HasPrefix(p, "openssl") {
			return "", "", false
		}
	}
	return parts[0], strings.Join(parts[1:], "-"), true
}

// IsPrereleaseChannelTag 判断标签是否为纯通道式预发布标签（如 beta / rc / next / nightly / beta-slim）。
func IsPrereleaseChannelTag(raw string) bool {
	_, _, ok := ExtractPrereleaseChannel(raw)
	return ok
}

// IsPrimaryPrereleaseChannel 判断是否为适合在默认预发布列表中置顶展示的主预发布通道（alpha / beta / rc / preview）。
func IsPrimaryPrereleaseChannel(raw string) (variant string, ok bool) {
	ch, v, matched := ExtractPrereleaseChannel(raw)
	if !matched {
		return "", false
	}
	switch ch {
	case "alpha", "beta", "rc", "preview":
		return v, true
	default:
		return "", false
	}
}

// IsPrereleaseAny 判断任意镜像标签（无论是 3.0.0-beta.1 数字预发布还是 :beta / :nightly 通道标签）是否属于预发布属性。
func IsPrereleaseAny(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	pt := ParseTag(s)
	if pt.Scheme != SchemeUnknown {
		return pt.Prerelease
	}
	return IsPrereleaseChannelTag(s)
}

// CoreVersion 返回不带 v 前缀和变体后缀的核心点分数字版本号，用于界面对比展示与前缀匹配。
func (t ParsedTag) CoreVersion() string {
	segs := segmentsOf(t)
	if len(segs) == 0 {
		return ""
	}
	parts := make([]string, len(segs))
	for i, n := range segs {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ".")
}

// Compare 逐段比较两个已解析版本的大小：a < b 返回 -1，a == b 返回 0，a > b 返回 1。
// 当核心数字段与构建号均相同时，正式版大于同版本预发布版（3.0.0 > 3.0.0-rc.1 > 3.0.0-beta.2 > 3.0.0-beta.1 > 3.0.0-alpha.1）。
func Compare(a, b ParsedTag) int {
	sa := segmentsOf(a)
	sb := segmentsOf(b)
	maxLen := len(sa)
	if len(sb) > maxLen {
		maxLen = len(sb)
	}
	for i := 0; i < maxLen; i++ {
		va, vb := 0, 0
		if i < len(sa) {
			va = sa[i]
		}
		if i < len(sb) {
			vb = sb[i]
		}
		if va != vb {
			return cmpInt(va, vb)
		}
	}
	if a.Build != b.Build {
		return cmpInt(a.Build, b.Build)
	}
	if a.Prerelease != b.Prerelease {
		if !a.Prerelease {
			return 1
		}
		return -1
	}
	if a.Prerelease && b.Prerelease {
		if a.PreStage != b.PreStage {
			return cmpInt(a.PreStage, b.PreStage)
		}
		pMax := len(a.PreNums)
		if len(b.PreNums) > pMax {
			pMax = len(b.PreNums)
		}
		for i := 0; i < pMax; i++ {
			pa, pb := 0, 0
			if i < len(a.PreNums) {
				pa = a.PreNums[i]
			}
			if i < len(b.PreNums) {
				pb = b.PreNums[i]
			}
			if pa != pb {
				return cmpInt(pa, pb)
			}
		}
	}
	return 0
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// MatchesPrefix 判断已解析标签的前导数字段是否精确等于 prefix 的点分数字段（如 131.0.6778.108 匹配 "131"、"131.0"、"131.0.6778"）。
func MatchesPrefix(tag ParsedTag, prefix string) bool {
	if tag.Scheme == SchemeUnknown {
		return false
	}
	p := strings.TrimSpace(prefix)
	if strings.HasPrefix(p, "v") || strings.HasPrefix(p, "V") {
		p = p[1:]
	}
	p = strings.Trim(p, ".")
	if p == "" {
		return false
	}
	pSegs, ok := parseNumericSegments(p)
	if !ok {
		return false
	}
	tSegs := segmentsOf(tag)
	if len(pSegs) > len(tSegs) {
		return false
	}
	for i := range pSegs {
		if tSegs[i] != pSegs[i] {
			return false
		}
	}
	return true
}

// CompatibleCandidate 判断 candidate 标签是否可作为 current 标签的升级候选：
// 必须同 Scheme、同 Variant、同 Precision，且当 current 不是预发布时排除预发布。
func CompatibleCandidate(current, candidate ParsedTag) bool {
	if current.Scheme == SchemeUnknown || candidate.Scheme != current.Scheme {
		return false
	}
	if len(segmentsOf(candidate)) != len(segmentsOf(current)) {
		return false
	}
	if candidate.Variant != current.Variant {
		return false
	}
	if !current.Prerelease && candidate.Prerelease {
		return false
	}
	return true
}

// SameSeries 判断 candidate 与 current 是否处于同一发行系列。
// seriesMode="minor" 时要求前两段（major.minor）相同；
// 默认要求第 1 段（major）相同，但当两端均为 SemVer 且主版本号均为 0（0.x 阶段）时要求第 2 段（minor）也相同。
func SameSeries(current, candidate ParsedTag, seriesMode string) bool {
	sa := segmentsOf(current)
	sb := segmentsOf(candidate)
	at := func(s []int, idx int) int {
		if idx < len(s) {
			return s[idx]
		}
		return 0
	}
	if seriesMode == "minor" {
		return at(sa, 0) == at(sb, 0) && at(sa, 1) == at(sb, 1)
	}
	if current.Scheme == SchemeSemVer && candidate.Scheme == SchemeSemVer && at(sa, 0) == 0 && at(sb, 0) == 0 {
		return at(sa, 1) == at(sb, 1)
	}
	return at(sa, 0) == at(sb, 0)
}

// SemVerDiffKind 表示候选版本相对当前版本的更新幅度档位。
type SemVerDiffKind string

const (
	DiffPatch SemVerDiffKind = "patch"
	DiffMinor SemVerDiffKind = "minor"
	DiffMajor SemVerDiffKind = "major"
)

// UpdateCandidates 记录同镜像下可用的最佳补丁、次版本与主版本候选标签。
type UpdateCandidates struct {
	Patch string `json:"patch,omitempty"`
	Minor string `json:"minor,omitempty"`
	Major string `json:"major,omitempty"`
}

// Count 返回非空候选档位的数量。
func (c UpdateCandidates) Count() int {
	n := 0
	if c.Patch != "" {
		n++
	}
	if c.Minor != "" {
		n++
	}
	if c.Major != "" {
		n++
	}
	return n
}

// DiffKind 计算兼容更高版本 candidate 相对 current 的更新幅度档位（patch / minor / major）。
// 若不兼容或未高于 current 则返回空字符串。
func DiffKind(current, candidate ParsedTag) SemVerDiffKind {
	if !CompatibleCandidate(current, candidate) || Compare(candidate, current) <= 0 {
		return ""
	}
	sa := segmentsOf(current)
	sb := segmentsOf(candidate)
	if len(sa) == 0 || len(sb) == 0 {
		return ""
	}
	if sa[0] != sb[0] {
		return DiffMajor
	}
	if len(sa) >= 2 && len(sb) >= 2 && sa[1] != sb[1] {
		return DiffMinor
	}
	return DiffPatch
}

// SelectUpdateCandidates 从候选标签名列表中分别挑出相对 currentTag 最高的补丁、次版本和主版本标签。
func SelectUpdateCandidates(currentTag string, candidateNames []string) UpdateCandidates {
	cur := ParseTag(currentTag)
	if cur.Scheme == SchemeUnknown || cur.Precision < 2 {
		return UpdateCandidates{}
	}
	var (
		bestPatch *ParsedTag
		bestMinor *ParsedTag
		bestMajor *ParsedTag
	)
	for _, raw := range candidateNames {
		cand := ParseTag(raw)
		switch DiffKind(cur, cand) {
		case DiffPatch:
			if bestPatch == nil || Compare(cand, *bestPatch) > 0 {
				cp := cand
				bestPatch = &cp
			}
		case DiffMinor:
			if bestMinor == nil || Compare(cand, *bestMinor) > 0 {
				cp := cand
				bestMinor = &cp
			}
		case DiffMajor:
			if bestMajor == nil || Compare(cand, *bestMajor) > 0 {
				cp := cand
				bestMajor = &cp
			}
		}
	}
	var out UpdateCandidates
	if bestPatch != nil {
		out.Patch = bestPatch.Raw
	}
	if bestMinor != nil {
		out.Minor = bestMinor.Raw
	}
	if bestMajor != nil {
		out.Major = bestMajor.Raw
	}
	return out
}

// SelectBestDisplayTag 从同一个 Digest 匹配到的多个标签中，选出最精细的标签用于展示（实施文档 §4.4 / §5.5 / 附录 D.1）。
// 优先选择非预发布的标准数字版本标签（Precision 最高、其次版本最高）；
// 若没有任何标准数字版本标签，则保留非滚动别名标签（如 20261110-3、build-512、sha-8a3f1c2），绝不丢弃真实版本别名。
func SelectBestDisplayTag(currentTag string, matchedTags []string) string {
	curTrim := strings.TrimSpace(currentTag)
	cur := ParseTag(curTrim)
	wantVariant := cur.Variant
	_, chVariant, isPreChannel := ExtractPrereleaseChannel(curTrim)
	if rules.Default().IsRollingTag(curTrim) {
		wantVariant = ""
	} else if isPreChannel {
		wantVariant = chVariant
	} else if cur.Scheme == SchemeUnknown && curTrim != "" {
		// 非数字且非 rolling/prerelease 通道的常见变体标签（如 alpine、slim），优先精确匹配同变体标准版本号（如 1.27.3-alpine）
		wantVariant = strings.ToLower(curTrim)
	}

	var best ParsedTag
	hasBest := false
	for _, raw := range matchedTags {
		if cur.Precision <= 2 && strings.EqualFold(strings.TrimSpace(raw), curTrim) {
			continue
		}
		pt := ParseTag(raw)
		if pt.Scheme == SchemeUnknown || pt.Prerelease || isArchOnlyAlias(pt.Variant) {
			continue
		}
		if cur.Scheme != SchemeUnknown && !MatchesPrefix(pt, cur.CoreVersion()) {
			continue
		}
		if cur.Scheme != SchemeUnknown && cur.Precision <= 2 && pt.Precision <= cur.Precision {
			continue
		}
		if pt.Variant != wantVariant && !(wantVariant == "" && pt.Variant == "ls") {
			continue
		}
		if !hasBest || betterDisplayTag(pt, best) {
			best = pt
			hasBest = true
		}
	}
	if hasBest {
		return best.Raw
	}

	// 若未命中同变体的标准数字版本，且当前是滚动标签、非预发布未知别名标签（如 lts/bookworm/alpine）或短系列浮动标签（如 :2 实际指向 2.1.2-alpine），放宽变体限制再尝试一次非预发布数字版本
	if rules.Default().IsRollingTag(curTrim) || (cur.Scheme == SchemeUnknown && !isPreChannel) || (cur.Scheme != SchemeUnknown && cur.Precision <= 2 && cur.Variant == "") {
		needPrefix := ""
		if cur.Scheme != SchemeUnknown {
			needPrefix = cur.CoreVersion()
		}
		for _, raw := range matchedTags {
			pt := ParseTag(raw)
			if pt.Scheme == SchemeUnknown || pt.Prerelease || isArchOnlyAlias(pt.Variant) {
				continue
			}
			if needPrefix != "" && (!MatchesPrefix(pt, needPrefix) || pt.Precision <= cur.Precision) {
				continue
			}
			if !hasBest || betterDisplayTag(pt, best) {
				best = pt
				hasBest = true
			}
		}
		if hasBest {
			return best.Raw
		}
	}

	// 若当前标签属于预发布通道/预发布版本（如 :beta / :beta-slim / :nightly），或滚动标签无任何正式版别名时，回退匹配预发布标准版本号（如 3.0.0-beta.1）
	if isPreChannel || cur.Prerelease || rules.Default().IsRollingTag(curTrim) {
		for _, raw := range matchedTags {
			if strings.EqualFold(strings.TrimSpace(raw), curTrim) {
				continue
			}
			pt := ParseTag(raw)
			if pt.Scheme == SchemeUnknown || !pt.Prerelease || isArchOnlyAlias(pt.Variant) {
				continue
			}
			if pt.Variant != wantVariant && !(wantVariant == "" && pt.Variant == "ls") {
				continue
			}
			if !hasBest || betterDisplayTag(pt, best) {
				best = pt
				hasBest = true
			}
		}
		if hasBest {
			return best.Raw
		}
	}

	// 非标准数字版本兜底：仅当当前标签自身不是结构化数字版本时，才挑选非滚动别名标签（如 20261110-3、build-512、sha-8a3f1c2）
	if cur.Scheme != SchemeUnknown {
		return ""
	}
	bestAlias := ""
	for _, raw := range matchedTags {
		t := strings.TrimSpace(raw)
		if t == "" || strings.EqualFold(t, curTrim) || rules.Default().IsRollingTag(t) || IsPrereleaseChannelTag(t) {
			continue
		}
		if bestAlias == "" || betterAliasTag(t, bestAlias) {
			bestAlias = t
		}
	}
	return bestAlias
}

func betterDisplayTag(a, b ParsedTag) bool {
	if a.Precision != b.Precision {
		return a.Precision > b.Precision
	}
	return Compare(a, b) > 0
}

func betterAliasTag(cand, cur string) bool {
	cArch, bArch := isArchOnlyAlias(cand), isArchOnlyAlias(cur)
	if cArch != bArch {
		return !cArch
	}
	cDigit, bDigit := containsDigit(cand), containsDigit(cur)
	if cDigit != bDigit {
		return cDigit
	}
	if len(cand) != len(cur) {
		return len(cand) > len(cur)
	}
	return cand > cur
}

func containsDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func isArchOnlyAlias(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "amd64", "x86_64", "arm64", "arm64v8", "aarch64", "armv7", "armhf", "386":
		return true
	default:
		return false
	}
}

func isShortHex6(s string) bool {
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

func shortDigestHex6(d string) string {
	s := strings.TrimSpace(d)
	if _, hexPart, ok := strings.Cut(s, ":"); ok {
		s = hexPart
	}
	if len(s) > 6 {
		return s[:6]
	}
	return s
}

// UnwrapDisplayVersion 从形如 "latest (v3.16.0)" 或 "2.6 (2.6.8)" 的展示文本中提取真实版本号（若括号内仅为 6 位短哈希则返回外层标签）。
func UnwrapDisplayVersion(display string) string {
	s := strings.TrimSpace(display)
	if base, rest, ok := strings.Cut(s, " ("); ok && strings.HasSuffix(rest, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if inner != "" && !isShortHex6(inner) {
			return inner
		}
		return strings.TrimSpace(base)
	}
	return s
}

// FormatTagVersionDisplay 将配置的更新标签（如 latest、main、2.6、8.4、17、2）与提取到的具体版本格式化为统一展示文案：
//   - 固定具体版本标签（如 0.5.112 -> 0.5.112）：直接输出 "0.5.112"，不重复套括号；
//   - 滚动/通道标签（如 latest 提取到 v3.16.0）：输出 "latest (v3.16.0)"，无具体版本时若有摘要则输出 "latest (d57da5)"；
//   - 系列浮动标签（如 2.6 提取到 2.6.8，8.4 提取到 8.4.13，2 提取到 2.1.2-alpine）：输出 "2.6 (2.6.8)" / "8.4 (8.4.13)" / "2 (2.1.2-alpine)"。
func FormatTagVersionDisplay(configuredTag, resolvedVer, fallbackDigest string) string {
	cfg := strings.TrimSpace(configuredTag)
	if cfg == "" {
		cfg = "latest"
	}
	res := strings.TrimSpace(resolvedVer)
	hash6 := shortDigestHex6(fallbackDigest)

	// 若传入的 resolvedVer 已经是 "cfg (inner)" 形态，拆出 inner 供升级替换或原样保留
	if base, rest, ok := strings.Cut(res, " ("); ok && strings.EqualFold(strings.TrimSpace(base), cfg) && strings.HasSuffix(rest, ")") {
		inner := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if isShortHex6(inner) {
			if hash6 == "" {
				hash6 = inner
			}
			res = ""
		} else {
			res = inner
		}
	}

	pCfg := ParseTag(cfg)
	if pCfg.Scheme == SchemeUnknown {
		if res != "" && !strings.EqualFold(res, cfg) {
			return cfg + " (" + res + ")"
		}
		if hash6 != "" {
			return cfg + " (" + hash6 + ")"
		}
		return cfg
	}

	if res != "" && !strings.EqualFold(res, cfg) {
		pRes := ParseTag(res)
		if pRes.Scheme != SchemeUnknown && MatchesPrefix(pRes, pCfg.CoreVersion()) {
			if pRes.Precision > pCfg.Precision {
				return cfg + " (" + res + ")"
			}
			return res
		}
	}

	if hash6 != "" {
		return cfg + " (" + hash6 + ")"
	}
	return cfg
}
