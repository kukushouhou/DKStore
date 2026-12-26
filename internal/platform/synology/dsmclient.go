package synology

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
)

const (
	dsmSession         = "ContainerManager"
	dsmDefaultTimeout  = 60 * time.Second
	dsmLongCallTimeout = 15 * time.Minute // build / build_stream 可能包含镜像拉取与容器重建
)

// DSMAuthError 表示群晖 DSM WebAPI 登录认证错误（含需要 2FA OTP 动态验证码的情况）。
// Kind 取值：missing_config | connect_failed | bad_response | need_otp | otp_invalid | login_failed。
type DSMAuthError struct {
	Code    int
	NeedOTP bool
	Kind    string
	URL     string
	Err     error
}

func (e *DSMAuthError) Error() string { return e.Localize(i18n.ZhCN) }

func (e *DSMAuthError) Unwrap() error { return e.Err }

// Localize 按语言渲染登录错误文案。
func (e *DSMAuthError) Localize(lang i18n.Lang) string {
	switch e.Kind {
	case "missing_config":
		return i18n.HostText(lang, "dsm.missing_url_user")
	case "connect_failed":
		return i18n.NewHostError("dsm.connect_failed", e.Err, e.URL).Localize(lang)
	case "bad_response":
		return i18n.NewHostError("dsm.bad_response", e.Err, "SYNO.API.Auth").Localize(lang)
	case "need_otp":
		return i18n.HostText(lang, "dsm.need_otp")
	case "otp_invalid":
		return i18n.HostText(lang, "dsm.otp_invalid")
	default:
		return i18n.HostText(lang, "dsm.login_failed", e.Code)
	}
}

// DSMError 表示 DSM WebAPI 调用返回 success=false 的结构化错误。
type DSMError struct {
	API    string
	Method string
	Code   int
}

func (e *DSMError) Error() string { return e.Localize(i18n.ZhCN) }

// Localize 按语言渲染接口错误文案。
func (e *DSMError) Localize(lang i18n.Lang) string {
	return i18n.HostText(lang, "dsm.api_failed", e.API, e.Method, e.Code)
}

// SessionExpired 判断错误码是否表示会话失效需要重新登录：
// 106 = 会话超时，107 = 会话被重复登录踢出，119 = SID 未找到/失效。
func (e *DSMError) SessionExpired() bool {
	switch e.Code {
	case 106, 107, 119:
		return true
	}
	return false
}

// dsmDecodeError 表示响应体不是标准 JSON 信封（例如 build_stream 返回的流式文本）。
type dsmDecodeError struct {
	API, Method string
	Err         error
}

func (e *dsmDecodeError) Error() string { return e.Localize(i18n.ZhCN) }
func (e *dsmDecodeError) Unwrap() error { return e.Err }
func (e *dsmDecodeError) Localize(lang i18n.Lang) string {
	return i18n.NewHostError("dsm.bad_response", e.Err, e.API+"."+e.Method).Localize(lang)
}

// loginCall 表示一次进行中的登录，用于合并并发登录请求。
type loginCall struct {
	done chan struct{}
	sid  string
	err  error
}

type dsmClient struct {
	cfg        DSMConfig
	httpClient *http.Client

	mu            sync.Mutex
	sid           string
	deviceToken   string
	otpCode       string
	inflight      *loginCall
	authFailCount int
	cooldownUntil time.Time
	lastAuthErr   error
	cachedCores   int
	coresProbed   bool
}

func newDSMClient(cfg DSMConfig) *dsmClient {
	u := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	low := strings.ToLower(u)
	if u != "" && !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		if strings.HasSuffix(u, ":5001") {
			u = "https://" + u
		} else {
			u = "http://" + u
		}
	}
	cfg.URL = u
	return &dsmClient{
		cfg: cfg,
		// 不设置整体 Timeout：每次请求通过 context 控制超时（普通调用 60s，重建类调用更长）。
		// 家庭内网 DSM 多为自签证书，按配置跳过证书校验。
		httpClient: &http.Client{
			Transport: &http.Transport{
				TLSClientConfig:     &tls.Config{InsecureSkipVerify: cfg.SkipTLSVerify}, //nolint:gosec
				IdleConnTimeout:     60 * time.Second,
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 8,
			},
		},
		deviceToken: cfg.DeviceToken,
		otpCode:     strings.TrimSpace(cfg.OTPCode),
	}
}

// DSMSession 封装可在同一主机多个短生命周期 Adapter 与常驻轮询 Adapter 之间安全共享的群晖 DSM WebAPI 会话。
// 避免短请求 Close() 调用 Logout 误注销 DSM 7 同账号共享的 ContainerManager SID。
type DSMSession struct {
	cli *dsmClient
}

// NewSharedDSMSession 创建可跨多个 Adapter 复用的共享 DSM 会话客户端。
func NewSharedDSMSession(cfg DSMConfig) *DSMSession {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil
	}
	return &DSMSession{cli: newDSMClient(cfg)}
}

// SyncDeviceToken 在共享会话尚未记录设备令牌时补齐数据库中的令牌（不重置已有 SID 或运行期轮换后的新令牌），
// 并清除前置认证冷却态，避免旧的 need_otp 冷却阻断新令牌登录。
func (s *DSMSession) SyncDeviceToken(tok string) {
	tok = strings.TrimSpace(tok)
	if s == nil || s.cli == nil || tok == "" {
		return
	}
	s.cli.mu.Lock()
	if s.cli.deviceToken == "" {
		s.cli.deviceToken = tok
		s.cli.authFailCount = 0
		s.cli.cooldownUntil = time.Time{}
		s.cli.lastAuthErr = nil
	}
	s.cli.mu.Unlock()
}

// Close 主动登出并释放底层 HTTP 空闲连接池（仅在删除设备、凭据变更或进程退出时调用）。
func (s *DSMSession) Close() {
	if s == nil || s.cli == nil {
		return
	}
	s.cli.closeClient()
}

func (c *dsmClient) sessionName() string {
	if s := strings.TrimSpace(c.cfg.Session); s != "" {
		return s
	}
	return dsmSession
}

func (c *dsmClient) closeClient() {
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = c.Logout(ctx)
	cancel()
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

func (c *dsmClient) DeviceToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deviceToken
}

// Login 登录群晖 DSM WebAPI，支持 2FA OTP 动态口令与 device_id (did) 免二次验证令牌。
// 并发调用会合并为一次 HTTP 登录；登录请求期间不持有互斥锁。
func (c *dsmClient) Login(ctx context.Context) (sid string, deviceToken string, err error) {
	sid, err = c.login(ctx)
	return sid, c.DeviceToken(), err
}

