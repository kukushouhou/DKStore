// Package api 提供 HTTP API（/api/v1）与前端静态资源服务（实施文档 §10.1 / §10.4）。
package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/auth"
	"github.com/kukushouhou/DKStore/internal/checker"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/hostauth"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/meta"
	"github.com/kukushouhou/DKStore/internal/notify"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/selfupdate"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/transport"
	"github.com/kukushouhou/DKStore/internal/updater"
	"github.com/kukushouhou/DKStore/internal/version"
)

// Deps 汇总 API 层所需的全部业务服务。
type Deps struct {
	Log        *slog.Logger
	Store      *store.Store
	Auth       *auth.Service
	Hosts      *host.Registry
	Reg        *registry.Client
	Ignore     *ignore.Service
	Notify     *notify.Service
	Checker    *checker.Service
	Updater    *updater.Service
	SelfUpdate *selfupdate.Service
	Assets     fs.FS
}

// Server 组装 HTTP 路由。
type Server struct {
	d Deps

	loginLimitMu    sync.Mutex
	loginFails      map[string]loginFailRecord
	loginInFlight   map[string]bool
	loginChallenges map[string]loginChallengeRecord
}

type loginFailRecord struct {
	fails        int
	blockedUntil time.Time
	lastFailAt   time.Time
}

type loginChallengeRecord struct {
	clientKey  string
	difficulty int
	expiresAt  time.Time
}

// New 创建 API 服务。
func New(d Deps) *Server {
	if d.SelfUpdate == nil {
		d.SelfUpdate = selfupdate.New(d.Log, d.Store, "", nil)
	}
	if d.Updater != nil {
		if d.Ignore != nil {
			d.Updater.SetIgnore(d.Ignore)
		}
		if d.Checker != nil {
			d.Updater.SetOnHostUpdated(func(hostID string) {
				d.Checker.Trigger("manual", hostID, false)
				if d.Hosts != nil {
					d.Hosts.RefreshRuntimeAsync(hostID)
				}
			})
		}
	}
	return &Server{
		d:               d,
		loginFails:      make(map[string]loginFailRecord),
		loginInFlight:   make(map[string]bool),
		loginChallenges: make(map[string]loginChallengeRecord),
	}
}

// Handler 返回根 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 无需登录的公开端点
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	mux.HandleFunc("GET /api/v1/auth/challenge", s.handleLoginChallenge)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("POST /api/v1/auth/setup", s.handleSetup)
	mux.HandleFunc("POST /api/v1/auth/device-ticket", s.handleIssueDeviceTicket)
	mux.HandleFunc("GET /api/v1/auth/handoff", s.handleDeviceHandoff)

	// 需要认证的业务端点
	mux.HandleFunc("POST /api/v1/auth/password", s.requireAuth(s.handleSetPassword))
	mux.HandleFunc("GET /api/v1/overview", s.requireAuth(s.handleOverview))
	mux.HandleFunc("GET /api/v1/icons", s.requireAuth(s.handleGetIcon))
	mux.HandleFunc("GET /api/v1/apps", s.requireAuth(s.handleGetApp))
	mux.HandleFunc("GET /api/v1/apps/compose", s.requireAuth(s.handleGetAppCompose))
	mux.HandleFunc("GET /api/v1/apps/compose-dirs", s.requireAuth(s.handleListAppComposeDirs))
	mux.HandleFunc("POST /api/v1/apps/compose-mkdir", s.requireAuth(s.handleCreateAppComposeDir))
	mux.HandleFunc("POST /api/v1/apps/compose-check-dir", s.requireAuth(s.handleCheckAppComposeDir))
	mux.HandleFunc("POST /api/v1/apps/compose-clean-dir", s.requireAuth(s.handleCleanComposeDir))
	mux.HandleFunc("POST /api/v1/apps/compose-update", s.requireAuth(s.handleUpdateAppCompose))
	mux.HandleFunc("PUT /api/v1/apps/compose", s.requireAuth(s.handleUpdateAppCompose))
	mux.HandleFunc("POST /api/v1/apps/create-compose", s.requireAuth(s.handleCreateAppCompose))
	mux.HandleFunc("POST /api/v1/apps/create-standalone", s.requireAuth(s.handleCreateAppStandalone))
	mux.HandleFunc("GET /api/v1/create/search-repos", s.requireAuth(s.handleCreateSearchRepos))
	mux.HandleFunc("GET /api/v1/create/resolve-tag", s.requireAuth(s.handleCreateResolveTag))
	mux.HandleFunc("GET /api/v1/create/tags", s.requireAuth(s.handleCreateSearchTags))
	mux.HandleFunc("GET /api/v1/create/image-defaults", s.requireAuth(s.handleCreateImageDefaults))
	mux.HandleFunc("GET /api/v1/apps/delete-preview", s.requireAuth(s.handlePreviewDeleteApp))
	mux.HandleFunc("POST /api/v1/apps/delete-preview", s.requireAuth(s.handlePreviewDeleteApp))
	mux.HandleFunc("POST /api/v1/apps/delete", s.requireAuth(s.handleDeleteApp))
	mux.HandleFunc("POST /api/v1/apps/lifecycle", s.requireAuth(s.handleAppLifecycle))
	mux.HandleFunc("GET /api/v1/services/tags", s.requireAuth(s.handleSearchServiceTags))
	mux.HandleFunc("GET /api/v1/services/{key}/tags", s.requireAuth(s.handleSearchServiceTags))
	mux.HandleFunc("GET /api/v1/services/config", s.requireAuth(s.handleGetServiceConfig))
	mux.HandleFunc("POST /api/v1/services/config-update", s.requireAuth(s.handleUpdateServiceConfig))
	mux.HandleFunc("GET /api/v1/containers", s.requireAuth(s.handleListContainers))
	mux.HandleFunc("PUT /api/v1/meta", s.requireAuth(s.handleSaveMeta))
	mux.HandleFunc("POST /api/v1/check", s.requireAuth(s.handleTriggerCheck))
	mux.HandleFunc("GET /api/v1/check/current", s.requireAuth(s.handleCurrentCheck))
	mux.HandleFunc("GET /api/v1/events", s.requireAuth(s.handleEvents))
	mux.HandleFunc("GET /api/v1/check-runs", s.requireAuth(s.handleCheckRuns))

	mux.HandleFunc("POST /api/v1/ignore", s.requireAuth(s.handleSetIgnore))
	mux.HandleFunc("DELETE /api/v1/ignore", s.requireAuth(s.handleDeleteIgnore))

	mux.HandleFunc("GET /api/v1/hosts", s.requireAuth(s.handleListHosts))
	mux.HandleFunc("GET /api/v1/hosts/metrics", s.requireAuth(s.handleListHostMetrics))
	mux.HandleFunc("POST /api/v1/hosts", s.requireAuth(s.handleCreateHost))
	mux.HandleFunc("PUT /api/v1/hosts/{id}", s.requireAuth(s.handleUpdateHost))
	mux.HandleFunc("DELETE /api/v1/hosts/{id}", s.requireAuth(s.handleDeleteHost))
	mux.HandleFunc("GET /api/v1/hosts/{id}/mirrors", s.requireAuth(s.handleGetHostMirrors))
	mux.HandleFunc("PUT /api/v1/hosts/{id}/mirrors", s.requireAuth(s.handleSaveHostMirrors))
	mux.HandleFunc("POST /api/v1/hosts/{id}/mirrors/test", s.requireAuth(s.handleTestHostMirrors))
	mux.HandleFunc("GET /api/v1/hosts/{id}/mirrors/search", s.requireAuth(s.handleSearchHostMirrorRepos))
	mux.HandleFunc("GET /api/v1/hosts/{id}/create-env", s.requireAuth(s.handleGetHostCreateEnv))
	mux.HandleFunc("POST /api/v1/hosts/{id}/check-ports", s.requireAuth(s.handleCheckHostPorts))
	mux.HandleFunc("POST /api/v1/hosts/{id}/check-dirs", s.requireAuth(s.handleCheckHostDirs))
	mux.HandleFunc("POST /api/v1/hosts/{id}/mkdir", s.requireAuth(s.handleCreateHostDirs))
	mux.HandleFunc("GET /api/v1/hosts/{id}/dirs", s.requireAuth(s.handleListHostDirs))
	mux.HandleFunc("POST /api/v1/hosts/{id}/sub-mkdir", s.requireAuth(s.handleCreateHostSubDir))
	mux.HandleFunc("POST /api/v1/hosts/{id}/check-compose-dir", s.requireAuth(s.handleCheckHostComposeDir))
	mux.HandleFunc("POST /api/v1/hosts/{id}/clean-compose-dir", s.requireAuth(s.handleCleanComposeDir))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/upload", s.requireAuth(s.handleUploadHostFile))
	mux.HandleFunc("GET /api/v1/hosts/{id}/files/read", s.requireAuth(s.handleReadHostFile))
	mux.HandleFunc("POST /api/v1/hosts/test", s.requireAuth(s.handleTestHost))
	mux.HandleFunc("POST /api/v1/hosts/keygen", s.requireAuth(s.handleKeygen))

	mux.HandleFunc("GET /api/v1/settings", s.requireAuth(s.handleGetSettings))
	mux.HandleFunc("PUT /api/v1/settings", s.requireAuth(s.handleSaveSettings))
	mux.HandleFunc("POST /api/v1/notify/test", s.requireAuth(s.handleTestNotify))
	mux.HandleFunc("GET /api/v1/notification-channels", s.requireAuth(s.handleListNotifyChannels))
	mux.HandleFunc("POST /api/v1/notification-channels", s.requireAuth(s.handleCreateNotifyChannel))
	mux.HandleFunc("POST /api/v1/notification-channels/test", s.requireAuth(s.handleTestDraftNotifyChannel))
	mux.HandleFunc("PUT /api/v1/notification-channels/{id}", s.requireAuth(s.handleUpdateNotifyChannel))
	mux.HandleFunc("DELETE /api/v1/notification-channels/{id}", s.requireAuth(s.handleDeleteNotifyChannel))
	mux.HandleFunc("POST /api/v1/notification-channels/{id}/test", s.requireAuth(s.handleTestSavedNotifyChannel))

	mux.HandleFunc("GET /api/v1/registry-credentials", s.requireAuth(s.handleListRegCreds))
	mux.HandleFunc("POST /api/v1/registry-credentials", s.requireAuth(s.handleSaveRegCred))
	mux.HandleFunc("POST /api/v1/registry-credentials/test", s.requireAuth(s.handleTestRegCred))
	mux.HandleFunc("POST /api/v1/registry-credentials/check-images", s.requireAuth(s.handleCheckImagesAuth))
	mux.HandleFunc("DELETE /api/v1/registry-credentials", s.requireAuth(s.handleDeleteRegCred))

	mux.HandleFunc("GET /api/v1/updates", s.requireAuth(s.handleListUpdates))
	mux.HandleFunc("POST /api/v1/updates", s.requireAuth(s.handleStartUpdates))
	mux.HandleFunc("DELETE /api/v1/updates", s.requireAuth(s.handleClearUpdates))
	mux.HandleFunc("GET /api/v1/updates/{id}", s.requireAuth(s.handleGetUpdateJob))
	mux.HandleFunc("POST /api/v1/updates/{id}/retry", s.requireAuth(s.handleRetryUpdate))
	mux.HandleFunc("GET /api/v1/updates/{id}/rollback-check", s.requireAuth(s.handleVerifyRollback))
	mux.HandleFunc("POST /api/v1/updates/{id}/rollback", s.requireAuth(s.handleExecuteRollback))
	mux.HandleFunc("GET /api/v1/self-update/probe-github", s.handleSelfUpdateProbeGitHub)
	mux.HandleFunc("GET /api/v1/self-update/status", s.requireAuth(s.handleSelfUpdateStatus))
	mux.HandleFunc("PUT /api/v1/self-update/config", s.requireAuth(s.handleSaveSelfUpdateConfig))
	mux.HandleFunc("POST /api/v1/self-update/test", s.requireAuth(s.handleTestSelfUpdateSource))
	mux.HandleFunc("POST /api/v1/self-update/apply", s.requireAuth(s.handleApplySelfUpdate))
	mux.HandleFunc("POST /api/v1/self-update/upload", s.requireAuth(s.handleUploadSelfUpdate))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		lang := s.langOf(r)
		writeError(w, lang, http.StatusNotFound, "not_found", "")
	})
	mux.Handle("/", s.staticHandler())
	return s.logMiddleware(mux)
}

