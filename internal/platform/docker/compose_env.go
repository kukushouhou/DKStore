package docker

import (
	"bufio"
	"bytes"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// MissingRequiredVar 记录 Compose 文件中通过 ${VAR:?err} 或 ${VAR?err} 声明但当前尚未赋值的必填变量。
type MissingRequiredVar struct {
	Name    string `json:"name"`
	Message string `json:"message,omitempty"`
}

func isComposeVarStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isComposeVarChar(b byte) bool {
	return isComposeVarStart(b) || (b >= '0' && b <= '9')
}

// ExpandEnv 按 Docker Compose 官方插值语义展开字符串中的环境变量引用（兼容 $$、$VAR、${VAR:-def}、${VAR-def}、${VAR:?err}、${VAR:+alt} 及嵌套花括号）。
func ExpandEnv(s string, env map[string]string) string {
	out, _ := ExpandComposeEnv(s, env)
	return out
}

// ExpandComposeEnv 按 Docker Compose 官方插值规范递归展开字符串，并返回所有未满足的必填变量（:? / ?）。
func ExpandComposeEnv(s string, env map[string]string) (string, []MissingRequiredVar) {
	if !strings.Contains(s, "$") {
		return s, nil
	}
	var missing []MissingRequiredVar
	seenMissing := make(map[string]bool)
	addMissing := func(name, msg string) {
		if name == "" || seenMissing[name] {
			return
		}
		seenMissing[name] = true
		missing = append(missing, MissingRequiredVar{Name: name, Message: strings.TrimSpace(msg)})
	}

	var eval func(in string) string
	eval = func(in string) string {
		var sb strings.Builder
		n := len(in)
		for i := 0; i < n; {
			if in[i] != '$' || i+1 >= n {
				sb.WriteByte(in[i])
				i++
				continue
			}
			next := in[i+1]
			if next == '$' {
				sb.WriteByte('$')
				i += 2
				continue
			}
			if isComposeVarStart(next) {
				j := i + 2
				for j < n && isComposeVarChar(in[j]) {
					j++
				}
				name := in[i+1 : j]
				if env != nil {
					sb.WriteString(env[name])
				}
				i = j
				continue
			}
			if next == '{' {
				end := findMatchingBrace(in, i+1)
				if end < 0 {
					sb.WriteByte(in[i])
					i++
					continue
				}
				inner := in[i+2 : end]
				sb.WriteString(evalBracedExpr(inner, env, eval, addMissing))
				i = end + 1
				continue
			}
			sb.WriteByte(in[i])
			i++
		}
		return sb.String()
	}

	return eval(s), missing
}

func findMatchingBrace(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			depth++
			i++
			continue
		}
		if s[i] == '{' && i == openIdx {
			depth = 1
			continue
		}
		if s[i] == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func evalBracedExpr(
	inner string,
	env map[string]string,
	eval func(string) string,
	addMissing func(name, msg string),
) string {
	if inner == "" || !isComposeVarStart(inner[0]) {
		return "${" + inner + "}"
	}
	j := 1
	for j < len(inner) && isComposeVarChar(inner[j]) {
		j++
	}
	name := inner[:j]
	rest := inner[j:]
	val := ""
	isSet := false
	if env != nil {
		val, isSet = env[name]
	}
	if rest == "" {
		return val
	}

	var op, arg string
	switch {
	case strings.HasPrefix(rest, ":-"), strings.HasPrefix(rest, ":?"), strings.HasPrefix(rest, ":+"):
		op = rest[:2]
		arg = rest[2:]
	case strings.HasPrefix(rest, "-"), strings.HasPrefix(rest, "?"), strings.HasPrefix(rest, "+"):
		op = rest[:1]
		arg = rest[1:]
	default:
		return "${" + inner + "}"
	}

	switch op {
	case ":-":
		if isSet && val != "" {
			return val
		}
		return eval(arg)
	case "-":
		if isSet {
			return val
		}
		return eval(arg)
	case ":?":
		if isSet && val != "" {
			return val
		}
		addMissing(name, eval(arg))
		return ""
	case "?":
		if isSet {
			return val
		}
		addMissing(name, eval(arg))
		return ""
	case ":+":
		if isSet && val != "" {
			return eval(arg)
		}
		return ""
	case "+":
		if isSet {
			return eval(arg)
		}
		return ""
	default:
		return val
	}
}

// ParseDotEnv 按 Docker Compose .env 语法解析字节流（支持 export 前缀、单引号字面量、双引号转义与行尾 # 注释）。
func ParseDotEnv(b []byte) map[string]string {
	out := make(map[string]string)
	if len(b) == 0 {
		return out
	}
	// 去除可选 UTF-8 BOM
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 2<<20)
	for sc.Scan() {
		rawLine := strings.TrimRight(sc.Text(), "\r")
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "export\t") {
			trimmed = strings.TrimSpace(trimmed[len("export"):])
		}
		k, rawVal, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[k] = parseDotEnvValue(rawVal)
	}
	return out
}