func (c *dsmClient) login(ctx context.Context) (string, error) {
	c.mu.Lock()
	if lc := c.inflight; lc != nil {
		c.mu.Unlock()
		select {
		case <-lc.done:
			return lc.sid, lc.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	now := time.Now()
	if c.otpCode == "" && !c.cooldownUntil.IsZero() && now.Before(c.cooldownUntil) && c.lastAuthErr != nil {
		cachedErr := c.lastAuthErr
		c.mu.Unlock()
		return "", cachedErr
	}
	lc := &loginCall{done: make(chan struct{})}
	c.inflight = lc
	otp, did := c.otpCode, c.deviceToken
	c.mu.Unlock()

	go func() {
		loginCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dsmDefaultTimeout)
		sid, newDID, err := c.doLogin(loginCtx, otp, did)
		cancel()

		c.mu.Lock()
		if err == nil {
			c.sid = sid
			if newDID != "" {
				c.deviceToken = newDID
			}
			// OTP 为一次性口令，成功后不再重复提交，后续靠 device_id 续期
			c.otpCode = ""
			c.authFailCount = 0
			c.cooldownUntil = time.Time{}
			c.lastAuthErr = nil
		} else {
			var ae *DSMAuthError
			if errors.As(err, &ae) && (ae.Kind == "login_failed" || ae.Kind == "need_otp" || ae.Kind == "otp_invalid") {
				// 任意鉴权失败（密码错误 / 缺少或失效 OTP）均清空一次性 OTP，确保冷却窗口生效且不再重复提交触发 DSM 自动封锁
				c.otpCode = ""
				c.authFailCount++
				var cd time.Duration
				switch c.authFailCount {
				case 1:
					cd = 30 * time.Second
				case 2:
					cd = 2 * time.Minute
				default:
					cd = 10 * time.Minute
				}
				c.cooldownUntil = time.Now().Add(cd)
				c.lastAuthErr = err
			}
		}
		c.inflight = nil
		lc.sid, lc.err = sid, err
		c.mu.Unlock()
		close(lc.done)
	}()

	select {
	case <-lc.done:
		return lc.sid, lc.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (c *dsmClient) doLogin(ctx context.Context, otp, did string) (string, string, error) {
	if c.cfg.URL == "" || c.cfg.Username == "" {
		return "", "", &DSMAuthError{Kind: "missing_config"}
	}
	vals := url.Values{
		"api":     {"SYNO.API.Auth"},
		"version": {"6"},
		"method":  {"login"},
		"account": {c.cfg.Username},
		"passwd":  {c.cfg.Secret},
		"session": {c.sessionName()},
		"format":  {"sid"},
	}
	if otp != "" {
		vals.Set("otp_code", otp)
		vals.Set("enable_device_token", "yes")
		vals.Set("device_name", "DKStore")
	} else if did != "" {
		vals.Set("device_id", did)
	}

	// 密码通过 POST 表单提交，避免进入 DSM 访问日志的网址参数中
	body, err := c.post(ctx, vals, dsmDefaultTimeout)
	if err != nil {
		return "", "", &DSMAuthError{Kind: "connect_failed", URL: c.cfg.URL, Err: err}
	}
	var authRes struct {
		Success bool `json:"success"`
		Error   struct {
			Code int `json:"code"`
		} `json:"error"`
		Data struct {
			SID string `json:"sid"`
			DID string `json:"did"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &authRes); err != nil {
		return "", "", &DSMAuthError{Kind: "bad_response", Err: err}
	}
	if !authRes.Success || authRes.Data.SID == "" {
		code := authRes.Error.Code
		// DSM SYNO.API.Auth 错误码：403/406 = 需要 2FA OTP；404 = OTP 错误；400 = 账号或密码错误
		switch code {
		case 403, 406:
			return "", "", &DSMAuthError{Code: code, NeedOTP: true, Kind: "need_otp"}
		case 404:
			return "", "", &DSMAuthError{Code: code, NeedOTP: true, Kind: "otp_invalid"}
		}
		return "", "", &DSMAuthError{Code: code, Kind: "login_failed"}
	}
	return authRes.Data.SID, authRes.Data.DID, nil
}

// Logout 注销当前会话（尽力而为）。
func (c *dsmClient) Logout(ctx context.Context) error {
	c.mu.Lock()
	sid := c.sid
	c.sid = ""
	c.mu.Unlock()
	if sid == "" || c.cfg.URL == "" {
		return nil
	}
	_, err := c.post(ctx, url.Values{
		"api":     {"SYNO.API.Auth"},
		"version": {"6"},
		"method":  {"logout"},
		"session": {c.sessionName()},
		"_sid":    {sid},
	}, 10*time.Second)
	return err
}

func (c *dsmClient) post(ctx context.Context, vals url.Values, timeout time.Duration) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, c.cfg.URL+"/webapi/entry.cgi", strings.NewReader(vals.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// currentSID 返回已有 SID；为空时登录。
func (c *dsmClient) currentSID(ctx context.Context) (string, error) {
	c.mu.Lock()
	sid := c.sid
	c.mu.Unlock()
	if sid != "" {
		return sid, nil
	}
	return c.login(ctx)
}

// relogin 在 SID 失效后重登；若其他协程已经换到新的 SID 则直接复用（二次检查）。
func (c *dsmClient) relogin(ctx context.Context, stale string) (string, error) {
	c.mu.Lock()
	if c.sid != "" && c.sid != stale {
		sid := c.sid
		c.mu.Unlock()
		return sid, nil
	}
	if c.sid == stale {
		c.sid = ""
	}
	c.mu.Unlock()
	return c.login(ctx)
}

func (c *dsmClient) call(ctx context.Context, apiName, version, method string, params map[string]string, out any) error {
	sid, err := c.currentSID(ctx)
	if err != nil {
		return err
	}
	err = c.doCall(ctx, sid, apiName, version, method, params, out)
	var de *DSMError
	if errors.As(err, &de) && de.SessionExpired() {
		newSID, loginErr := c.relogin(ctx, sid)
		if loginErr != nil {
			return loginErr
		}
		return c.doCall(ctx, newSID, apiName, version, method, params, out)
	}
	return err
}

func (c *dsmClient) doCall(ctx context.Context, sid, apiName, version, method string, params map[string]string, out any) error {
	vals := url.Values{
		"api":     {apiName},
		"version": {version},
		"method":  {method},
		"_sid":    {sid},
	}
	for k, v := range params {
		vals.Set(k, v)
	}
	timeout := dsmDefaultTimeout
	if method == "build" || method == "build_stream" || (apiName == "SYNO.Docker.Registry" && method == "set") {
		timeout = dsmLongCallTimeout
	}
	body, err := c.post(ctx, vals, timeout)
	if err != nil {
		return err
	}

	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return &dsmDecodeError{API: apiName, Method: method, Err: err}
	}
	if !env.Success {
		return &DSMError{API: apiName, Method: method, Code: env.Error.Code}
	}
	if out != nil && len(env.Data) > 0 {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func jsonParam(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type dsmSysInfo struct {
	Model         string `json:"model"`
	Version       string `json:"version"`
	VersionString string `json:"version_string"`
	// Arch 为归一化后的 CPU 架构（amd64 / arm64 / arm），无法判断时为空
	Arch string `json:"-"`
}

// GetDSMInfo 读取 DSM 版本、型号，并尽量识别 CPU 架构。
func (c *dsmClient) GetDSMInfo(ctx context.Context) (*dsmSysInfo, error) {
	var raw map[string]any
	if err := c.call(ctx, "SYNO.DSM.Info", "2", "getinfo", nil, &raw); err != nil {
		return nil, err
	}
	info := &dsmSysInfo{
		Model:         anyString(raw["model"]),
		Version:       anyString(raw["version"]),
		VersionString: anyString(raw["version_string"]),
	}
	info.Arch = detectArch(raw)
	if info.Arch == "" {
		// SYNO.Core.System info 通常包含 cpu_vendor / cpu_family / cpu_series 等字段
		var sys map[string]any
		if err := c.call(ctx, "SYNO.Core.System", "1", "info", nil, &sys); err == nil {
			info.Arch = detectArch(sys)
			if info.Model == "" {
				info.Model = anyString(sys["model"])
			}
		}
	}
	return info, nil
}

// GetDockerVersion 通过 DSM WebAPI（及本机回环时的套件目录兜底）读取群晖上实际的 Docker 引擎版本号（如 "24.0.2"）。
// 读取不到时返回空串，由上层保持兜底文案。
func (c *dsmClient) GetDockerVersion(ctx context.Context) string {
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// 1. 优先通过 SYNO.Core.Package 读取已安装的 ContainerManager / Docker 套件版本（格式如 "24.0.2-1535"）
	for _, apiVer := range []string{"1", "2"} {
		var listResp struct {
			Packages []struct {
				ID      string `json:"id"`
				Version string `json:"version"`
			} `json:"packages"`
		}
		if err := c.call(pCtx, "SYNO.Core.Package", apiVer, "list", nil, &listResp); err == nil && len(listResp.Packages) > 0 {
			var dockerFallback string
			for _, pkg := range listResp.Packages {
				switch pkg.ID {
				case "ContainerManager":
					if v := extractDSMDockerVersion(pkg.Version); v != "" {
						return v
					}
				case "Docker":
					if v := extractDSMDockerVersion(pkg.Version); v != "" {
						dockerFallback = v
					}
				}
			}
			if dockerFallback != "" {
				return dockerFallback
			}
			break
		}
	}

	for _, pkgID := range []string{"ContainerManager", "Docker"} {
		var getResp struct {
			Version string `json:"version"`
			Package struct {
				Version string `json:"version"`
			} `json:"package"`
		}
		if err := c.call(pCtx, "SYNO.Core.Package", "1", "get", map[string]string{"id": pkgID}, &getResp); err == nil {
			if v := extractDSMDockerVersion(firstNonEmptyStr(getResp.Package.Version, getResp.Version)); v != "" {
				return v
			}
		}
	}

	// 2. 若 DSM 地址指向本机回环（如套件版 DKStore 连接本机 127.0.0.1:5000），尝试读取本机套件 INFO 或二进制版本兜底
	if isLoopbackURL(c.cfg.URL) {
		if v := readLocalSynologyDockerVersion(pCtx); v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func readLocalSynologyDockerVersion(ctx context.Context) string {
	for _, infoPath := range []string{"/var/packages/ContainerManager/INFO", "/var/packages/Docker/INFO"} {
		if b, err := os.ReadFile(infoPath); err == nil && len(b) > 0 {
			for _, line := range strings.Split(string(b), "\n") {
				k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
				if ok && strings.TrimSpace(k) == "version" {
					if ver := extractDSMDockerVersion(strings.Trim(strings.TrimSpace(v), `"'`)); ver != "" {
						return ver
					}
				}
			}
		}
	}
	for _, binPath := range []string{
		"/var/packages/ContainerManager/target/usr/bin/docker",
		"/var/packages/Docker/target/usr/bin/docker",
	} {
		if _, err := os.Stat(binPath); err == nil {
			out, err := exec.CommandContext(ctx, binPath, "--version").Output()
			if err == nil {
				if ver := extractDSMDockerVersion(string(out)); ver != "" {
					return ver
				}
			}
		}
	}
	return ""
}

