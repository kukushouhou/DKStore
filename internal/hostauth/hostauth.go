// Package hostauth 判定 DKStore 的安装方式，并在群晖套件 / OpenWrt 套件安装时
// 核验本次请求是否携带宿主设备管理员的有效登录态（实施文档 §10.1.1）。
//
// 定位为家庭内网、自有设备：只做“复用宿主登录态”的便捷判定，核验不到时由上层回落到
// DKStore 自有密码（setup_required），不做服务器级加固。
package hostauth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 安装方式（与 internal/selfupdate 的 installMode 取值保持一致）。
const (
	ModeDocker   = "docker"
	ModeSynology = "synology_spk"
	ModeFnOS     = "fnos_fpk"
	ModeOpenWrt  = "openwrt"
	ModeBinary   = "binary"
)

// 核验失败原因码（由 internal/i18n.HostAuthHint 转为本地化文案）。
const (
	ReasonUnsupportedMode = "unsupported_mode"      // 非群晖/飞牛/OpenWrt 套件安装，不支持宿主登录态
	ReasonNoCookie        = "no_host_cookie"        // 请求中没有宿主登录 Cookie
	ReasonNoFnOSGateway   = "no_fnos_gateway"       // 飞牛套件未通过桌面统一网关 Socket 访问
	ReasonInvalidCookie   = "invalid_host_cookie"   // Cookie 含非法字符
	ReasonUnavailable     = "host_auth_unavailable" // 宿主核验程序不存在（如未安装 LuCI / 非标准 DSM）
	ReasonSessionInvalid  = "host_session_invalid"  // 宿主会话无效或已过期
	ReasonNotAdmin        = "host_not_admin"        // 登录用户不是宿主管理员
	ReasonNoOpenWrtLuCI   = "no_openwrt_luci"       // OpenWrt 已安装 LuCI 插件但请求未携带设备会话/Cookie
)

type trustedGatewayKey struct{}
type trustedGatewayRootKey struct{}

// WithTrustedGateway 标记请求来自受信任的本机统一网关 Unix Socket（严禁用于 TCP 端口监听连接）。
func WithTrustedGateway(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, trustedGatewayKey{}, true)
	return context.WithValue(ctx, trustedGatewayRootKey{}, true)
}

// WithTrustedGatewayPeer 按 SO_PEERCRED 校验结果标记本机网关连接及是否为 root 对端（如 OpenWrt rpcd）。
func WithTrustedGatewayPeer(ctx context.Context, isRoot bool) context.Context {
	ctx = context.WithValue(ctx, trustedGatewayKey{}, true)
	return context.WithValue(ctx, trustedGatewayRootKey{}, isRoot)
}

// IsTrustedGateway 判断请求上下文是否来自本机统一网关 Unix Socket。
func IsTrustedGateway(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(trustedGatewayKey{}).(bool)
	return v
}

// IsTrustedRootGateway 判断请求是否来自 root 身份的本机网关连接（用于签发一次性设备交接票据）。
func IsTrustedRootGateway(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(trustedGatewayRootKey{}).(bool)
	return v
}

const (
	execTimeout     = 3 * time.Second
	cacheOKTTL      = 60 * time.Second
	cacheFailTTL    = 10 * time.Second // 失败结果缓存更短，便于用户登录宿主后快速生效
	cacheMaxEntries = 256

	synoAuthCGI = "/usr/syno/synoman/webman/modules/authenticate.cgi"
	synoIDBin   = "/usr/bin/id"
	synoAdminGr = "administrators"
)

// Result 是一次宿主登录态核验的结果。
type Result struct {
	OK     bool
	User   string
	Reason string // OK=false 时的原因码
}

// Runner 执行外部命令并返回 stdout；参数以数组传递，不经过 shell。
type Runner func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)

// FS 抽象文件系统访问，便于测试。
type FS interface {
	Exists(path string) bool
	ReadFile(path string) ([]byte, error)
}

type osFS struct{}

func (osFS) Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
func (osFS) ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }

// OSFS 返回真实文件系统实现。
func OSFS() FS { return osFS{} }

// DefaultRunner 使用 os/exec 执行命令（带 3 秒超时）。
func DefaultRunner(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, execTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = env
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	return stdout.Bytes(), err
}