func (s *Server) langOf(r *http.Request) i18n.Lang {
	if r != nil {
		if q := strings.TrimSpace(r.URL.Query().Get("lang")); q != "" {
			return i18n.Normalize(q)
		}
		if h := strings.TrimSpace(r.Header.Get("X-DKStore-Lang")); h != "" {
			return i18n.Normalize(h)
		}
	}
	var saved string
	if s.d.Notify != nil {
		saved = s.d.Notify.LoadConfig(r.Context()).Locale
	}
	return i18n.FromRequest(r, i18n.Normalize(saved))
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 已设密码 → 校验 DKStore 会话；未设密码 → 仅宿主管理员登录态核验通过时放行，否则 setup_required。
		if ok, code := s.d.Auth.Authorize(r.Context(), r); !ok {
			writeError(w, s.langOf(r), http.StatusUnauthorized, code, "")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	schema, err := s.d.Store.SchemaVersion(r.Context())
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"version":       version.Version,
		"commit":        version.Commit,
		"schemaVersion": schema,
		"time":          time.Now().Unix(),
	})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	st := s.d.Auth.Status(r.Context(), r)
	var hasLocalHost, canAddLocal bool
	localStatus := "socket_missing"
	if s.d.Hosts != nil && (st.Authenticated || st.Mode == auth.ModeSetupRequired) {
		if st.Authenticated {
			if added, _ := s.d.Hosts.EnsureLocalHostAdded(r.Context()); added != nil && s.d.Checker != nil {
				s.d.Checker.Trigger("auto_local", added.ID, false)
			}
		}
		hasLocalHost, canAddLocal, localStatus = s.d.Hosts.LocalStatus(r.Context())
	}
	resp := map[string]any{
		"mode":          st.Mode,
		"authenticated": st.Authenticated,
		"passwordSet":   s.d.Auth.PasswordSet(r.Context()),
		"installMode":   st.InstallMode,
		"hasLocalHost":  hasLocalHost,
		"canAddLocal":   canAddLocal,
		"localStatus":   localStatus,
	}
	if !st.Authenticated && st.HintCode != "" {
		if hint := i18n.HostAuthHint(s.langOf(r), st.HintCode); hint != "" {
			resp["deviceAuthHint"] = hint
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// writeAuthError 将 auth 包的错误映射为 API 错误码与 HTTP 状态。
func (s *Server) writeAuthError(w http.ResponseWriter, r *http.Request, err error) {
	lang := s.langOf(r)
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(w, lang, http.StatusUnauthorized, "invalid_credentials", "")
	case errors.Is(err, auth.ErrSetupRequired):
		writeError(w, lang, http.StatusConflict, "setup_required", "")
	case errors.Is(err, auth.ErrPasswordSet):
		writeError(w, lang, http.StatusConflict, "password_already_set", "")
	case errors.Is(err, auth.ErrPasswordTooShort):
		writeError(w, lang, http.StatusBadRequest, "password_too_short", "")
	default:
		writeError(w, lang, http.StatusInternalServerError, "db_error", "")
	}
}

func clientAttemptKey(r *http.Request) string {
	if ip := hostauth.EffectiveClientIP(r.Context(), r); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return "local"
}

// loginChallengeDifficulty 按近期连续失败次数阶梯递增工作量挑战难度（bit 前导零）：
// 0 次失败免算（0），1..7 次逐级 9..15 bit，8 次及以上封顶 16 bit（常规旧手机 1 秒内可算完）。
func loginChallengeDifficulty(fails int) int {
	if fails <= 0 {
		return 0
	}
	if fails >= 8 {
		return 16
	}
	return 8 + fails
}

func hasLeadingZeroBits(sum [32]byte, bits int) bool {
	if bits <= 0 {
		return true
	}
	fullBytes := bits / 8
	remBits := bits % 8
	for i := 0; i < fullBytes && i < len(sum); i++ {
		if sum[i] != 0 {
			return false
		}
	}
	if remBits > 0 && fullBytes < len(sum) {
		mask := byte(0xff << (8 - remBits))
		if sum[fullBytes]&mask != 0 {
			return false
		}
	}
	return true
}

func (s *Server) currentLoginFailsLocked(key string, now time.Time) int {
	rec, ok := s.loginFails[key]
	if !ok || now.Sub(rec.lastFailAt) > 10*time.Minute {
		return 0
	}
	return rec.fails
}

func (s *Server) handleLoginChallenge(w http.ResponseWriter, r *http.Request) {
	key := clientAttemptKey(r)
	now := time.Now()
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	chal := hex.EncodeToString(buf[:])

	s.loginLimitMu.Lock()
	// 先清理已过期挑战；同一客户端 IP 最多保留最近 4 个活跃挑战（兼顾多标签页或共享反代网桥 IP 并发计算，同时防止单 IP 刷挑战挤占全局容量）
	const maxChallengesPerClient = 4
	var clientKeys []string
	for k, v := range s.loginChallenges {
		if now.After(v.expiresAt) {
			delete(s.loginChallenges, k)
			continue
		}
		if v.clientKey == key {
			clientKeys = append(clientKeys, k)
		}
	}
	for len(clientKeys) >= maxChallengesPerClient {
		oldestIdx := 0
		oldestKey := clientKeys[0]
		oldestExp := s.loginChallenges[oldestKey].expiresAt
		for i := 1; i < len(clientKeys); i++ {
			ck := clientKeys[i]
			if exp := s.loginChallenges[ck].expiresAt; exp.Before(oldestExp) {
				oldestIdx = i
				oldestKey = ck
				oldestExp = exp
			}
		}
		delete(s.loginChallenges, oldestKey)
		clientKeys = append(clientKeys[:oldestIdx], clientKeys[oldestIdx+1:]...)
	}
	if len(s.loginChallenges) >= 1024 {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range s.loginChallenges {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(s.loginChallenges, oldestKey)
		}
	}
	diff := loginChallengeDifficulty(s.currentLoginFailsLocked(key, now))
	s.loginChallenges[chal] = loginChallengeRecord{
		clientKey:  key,
		difficulty: diff,
		expiresAt:  now.Add(2 * time.Minute),
	}
	s.loginLimitMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":  chal,
		"difficulty": diff,
	})
}