// extractDSMDockerVersion 从群晖套件版本号（如 "24.0.2-1535"）或 "Docker version 24.0.2, build ..." 中提取纯净版本号。
func extractDSMDockerVersion(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if idx := strings.Index(lower, "docker version "); idx >= 0 {
		s = strings.TrimSpace(s[idx+len("docker version "):])
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexAny(s, "-+, \t\r\n"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return ""
	}
	for _, p := range parts {
		if p == "" {
			return ""
		}
		if _, err := strconv.Atoi(p); err != nil {
			return ""
		}
	}
	return s
}

func anyString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return fmt.Sprintf("%v", t)
	}
	return ""
}

// detectArch 从 DSM 接口返回字段中推断 Docker 平台架构；字段缺失或无法判断时返回空串（未知）。
func detectArch(m map[string]any) string {
	if m == nil {
		return ""
	}
	for _, k := range []string{"arch", "cpu_arch", "architecture", "machine"} {
		if a := normalizeArch(anyString(m[k])); a != "" {
			return a
		}
	}
	// 平台代号（如 synoinfo 的 unique / platform_name），按已知 ARM 平台判断
	for _, k := range []string{"platform", "platform_name", "unique", "cpu_series", "cpu_family"} {
		if a := archFromPlatform(strings.ToLower(anyString(m[k]))); a != "" {
			return a
		}
	}
	vendor := strings.ToLower(anyString(m["cpu_vendor"]))
	if strings.Contains(vendor, "intel") || strings.Contains(vendor, "amd") {
		return "amd64"
	}
	return ""
}

func normalizeArch(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "x86_64", "amd64", "x64", "x86-64":
		return "amd64"
	case "aarch64", "arm64", "armv8":
		return "arm64"
	case "armv7", "armv7l", "armhf", "arm":
		return "arm"
	}
	return ""
}

func archFromPlatform(s string) string {
	if s == "" {
		return ""
	}
	for _, p := range []string{"rtd1296", "rtd1619", "armada37xx", "aarch64", "arm64"} {
		if strings.Contains(s, p) {
			return "arm64"
		}
	}
	for _, p := range []string{"armada370", "armada375", "armada38x", "armada385", "armadaxp", "alpine", "comcerto", "monaco", "hi3535"} {
		if strings.Contains(s, p) {
			return "arm"
		}
	}
	for _, p := range []string{"x86_64", "geminilake", "apollolake", "denverton", "broadwell", "braswell", "v1000", "r1000", "epyc7002", "purley", "kvmx64", "avoton", "cedarview", "bromolow", "grantley"} {
		if strings.Contains(s, p) {
			return "amd64"
		}
	}
	return ""
}

type dsmProjectDetail struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Path         string                 `json:"path"`
	Status       string                 `json:"status"`
	IsPackage    bool                   `json:"is_package"`
	Content      string                 `json:"content"`
	ContainerIDs []string               `json:"containerIds"`
	Containers   []dsmContainerDetailed `json:"containers"`
}

type dsmHealthState struct {
	Status        string                         `json:"Status"`
	FailingStreak int                            `json:"FailingStreak"`
	Log           []platform.HealthProbeLogEntry `json:"Log"`
}

type dsmContainerDetailed struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Image        string            `json:"Image"`
		Hostname     string            `json:"Hostname"`
		Domainname   string            `json:"Domainname"`
		Labels       map[string]string `json:"Labels"`
		ExposedPorts map[string]any    `json:"ExposedPorts"`
		Volumes      map[string]any    `json:"Volumes"`
	} `json:"Config"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          *bool  `json:"RW"`
	} `json:"Mounts"`
	HostConfig      map[string]any `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string]any `json:"Ports"`
	} `json:"NetworkSettings"`
	State struct {
		Status    string         `json:"Status"`
		Running   bool           `json:"Running"`
		StartedAt string         `json:"StartedAt"`
		Health    dsmHealthState `json:"Health"`
	} `json:"State"`
}