// DetectInstallMode 按运行环境判定安装方式：
// 容器内运行 → docker；/var/packages/dkstore 存在 → synology_spk；/var/apps/dkstore 或 TRIM_APPNAME=dkstore → fnos_fpk；/etc/openwrt_release 存在 → openwrt；其他 → binary。
func DetectInstallMode(fs FS) string {
	if inContainer(fs) {
		return ModeDocker
	}
	if fs.Exists("/var/packages/dkstore") {
		return ModeSynology
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TRIM_APPNAME")), "dkstore") || fs.Exists("/var/apps/dkstore") {
		return ModeFnOS
	}
	if fs.Exists("/etc/openwrt_release") {
		return ModeOpenWrt
	}
	return ModeBinary
}

func inContainer(fs FS) bool {
	if fs.Exists("/.dockerenv") || fs.Exists("/run/.containerenv") {
		return true
	}
	if b, err := fs.ReadFile("/proc/1/cgroup"); err == nil {
		s := strings.ToLower(string(b))
		if strings.Contains(s, "docker") || strings.Contains(s, "containerd") || strings.Contains(s, "kubepods") {
			return true
		}
	}
	if strings.Contains(strings.ToLower(os.Getenv("CONTAINER")), "docker") {
		return true
	}
	return false
}

// ValidToken 校验 Cookie / sid / SynoToken 只包含 [A-Za-z0-9._-] 且长度合理。
func ValidToken(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// validUser 校验宿主返回的用户名可安全地作为命令参数（不以 - 开头、无控制字符/空白）。
func validUser(u string) bool {
	if u == "" || len(u) > 128 || strings.HasPrefix(u, "-") {
		return false
	}
	for _, r := range u {
		if r < 0x21 || r == 0x7f || r == ':' || r == '/' {
			return false
		}
	}
	return true
}

type cacheEntry struct {
	res Result
	exp time.Time
}

// Verifier 核验宿主设备登录态并按 Cookie 值短时缓存结果。
type Verifier struct {
	mode          string
	run           Runner
	fs            FS
	now           func() time.Time
	synoWebAPIURL string // 测试覆盖用；为空时默认请求本机 127.0.0.1 DSM WebAPI

	mu    sync.Mutex
	cache map[string]cacheEntry
}

// New 创建核验器；run/fs 为 nil 时使用真实实现。mode 为空时自动判定。
func New(mode string, run Runner, fs FS) *Verifier {
	if fs == nil {
		fs = OSFS()
	}
	if run == nil {
		run = DefaultRunner
	}
	if mode == "" {
		mode = DetectInstallMode(fs)
	}
	return &Verifier{mode: mode, run: run, fs: fs, now: time.Now, cache: make(map[string]cacheEntry)}
}

// InstallMode 返回当前安装方式。
func (v *Verifier) InstallMode() string { return v.mode }

// Supported 表示当前安装方式是否支持复用宿主登录态。
func (v *Verifier) Supported() bool {
	return v.mode == ModeSynology || v.mode == ModeFnOS || v.mode == ModeOpenWrt
}

// Verify 核验请求是否携带宿主管理员的有效登录态。
func (v *Verifier) Verify(ctx context.Context, r *http.Request) Result {
	switch v.mode {
	case ModeSynology:
		return v.verifySynology(ctx, r)
	case ModeFnOS:
		return v.verifyFnOS(ctx, r)
	case ModeOpenWrt:
		return v.verifyOpenWrt(ctx, r)
	default:
		return Result{Reason: ReasonUnsupportedMode}
	}
}

// ---------- 飞牛 fnOS 统一网关 ----------

// verifyFnOS 仅信任来自本机统一网关 Unix Socket（${TRIM_APPDEST}/app.sock）转发的 X-Trim-* 身份头；
// 对直接访问 TCP 端口（如 :8090）的请求一律拒绝信任任何 X-Trim-* Header，防止局域网伪造请求头绕过鉴权。
func (v *Verifier) verifyFnOS(ctx context.Context, r *http.Request) Result {
	if r == nil || (!IsTrustedGateway(ctx) && !IsTrustedGateway(r.Context())) {
		return Result{Reason: ReasonNoFnOSGateway}
	}
	isAdmin := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Trim-Isadmin")))
	user := strings.TrimSpace(r.Header.Get("X-Trim-Username"))
	if user == "" {
		user = strings.TrimSpace(r.Header.Get("X-Trim-Userid"))
	}
	if isAdmin == "" && user == "" {
		return Result{Reason: ReasonNoFnOSGateway}
	}
	if isAdmin != "true" && isAdmin != "1" {
		return Result{Reason: ReasonNotAdmin}
	}
	if !validUser(user) {
		user = "admin"
	}
	return Result{OK: true, User: user}
}

func (v *Verifier) cached(ctx context.Context, key string, fn func() Result) Result {
	now := v.now()
	v.mu.Lock()
	if e, ok := v.cache[key]; ok && now.Before(e.exp) {
		v.mu.Unlock()
		return e.res
	}
	v.mu.Unlock()

	res := fn()
	// 并发请求被浏览器取消（如页面切换卸载图标请求）导致的失败绝不能写入负缓存，避免 10 秒内把管理员踢下线
	if !res.OK && ctx != nil && ctx.Err() != nil {
		return res
	}

	ttl := cacheFailTTL
	if res.OK {
		ttl = cacheOKTTL
	}
	v.mu.Lock()
	if len(v.cache) >= cacheMaxEntries {
		for k, e := range v.cache {
			if !now.Before(e.exp) {
				delete(v.cache, k)
			}
		}
		if len(v.cache) >= cacheMaxEntries {
			v.cache = make(map[string]cacheEntry)
		}
	}
	v.cache[key] = cacheEntry{res: res, exp: now.Add(ttl)}
	v.mu.Unlock()
	return res
}

func cookieValue(r *http.Request, name string) string {
	vals := cookieValues(r, name)
	if len(vals) > 0 {
		return vals[0]
	}
	return ""
}

func cookieValues(r *http.Request, name string) []string {
	if r == nil {
		return nil
	}
	var out []string
	for _, c := range r.Cookies() {
		if c != nil && c.Name == name && c.Value != "" {
			out = append(out, c.Value)
		}
	}
	return out
}

func stripIPZone(raw string) string {
	s := strings.Trim(strings.TrimSpace(raw), "[]")
	if idx := strings.IndexByte(s, '%'); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func rawRemoteHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	addr := strings.TrimSpace(r.RemoteAddr)
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return stripIPZone(addr)
	}
	return stripIPZone(host)
}