func (s *Server) checkLoginAllowed(r *http.Request) bool {
	key := clientAttemptKey(r)
	now := time.Now()
	s.loginLimitMu.Lock()
	defer s.loginLimitMu.Unlock()
	if rec, ok := s.loginFails[key]; ok {
		if now.Before(rec.blockedUntil) {
			return false
		}
	}
	return true
}

func (s *Server) acquireLoginSlot(r *http.Request) (key string, reqDiff int, allowed bool) {
	key = clientAttemptKey(r)
	now := time.Now()
	s.loginLimitMu.Lock()
	defer s.loginLimitMu.Unlock()
	if s.loginInFlight[key] {
		return key, 0, false
	}
	if rec, ok := s.loginFails[key]; ok {
		if now.Before(rec.blockedUntil) {
			return key, 0, false
		}
	}
	s.loginInFlight[key] = true
	return key, loginChallengeDifficulty(s.currentLoginFailsLocked(key, now)), true
}

func (s *Server) releaseLoginSlot(key string) {
	s.loginLimitMu.Lock()
	delete(s.loginInFlight, key)
	s.loginLimitMu.Unlock()
}

func (s *Server) verifyAndConsumeLoginChallenge(key, chal, nonce string, requiredDiff int) bool {
	chal = strings.TrimSpace(chal)
	s.loginLimitMu.Lock()
	rec, ok := s.loginChallenges[chal]
	if ok {
		delete(s.loginChallenges, chal)
	}
	s.loginLimitMu.Unlock()

	if requiredDiff <= 0 {
		return true
	}
	if !ok || chal == "" || time.Now().After(rec.expiresAt) || rec.clientKey != key || rec.difficulty < requiredDiff {
		return false
	}
	sum := sha256.Sum256([]byte(chal + ":" + nonce))
	return hasLeadingZeroBits(sum, rec.difficulty)
}

func (s *Server) recordLoginResult(r *http.Request, ok bool) {
	key := clientAttemptKey(r)
	now := time.Now()
	s.loginLimitMu.Lock()
	defer s.loginLimitMu.Unlock()
	if len(s.loginFails) > 256 {
		for k, v := range s.loginFails {
			if now.Sub(v.lastFailAt) > 15*time.Minute {
				delete(s.loginFails, k)
			}
		}
	}
	if ok {
		delete(s.loginFails, key)
		return
	}
	rec := s.loginFails[key]
	if now.Sub(rec.lastFailAt) > 10*time.Minute {
		rec.fails = 0
	}
	rec.fails++
	rec.lastFailAt = now
	if rec.fails >= 8 {
		backoff := time.Duration(min(30, (rec.fails-7)*3)) * time.Second
		rec.blockedUntil = now.Add(backoff)
	}
	s.loginFails[key] = rec
}