type dsmContainerListItem struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Image        string            `json:"Image"`
	ImageAlt     string            `json:"image"`
	ImageID      string            `json:"ImageID"`
	Status       string            `json:"status"`
	UpStatus     string            `json:"up_status"`
	IsPackage    bool              `json:"is_package"`
	Labels       map[string]string `json:"Labels"`
	Config       struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	Ports        []map[string]any `json:"ports"`
	PortBindings []map[string]any `json:"port_bindings"`
	DockerPorts  []map[string]any `json:"Ports"`
	State        struct {
		Status    string         `json:"Status"`
		Running   bool           `json:"Running"`
		StartedAt string         `json:"StartedAt"`
		Health    dsmHealthState `json:"Health"`
	} `json:"State"`
}

func (c dsmContainerListItem) Label(key string) string {
	if c.Labels != nil {
		if v, ok := c.Labels[key]; ok && v != "" {
			return v
		}
	}
	if c.Config.Labels != nil {
		if v, ok := c.Config.Labels[key]; ok {
			return v
		}
	}
	return ""
}

func (c dsmContainerListItem) EffectiveLabels() map[string]string {
	if len(c.Labels) > 0 && len(c.Config.Labels) == 0 {
		return c.Labels
	}
	if len(c.Config.Labels) > 0 && len(c.Labels) == 0 {
		return c.Config.Labels
	}
	if len(c.Labels) == 0 && len(c.Config.Labels) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.Config.Labels)+len(c.Labels))
	for k, v := range c.Config.Labels {
		out[k] = v
	}
	for k, v := range c.Labels {
		out[k] = v
	}
	return out
}

func (c dsmContainerListItem) NormalizedState() string {
	for _, raw := range []string{c.State.Status, c.Status} {
		st := strings.ToLower(strings.TrimSpace(raw))
		if st == "" {
			continue
		}
		if st == "running" || st == "up" || strings.HasPrefix(st, "up ") {
			return "running"
		}
		return st
	}
	if c.State.Running {
		return "running"
	}
	up := strings.ToLower(strings.TrimSpace(c.UpStatus))
	if up == "up" || strings.HasPrefix(up, "up ") {
		return "running"
	}
	return ""
}

func (c dsmContainerListItem) IsRunning() bool {
	return c.State.Running || c.NormalizedState() == "running"
}

type dsmCPUUsage struct {
	TotalUsage  uint64   `json:"total_usage"`
	PercpuUsage []uint64 `json:"percpu_usage"`
}

type dsmCPUStats struct {
	CPUUsage       dsmCPUUsage `json:"cpu_usage"`
	SystemCPUUsage uint64      `json:"system_cpu_usage"`
	OnlineCPUs     int         `json:"online_cpus"`
}

type dsmMemoryStats struct {
	Usage    uint64            `json:"usage"`
	MaxUsage uint64            `json:"max_usage"`
	Limit    uint64            `json:"limit"`
	Stats    map[string]uint64 `json:"stats"`
}

type dsmContainerStat struct {
	Name        string         `json:"name"`
	CPU         float64        `json:"cpu"`
	Memory      int64          `json:"memory"`
	MemoryLimit int64          `json:"memory_limit"`
	CPUStats    dsmCPUStats    `json:"cpu_stats"`
	PreCPUStats dsmCPUStats    `json:"precpu_stats"`
	MemoryStats dsmMemoryStats `json:"memory_stats"`
}

type dsmImageListItem struct {
	ID         string   `json:"id"`
	Repository string   `json:"repository"`
	Tags       []string `json:"tags"`
	Digest     string   `json:"digest"`
}

func (c *dsmClient) ListProjects(ctx context.Context) ([]dsmProject, error) {
	var data map[string]dsmProject
	if err := c.call(ctx, "SYNO.Docker.Project", "1", "list", nil, &data); err != nil {
		return nil, err
	}
	out := make([]dsmProject, 0, len(data))
	for k, p := range data {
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

func (c *dsmClient) GetProject(ctx context.Context, id string) (*dsmProjectDetail, error) {
	var detail dsmProjectDetail
	if err := c.call(ctx, "SYNO.Docker.Project", "1", "get", map[string]string{
		"id": jsonParam(id),
	}, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

func (c *dsmClient) ListContainers(ctx context.Context) ([]dsmContainerListItem, error) {
	var data struct {
		Containers []dsmContainerListItem `json:"containers"`
	}
	if err := c.call(ctx, "SYNO.Docker.Container", "1", "list", map[string]string{
		"limit":  "-1",
		"offset": "0",
	}, &data); err != nil {
		return nil, err
	}
	return data.Containers, nil
}

func (c *dsmClient) ContainerStats(ctx context.Context) (map[string]dsmContainerStat, error) {
	var raw json.RawMessage
	if err := c.call(ctx, "SYNO.Docker.Container", "1", "stats", nil, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]dsmContainerStat)
	var wrap struct {
		Containers []dsmContainerStat          `json:"containers"`
		Stats      map[string]dsmContainerStat `json:"stats"`
	}
	if json.Unmarshal(raw, &wrap) == nil && (wrap.Containers != nil || wrap.Stats != nil) {
		for k, v := range wrap.Stats {
			out[strings.TrimPrefix(k, "/")] = v
		}
		for _, item := range wrap.Containers {
			name := strings.TrimPrefix(item.Name, "/")
			if name != "" {
				out[name] = item
			}
		}
		return out, nil
	}
	var direct map[string]dsmContainerStat
	if err := json.Unmarshal(raw, &direct); err != nil {
		return nil, err
	}
	for k, v := range direct {
		out[strings.TrimPrefix(k, "/")] = v
	}
	return out, nil
}

func (c *dsmClient) ListImages(ctx context.Context) ([]dsmImageListItem, error) {
	var data struct {
		Images []dsmImageListItem `json:"images"`
	}
	if err := c.call(ctx, "SYNO.Docker.Image", "1", "list", map[string]string{
		"limit":  "-1",
		"offset": "0",
	}, &data); err != nil {
		return nil, err
	}
	return data.Images, nil
}

// taskFailure 从任务状态响应中识别失败标志，返回失败原因（未失败时返回空串）。
func taskFailure(st map[string]any) string {
	for _, k := range []string{"error", "err", "error_msg", "errmsg"} {
		switch v := st[k].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return v
			}
		case map[string]any:
			if code := anyFloat(v["code"]); code != 0 {
				return fmt.Sprintf("code=%v", code)
			}
		case bool:
			if v {
				return k
			}
		}
	}
	for _, k := range []string{"failed", "fail", "is_failed"} {
		if b, ok := st[k].(bool); ok && b {
			return k
		}
	}
	for _, k := range []string{"status", "state", "result"} {
		s := strings.ToLower(anyString(st[k]))
		switch s {
		case "fail", "failed", "error", "aborted", "cancelled", "canceled":
			return s
		}
	}
	return ""
}

func anyBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "yes" || t == "1"
	case float64:
		return t != 0
	}
	return false
}

func anyFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case string:
		var f float64
		_, _ = fmt.Sscanf(t, "%g", &f)
		return f
	}
	return 0
}

// taskPollInterval 为任务状态轮询间隔（测试中可调小）。
var taskPollInterval = 1200 * time.Millisecond

// splitDSMRegistryAndRepo 拆分群晖 SYNO.Docker.Image.pull_start 所需的 registry 地址与不含域名前缀的 repository（附录 E.1）：
// 若首段路径包含 '.' / ':' 或为 'localhost'（如 ghcr.io/kukushouhou/card-bill-assistant），
// 提取域名作为 registry="https://<host>" 并剥离前缀；若域名为 docker.io 系列则 registry="" 且仅剥离 docker.io/ 前缀。
func splitDSMRegistryAndRepo(repository string) (registryURL, strippedRepo string) {
	r := strings.TrimSpace(repository)
	first, rest, hasSlash := strings.Cut(r, "/")
	if !hasSlash || rest == "" {
		return "", r
	}
	if strings.Contains(first, ".") || strings.Contains(first, ":") || strings.EqualFold(first, "localhost") {
		switch strings.ToLower(first) {
		case "docker.io", "index.docker.io", "registry-1.docker.io":
			return "", rest
		default:
			return "https://" + first, rest
		}
	}
	return "", r
}