func parseDotEnvValue(raw string) string {
	s := strings.TrimLeft(raw, " \t")
	if s == "" {
		return ""
	}
	if s[0] == '\'' {
		if end := strings.IndexByte(s[1:], '\''); end >= 0 {
			return s[1 : 1+end]
		}
		return strings.TrimPrefix(s, "'")
	}
	if s[0] == '"' {
		var sb strings.Builder
		for i := 1; i < len(s); i++ {
			ch := s[i]
			if ch == '\\' && i+1 < len(s) {
				i++
				switch s[i] {
				case 'n':
					sb.WriteByte('\n')
				case 'r':
					sb.WriteByte('\r')
				case 't':
					sb.WriteByte('\t')
				case '"', '\\', '$':
					sb.WriteByte(s[i])
				default:
					sb.WriteByte('\\')
					sb.WriteByte(s[i])
				}
				continue
			}
			if ch == '"' {
				return sb.String()
			}
			sb.WriteByte(ch)
		}
		return sb.String()
	}
	// 未加引号：仅将空白符后紧跟的 # 视为行尾注释
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			s = s[:i]
			break
		}
	}
	return strings.TrimRight(s, " \t")
}

// FormatDotEnvValue 按安全的 Docker Compose .env 编码规则格式化单个值（含 $、#、空白或引号时使用引号包裹避免被截断或二次展开）。
func FormatDotEnvValue(v string) string {
	if v == "" {
		return ""
	}
	needsQuote := strings.ContainsAny(v, " \t#\"'$\\\r\n")
	if !needsQuote {
		return v
	}
	if !strings.ContainsAny(v, "'\r\n") {
		return "'" + v + "'"
	}
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '$':
			sb.WriteString(`\$`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			sb.WriteByte(v[i])
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// MergeDotEnvBytes 在完整保留既有注释、空行与顺序的前提下，就地更新或追加给定的键值。
func MergeDotEnvBytes(existing []byte, updates map[string]string) []byte {
	if len(updates) == 0 {
		return existing
	}
	existing = bytes.TrimPrefix(existing, []byte{0xEF, 0xBB, 0xBF})
	text := strings.ReplaceAll(string(existing), "\r\n", "\n")
	var lines []string
	if strings.TrimSpace(text) != "" {
		lines = strings.Split(strings.TrimRight(text, "\n"), "\n")
	}

	applied := make(map[string]bool, len(updates))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		prefix := ""
		work := trimmed
		if strings.HasPrefix(work, "export ") || strings.HasPrefix(work, "export\t") {
			prefix = "export "
			work = strings.TrimSpace(work[len("export"):])
		}
		k, _, ok := strings.Cut(work, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if newVal, has := updates[k]; has {
			lines[i] = prefix + k + "=" + FormatDotEnvValue(newVal)
			applied[k] = true
		}
	}

	var remaining []string
	for k := range updates {
		if !applied[k] && strings.TrimSpace(k) != "" {
			remaining = append(remaining, k)
		}
	}
	sort.Strings(remaining)
	for _, k := range remaining {
		lines = append(lines, k+"="+FormatDotEnvValue(updates[k]))
	}
	if len(lines) == 0 {
		return nil
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// SplitComposeColonFields 按顶层冒号切分 Compose 端口/卷/设备短表达式，自动忽略 ${...} 变量内部与 [...] IPv6 方括号内部的冒号，同时保留 Windows 盘符（如 C:/...）。
func SplitComposeColonFields(spec string) []string {
	s := strings.TrimSpace(spec)
	if s == "" {
		return nil
	}
	var parts []string
	braceDepth := 0
	bracketDepth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			braceDepth++
			i++
			continue
		}
		if s[i] == '}' && braceDepth > 0 {
			braceDepth--
			continue
		}
		if s[i] == '[' && braceDepth == 0 {
			bracketDepth++
			continue
		}
		if s[i] == ']' && braceDepth == 0 && bracketDepth > 0 {
			bracketDepth--
			continue
		}
		if s[i] == ':' && braceDepth == 0 && bracketDepth == 0 {
			// 保留诸如 C:/data 的 Windows 盘符前缀
			segLen := i - start
			if segLen == 1 && ((s[start] >= 'a' && s[start] <= 'z') || (s[start] >= 'A' && s[start] <= 'Z')) &&
				i+1 < len(s) && (s[i+1] == '/' || s[i+1] == '\\') {
				continue
			}
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// ValidateComposeInterpolated 结合 .env 变量字典校验 Compose YAML，返回插值后的各服务镜像映射与缺失的必填变量列表。
// 通过 yaml.Node 仅扫描非注释标量值，避免 YAML 注释中的示例 `${VAR:?err}` 误拦新建与更新。
func ValidateComposeInterpolated(rawYAML string, env map[string]string) (map[string]string, []MissingRequiredVar, error) {
	rawImgs, err := ValidateComposeYAML(rawYAML)
	if err != nil {
		return nil, nil, err
	}
	var doc yaml.Node
	var missing []MissingRequiredVar
	seenMissing := make(map[string]bool)
	if yaml.Unmarshal([]byte(rawYAML), &doc) == nil {
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n == nil {
				return
			}
			if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "$") {
				_, m := ExpandComposeEnv(n.Value, env)
				for _, item := range m {
					if !seenMissing[item.Name] {
						seenMissing[item.Name] = true
						missing = append(missing, item)
					}
				}
			}
			for _, ch := range n.Content {
				walk(ch)
			}
		}
		walk(&doc)
	}
	resolved := make(map[string]string, len(rawImgs))
	for svc, imgTpl := range rawImgs {
		exp, _ := ExpandComposeEnv(imgTpl, env)
		resolved[svc] = strings.TrimSpace(exp)
	}
	return resolved, missing, nil
}

// UpdateServiceImageOrEnv 在单服务升级/回退镜像标签时，优先检测该服务的 image: 标签是否由单个 ${VAR} 或 ${VAR:-default} 控制：
// 若是（且目标镜像不含 @sha256: 固定摘要），则只更新 .env 字典中的对应变量以保持 Compose 模板变量引用不被破坏；否则直接替换 YAML 中的 image: 行。
func UpdateServiceImageOrEnv(
	rawYAML []byte,
	existingEnv []byte,
	serviceName string,
	newImage string,
) (updatedYAML []byte, yamlChanged bool, updatedEnv []byte, envVarName string, ok bool) {
	if !strings.Contains(newImage, "@") {
		rawImgs, err := ValidateComposeYAML(string(rawYAML))
		if err == nil {
			if imgTpl, has := rawImgs[serviceName]; has && strings.Contains(imgTpl, "${") {
				envMap := ParseDotEnv(existingEnv)
				lastColon := findTopLevelLastColon(imgTpl)
				if lastColon > 0 {
					repoTpl := imgTpl[:lastColon]
					tagTpl := strings.TrimSpace(imgTpl[lastColon+1:])
					if varKey := extractSingleBracedVarName(tagTpl); varKey != "" {
						newRepo, newTag := splitPullImageAndTag(newImage)
						resolvedRepo := strings.TrimSpace(ExpandEnv(repoTpl, envMap))
						if normalizeRepoName(resolvedRepo) == normalizeRepoName(newRepo) && newTag != "" {
							mergedEnv := MergeDotEnvBytes(existingEnv, map[string]string{varKey: newTag})
							return rawYAML, false, mergedEnv, varKey, true
						}
					}
				}
			}
		}
	}
	afterYAML, changed := ReplaceServiceImageInYAML(rawYAML, serviceName, newImage)
	if !changed {
		return rawYAML, false, existingEnv, "", false
	}
	return afterYAML, true, existingEnv, "", true
}

func findTopLevelLastColon(s string) int {
	braceDepth := 0
	lastSlash := -1
	lastColon := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			braceDepth++
			i++
			continue
		}
		if s[i] == '}' && braceDepth > 0 {
			braceDepth--
			continue
		}
		if braceDepth == 0 {
			if s[i] == '/' {
				lastSlash = i
			} else if s[i] == ':' {
				lastColon = i
			}
		}
	}
	if lastColon > lastSlash {
		return lastColon
	}
	return -1
}

func extractSingleBracedVarName(expr string) string {
	s := strings.TrimSpace(expr)
	if !strings.HasPrefix(s, "${") || !strings.HasSuffix(s, "}") {
		return ""
	}
	if findMatchingBrace(s, 1) != len(s)-1 {
		return ""
	}
	inner := s[2 : len(s)-1]
	if inner == "" || !isComposeVarStart(inner[0]) {
		return ""
	}
	j := 1
	for j < len(inner) && isComposeVarChar(inner[j]) {
		j++
	}
	name := inner[:j]
	rest := inner[j:]
	if rest == "" || strings.HasPrefix(rest, ":-") || strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, ":?") || strings.HasPrefix(rest, "?") {
		return name
	}
	return ""
}