func limitAuthJSONBody(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	key, reqDiff, allowed := s.acquireLoginSlot(r)
	if !allowed {
		writeError(w, s.langOf(r), http.StatusTooManyRequests, "too_many_requests", "")
		return
	}
	defer s.releaseLoginSlot(key)

	limitAuthJSONBody(w, r)
	var body struct {
		Password  string `json:"password"`
		Challenge string `json:"challenge"`
		Nonce     string `json:"nonce"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if reqDiff > 0 && !s.verifyAndConsumeLoginChallenge(key, body.Challenge, body.Nonce, reqDiff) {
		writeError(w, s.langOf(r), http.StatusTooManyRequests, "too_many_requests", "")
		return
	}
	if err := s.d.Auth.Login(r.Context(), w, body.Password); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			s.recordLoginResult(r, false)
		}
		s.writeAuthError(w, r, err)
		return
	}
	s.recordLoginResult(r, true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.d.Auth.Logout(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleIssueDeviceTicket 仅允许受信任本机 root 网关 Unix Socket 调用（如 OpenWrt LuCI rpcd），签发一次性设备免登交接票据。
func (s *Server) handleIssueDeviceTicket(w http.ResponseWriter, r *http.Request) {
	if !hostauth.IsTrustedRootGateway(r.Context()) {
		writeError(w, s.langOf(r), http.StatusForbidden, "forbidden", "")
		return
	}
	tok := s.d.Auth.IssueDeviceTicket()
	writeJSON(w, http.StatusOK, map[string]any{"ticket": tok})
}

// handleDeviceHandoff 核销一次性宿主交接票据并下发宿主设备登录 Cookie 后跳转首页。
func (s *Server) handleDeviceHandoff(w http.ResponseWriter, r *http.Request) {
	ticket := strings.TrimSpace(r.URL.Query().Get("ticket"))
	if ticket != "" {
		s.d.Auth.ConsumeDeviceTicket(w, ticket)
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// handleSetup 首次设置管理员密码（仅未设置密码时可用；套件模式下必须已通过宿主管理员认证），成功后直接登录。
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	st := s.d.Auth.Status(r.Context(), r)
	if st.Mode != auth.ModeSetupRequired && !st.Authenticated {
		writeError(w, s.langOf(r), http.StatusUnauthorized, "unauthorized", "")
		return
	}
	limitAuthJSONBody(w, r)
	var body struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := s.d.Auth.Setup(r.Context(), w, body.Password); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSetPassword 修改管理员密码（必须已设置密码并提供旧密码；若为飞牛免密设备态首次设置密码则直接初始化）。
func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	if !s.checkLoginAllowed(r) {
		writeError(w, s.langOf(r), http.StatusTooManyRequests, "too_many_requests", "")
		return
	}
	limitAuthJSONBody(w, r)
	var body struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if !s.d.Auth.PasswordSet(r.Context()) && s.d.Auth.IsAuthenticated(r.Context(), r) {
		if err := s.d.Auth.Setup(r.Context(), w, body.NewPassword); err != nil {
			s.writeAuthError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if err := s.d.Auth.SetPassword(r.Context(), w, body.OldPassword, body.NewPassword); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			s.recordLoginResult(r, false)
			// 旧密码错误不应让前端误判为会话失效（401），用 400 返回
			writeError(w, s.langOf(r), http.StatusBadRequest, "invalid_credentials", "")
			return
		}
		s.writeAuthError(w, r, err)
		return
	}
	s.recordLoginResult(r, true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if s.d.Hosts != nil {
		if added, _ := s.d.Hosts.EnsureLocalHostAdded(r.Context()); added != nil && s.d.Checker != nil {
			s.d.Checker.Trigger("auto_local", added.ID, false)
		}
	}
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	ov, err := s.d.Checker.Overview(r.Context(), hostID, s.langOf(r))
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleGetApp(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", "missing key")
		return
	}
	card, err := s.d.Checker.GetApp(r.Context(), key, s.langOf(r))
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if card == nil && s.d.Hosts != nil && s.d.Updater != nil {
		if hosts, hErr := s.d.Hosts.List(r.Context()); hErr == nil {
			for _, h := range hosts {
				if h.ID != "" && strings.HasPrefix(key, h.ID+"/") {
					s.d.Updater.SyncHostInventory(r.Context(), h.ID)
					card, _ = s.d.Checker.GetApp(r.Context(), key, s.langOf(r))
					break
				}
			}
		}
	}
	if card == nil {
		writeError(w, s.langOf(r), http.StatusNotFound, "not_found", "")
		return
	}
	writeJSON(w, http.StatusOK, card)
}

func (s *Server) handleListContainers(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	var allTags []string
	if s.d.Store != nil {
		_, allTags, _ = meta.ListAll(r.Context(), s.d.Store)
	}
	cachedParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("cached")))
	if cachedParam == "1" || cachedParam == "true" {
		items, err := s.d.Hosts.ListCachedRuntimeContainers(r.Context(), hostID)
		if err != nil {
			writeError(w, lang, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		hosts, _ := s.d.Hosts.List(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"items":   items,
			"allTags": allTags,
			"hosts":   host.LocalizeHosts(lang, hosts),
			"cached":  true,
		})
		return
	}
	statsParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("stats")))
	withStats := statsParam != "0" && statsParam != "false"
	items, err := s.d.Hosts.ListRuntimeContainers(r.Context(), hostID, withStats)
	if err != nil {
		writeError(w, lang, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	hosts, _ := s.d.Hosts.List(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"items":   items,
		"allTags": allTags,
		"hosts":   host.LocalizeHosts(lang, hosts),
	})
}

func (s *Server) handleSaveMeta(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items     []meta.Entry         `json:"items"`
		Policies  []ignore.PolicyEntry `json:"policies"`
		TargetKey string               `json:"targetKey"`
		HostID    string               `json:"hostId"`
		Meta      platform.LocalMeta   `json:"meta"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	items := body.Items
	if len(items) == 0 && strings.TrimSpace(body.TargetKey) != "" {
		items = []meta.Entry{{
			TargetKey: body.TargetKey,
			HostID:    body.HostID,
			Meta:      body.Meta,
		}}
	}
	if len(items) == 0 && len(body.Policies) == 0 {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", meta.ErrInvalidTarget.Error())
		return
	}
	// 先校验全部策略参数（与 SetPoliciesBatch 口径完全一致），避免元数据已落库但策略校验失败导致部分写入
	if len(body.Policies) > 0 {
		if err := ignore.ValidatePoliciesBatch(body.Policies); err != nil {
			lang := s.langOf(r)
			writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
			return
		}
	}
	if len(items) > 0 {
		if err := meta.SaveBatch(r.Context(), s.d.Store, items); err != nil {
			if errors.Is(err, meta.ErrInvalidTarget) {
				writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
				return
			}
			writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
			return
		}
	}
	if len(body.Policies) > 0 && s.d.Ignore != nil {
		if err := s.d.Ignore.SetPoliciesBatch(r.Context(), body.Policies); err != nil {
			lang := s.langOf(r)
			writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
			return
		}
		if s.d.Checker != nil {
			svcKeys := make([]string, 0, len(body.Policies))
			for _, p := range body.Policies {
				if strings.TrimSpace(p.ServiceKey) != "" {
					svcKeys = append(svcKeys, p.ServiceKey)
				}
			}
			s.d.Checker.ReevaluateLocalServices(r.Context(), svcKeys)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTriggerCheck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HostID      string `json:"hostId"`
		BypassCache bool   `json:"bypassCache"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p := s.d.Checker.Trigger("manual", body.HostID, body.BypassCache)
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleCurrentCheck(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.d.Checker.CurrentProgress())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "sse_unsupported", "SSE not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.d.Checker.Subscribe()
	defer unsub()

	var upCh <-chan updater.Job
	if s.d.Updater != nil {
		var unsubUp func()
		upCh, unsubUp = s.d.Updater.Subscribe()
		defer unsubUp()
	}

	reqLang := s.langOf(r)
	keepAlive := time.NewTicker(20 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case p, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(p)
			_, _ = fmt.Fprintf(w, "event: progress\ndata: %s\n\n", string(b))
			flusher.Flush()
		case j, ok := <-upCh:
			if !ok {
				upCh = nil
				continue
			}
			b, _ := json.Marshal(j.LocalizeFor(reqLang))
			_, _ = fmt.Fprintf(w, "event: update_job\ndata: %s\n\n", string(b))
			flusher.Flush()
		case <-keepAlive.C:
			if s.d.Auth != nil && !s.d.Auth.IsAuthenticated(r.Context(), r) {
				return
			}
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleCheckRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.d.Checker.ListCheckRuns(r.Context(), 30)
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runs})
}

func (s *Server) handleSetIgnore(w http.ResponseWriter, r *http.Request) {
	var body ignore.SetOptions
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.d.Ignore.SetWithOptions(r.Context(), body); err != nil {
		lang := s.langOf(r)
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	if s.d.Checker != nil {
		s.d.Checker.ReevaluateLocalServices(r.Context(), body.ServiceKeys)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteIgnore(w http.ResponseWriter, r *http.Request) {
	svcKey := strings.TrimSpace(r.URL.Query().Get("serviceKey"))
	appKey := strings.TrimSpace(r.URL.Query().Get("appKey"))
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	clearTags := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("clearTags")))

	var err error
	var affectedKeys []string
	if svcKey != "" {
		affectedKeys = []string{svcKey}
		switch {
		case tag != "":
			err = s.d.Ignore.RemoveIgnoredVersion(r.Context(), svcKey, tag)
		case clearTags == "1" || clearTags == "true":
			err = s.d.Ignore.ClearIgnoredVersions(r.Context(), svcKey)
		default:
			err = s.d.Ignore.Remove(r.Context(), svcKey)
		}
	} else if appKey != "" {
		if s.d.Store != nil && s.d.Store.DB != nil {
			rows, qErr := s.d.Store.DB.QueryContext(r.Context(), `SELECT key FROM service WHERE app_key=? AND gone_at IS NULL`, appKey)
			if qErr == nil {
				for rows.Next() {
					var k string
					if rows.Scan(&k) == nil && k != "" {
						affectedKeys = append(affectedKeys, k)
					}
				}
				rows.Close()
			}
		}
		err = s.d.Ignore.RemoveByApp(r.Context(), appKey)
	} else {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", "missing serviceKey or appKey")
		return
	}
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if s.d.Checker != nil && len(affectedKeys) > 0 {
		s.d.Checker.ReevaluateLocalServices(r.Context(), affectedKeys)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	refreshParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("refresh")))
	var (
		list []host.Host
		err  error
	)
	if refreshParam == "1" || refreshParam == "true" {
		list, err = s.d.Hosts.RefreshHostsInfo(r.Context())
	} else {
		list, err = s.d.Hosts.List(r.Context())
	}
	if err != nil {
		writeError(w, lang, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	host.LocalizeHosts(lang, list)
	hasLocalHost, canAddLocal, localStatus := s.d.Hosts.LocalStatus(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"items":        list,
		"hasLocalHost": hasLocalHost,
		"canAddLocal":  canAddLocal,
		"localStatus":  localStatus,
	})
}

func (s *Server) handleListHostMetrics(w http.ResponseWriter, r *http.Request) {
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	cachedParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("cached")))
	if cachedParam == "1" || cachedParam == "true" {
		items, err := s.d.Hosts.ListCachedHostMetrics(r.Context(), hostID)
		if err != nil {
			writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "cached": true})
		return
	}
	items, err := s.d.Hosts.ListHostMetrics(r.Context(), hostID)
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateHost(w http.ResponseWriter, r *http.Request) {
	var in host.CreateOrUpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	lang := s.langOf(r)
	h, err := s.d.Hosts.Create(r.Context(), in, lang)
	if err != nil {
		var ve *host.SaveVerifyError
		if errors.As(err, &ve) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":      map[string]string{"code": ve.Code, "message": ve.Message},
				"testResult": ve.TestResult,
			})
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeErr(lang, err))
		return
	}
	// 新增设备后自动触发对该设备的检查与运行态快照收录
	s.d.Checker.Trigger("manual", h.ID, false)
	s.d.Hosts.RefreshRuntimeAsync(h.ID)
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) handleUpdateHost(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in host.CreateOrUpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	lang := s.langOf(r)
	h, err := s.d.Hosts.Update(r.Context(), id, in, lang)
	if err != nil {
		var ve *host.SaveVerifyError
		if errors.As(err, &ve) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":      map[string]string{"code": ve.Code, "message": ve.Message},
				"testResult": ve.TestResult,
			})
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeErr(lang, err))
		return
	}
	// 编辑保存并重连校验成功后，自动触发对该设备的检查与运行态快照收录
	s.d.Checker.Trigger("manual", h.ID, false)
	s.d.Hosts.RefreshRuntimeAsync(h.ID)
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) handleDeleteHost(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.d.Hosts.Delete(r.Context(), id); err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetHostMirrors(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	id := strings.TrimSpace(r.PathValue("id"))
	pairs, err := s.d.Hosts.GetHostMirrors(r.Context(), id)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeErr(lang, err))
		return
	}
	localContainers := s.d.Hosts.ListHostMirrorContainers(r.Context(), id)
	if localContainers == nil {
		localContainers = []platform.HostMirrorContainerItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pairs":           pairs,
		"localContainers": localContainers,
	})
}

func (s *Server) handleSaveHostMirrors(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Pairs            []platform.MirrorPair `json:"pairs"`
		AlsoApplyHostIDs []string              `json:"alsoApplyHostIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	saved, err := s.d.Hosts.SaveHostMirrors(r.Context(), id, body.Pairs, body.AlsoApplyHostIDs)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeErr(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pairs": saved})
}

func (s *Server) handleTestHostMirrors(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Source      string   `json:"source"`
		URLs        []string `json:"urls"`
		TargetImage string   `json:"targetImage"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	items, err := s.d.Hosts.TestHostMirrors(r.Context(), id, body.Source, body.URLs, body.TargetImage, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeErr(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleSearchHostMirrorRepos(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	items := s.d.Hosts.SearchRegistryRepositories(r.Context(), id, source, q)
	if items == nil {
		items = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleTestHost(w http.ResponseWriter, r *http.Request) {
	var in host.CreateOrUpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	lang := s.langOf(r)
	res, err := s.d.Hosts.TestConnection(r.Context(), in, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeErr(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleKeygen(w http.ResponseWriter, r *http.Request) {
	priv, pub, err := transport.GenerateEd25519KeyPair("dkstore")
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "keygen_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"privateKey":    priv,
		"authorizedKey": pub,
	})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Notify.LoadConfig(r.Context())
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Notify.LoadConfig(r.Context())
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.d.Notify.SaveConfig(r.Context(), cfg); err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	saved := s.d.Notify.LoadConfig(r.Context())
	if s.d.Notify.HasEnabledChannels(r.Context()) && s.d.SelfUpdate != nil {
		s.d.SelfUpdate.Wakeup(r.Context())
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleTestNotify(w http.ResponseWriter, r *http.Request) {
	var cfg notify.Config
	_ = json.NewDecoder(r.Body).Decode(&cfg)
	if err := s.d.Notify.SendTest(r.Context(), &cfg, s.langOf(r)); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) parseChannelID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", "invalid channel id")
		return 0, false
	}
	return id, true
}

func (s *Server) handleListNotifyChannels(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	view, err := s.d.Notify.GetChannelSettings(r.Context(), lang)
	if err != nil {
		writeError(w, lang, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleCreateNotifyChannel(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	var in notify.ChannelCreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	created, err := s.d.Notify.CreateChannel(r.Context(), in, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if created.Enabled && s.d.SelfUpdate != nil {
		s.d.SelfUpdate.Wakeup(r.Context())
	}
	writeJSON(w, http.StatusOK, created)
}

func (s *Server) handleUpdateNotifyChannel(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	id, ok := s.parseChannelID(w, r)
	if !ok {
		return
	}
	var in notify.ChannelUpdateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	updated, err := s.d.Notify.UpdateChannel(r.Context(), id, in, lang)
	if err != nil {
		code := http.StatusBadRequest
		errCode := "bad_request"
		if errors.Is(err, notify.ErrChannelNotFound) {
			code = http.StatusNotFound
			errCode = "not_found"
		}
		writeError(w, lang, code, errCode, err.Error())
		return
	}
	if updated.Enabled && s.d.SelfUpdate != nil {
		s.d.SelfUpdate.Wakeup(r.Context())
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteNotifyChannel(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	id, ok := s.parseChannelID(w, r)
	if !ok {
		return
	}
	if err := s.d.Notify.DeleteChannel(r.Context(), id); err != nil {
		code := http.StatusInternalServerError
		errCode := "db_error"
		if errors.Is(err, notify.ErrChannelNotFound) {
			code = http.StatusNotFound
			errCode = "not_found"
		}
		writeError(w, lang, code, errCode, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestDraftNotifyChannel(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	var in notify.DraftTestInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.d.Notify.TestDraftChannel(r.Context(), in, lang); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestSavedNotifyChannel(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	id, ok := s.parseChannelID(w, r)
	if !ok {
		return
	}
	if err := s.d.Notify.TestSavedChannel(r.Context(), id, lang); err != nil {
		code := http.StatusBadRequest
		errCode := "bad_request"
		if errors.Is(err, notify.ErrChannelNotFound) {
			code = http.StatusNotFound
			errCode = "not_found"
		}
		writeError(w, lang, code, errCode, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListRegCreds(w http.ResponseWriter, r *http.Request) {
	list, err := s.d.Reg.ListCredentials(r.Context())
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleSaveRegCred(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	var in registry.Creds
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	normScope := registry.NormalizeCredentialScope(in.Registry)
	regHost, repoPrefix := registry.SplitCredentialScope(normScope)
	if regHost != "" && registry.IsMultiTenantPublicRegistry(regHost) && repoPrefix == "" {
		msg := fmt.Sprintf("%s 为多用户公共平台，请指定命名空间或镜像路径（如 %s/%s）", regHost, regHost, strings.TrimSpace(in.Username))
		if lang == i18n.EnUS {
			msg = fmt.Sprintf("%s is a public multi-tenant registry; please include a namespace or repository path (e.g. %s/%s)", regHost, regHost, strings.TrimSpace(in.Username))
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", msg)
		return
	}
	in.Registry = normScope
	if err := s.d.Reg.SaveCredential(r.Context(), in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "registry": normScope})
}

func (s *Server) handleTestRegCred(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	var body struct {
		Registry         string `json:"registry"`
		OriginalRegistry string `json:"originalRegistry"`
		Username         string `json:"username"`
		Secret           string `json:"secret"`
		SampleImage      string `json:"sampleImage"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	normScope := registry.NormalizeCredentialScope(body.Registry)
	regHost, repoPrefix := registry.SplitCredentialScope(normScope)
	if regHost != "" && registry.IsMultiTenantPublicRegistry(regHost) && repoPrefix == "" {
		msg := fmt.Sprintf("%s 为多用户公共平台，请指定命名空间或镜像路径（如 %s/%s）", regHost, regHost, strings.TrimSpace(body.Username))
		if lang == i18n.EnUS {
			msg = fmt.Sprintf("%s is a public multi-tenant registry; please include a namespace or repository path (e.g. %s/%s)", regHost, regHost, strings.TrimSpace(body.Username))
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", msg)
		return
	}
	err := s.d.Reg.TestCredential(r.Context(), registry.Creds{
		Registry:         normScope,
		OriginalRegistry: body.OriginalRegistry,
		Username:         body.Username,
		Secret:           body.Secret,
	}, body.SampleImage)
	if err != nil {
		errCode := "auth_failed"
		var regErr *registry.RegistryError
		if errors.As(err, &regErr) && regErr.Kind == registry.ErrNetwork {
			errCode = "network_error"
		}
		writeError(w, lang, http.StatusBadRequest, errCode, i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "registry": normScope})
}

func (s *Server) handleCheckImagesAuth(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HostID string   `json:"hostId"`
		Images []string `json:"images"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var skipFn func(string) bool
	if hid := strings.TrimSpace(body.HostID); hid != "" && s.d.Hosts != nil {
		if ad, _, err := s.d.Hosts.OpenAdapter(r.Context(), hid); err == nil {
			defer ad.Close()
			if upAd, ok := ad.(platform.UpdateCapableAdapter); ok {
				var mu sync.Mutex
				skipFn = func(img string) bool {
					pr, pErr := version.ParseImageRef(img)
					if pErr == nil && (pr.Tag == "" || strings.EqualFold(pr.Tag, "latest")) && pr.Digest == "" {
						return false
					}
					mu.Lock()
					defer mu.Unlock()
					return upAd.HasLocalImage(r.Context(), img)
				}
			}
		}
	}
	items := s.d.Reg.CheckImagesAuth(r.Context(), body.Images, skipFn)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleDeleteRegCred(w http.ResponseWriter, r *http.Request) {
	reg := strings.TrimSpace(r.URL.Query().Get("registry"))
	if err := s.d.Reg.DeleteCredential(r.Context(), reg); err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListUpdates(w http.ResponseWriter, r *http.Request) {
	if s.d.Updater == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	items, err := s.d.Updater.ListJobs(r.Context(), 50, s.langOf(r))
	if err != nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleClearUpdates(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope == "" {
		scope = "failed"
	}
	deleted, err := s.d.Updater.ClearJobs(r.Context(), scope)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

func (s *Server) handleStartUpdates(w http.ResponseWriter, r *http.Request) {
	if s.d.Updater == nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var body struct {
		ServiceKeys []string                    `json:"serviceKeys"`
		Items       []updater.UpdateItemRequest `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, s.langOf(r), http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	items := body.Items
	if len(items) == 0 && len(body.ServiceKeys) > 0 {
		items = make([]updater.UpdateItemRequest, 0, len(body.ServiceKeys))
		for _, sk := range body.ServiceKeys {
			items = append(items, updater.UpdateItemRequest{ServiceKey: sk})
		}
	}
	lang := s.langOf(r)
	jobs, err := s.d.Updater.StartUpdatesWithItems(r.Context(), items, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

func (s *Server) handleSearchServiceTags(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	svcKey := strings.TrimSpace(r.URL.Query().Get("serviceKey"))
	if svcKey == "" {
		svcKey = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	if svcKey == "" {
		svcKey = strings.TrimSpace(r.PathValue("key"))
	}
	if svcKey == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing serviceKey")
		return
	}
	var imageRef, repoDigest, curTagsJ, curResolvedTag string
	err := s.d.Store.DB.QueryRowContext(r.Context(), `
		SELECT COALESCE(s.image_ref,''), COALESCE(s.repo_digest,''), COALESCE(s.current_tags_json,''), COALESCE(f.current_resolved_tag,'')
		FROM service s
		LEFT JOIN finding f ON f.service_key = s.key
		WHERE s.key=? AND s.gone_at IS NULL`, svcKey).Scan(&imageRef, &repoDigest, &curTagsJ, &curResolvedTag)
	if err != nil || strings.TrimSpace(imageRef) == "" {
		writeError(w, lang, http.StatusNotFound, "not_found", "")
		return
	}
	ref, err := version.ParseImageRef(imageRef)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if curResolvedTag == "" && curTagsJ != "" {
		var curTags []string
		if json.Unmarshal([]byte(curTagsJ), &curTags) == nil && len(curTags) > 0 {
			if best := version.SelectBestDisplayTag(ref.Tag, curTags); best != "" && version.ParseTag(best).Scheme != version.SchemeUnknown {
				curResolvedTag = best
			}
		}
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	remoteParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("remote")))
	remote := remoteParam == "1" || remoteParam == "true"
	allParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("all")))
	all := allParam == "1" || allParam == "true"
	sortBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))

	var includePrePtr *bool
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("prerelease"))) {
	case "1", "true":
		v := true
		includePrePtr = &v
	case "0", "false":
		v := false
		includePrePtr = &v
	}

	res, err := s.d.Reg.SearchTagsEx(r.Context(), ref, registry.SearchOptions{
		Query:              q,
		Remote:             remote,
		All:                all,
		IncludePrerelease:  includePrePtr,
		SortBy:             sortBy,
		CurrentResolvedTag: curResolvedTag,
		CurrentRepoDigest:  repoDigest,
	})
	if err != nil {
		writeError(w, lang, http.StatusBadGateway, "check_failed", i18n.LocalizeError(lang, err))
		return
	}

	type tagItem struct {
		Tag           string `json:"tag"`
		UpdatedAt     int64  `json:"updatedAt,omitempty"`
		Digest        string `json:"digest,omitempty"`
		Prerelease    bool   `json:"prerelease,omitempty"`
		AliasOf       string `json:"aliasOf,omitempty"`
		StableVisible bool   `json:"stableVisible,omitempty"`
		PreVisible    bool   `json:"preVisible,omitempty"`
		SearchOrder   int    `json:"searchOrder"`
	}
	out := make([]tagItem, 0, len(res.Items))
	for _, e := range res.Items {
		out = append(out, tagItem{
			Tag:           e.Name,
			UpdatedAt:     e.UpdatedAt,
			Digest:        e.RepoDigest,
			Prerelease:    e.Prerelease,
			AliasOf:       e.AliasOf,
			StableVisible: e.StableVisible,
			PreVisible:    e.PreVisible,
			SearchOrder:   e.SearchOrder,
		})
	}
	resp := map[string]any{
		"items":                out,
		"highestTag":           res.HighestTag,
		"highestStableTag":     res.HighestStableTag,
		"highestPrereleaseTag": res.HighestPrereleaseTag,
		"currentPrerelease":    res.CurrentPrerelease,
		"hasTimestamps":        res.HasTimestamps,
	}
	if res.Candidates != nil && res.Candidates.Count() > 0 {
		resp["candidates"] = res.Candidates
	}
	if s.d.Ignore != nil {
		if rulesMap, rErr := s.d.Ignore.ListAll(r.Context()); rErr == nil {
			if rule, has := rulesMap[svcKey]; has {
				resp["policyMode"] = rule.PolicyMode()
				resp["policyPrefix"] = rule.Prefix
				resp["ignoredTags"] = rule.IgnoredTags
			} else {
				resp["policyMode"] = ignore.ModeAll
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetAppCompose(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("appKey"))
	}
	if key == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing key")
		return
	}
	info, err := s.d.Updater.GetAppCompose(r.Context(), key, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleListAppComposeDirs(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("appKey"))
	}
	dirPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if key == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing key")
		return
	}
	res, err := s.d.Updater.ListAppComposeDirs(r.Context(), key, dirPath)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateAppComposeDir(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var body struct {
		Key        string `json:"key"`
		AppKey     string `json:"appKey"`
		ParentPath string `json:"parentPath"`
		Name       string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	key := strings.TrimSpace(body.AppKey)
	if key == "" {
		key = strings.TrimSpace(body.Key)
	}
	if key == "" || strings.TrimSpace(body.Name) == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing key or name")
		return
	}
	createdPath, err := s.d.Updater.CreateAppComposeDir(r.Context(), key, body.ParentPath, body.Name)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": createdPath})
}