func isLocalProxyPeer(ctx context.Context, r *http.Request) bool {
	if r == nil {
		return false
	}
	if IsTrustedGateway(ctx) || IsTrustedGateway(r.Context()) {
		return true
	}
	ip := net.ParseIP(rawRemoteHost(r))
	return ip != nil && ip.IsLoopback()
}

// EffectiveClientIP 提取真实客户端 IP：仅当连接来自本机回环反代（如群晖 /dkstore/ nginx）或受信任本机网关 Unix Socket 时才采信 X-Real-IP / X-Forwarded-For；
// 外部局域网直连（如 :8090）严格使用 TCP 对端 IP，防止伪造请求头绕过会话 IP 校验或限流。
func EffectiveClientIP(ctx context.Context, r *http.Request) string {
	if r == nil {
		return ""
	}
	rawHost := rawRemoteHost(r)
	if isLocalProxyPeer(ctx, r) {
		if xrip := stripIPZone(r.Header.Get("X-Real-IP")); net.ParseIP(xrip) != nil {
			return xrip
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			var fallbackIP string
			for i := len(parts) - 1; i >= 0; i-- {
				cand := stripIPZone(parts[i])
				parsed := net.ParseIP(cand)
				if parsed == nil {
					continue
				}
				if fallbackIP == "" {
					fallbackIP = cand
				}
				if !parsed.IsLoopback() {
					return cand
				}
			}
			if fallbackIP != "" {
				return fallbackIP
			}
		}
	}
	if net.ParseIP(rawHost) != nil {
		return rawHost
	}
	return ""
}

// ---------- 群晖 DSM ----------