// decodeRegistryAuth 从 Docker X-Registry-Auth Base64 头中解析可选的仓库账号与密码。
func decodeRegistryAuth(b64 string) (user, pass string) {
	b64 = strings.TrimSpace(b64)
	if b64 == "" {
		return "", ""
	}
	for _, enc := range []*base64.Encoding{
		base64.URLEncoding,
		base64.RawURLEncoding,
		base64.StdEncoding,
		base64.RawStdEncoding,
	} {
		raw, err := enc.DecodeString(b64)
		if err != nil || len(raw) == 0 {
			continue
		}
		var payload struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if json.Unmarshal(raw, &payload) == nil && payload.Username != "" {
			return payload.Username, payload.Password
		}
	}
	return "", ""
}

// PullImage 通过 SYNO.Docker.Image (pull_start + pull_status) 拉取目标镜像并回报进度。
func (c *dsmClient) PullImage(
	ctx context.Context,
	repository, tag, authUser, authPass string,
	onProgress func(platform.PullProgress),
) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dsmLongCallTimeout)
		defer cancel()
	}
	if tag == "" {
		tag = "latest"
	}
	registryURL, strippedRepo := splitDSMRegistryAndRepo(repository)
	if registryURL != "" {
		registryURL = c.ensureRegistryRegistered(ctx, registryURL)
	}
	params := map[string]string{
		"registry":   jsonParam(registryURL),
		"repository": jsonParam(strippedRepo),
		"tag":        jsonParam(tag),
	}
	if authUser != "" {
		params["username"] = jsonParam(authUser)
		params["password"] = jsonParam(authPass)
	}

	if onProgress != nil {
		onProgress(platform.PullProgress{
			Phase:      "pulling",
			StatusText: fmt.Sprintf("Pulling %s:%s", repository, tag),
			Percent:    0,
			LogChunk:   fmt.Sprintf("Pulling %s:%s via DSM WebAPI...\r\n", repository, tag),
		})
	}

	var startRes struct {
		TaskID string `json:"task_id"`
	}
	if err := c.call(ctx, "SYNO.Docker.Image", "1", "pull_start", params, &startRes); err != nil {
		return err
	}
	if startRes.TaskID == "" {
		if onProgress != nil {
			onProgress(platform.PullProgress{
				Phase:      "pulling",
				StatusText: "Pull complete",
				Percent:    85,
				LogChunk:   fmt.Sprintf("Pull complete: %s:%s\r\n", repository, tag),
			})
		}
		return nil
	}

	ticker := time.NewTicker(taskPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			var st map[string]any
			if err := c.call(ctx, "SYNO.Docker.Image", "1", "pull_status", map[string]string{
				"task_id": jsonParam(startRes.TaskID),
			}, &st); err != nil {
				return err
			}
			if reason := taskFailure(st); reason != "" {
				return i18n.NewHostError("dsm.task_failed", nil, "pull_status", reason)
			}
			finished := anyBool(st["finished"])
			if onProgress != nil {
				_, hasDownloadedField := st["downloaded"]
				downloaded := anyFloat(st["downloaded"])
				current := int64(anyFloat(st["current"]))
				total := int64(anyFloat(st["total"]))
				rawPct := int(downloaded * 100)
				if !hasDownloadedField && rawPct <= 0 && total > 0 {
					rawPct = int(current * 100 / total)
				}
				if rawPct > 99 && !finished {
					rawPct = 99
				}
				if rawPct < 0 {
					rawPct = 0
				}
				pct := rawPct * 85 / 100
				if finished {
					pct = 85
				} else if pct >= 85 {
					pct = 84
				}
				chunk := ""
				if !finished && rawPct > 0 {
					chunk = fmt.Sprintf("\r\x1b[2KPulling %s:%s ... %d%%", strippedRepo, tag, rawPct)
				}
				onProgress(platform.PullProgress{
					Phase:           "pulling",
					StatusText:      fmt.Sprintf("Pulling %s:%s", repository, tag),
					DownloadedBytes: current,
					TotalBytes:      total,
					Percent:         pct,
					LogChunk:        chunk,
				})
			}
			if finished {
				if onProgress != nil {
					onProgress(platform.PullProgress{
						Phase:      "pulling",
						StatusText: "Pull complete",
						Percent:    85,
						LogChunk:   fmt.Sprintf("\r\x1b[2K\x1b[32m✔\x1b[0m Pull complete: %s:%s\r\n", repository, tag),
					})
				}
				return nil
			}
		}
	}
}

// dsmStreamDaemonError 表示 build_stream 实时终端输出中明确包含守护进程或仓库拉取致命错误。
type dsmStreamDaemonError struct {
	Line string
}

func (e *dsmStreamDaemonError) Error() string { return e.Line }

// ProjectBuildError 表示 Project 更新/重建失败；YAMLWritten 表示新 YAML 是否已写入 DSM（需要回写原内容）。
type ProjectBuildError struct {
	YAMLWritten bool
	Err         error
}

func (e *ProjectBuildError) Error() string { return e.Localize(i18n.ZhCN) }
func (e *ProjectBuildError) Unwrap() error { return e.Err }
func (e *ProjectBuildError) Localize(lang i18n.Lang) string {
	if !e.YAMLWritten {
		return i18n.NewHostError("dsm.project_update_fail", e.Err).Localize(lang)
	}
	return i18n.NewHostError("dsm.build_failed", e.Err).Localize(lang)
}

// UpdateAndBuildProject 通过 SYNO.Docker.Project 更新 compose.yaml 内容并触发重建（兼容无流回调调用）。
func (c *dsmClient) UpdateAndBuildProject(ctx context.Context, projectID, content string) error {
	return c.UpdateAndBuildProjectStream(ctx, projectID, content, nil)
}

// UpdateAndBuildProjectStream 通过 SYNO.Docker.Project 写入新版 compose.yaml 并实时流式读取 build_stream 输出。
// build_stream 与 build 均失败时返回 *ProjectBuildError{YAMLWritten: true}，由调用方写回原 YAML。
func (c *dsmClient) UpdateAndBuildProjectStream(ctx context.Context, projectID, content string, onChunk func(chunk string)) error {
	return c.UpdateAndBuildProjectStreamWithBeforeBuild(ctx, projectID, content, nil, onChunk)
}

// UpdateAndBuildProjectStreamWithBeforeBuild 在成功写入新版 compose.yaml 后、调用 build_stream 前执行 beforeBuild 钩子
// （用于在镜像已本地就绪时通过 SYNO.Docker.Container.stop 优雅停掉旧容器，避免群晖 docker_event_watcherd 误报「容器意外停止」）。
func (c *dsmClient) UpdateAndBuildProjectStreamWithBeforeBuild(
	ctx context.Context,
	projectID, content string,
	beforeBuild func(),
	onChunk func(chunk string),
) error {
	if err := c.call(ctx, "SYNO.Docker.Project", "1", "update", map[string]string{
		"id":      jsonParam(projectID),
		"content": jsonParam(content),
	}, nil); err != nil {
		return &ProjectBuildError{YAMLWritten: false, Err: err}
	}
	if beforeBuild != nil {
		beforeBuild()
	}
	if err := c.buildProjectWithStream(ctx, projectID, onChunk); err != nil {
		return &ProjectBuildError{YAMLWritten: true, Err: err}
	}
	return nil
}