// IsSensitiveEnvKey 判断环境变量名是否属于密码、密钥、令牌或连接串等敏感项。
func IsSensitiveEnvKey(key string) bool {
	u := strings.ToUpper(strings.TrimSpace(key))
	if u == "" {
		return false
	}
	for _, kw := range []string{"PASSWORD", "PASSWD", "PWD", "SECRET", "TOKEN", "API_KEY", "APIKEY", "PRIVATE_KEY", "ENCRYPTION_KEY", "ACCESS_KEY", "AUTH", "CREDENTIAL", "DATABASE_URL", "REDIS_URL", "DSN"} {
		if strings.Contains(u, kw) {
			return true
		}
	}
	return strings.HasSuffix(u, "_KEY")
}

// CollectSensitiveValues 收集 .env 与环境变量列表中需要从任务终端日志脱敏的敏感明文值（长度 >= 6）。
func CollectSensitiveValues(dotEnvContent string, extraEnvs []struct{ Key, Value string }) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(val string) {
		v := strings.TrimSpace(val)
		if len(v) < 6 || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	if strings.TrimSpace(dotEnvContent) != "" {
		for k, v := range ParseDotEnv([]byte(dotEnvContent)) {
			if IsSensitiveEnvKey(k) {
				add(v)
			}
		}
	}
	for _, ev := range extraEnvs {
		if IsSensitiveEnvKey(ev.Key) {
			add(ev.Value)
		}
	}
	// 按长度降序替换，防止短子串先截断长密钥
	sort.Slice(out, func(i, j int) bool {
		return len(out[i]) > len(out[j])
	})
	return out
}

// FormatMissingRequiredVars 将未填写的必填变量格式化为用户可读提示。
func FormatMissingRequiredVars(missing []MissingRequiredVar) string {
	if len(missing) == 0 {
		return ""
	}
	parts := make([]string, 0, len(missing))
	for _, m := range missing {
		if m.Message != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", m.Name, m.Message))
		} else {
			parts = append(parts, m.Name)
		}
	}
	return strings.Join(parts, "; ")
}