func (v *Verifier) verifySynology(ctx context.Context, r *http.Request) Result {
	ids := cookieValues(r, "id")
	if len(ids) == 0 {
		return Result{Reason: ReasonNoCookie}
	}
	// SynoToken 是否必需待实机验证：DSM 开启“CSRF 保护”时 authenticate.cgi 可能要求附带 SynoToken。
	// 这里尽量从请求头 X-SYNO-TOKEN、query 或 Cookie 中取得并一并传给 CGI。
	token := r.Header.Get("X-SYNO-TOKEN")
	if token == "" {
		token = r.URL.Query().Get("SynoToken")
	}
	if token == "" {
		token = cookieValue(r, "SynoToken")
	}
	if token != "" && !ValidToken(token) {
		return Result{Reason: ReasonInvalidCookie}
	}
	ip := EffectiveClientIP(ctx, r)
	var srvPort string
	var isHTTPS bool
	if isLocalProxyPeer(ctx, r) {
		srvPort = strings.TrimSpace(r.Header.Get("X-Server-Port"))
		isHTTPS = strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Real-HTTPS")), "on") ||
			strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	}
	lastRes := Result{Reason: ReasonInvalidCookie}
	for _, id := range ids {
		if !ValidToken(id) {
			continue
		}
		key := "syno|" + id + "|" + token + "|" + ip + "|" + srvPort
		res := v.cached(ctx, key, func() Result { return v.checkSynology(ctx, id, token, ip, srvPort, isHTTPS) })
		if res.OK {
			return res
		}
		lastRes = res
	}
	return lastRes
}

func (v *Verifier) checkSynology(ctx context.Context, id, token, ip, srvPort string, isHTTPS bool) Result {
	if !v.fs.Exists(synoAuthCGI) {
		return Result{Reason: ReasonUnavailable}
	}
	cookie := "id=" + id
	query := ""
	if token != "" {
		query = "SynoToken=" + token
	}
	env := []string{
		"PATH=/sbin:/bin:/usr/sbin:/usr/bin:/usr/syno/sbin:/usr/syno/bin",
		"REQUEST_METHOD=GET",
		"HTTP_COOKIE=" + cookie,
		"REMOTE_ADDR=" + ip,
		"HTTP_X_SYNO_TOKEN=" + token,
		"QUERY_STRING=" + query,
	}
	out, err := v.run(ctx, env, synoAuthCGI)
	if err != nil {
		// DSM 7 强制第三方套件以非 root 的 package 用户运行，authenticate.cgi 无法读取 0700 root:root 的 session 目录。
		// 此时必须向本机 DSM WebAPI 实测核验该 id Cookie 确属有效会话且登录用户位于 administrators 组，绝不盲信任意字符串。
		if v.mode == ModeSynology {
			return v.checkSynologyLocalWebAPI(ctx, id, token, ip, srvPort, isHTTPS)
		}
		return Result{Reason: ReasonSessionInvalid}
	}
	user := lastLine(out)
	if !validUser(user) {
		return Result{Reason: ReasonSessionInvalid}
	}
	if !v.synoIsAdmin(ctx, user) {
		return Result{User: user, Reason: ReasonNotAdmin}
	}
	return Result{OK: true, User: user}
}

func (v *Verifier) readConfiguredDSMPorts() (httpPort int, httpsPort int, forceHTTPS bool, found bool) {
	httpPort, httpsPort = 5000, 5001
	if b, err := v.fs.ReadFile("/usr/syno/etc/www/DSM.json"); err == nil && len(b) > 0 {
		var dsmCfg struct {
			Port int `json:"port"`
			SSL  struct {
				Port     int  `json:"port"`
				Redirect bool `json:"redirect"`
			} `json:"ssl"`
		}
		if json.Unmarshal(b, &dsmCfg) == nil {
			if dsmCfg.Port > 0 && dsmCfg.Port <= 65535 {
				httpPort = dsmCfg.Port
				found = true
			}
			if dsmCfg.SSL.Port > 0 && dsmCfg.SSL.Port <= 65535 {
				httpsPort = dsmCfg.SSL.Port
				found = true
			}
			forceHTTPS = dsmCfg.SSL.Redirect
		}
	}
	if b, err := v.fs.ReadFile("/etc/synoinfo.conf"); err == nil && len(b) > 0 {
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, val, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			val = strings.Trim(strings.TrimSpace(val), `"'`)
			switch k {
			case "admin_port":
				if p, err := strconv.Atoi(val); err == nil && p > 0 && p <= 65535 {
					if httpPort == 5000 {
						httpPort = p
					}
					found = true
				}
			case "secure_admin_port":
				if p, err := strconv.Atoi(val); err == nil && p > 0 && p <= 65535 {
					if httpsPort == 5001 {
						httpsPort = p
					}
					found = true
				}
			}
		}
	}
	return httpPort, httpsPort, forceHTTPS, found
}