// buildProject 优先调用实时流式 build_stream，失败再回退 build。
func (c *dsmClient) buildProject(ctx context.Context, projectID string) error {
	return c.buildProjectWithStream(ctx, projectID, nil)
}

func (c *dsmClient) buildProjectWithStream(ctx context.Context, projectID string, onChunk func(chunk string)) error {
	errStream := c.buildProjectStream(ctx, projectID, onChunk)
	if errStream == nil {
		return nil
	}
	var daemonErr *dsmStreamDaemonError
	if errors.As(errStream, &daemonErr) {
		return errStream
	}
	params := map[string]string{"id": jsonParam(projectID)}
	errBuild := c.call(ctx, "SYNO.Docker.Project", "1", "build", params, nil)
	if errBuild == nil {
		return nil
	}
	return fmt.Errorf("build_stream: %s; build: %s", errStream.Error(), errBuild.Error())
}

// buildProjectStream 调用 SYNO.Docker.Project (method=build_stream)，以 2048 字节块增量读取流式日志并回调 onChunk（附录 E.1）。
// 若响应为 DSM JSON 错误信封（如会话失效或接口报错）则解析为 *DSMError（支持会话自动重登重试）；
// 若流中检测到致命 docker compose / daemon 拉取错误则返回 *dsmStreamDaemonError。
func (c *dsmClient) buildProjectStream(ctx context.Context, projectID string, onChunk func(chunk string)) error {
	sid, err := c.currentSID(ctx)
	if err != nil {
		return err
	}
	err = c.doBuildProjectStream(ctx, sid, projectID, onChunk)
	var de *DSMError
	if errors.As(err, &de) && de.SessionExpired() {
		newSID, loginErr := c.relogin(ctx, sid)
		if loginErr != nil {
			return loginErr
		}
		return c.doBuildProjectStream(ctx, newSID, projectID, onChunk)
	}
	return err
}

func (c *dsmClient) doBuildProjectStream(ctx context.Context, sid, projectID string, onChunk func(chunk string)) error {
	cctx, cancel := context.WithTimeout(ctx, dsmLongCallTimeout)
	defer cancel()

	vals := url.Values{
		"api":     {"SYNO.Docker.Project"},
		"version": {"1"},
		"method":  {"build_stream"},
		"id":      {jsonParam(projectID)},
		"_sid":    {sid},
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, c.cfg.URL+"/webapi/entry.cgi", strings.NewReader(vals.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	parser := platform.NewComposeStreamParser()
	buf := make([]byte, 2048)
	var headBuf bytes.Buffer
	var rawStream bytes.Buffer
	decidedNotJSON := false

	flushHeadAsStream := func() {
		if decidedNotJSON {
			return
		}
		decidedNotJSON = true
		if headBuf.Len() > 0 {
			s := headBuf.String()
			headBuf.Reset()
			rawStream.WriteString(s)
			parser.Feed(s)
			if onChunk != nil {
				onChunk(s)
			}
		}
	}

	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			chunkBytes := buf[:n]
			if !decidedNotJSON {
				headBuf.Write(chunkBytes)
				trimmed := bytes.TrimSpace(headBuf.Bytes())
				if len(trimmed) > 0 && trimmed[0] != '{' {
					flushHeadAsStream()
				} else if headBuf.Len() > 4096 {
					flushHeadAsStream()
				}
			} else {
				s := string(chunkBytes)
				rawStream.WriteString(s)
				parser.Feed(s)
				if onChunk != nil {
					onChunk(s)
				}
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			return rErr
		}
	}

	if !decidedNotJSON && headBuf.Len() > 0 {
		var env struct {
			Success *bool `json:"success"`
			Error   struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(bytes.TrimSpace(headBuf.Bytes()), &env) == nil && env.Success != nil {
			if !*env.Success {
				return &DSMError{API: "SYNO.Docker.Project", Method: "build_stream", Code: env.Error.Code}
			}
			return nil
		}
		flushHeadAsStream()
	}

	parser.Flush()
	if fatal := parser.FatalError(); fatal != "" {
		return &dsmStreamDaemonError{Line: fatal}
	}
	if exitErr := detectDSMStreamNonZeroExit(rawStream.String()); exitErr != "" {
		return &dsmStreamDaemonError{Line: exitErr}
	}
	return nil
}

// detectDSMStreamNonZeroExit 检测群晖 SYNO.Docker.Project *_stream 响应尾部的 "Exit status: <N>" 非零退出码。
func detectDSMStreamNonZeroExit(raw string) string {
	var lastNonEmpty string
	var nonZeroExit string
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		clean := strings.TrimSpace(platform.StripANSI(line))
		if clean == "" {
			continue
		}
		low := strings.ToLower(clean)
		if strings.HasPrefix(low, "exit status:") {
			codeStr := strings.TrimSpace(clean[len("exit status:"):])
			if code, err := strconv.Atoi(codeStr); err == nil {
				if code != 0 {
					nonZeroExit = clean
				} else {
					nonZeroExit = ""
				}
				continue
			}
		}
		lastNonEmpty = clean
	}
	if nonZeroExit == "" {
		return ""
	}
	if lastNonEmpty != "" {
		return lastNonEmpty + " (" + nonZeroExit + ")"
	}
	return nonZeroExit
}

// UpgradeByRepository 通过 SYNO.Docker.Image (upgrade_start + upgrade_status) 重建使用该镜像的独立容器。
func (c *dsmClient) UpgradeByRepository(ctx context.Context, repository string) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dsmLongCallTimeout)
		defer cancel()
	}
	regURL, strippedRepo := splitDSMRegistryAndRepo(repository)
	if regURL == "" && strippedRepo != "" {
		repository = strippedRepo
	}
	var startRes struct {
		TaskID string `json:"task_id"`
	}
	if err := c.call(ctx, "SYNO.Docker.Image", "1", "upgrade_start", map[string]string{
		"repository": jsonParam(repository),
	}, &startRes); err != nil {
		return err
	}
	if startRes.TaskID == "" {
		return nil
	}
	ticker := time.NewTicker(taskPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			var st map[string]any
			if err := c.call(ctx, "SYNO.Docker.Image", "1", "upgrade_status", map[string]string{
				"task_id": jsonParam(startRes.TaskID),
			}, &st); err != nil {
				return err
			}
			if reason := taskFailure(st); reason != "" {
				return i18n.NewHostError("dsm.task_failed", nil, "upgrade_status", reason)
			}
			if anyBool(st["finished"]) {
				return nil
			}
		}
	}
}

func stripComposeRecreateHashPrefix(name string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	prefix, rest, ok := strings.Cut(clean, "_")
	if !ok || len(prefix) < 6 || len(prefix) > 64 || rest == "" {
		return ""
	}
	for i := 0; i < len(prefix); i++ {
		ch := prefix[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return ""
		}
	}
	return rest
}

func sameContainerID(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return true
	}
	return a == b || strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func isDSMContainerNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	var de *DSMError
	if errors.As(err, &de) && (de.Code == 1301 || de.Code == 1200) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "no such container")
}