func (s *Server) handleCheckAppComposeDir(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var body struct {
		Key       string `json:"key"`
		AppKey    string `json:"appKey"`
		Path      string `json:"path"`
		SubFolder string `json:"subFolder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	key := strings.TrimSpace(body.AppKey)
	if key == "" {
		key = strings.TrimSpace(body.Key)
	}
	if key == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing key")
		return
	}
	res, err := s.d.Updater.CheckAppComposeDir(r.Context(), key, body.Path, body.SubFolder)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdateAppCompose(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var body struct {
		Key                   string   `json:"key"`
		AppKey                string   `json:"appKey"`
		Content               string   `json:"content"`
		YAML                  string   `json:"yaml"`
		TargetComposePath     string   `json:"targetComposePath"`
		EnvPath               string   `json:"envPath"`
		EnvContent            *string  `json:"envContent"`
		ServiceKey            string   `json:"serviceKey"`
		PolicyMode            string   `json:"policyMode"`
		PolicyPrefix          string   `json:"policyPrefix"`
		SkipTargetTag         string   `json:"skipTargetTag"`
		ConfirmRemoveServices bool     `json:"confirmRemoveServices"`
		DeleteRemovedImages   bool     `json:"deleteRemovedImages"`
		DeleteRemovedFileIDs  []string `json:"deleteRemovedFileIds"`
		StartAfter            *bool    `json:"startAfter"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	key := strings.TrimSpace(body.AppKey)
	if key == "" {
		key = strings.TrimSpace(body.Key)
	}
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	yamlContent := body.Content
	if yamlContent == "" {
		yamlContent = body.YAML
	}
	if key == "" || strings.TrimSpace(yamlContent) == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing key or content")
		return
	}
	job, err := s.d.Updater.StartComposeUpdate(r.Context(), updater.ComposeUpdateRequest{
		AppKey:                key,
		Content:               yamlContent,
		TargetComposePath:     body.TargetComposePath,
		EnvPath:               body.EnvPath,
		EnvContent:            body.EnvContent,
		ServiceKey:            body.ServiceKey,
		PolicyMode:            body.PolicyMode,
		PolicyPrefix:          body.PolicyPrefix,
		SkipTargetTag:         body.SkipTargetTag,
		ConfirmRemoveServices: body.ConfirmRemoveServices,
		DeleteRemovedImages:   body.DeleteRemovedImages,
		DeleteRemovedFileIDs:  body.DeleteRemovedFileIDs,
		StartAfter:            body.StartAfter,
	}, lang)
	if err != nil {
		var csrErr *platform.ComposeServicesRemovedError
		if errors.As(err, &csrErr) {
			msg := i18n.EngineMessage(lang, i18n.MsgComposeServicesRemoved, strings.Join(csrErr.RemovedServices, ", "))
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": map[string]string{
					"code":    "compose_services_removed",
					"message": msg,
				},
				"removedServices": csrErr.RemovedServices,
				"addedServices":   csrErr.AddedServices,
			})
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job, "hostId": job.HostID})
}