func (v *Verifier) synoCandidateBaseURLs(srvPort string, isHTTPS bool) []string {
	if v.synoWebAPIURL != "" {
		return []string{strings.TrimRight(v.synoWebAPIURL, "/")}
	}
	_, realOS := v.fs.(osFS)
	httpPort, httpsPort, forceHTTPS, foundCfg := v.readConfiguredDSMPorts()
	// 单元测试使用未配置端口文件的 fakeFS 时禁止误连宿主本机 127.0.0.1:5000
	if !realOS && !foundCfg {
		return nil
	}
	var urls []string
	add := func(u string) {
		for _, existing := range urls {
			if existing == u {
				return
			}
		}
		urls = append(urls, u)
	}
	if p, err := strconv.Atoi(srvPort); err == nil && p > 0 && p <= 65535 && p != 8090 && p != 8780 {
		scheme := "http"
		if isHTTPS {
			scheme = "https"
		}
		add(scheme + "://127.0.0.1:" + strconv.Itoa(p))
	}
	if forceHTTPS || isHTTPS {
		add("https://127.0.0.1:" + strconv.Itoa(httpsPort))
		add("http://127.0.0.1:" + strconv.Itoa(httpPort))
	} else {
		add("http://127.0.0.1:" + strconv.Itoa(httpPort))
		add("https://127.0.0.1:" + strconv.Itoa(httpsPort))
	}
	if realOS {
		add("http://127.0.0.1:5000")
		add("https://127.0.0.1:5001")
	}
	return urls
}