// callContainerByName 调用按 name 定位的 SYNO.Docker.Container 接口；
// 当群晖 Container.list 缓存了 Compose 重建临时前缀（如 4db1da2f4cf4_comfy-colab-kit）导致返回 1301 No such container 时，自动剥离十六进制前缀重试真实容器名。
func (c *dsmClient) callContainerByName(ctx context.Context, method, name string, extraParams map[string]string, out any) error {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	buildParams := func(target string) map[string]string {
		p := make(map[string]string, len(extraParams)+1)
		for k, v := range extraParams {
			p[k] = v
		}
		p["name"] = jsonParam(target)
		return p
	}
	err := c.call(ctx, "SYNO.Docker.Container", "1", method, buildParams(clean), out)
	if isDSMContainerNotFoundErr(err) {
		if stripped := stripComposeRecreateHashPrefix(clean); stripped != "" && stripped != clean {
			if retryErr := c.call(ctx, "SYNO.Docker.Container", "1", method, buildParams(stripped), out); retryErr == nil {
				return nil
			}
		}
	}
	return err
}

// GetContainerDetails 读取单个容器的 DSM profile 与底层 Docker Engine details（含 Mounts 命名卷与绑定目录）。
func (c *dsmClient) GetContainerDetails(ctx context.Context, name string) (profile map[string]any, details dsmContainerDetailed, err error) {
	var data struct {
		Profile map[string]any       `json:"profile"`
		Details dsmContainerDetailed `json:"details"`
	}
	if err := c.callContainerByName(ctx, "get", name, nil, &data); err != nil {
		return nil, dsmContainerDetailed{}, err
	}
	if data.Profile != nil {
		normalizeProfilePortBindings(data.Profile)
	}
	return data.Profile, data.Details, nil
}

// GetContainerProfile 读取单个容器的 DSM profile 配置及当前运行状态。
// 参考群晖前端 BJ(profile) 逻辑：若 port_bindings 中某项的 type 为 "tcp_udp"，拆分为 "tcp" 与 "udp" 两条记录以兼容 create 接口。
func (c *dsmClient) GetContainerProfile(ctx context.Context, name string) (profile map[string]any, running bool, err error) {
	var data struct {
		Profile map[string]any `json:"profile"`
		Details struct {
			State struct {
				Running bool `json:"Running"`
			} `json:"State"`
		} `json:"details"`
	}
	if err := c.callContainerByName(ctx, "get", name, nil, &data); err != nil {
		return nil, false, err
	}
	if data.Profile == nil {
		return nil, false, fmt.Errorf("empty container profile for %s", name)
	}
	normalizeProfilePortBindings(data.Profile)
	return data.Profile, data.Details.State.Running, nil
}

// GetContainerAllPortsForID 读取群晖单个容器明确配置的全部宿主机端口映射及底层真实容器名（不做网页协议/回环过滤，并校验 expectedID 防止同名误关联）。
func (c *dsmClient) GetContainerAllPortsForID(ctx context.Context, name, expectedID string) ([]platform.PortBinding, string, error) {
	var data struct {
		Profile map[string]any       `json:"profile"`
		Details dsmContainerDetailed `json:"details"`
	}
	if err := c.callContainerByName(ctx, "get", name, nil, &data); err != nil {
		return nil, "", err
	}
	if expectedID != "" && data.Details.ID != "" && !sameContainerID(data.Details.ID, expectedID) {
		return nil, "", fmt.Errorf("container %s id mismatch: got %s, want %s", name, data.Details.ID, expectedID)
	}
	var raw []platform.PortBinding
	if data.Profile != nil {
		normalizeProfilePortBindings(data.Profile)
		raw = append(raw, extractDSMPorts(data.Profile)...)
	}
	raw = append(raw, extractDSMDetailedAllPorts(data.Details, nil)...)
	realName := strings.TrimPrefix(strings.TrimSpace(data.Details.Name), "/")
	return dedupRawPortBindings(raw), realName, nil
}

// GetContainerAllPorts 读取群晖单个容器明确配置的全部宿主机端口映射（不做网页协议/回环过滤，供端口冲突检测与空闲端口分配使用）。
func (c *dsmClient) GetContainerAllPorts(ctx context.Context, name string) ([]platform.PortBinding, error) {
	pts, _, err := c.GetContainerAllPortsForID(ctx, name, "")
	return pts, err
}

// GetContainerWebPorts 读取群晖单个容器明确配置的对外 Web 映射端口（仅采集真实端口映射，不对 host 网络模式读取 ExposedPorts 猜测端口）。
func (c *dsmClient) GetContainerWebPorts(ctx context.Context, name string) ([]platform.PortBinding, error) {
	raw, err := c.GetContainerAllPorts(ctx, name)
	if err != nil {
		return nil, err
	}
	return platform.FilterAndSortWebPorts(raw), nil
}

// StopContainer 停止指定名称的独立容器。
func (c *dsmClient) StopContainer(ctx context.Context, name string) error {
	return c.callContainerByName(ctx, "stop", name, nil, nil)
}

// DeleteContainer 删除指定名称的独立容器（不保留旧 profile，以便随后同名重建）。
// 破坏性删除绝不沿用 callContainerByName 的十六进制前缀剥离重试，防止清理 4db1da2f4cf4_myapp 残留容器返回 1301/1200 时误删正在运行的同名容器 myapp。
func (c *dsmClient) DeleteContainer(ctx context.Context, name string) error {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	return c.call(ctx, "SYNO.Docker.Container", "1", "delete", map[string]string{
		"name":             jsonParam(clean),
		"force":            "false",
		"preserve_profile": "false",
	}, nil)
}

// DeleteContainerForce 强制删除指定名称的容器（用于清理带非法匿名卷或重建残留的旧容器）。
// 同 DeleteContainer，严禁在删除失败时剥离十六进制前缀重试。
func (c *dsmClient) DeleteContainerForce(ctx context.Context, name string) error {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	return c.call(ctx, "SYNO.Docker.Container", "1", "delete", map[string]string{
		"name":             jsonParam(clean),
		"force":            "true",
		"preserve_profile": "false",
	}, nil)
}

// CreateContainer 根据 DSM profile 创建独立容器，并按 runInstantly 决定是否立即启动。
func (c *dsmClient) CreateContainer(ctx context.Context, profile map[string]any, runInstantly bool) error {
	return c.call(ctx, "SYNO.Docker.Container", "1", "create", map[string]string{
		"is_run_instantly": strconv.FormatBool(runInstantly),
		"profile":          jsonParam(profile),
	}, nil)
}

// normalizeProfilePortBindings 将 profile["port_bindings"] 中 type=="tcp_udp" 的条目拆分为 tcp 与 udp 两条。
func normalizeProfilePortBindings(profile map[string]any) {
	if profile == nil {
		return
	}
	raw, ok := profile["port_bindings"].([]any)
	if !ok || len(raw) == 0 {
		return
	}
	expanded := make([]any, 0, len(raw))
	changed := false
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			expanded = append(expanded, item)
			continue
		}
		if strings.EqualFold(anyString(m["type"]), "tcp_udp") {
			changed = true
			tcpItem := cloneProfile(m)
			tcpItem["type"] = "tcp"
			udpItem := cloneProfile(m)
			udpItem["type"] = "udp"
			expanded = append(expanded, tcpItem, udpItem)
		} else {
			expanded = append(expanded, item)
		}
	}
	if changed {
		profile["port_bindings"] = expanded
	}
}