func (s *Server) handleGetServiceConfig(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	svcKey := strings.TrimSpace(r.URL.Query().Get("serviceKey"))
	if svcKey == "" {
		svcKey = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	if svcKey == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing serviceKey")
		return
	}
	cfg, err := s.d.Updater.GetServiceStandaloneConfig(r.Context(), svcKey, lang)
	if err != nil {
		var ee *i18n.EngineError
		if errors.As(err, &ee) && ee.Key == i18n.MsgUpdateServiceNotFound {
			writeError(w, lang, http.StatusNotFound, "not_found", i18n.LocalizeError(lang, err))
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleUpdateServiceConfig(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var req updater.StandaloneConfigUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.ServiceKey) == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing serviceKey")
		return
	}
	job, err := s.d.Updater.StartStandaloneConfigUpdate(r.Context(), req, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}

func (s *Server) handlePreviewDeleteApp(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	if r.Method == http.MethodPost {
		var req updater.ComposeRemovalPreviewSubmitRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if strings.TrimSpace(req.AppKey) == "" {
			writeError(w, lang, http.StatusBadRequest, "bad_request", "missing appKey")
			return
		}
		var prev *platform.DeleteAppPreview
		var err error
		if len(req.Services) > 0 {
			prev, err = s.d.Updater.PreviewComposeRemoval(r.Context(), req, lang)
		} else {
			prev, err = s.d.Updater.PreviewDeleteApp(r.Context(), req.AppKey, lang)
		}
		if err != nil {
			var ee *i18n.EngineError
			if errors.As(err, &ee) && ee.Key == i18n.MsgDeleteAppNotFound {
				writeError(w, lang, http.StatusNotFound, "not_found", i18n.LocalizeError(lang, err))
				return
			}
			writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
			return
		}
		writeJSON(w, http.StatusOK, prev)
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("appKey"))
	}
	if key == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing key")
		return
	}
	prev, err := s.d.Updater.PreviewDeleteApp(r.Context(), key, lang)
	if err != nil {
		var ee *i18n.EngineError
		if errors.As(err, &ee) && ee.Key == i18n.MsgDeleteAppNotFound {
			writeError(w, lang, http.StatusNotFound, "not_found", i18n.LocalizeError(lang, err))
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, prev)
}

func (s *Server) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var req updater.AppDeleteSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.AppKey) == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing appKey")
		return
	}
	res, err := s.d.Updater.DeleteApp(r.Context(), req, lang)
	if err != nil {
		var ee *i18n.EngineError
		if errors.As(err, &ee) && ee.Key == i18n.MsgDeleteAppNotFound {
			writeError(w, lang, http.StatusNotFound, "not_found", i18n.LocalizeError(lang, err))
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	_ = meta.DeleteByApp(r.Context(), s.d.Store, req.AppKey)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (s *Server) handleAppLifecycle(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var req updater.AppLifecycleSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.AppKey) == "" || strings.TrimSpace(req.Action) == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing appKey or action")
		return
	}
	if err := s.d.Updater.ControlLifecycle(r.Context(), req, lang); err != nil {
		var ee *i18n.EngineError
		if errors.As(err, &ee) && ee.Key == i18n.MsgDeleteAppNotFound {
			writeError(w, lang, http.StatusNotFound, "not_found", i18n.LocalizeError(lang, err))
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetUpdateJob(w http.ResponseWriter, r *http.Request) {
	if s.d.Updater == nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	id := r.PathValue("id")
	lang := s.langOf(r)
	job, err := s.d.Updater.GetJob(r.Context(), id, lang)
	if err != nil {
		writeError(w, lang, http.StatusNotFound, "not_found", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleVerifyRollback(w http.ResponseWriter, r *http.Request) {
	if s.d.Updater == nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	id := r.PathValue("id")
	lang := s.langOf(r)
	res, err := s.d.Updater.VerifyRollback(r.Context(), id, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleExecuteRollback(w http.ResponseWriter, r *http.Request) {
	if s.d.Updater == nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	id := r.PathValue("id")
	lang := s.langOf(r)
	job, err := s.d.Updater.ExecuteRollback(r.Context(), id, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleRetryUpdate(w http.ResponseWriter, r *http.Request) {
	if s.d.Updater == nil {
		writeError(w, s.langOf(r), http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	id := r.PathValue("id")
	lang := s.langOf(r)
	job, err := s.d.Updater.RetryJob(r.Context(), id, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleSelfUpdateProbeGitHub(w http.ResponseWriter, r *http.Request) {
	if s.d.Auth != nil {
		st := s.d.Auth.Status(r.Context(), r)
		if st.Mode != auth.ModeSetupRequired && !st.Authenticated {
			writeError(w, s.langOf(r), http.StatusUnauthorized, "unauthorized", "")
			return
		}
	}
	res := s.d.SelfUpdate.GetDefaultGitHubProbe()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSelfUpdateStatus(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("refresh")))
	refresh := q == "1" || q == "true"
	st := s.d.SelfUpdate.CheckStatus(r.Context(), s.langOf(r), refresh)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSaveSelfUpdateConfig(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	var in selfupdate.Config
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	saved, err := s.d.SelfUpdate.SaveConfig(r.Context(), in)
	if err != nil {
		msg := err.Error()
		if locErr := localizeSelfUpdateCfgErr(lang, err); locErr != "" {
			msg = locErr
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"config":       saved,
		"effectiveUrl": selfupdate.EffectiveBaseURL(saved),
	})
}

func (s *Server) handleTestSelfUpdateSource(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	var in selfupdate.Config
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.d.SelfUpdate.TestSource(r.Context(), in, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleApplySelfUpdate(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	force := r.URL.Query().Get("force") == "1" || strings.EqualFold(r.URL.Query().Get("force"), "true")
	job, err := s.d.SelfUpdate.ApplyOnlineWithOptions(r.Context(), lang, force)
	if err != nil {
		if errors.Is(err, selfupdate.ErrTasksBusy) {
			writeError(w, lang, http.StatusConflict, "busy_tasks", strings.TrimPrefix(err.Error(), selfupdate.ErrTasksBusy.Error()+": "))
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}

func (s *Server) handleUploadSelfUpdate(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	force := r.URL.Query().Get("force") == "1" || strings.EqualFold(r.URL.Query().Get("force"), "true")
	r.Body = http.MaxBytesReader(w, r.Body, 165<<20)

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		var (
			filePart io.ReadCloser
			fileName string
		)
		for {
			part, pErr := mr.NextPart()
			if errors.Is(pErr, io.EOF) {
				break
			}
			if pErr != nil {
				writeError(w, lang, http.StatusBadRequest, "bad_request", pErr.Error())
				return
			}
			if part.FormName() == "file" {
				filePart = part
				fileName = part.FileName()
				break
			}
			_ = part.Close()
		}
		if filePart == nil {
			writeError(w, lang, http.StatusBadRequest, "bad_request", "missing file")
			return
		}
		defer filePart.Close()
		job, err := s.d.SelfUpdate.ApplyUploadWithContext(r.Context(), filePart, fileName, lang, force)
		if err != nil {
			if errors.Is(err, selfupdate.ErrTasksBusy) {
				writeError(w, lang, http.StatusConflict, "busy_tasks", strings.TrimPrefix(err.Error(), selfupdate.ErrTasksBusy.Error()+": "))
				return
			}
			writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
		return
	}

	filename := strings.TrimSpace(r.Header.Get("X-File-Name"))
	job, err := s.d.SelfUpdate.ApplyUploadWithContext(r.Context(), r.Body, filename, lang, force)
	if err != nil {
		if errors.Is(err, selfupdate.ErrTasksBusy) {
			writeError(w, lang, http.StatusConflict, "busy_tasks", strings.TrimPrefix(err.Error(), selfupdate.ErrTasksBusy.Error()+": "))
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job})
}

func localizeSelfUpdateCfgErr(lang i18n.Lang, err error) string {
	if lang == i18n.EnUS {
		return err.Error()
	}
	switch {
	case errors.Is(err, selfupdate.ErrInvalidRepo):
		return "源码仓库格式不正确，请填写 owner/repo 格式（如 kukushouhou/DKStore）"
	case errors.Is(err, selfupdate.ErrCustomHostEmpty):
		return "请选择或输入镜像地址"
	case errors.Is(err, selfupdate.ErrCustomHostInvalid):
		return "镜像地址格式不正确，请输入有效的 http/https 域名"
	case errors.Is(err, selfupdate.ErrMirrorRepoLocked):
		return "官方镜像源仅支持官方主仓库 kukushouhou/DKStore"
	default:
		return err.Error()
	}
}

func (s *Server) staticHandler() http.Handler {
	if s.d.Assets == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><title>DKStore</title>
<p>Frontend not built. Run <code>cd web &amp;&amp; npm run dev</code> or <code>npm run build</code>.</p>`))
		})
	}
	fileServer := http.FileServerFS(s.d.Assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if _, err := fs.Stat(s.d.Assets, p); err == nil {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
			// 静态资源后缀缺失时直接返回 404，避免回退 index.html 触发 ES Module MIME 报错
			if isStaticAssetPath(p) {
				http.NotFound(w, r)
				return
			}
			// 非根 SPA 子路径带尾斜杠时重定向去掉尾斜杠（保留网关挂载前缀），防止 ./assets/ 相对路径错位白屏
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/") {
				mountPrefix, _ := r.Context().Value(mountPrefixCtxKey{}).(string)
				target := mountPrefix + strings.TrimRight(r.URL.Path, "/")
				if target == "" {
					target = "/"
				}
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, s.d.Assets, "index.html")
	})
}

func isStaticAssetPath(p string) bool {
	if strings.HasPrefix(p, "assets/") {
		return true
	}
	low := strings.ToLower(p)
	for _, ext := range []string{".js", ".mjs", ".css", ".map", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".woff", ".woff2", ".ttf", ".json"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	return false
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func extractHostnameOnly(hostPort string) string {
	h := strings.TrimSpace(hostPort)
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(h, "[]")
}

func hasNonSimpleMutationHeader(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("X-DKStore-Lang")) != "" {
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	return strings.HasPrefix(ct, "application/json")
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
		return true
	default:
		return false
	}
}

func isTrustedLocalReverseProxy(r *http.Request) bool {
	if r == nil {
		return false
	}
	if hostauth.IsTrustedGateway(r.Context()) {
		return true
	}
	addr := strings.TrimSpace(r.RemoteAddr)
	hostPart, _, err := net.SplitHostPort(addr)
	if err != nil {
		hostPart = addr
	}
	ip := net.ParseIP(hostPart)
	return ip != nil && ip.IsLoopback()
}

func isSameOriginMutation(r *http.Request) bool {
	if !isMutatingMethod(r.Method) || !strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	// 受信任本机 root 网关一次性票据签发接口无浏览器来源
	if hostauth.IsTrustedRootGateway(r.Context()) && r.URL.Path == "/api/v1/auth/device-ticket" {
		return true
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" && sfs != "none" {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return false
	}
	rHost := strings.TrimSpace(r.Host)
	hasCustomHdr := hasNonSimpleMutationHeader(r)

	// 严格直连同源（协议端外带完全相同的 host:port 且非本地反代重写 Host）
	if strings.EqualFold(u.Host, rHost) && !hostauth.IsTrustedGateway(r.Context()) {
		return true
	}
	// 跨端口或经反向代理转发时：HTTPS 下浏览器已通过 Sec-Fetch-Site: same-origin 证实同源，
	// HTTP 局域网（无 Sec-Fetch-Site）则必须携带无法免预检跨域伪造的自定义请求头（X-DKStore-Lang 或 application/json），
	// 同时阻断同机其他端口网页的 <form> 跨端口 CSRF，并放行局域网非 80 端口 HTTP 反向代理。
	if sfs != "same-origin" && !hasCustomHdr {
		return false
	}
	if rHost != "" && strings.EqualFold(u.Hostname(), extractHostnameOnly(rHost)) {
		return true
	}
	if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
		first, _, _ := strings.Cut(xfh, ",")
		first = strings.TrimSpace(first)
		if strings.EqualFold(u.Host, first) || strings.EqualFold(u.Hostname(), extractHostnameOnly(first)) {
			return true
		}
	}
	rh := extractHostnameOnly(rHost)
	if isTrustedLocalReverseProxy(r) && (strings.EqualFold(rh, "localhost") || rh == "127.0.0.1" || rh == "::1") {
		return true
	}
	return false
}

type mountPrefixCtxKey struct{}

func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/app/dkstore" || r.URL.Path == "/dkstore") {
			target := r.URL.Path + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		stripPrefix := func(prefix string) {
			if r.URL.Path == prefix {
				r.URL.Path = "/"
				if r.URL.RawPath != "" {
					r.URL.RawPath = "/"
				}
				r = r.WithContext(context.WithValue(r.Context(), mountPrefixCtxKey{}, prefix))
			} else if strings.HasPrefix(r.URL.Path, prefix+"/") {
				r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
				if r.URL.RawPath != "" {
					r.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)
				}
				r = r.WithContext(context.WithValue(r.Context(), mountPrefixCtxKey{}, prefix))
			}
		}
		if strings.HasPrefix(r.URL.Path, "/app/dkstore") {
			stripPrefix("/app/dkstore")
		} else if strings.HasPrefix(r.URL.Path, "/dkstore") {
			stripPrefix("/dkstore")
		}
		if !isSameOriginMutation(r) {
			writeError(w, s.langOf(r), http.StatusForbidden, "forbidden", "cross-origin mutating request rejected")
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && s.d.Log != nil {
			s.d.Log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur", time.Since(start))
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, lang i18n.Lang, status int, code, fallback string) {
	msg := i18n.APIErrorMessage(lang, code, fallback)
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}