func (v *Verifier) checkSynologyLocalWebAPI(ctx context.Context, id, token, ip, srvPort string, isHTTPS bool) Result {
	bases := v.synoCandidateBaseURLs(srvPort, isHTTPS)
	if len(bases) == 0 {
		return Result{Reason: ReasonSessionInvalid}
	}
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
	}
	defer tr.CloseIdleConnections()
	hc := &http.Client{
		Timeout:   2500 * time.Millisecond,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	fetchTokenViaLoginCGI := func(base string) (string, bool) {
		loginReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/webman/login.cgi", nil)
		if err != nil {
			return "", false
		}
		loginReq.Header.Set("Cookie", "id="+id)
		if ip != "" {
			loginReq.Header.Set("X-Real-IP", ip)
		}
		resp, err := hc.Do(loginReq)
		if err != nil {
			return "", false
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", false
		}
		var loginResp struct {
			SynoToken string `json:"SynoToken"`
			Result    string `json:"result"`
			Success   bool   `json:"success"`
		}
		if json.Unmarshal(body, &loginResp) != nil || (!loginResp.Success && !strings.EqualFold(loginResp.Result, "success")) {
			return "", false
		}
		if loginResp.SynoToken != "" && !ValidToken(loginResp.SynoToken) {
			return "", false
		}
		return loginResp.SynoToken, true
	}

	queryNormalUser := func(base, synoTok string) (string, bool) {
		uReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/webapi/entry.cgi?api=SYNO.Core.NormalUser&version=1&method=get", nil)
		if err != nil {
			return "", false
		}
		uReq.Header.Set("Cookie", "id="+id)
		if synoTok != "" {
			uReq.Header.Set("X-SYNO-TOKEN", synoTok)
		}
		if ip != "" {
			uReq.Header.Set("X-Real-IP", ip)
		}
		resp, err := hc.Do(uReq)
		if err != nil {
			return "", false
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", false
		}
		var userResp struct {
			Success bool `json:"success"`
			Data    struct {
				Username string `json:"username"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &userResp) != nil || !userResp.Success {
			return "", false
		}
		user := strings.TrimSpace(userResp.Data.Username)
		if !validUser(user) {
			return "", false
		}
		return user, true
	}

	for _, base := range bases {
		var (
			user string
			ok   bool
		)
		if token != "" {
			user, ok = queryNormalUser(base, token)
		}
		if !ok {
			if freshTok, tokOK := fetchTokenViaLoginCGI(base); tokOK {
				user, ok = queryNormalUser(base, freshTok)
			}
		}
		if !ok {
			continue
		}
		if !v.synoIsAdmin(ctx, user) {
			return Result{User: user, Reason: ReasonNotAdmin}
		}
		return Result{OK: true, User: user}
	}
	return Result{Reason: ReasonSessionInvalid}
}

// lastLine 取输出中最后一个非空行（authenticate.cgi 正常只输出用户名）。
func lastLine(out []byte) string {
	var last string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if s := strings.TrimSpace(sc.Text()); s != "" {
			last = s
		}
	}
	return last
}

func (v *Verifier) synoIsAdmin(ctx context.Context, user string) bool {
	if out, err := v.run(ctx, nil, synoIDBin, "-Gn", user); err == nil {
		for _, g := range strings.Fields(string(out)) {
			if g == synoAdminGr {
				return true
			}
		}
		return false
	}
	// 回退：读取 /etc/group
	b, err := v.fs.ReadFile("/etc/group")
	if err != nil {
		return false
	}
	return groupHasMember(b, synoAdminGr, user)
}

func groupHasMember(groupFile []byte, group, user string) bool {
	sc := bufio.NewScanner(bytes.NewReader(groupFile))
	for sc.Scan() {
		parts := strings.Split(strings.TrimSpace(sc.Text()), ":")
		if len(parts) < 4 || parts[0] != group {
			continue
		}
		for _, m := range strings.Split(parts[3], ",") {
			if strings.TrimSpace(m) == user {
				return true
			}
		}
	}
	return false
}

// ---------- OpenWrt / LuCI ----------

var openwrtCookieNames = []string{"sysauth_https", "sysauth_http", "sysauth"}

func (v *Verifier) verifyOpenWrt(ctx context.Context, r *http.Request) Result {
	if v.ubusPath() == "" || !v.hasLuCI() {
		return Result{Reason: ReasonUnavailable}
	}
	var sids []string
	seen := make(map[string]bool)
	for _, n := range openwrtCookieNames {
		for _, s := range cookieValues(r, n) {
			if !seen[s] {
				seen[s] = true
				sids = append(sids, s)
			}
		}
	}
	if len(sids) == 0 {
		// 若未安装 luci-app-dkstore 菜单插件（如独立安装主程序或 HTTPS LuCI 下无菜单票据入口），回退至常规首次密码初始化。
		if !v.fs.Exists("/usr/libexec/rpcd/luci.dkstore") {
			return Result{Reason: ReasonUnavailable}
		}
		return Result{Reason: ReasonNoOpenWrtLuCI}
	}
	lastRes := Result{Reason: ReasonInvalidCookie}
	for _, sid := range sids {
		if !ValidToken(sid) {
			continue
		}
		res := v.cached(ctx, "owrt|"+sid, func() Result { return v.checkOpenWrt(ctx, sid) })
		if res.OK {
			return res
		}
		lastRes = res
	}
	return lastRes
}

func (v *Verifier) ubusPath() string {
	for _, p := range []string{"/bin/ubus", "/usr/bin/ubus", "/sbin/ubus", "/usr/sbin/ubus"} {
		if v.fs.Exists(p) {
			return p
		}
	}
	return ""
}

func (v *Verifier) hasLuCI() bool {
	for _, p := range []string{"/www/luci-static", "/usr/lib/lua/luci", "/usr/share/ucode/luci", "/www/cgi-bin/luci"} {
		if v.fs.Exists(p) {
			return true
		}
	}
	return false
}

func (v *Verifier) checkOpenWrt(ctx context.Context, sid string) Result {
	ubus := v.ubusPath()
	if ubus == "" || !v.hasLuCI() {
		return Result{Reason: ReasonUnavailable}
	}
	arg, _ := json.Marshal(map[string]string{"ubus_rpc_session": sid})
	out, err := v.run(ctx, nil, ubus, "call", "session", "get", string(arg))
	if err != nil {
		// ubus 对不存在/过期的会话返回非零退出码（Not found）
		return Result{Reason: ReasonSessionInvalid}
	}
	var resp struct {
		Values struct {
			Username string `json:"username"`
		} `json:"values"`
	}
	if json.Unmarshal(out, &resp) != nil || resp.Values.Username == "" {
		return Result{Reason: ReasonSessionInvalid}
	}
	if resp.Values.Username != "root" {
		return Result{User: resp.Values.Username, Reason: ReasonNotAdmin}
	}
	return Result{OK: true, User: "root"}
}