// cloneProfile 深拷贝容器 profile 字典，避免修改新配置时污染失败回滚用的备份。
func cloneProfile(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out
	}
	var dst map[string]any
	if err := json.Unmarshal(b, &dst); err != nil {
		return nil
	}
	return dst
}

// GetHostMetrics 通过群晖 DSM WebAPI 读取宿主机实时 CPU、物理内存与各存储空间容量（免 SSH 模式专用）。
func (c *dsmClient) GetHostMetrics(ctx context.Context) (*platform.HostRuntimeStat, error) {
	var util struct {
		CPU struct {
			UserLoad   float64 `json:"user_load"`
			SystemLoad float64 `json:"system_load"`
			OtherLoad  float64 `json:"other_load"`
		} `json:"cpu"`
		Memory struct {
			MemorySize int64   `json:"memory_size"`
			TotalReal  int64   `json:"total_real"`
			AvailReal  int64   `json:"avail_real"`
			Buffer     int64   `json:"buffer"`
			Cached     int64   `json:"cached"`
			RealUsage  float64 `json:"real_usage"`
		} `json:"memory"`
	}
	if err := c.call(ctx, "SYNO.Core.System.Utilization", "1", "get", nil, &util); err != nil {
		return nil, err
	}

	cpuPct := util.CPU.UserLoad + util.CPU.SystemLoad + util.CPU.OtherLoad
	if cpuPct < 0 {
		cpuPct = 0
	}
	if cpuPct > 100 {
		cpuPct = 100
	}
	cpuPct = float64(int(cpuPct*10+0.5)) / 10

	totalKB := util.Memory.TotalReal
	if totalKB <= 0 {
		totalKB = util.Memory.MemorySize
	}
	var memTotalBytes, memUsedBytes int64
	if totalKB > 0 {
		memTotalBytes = totalKB * 1024
		availKB := util.Memory.AvailReal + util.Memory.Buffer + util.Memory.Cached
		if util.Memory.TotalReal > 0 && availKB > 0 && availKB <= util.Memory.TotalReal {
			memUsedBytes = (util.Memory.TotalReal - availKB) * 1024
		} else if util.Memory.RealUsage > 0 {
			memUsedBytes = int64(float64(memTotalBytes) * util.Memory.RealUsage / 100.0)
		}
		if memUsedBytes < 0 {
			memUsedBytes = 0
		}
		if memUsedBytes > memTotalBytes {
			memUsedBytes = memTotalBytes
		}
	}

	c.mu.Lock()
	cores := c.cachedCores
	probed := c.coresProbed
	c.mu.Unlock()
	if !probed {
		var sysInfo map[string]any
		if err := c.call(ctx, "SYNO.Core.System", "1", "info", nil, &sysInfo); err == nil {
			if parsed := parseLeadingInt(anyString(sysInfo["cpu_cores"])); parsed > 0 {
				cores = parsed
				c.mu.Lock()
				c.cachedCores = cores
				c.coresProbed = true
				c.mu.Unlock()
			}
		}
	}

	disks := c.fetchDSMVolumes(ctx)

	return &platform.HostRuntimeStat{
		Online:        true,
		CPUPercent:    cpuPct,
		CPUCores:      cores,
		MemUsedBytes:  memUsedBytes,
		MemTotalBytes: memTotalBytes,
		Disks:         disks,
		SampledAt:     time.Now().Unix(),
	}, nil
}

func (c *dsmClient) fetchDSMVolumes(ctx context.Context) []platform.DiskStat {
	var sysStorage struct {
		VolInfo []struct {
			Name      string `json:"name"`
			Desc      string `json:"desc"`
			TotalSize any    `json:"total_size"`
			UsedSize  any    `json:"used_size"`
		} `json:"vol_info"`
	}
	if err := c.call(ctx, "SYNO.Core.System", "1", "info", map[string]string{"type": "storage"}, &sysStorage); err == nil && len(sysStorage.VolInfo) > 0 {
		out := make([]platform.DiskStat, 0, len(sysStorage.VolInfo))
		for _, v := range sysStorage.VolInfo {
			total := parseAnyInt64(v.TotalSize)
			used := parseAnyInt64(v.UsedSize)
			if total <= 0 {
				continue
			}
			if used < 0 {
				used = 0
			}
			if used > total {
				used = total
			}
			out = append(out, platform.DiskStat{
				Mount:      normalizeDSMVolumeMount(v.Name, ""),
				Label:      strings.TrimSpace(v.Desc),
				TotalBytes: total,
				UsedBytes:  used,
				FreeBytes:  total - used,
			})
		}
		if len(out) > 0 {
			sortDSMVolumeDisks(out)
			return out
		}
	}

	var stResp struct {
		Volumes []struct {
			ID          string `json:"id"`
			VolPath     string `json:"vol_path"`
			Description string `json:"description"`
			Size        struct {
				Total any `json:"total"`
				Used  any `json:"used"`
			} `json:"size"`
		} `json:"volumes"`
	}
	if err := c.call(ctx, "SYNO.Storage.CGI.Storage", "1", "load_info", nil, &stResp); err == nil && len(stResp.Volumes) > 0 {
		out := make([]platform.DiskStat, 0, len(stResp.Volumes))
		for _, v := range stResp.Volumes {
			total := parseAnyInt64(v.Size.Total)
			used := parseAnyInt64(v.Size.Used)
			if total <= 0 {
				continue
			}
			if used < 0 {
				used = 0
			}
			if used > total {
				used = total
			}
			out = append(out, platform.DiskStat{
				Mount:      normalizeDSMVolumeMount(v.ID, v.VolPath),
				Label:      strings.TrimSpace(v.Description),
				TotalBytes: total,
				UsedBytes:  used,
				FreeBytes:  total - used,
			})
		}
		sortDSMVolumeDisks(out)
		return out
	}
	return nil
}

func normalizeDSMVolumeMount(id, volPath string) string {
	vp := strings.TrimSpace(volPath)
	if strings.HasPrefix(vp, "/") {
		return vp
	}
	raw := strings.TrimSpace(id)
	if strings.HasPrefix(raw, "/") {
		return raw
	}
	// 如 "volume_1" -> "/volume1"
	cleaned := strings.ReplaceAll(strings.ToLower(raw), "_", "")
	if cleaned != "" {
		return "/" + cleaned
	}
	return "/volume1"
}

func sortDSMVolumeDisks(disks []platform.DiskStat) {
	if len(disks) <= 1 {
		return
	}
	for i := 0; i < len(disks); i++ {
		for j := i + 1; j < len(disks); j++ {
			ni := parseLeadingInt(strings.TrimPrefix(disks[i].Mount, "/volume"))
			nj := parseLeadingInt(strings.TrimPrefix(disks[j].Mount, "/volume"))
			swap := false
			if ni > 0 && nj > 0 && ni != nj {
				swap = ni > nj
			} else {
				swap = disks[i].Mount > disks[j].Mount
			}
			if swap {
				disks[i], disks[j] = disks[j], disks[i]
			}
		}
	}
}

func parseAnyInt64(v any) int64 {
	switch t := v.(type) {
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	}
	return 0
}

func parseLeadingInt(s string) int {
	s = strings.TrimSpace(s)
	var digits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		} else {
			break
		}
	}
	if digits.Len() == 0 {
		return 0
	}
	n, _ := strconv.Atoi(digits.String())
	return n
}
