package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/auth"
	"github.com/kukushouhou/DKStore/internal/checker"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/hostauth"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/inventory"
	"github.com/kukushouhou/DKStore/internal/notify"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/selfupdate"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/updater"
	"github.com/kukushouhou/DKStore/internal/version"
)

func TestAPIEndpoints_IconsTagsIgnoreAndCustomUpdateValidation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secret.LoadOrCreate(dir)

	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	hubHits := 0
	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/media/repos_logo/v1/"):
			hubHits++
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case r.URL.Path == "/v2/repositories/library/nginx/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"next":"","results":[{"name":"1.27.3","digest":"sha256:aaa","last_updated":"2026-11-10T10:00:00Z","images":[]},{"name":"1.26.2","digest":"sha256:bbb","last_updated":"2026-10-01T10:00:00Z","images":[]}]}`))
		case r.URL.Path == "/v2/repositories/library/nginx/tags/99.99.99", r.URL.Path == "/v2/library/nginx/manifests/99.99.99":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockUp.Close()

	authSvc := auth.New(st, nil)
	hostReg := host.NewRegistry(st, box)
	invSvc := inventory.New(st, hostReg)
	regCli := registry.New(st, box)
	regCli.BaseURLOverride = map[string]string{
		"docker.io":      mockUp.URL,
		"hub.docker.com": mockUp.URL,
		"github.com":     mockUp.URL,
	}
	ignSvc := ignore.New(st)
	ntfSvc := notify.New(st)
	chkSvc := checker.New(slog.Default(), st, hostReg, invSvc, regCli, ignSvc, ntfSvc)
	upSvc := updater.New(slog.Default(), st, hostReg, invSvc, regCli)

	srv := New(Deps{
		Log:     slog.Default(),
		Store:   st,
		Auth:    authSvc,
		Hosts:   hostReg,
		Reg:     regCli,
		Ignore:  ignSvc,
		Notify:  ntfSvc,
		Checker: chkSvc,
		Updater: upSvc,
	}).Handler()

	// Setup password and capture session cookie
	setupRec := httptest.NewRecorder()
	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"password":"password123"}`))
	srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup status=%d body=%s", setupRec.Code, setupRec.Body.String())
	}
	cookies := setupRec.Result().Cookies()

	now := time.Now().Unix()
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'Local', 'docker', 'local', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/container/web', 'h1', 'web', 'standalone', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at) VALUES ('h1/container/web/main', 'h1/container/web', 'web', 'running', 'nginx:1.26.2', 'sha256:bbb', 'sha256:bbb', 'linux/amd64', ?)`, now)

	doReq := func(method, target, body string) *httptest.ResponseRecorder {
		var rBody *bytes.Reader
		if body != "" {
			rBody = bytes.NewReader([]byte(body))
		} else {
			rBody = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rBody)
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /api/v1/icons fetches and caches in SQLite (second call hits cache, hubHits stays 1)
	recIcon1 := doReq(http.MethodGet, "/api/v1/icons?serviceKey=h1%2Fcontainer%2Fweb%2Fmain", "")
	recIcon2 := doReq(http.MethodGet, "/api/v1/icons?serviceKey=h1%2Fcontainer%2Fweb%2Fmain", "")
	if recIcon1.Code != http.StatusOK || recIcon2.Code != http.StatusOK || hubHits != 1 {
		t.Fatalf("icon proxy failed: code1=%d code2=%d hubHits=%d", recIcon1.Code, recIcon2.Code, hubHits)
	}

	// 2. GET /api/v1/services/tags
	recTags := doReq(http.MethodGet, "/api/v1/services/tags?serviceKey=h1%2Fcontainer%2Fweb%2Fmain&q=1.27&remote=0", "")
	if recTags.Code != http.StatusOK || !strings.Contains(recTags.Body.String(), `"highestTag":"1.27.3"`) {
		t.Fatalf("tags search failed: code=%d body=%s", recTags.Code, recTags.Body.String())
	}

	// 3. POST /api/v1/ignore with prefix lock
	recIgn := doReq(http.MethodPost, "/api/v1/ignore", `{"serviceKeys":["h1/container/web/main"],"mode":"prefix","prefix":"1.26"}`)
	if recIgn.Code != http.StatusOK {
		t.Fatalf("set prefix ignore failed: %d %s", recIgn.Code, recIgn.Body.String())
	}

	// 4. POST /api/v1/updates with non-existent custom targetTag returns localized 400 error
	recUpd := doReq(http.MethodPost, "/api/v1/updates", `{"items":[{"serviceKey":"h1/container/web/main","targetTag":"99.99.99"}]}`)
	if recUpd.Code != http.StatusBadRequest || !strings.Contains(recUpd.Body.String(), "99.99.99") {
		t.Fatalf("expected localized tag-not-found error, got code=%d body=%s", recUpd.Code, recUpd.Body.String())
	}

	// 5. GET & PUT /api/v1/settings supports progressStyle (default "layered") and partial/full preservation
	recSet0 := doReq(http.MethodGet, "/api/v1/settings", "")
	if recSet0.Code != http.StatusOK || !strings.Contains(recSet0.Body.String(), `"progressStyle":"layered"`) {
		t.Fatalf("expected default progressStyle=layered, got %d %s", recSet0.Code, recSet0.Body.String())
	}
	recSet1 := doReq(http.MethodPut, "/api/v1/settings", `{"locale":"en-US","checkIntervalHours":12,"channel":"webhook","webhookUrl":"https://example.com/hook"}`)
	if recSet1.Code != http.StatusOK {
		t.Fatalf("save full settings failed: %d %s", recSet1.Code, recSet1.Body.String())
	}
	// Partial update of progressStyle must NOT wipe webhookUrl or checkIntervalHours
	recSet2 := doReq(http.MethodPut, "/api/v1/settings", `{"progressStyle":"unified"}`)
	if recSet2.Code != http.StatusOK || !strings.Contains(recSet2.Body.String(), `"progressStyle":"unified"`) || !strings.Contains(recSet2.Body.String(), `"checkIntervalHours":12`) || !strings.Contains(recSet2.Body.String(), `"https://example.com/hook"`) {
		t.Fatalf("partial progressStyle save clobbered settings: %d %s", recSet2.Code, recSet2.Body.String())
	}
	// Full update without progressStyle must preserve "unified"
	recSet3 := doReq(http.MethodPut, "/api/v1/settings", `{"locale":"zh-CN","checkIntervalHours":6}`)
	if recSet3.Code != http.StatusOK || !strings.Contains(recSet3.Body.String(), `"progressStyle":"unified"`) {
		t.Fatalf("full settings save lost progressStyle: %d %s", recSet3.Code, recSet3.Body.String())
	}

	// 6. POST /api/v1/apps/compose-update launches tracked Job, rejects unconfirmed service removal with 409, and allows confirmed removal
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, project_json, updated_at) VALUES ('h1/compose/stack', 'h1', 'stack', 'compose', '{"name":"stack","workingDir":"/tmp/nonexistent"}', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at) VALUES ('h1/compose/stack/api', 'h1/compose/stack', 'api', 'running', 'nginx:1.26.2', 'sha256:bbb', 'sha256:bbb', 'linux/amd64', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at) VALUES ('h1/compose/stack/db', 'h1/compose/stack', 'db', 'running', 'postgres:16-alpine', 'sha256:ccc', 'sha256:ccc', 'linux/amd64', ?)`, now)

	recCompBlocked := doReq(http.MethodPost, "/api/v1/apps/compose-update", `{"appKey":"h1/compose/stack","content":"services:\n  api:\n    image: nginx:1.27.3\n  postgres:\n    image: postgres:16-alpine\n"}`)
	if recCompBlocked.Code != http.StatusConflict ||
		!strings.Contains(recCompBlocked.Body.String(), `"compose_services_removed"`) ||
		!strings.Contains(recCompBlocked.Body.String(), `"removedServices":["db"]`) ||
		!strings.Contains(recCompBlocked.Body.String(), `"addedServices":["postgres"]`) {
		t.Fatalf("expected HTTP 409 compose_services_removed with removed=[db] added=[postgres], got %d %s", recCompBlocked.Code, recCompBlocked.Body.String())
	}

	recComp := doReq(http.MethodPost, "/api/v1/apps/compose-update", `{"appKey":"h1/compose/stack","serviceKey":"h1/compose/stack/api","policyMode":"prefix","policyPrefix":"1.27","confirmRemoveServices":true,"content":"services:\n  api:\n    image: nginx:1.27.3\n"}`)
	if recComp.Code != http.StatusOK || !strings.Contains(recComp.Body.String(), `"job":{`) {
		t.Fatalf("expected confirmed compose-update to return tracked job, got %d %s", recComp.Code, recComp.Body.String())
	}

	// 7. GET /api/v1/services/config & POST /api/v1/services/config-update
	recCfgNonSA := doReq(http.MethodGet, "/api/v1/services/config?serviceKey=h1%2Fcompose%2Fstack%2Fapi", "")
	if recCfgNonSA.Code != http.StatusOK || !strings.Contains(recCfgNonSA.Body.String(), `"editable":false`) {
		t.Fatalf("expected non-standalone service config editable=false, got %d %s", recCfgNonSA.Code, recCfgNonSA.Body.String())
	}
	recCfgUpd := doReq(http.MethodPost, "/api/v1/services/config-update", `{"serviceKey":"h1/container/web/main","policyMode":"forever","env":[{"key":"TZ","value":"UTC"}],"ports":[{"hostPort":"8080","containerPort":"80","protocol":"tcp"}]}`)
	if recCfgUpd.Code != http.StatusOK || !strings.Contains(recCfgUpd.Body.String(), `"job":{`) {
		t.Fatalf("expected services/config-update to return tracked job, got %d %s", recCfgUpd.Code, recCfgUpd.Body.String())
	}

	// 8. POST /api/v1/auth/device-ticket MUST reject untrusted TCP requests (HTTP 403), and succeed on trusted gateway context
	recUntrustedTicket := doReq(http.MethodPost, "/api/v1/auth/device-ticket", "{}")
	if recUntrustedTicket.Code != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 for untrusted TCP device-ticket request, got %d", recUntrustedTicket.Code)
	}
	trustedReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/device-ticket", strings.NewReader("{}"))
	trustedReq = trustedReq.WithContext(hostauth.WithTrustedGateway(trustedReq.Context()))
	recTrustedTicket := httptest.NewRecorder()
	srv.ServeHTTP(recTrustedTicket, trustedReq)
	if recTrustedTicket.Code != http.StatusOK || !strings.Contains(recTrustedTicket.Body.String(), `"ticket":"`) {
		t.Fatalf("expected HTTP 200 ticket on trusted gateway context, got %d %s", recTrustedTicket.Code, recTrustedTicket.Body.String())
	}

	// 9. GET /api/v1/hosts/metrics?cached=1 returns persisted SQLite host metrics snapshot
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host_metrics_snapshot(host_id, metrics_json, updated_at) VALUES ('h1', '{"hostId":"h1","online":true,"cpuPercent":21.5,"cpuCores":4,"memUsedBytes":4294967296,"memTotalBytes":17179869184,"disks":[{"mount":"/volume1","totalBytes":1099511627776,"freeBytes":549755813888,"usedBytes":549755813888}]}', ?)`, time.Now().Unix())
	recMetricsCached := doReq(http.MethodGet, "/api/v1/hosts/metrics?cached=1", "")
	if recMetricsCached.Code != http.StatusOK || !strings.Contains(recMetricsCached.Body.String(), `"cpuPercent":21.5`) || !strings.Contains(recMetricsCached.Body.String(), `"/volume1"`) {
		t.Fatalf("expected cached host metrics snapshot, got %d %s", recMetricsCached.Code, recMetricsCached.Body.String())
	}

	// Wait briefly for background goroutines launched against mock local socket to settle before TempDir cleanup
	time.Sleep(150 * time.Millisecond)
}

func TestSaveSettings_WakesSelfUpdateNotifyAfterChannelConfigured(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	oldVer := version.Version
	version.Version = "v0.5.0"
	defer func() { version.Version = oldVer }()

	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"v0.6.0","notesZh":"test"}`))
	}))
	defer relSrv.Close()

	var whHits int32
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&whHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	authSvc := auth.New(st, nil)
	ntfSvc := notify.New(st)
	suSvc := selfupdate.New(slog.Default(), st, dir, nil)
	suSvc.SetAutoUpdateDeps(ntfSvc, func() bool { return false })
	suSvc.StartScheduler(ctx)

	srv := New(Deps{
		Log:        slog.Default(),
		Store:      st,
		Auth:       authSvc,
		Notify:     ntfSvc,
		SelfUpdate: suSvc,
	}).Handler()

	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"password":"password123"}`)))
	cookies := setupRec.Result().Cookies()

	doReq := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. User selects "notify" in Setup Wizard before configuring any push channel
	recSu := doReq(http.MethodPut, "/api/v1/self-update/config", `{"policy":"notify","repo":"kukushouhou/DKStore","channel":"custom","customHost":"`+relSrv.URL+`","customMode":"host"}`)
	if recSu.Code != http.StatusOK {
		t.Fatalf("save self-update config failed: %d %s", recSu.Code, recSu.Body.String())
	}

	// Wait past initial 6s scheduler boot window so unconfigured check actually runs first
	time.Sleep(6300 * time.Millisecond)
	if got := atomic.LoadInt32(&whHits); got != 0 {
		t.Fatalf("expected 0 hits before webhook configured, got %d", got)
	}

	// 2. User saves Webhook channel via PUT /api/v1/settings -> immediately wakes SelfUpdate and delivers v0.6.0 once
	recSet := doReq(http.MethodPut, "/api/v1/settings", `{"locale":"zh-CN","checkIntervalHours":6,"channel":"webhook","webhookUrl":"`+whSrv.URL+`"}`)
	if recSet.Code != http.StatusOK {
		t.Fatalf("save settings failed: %d %s", recSet.Code, recSet.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&whHits) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&whHits); got != 1 {
		t.Fatalf("expected PUT /api/v1/settings to immediately trigger pending store update push once, got %d", got)
	}
}

type fakeHostVerifier struct {
	mode string
	res  hostauth.Result
}

func (f fakeHostVerifier) InstallMode() string { return f.mode }
func (f fakeHostVerifier) Supported() bool     { return true }
func (f fakeHostVerifier) Verify(_ context.Context, r *http.Request) hostauth.Result {
	if hostauth.IsTrustedGateway(r.Context()) {
		return hostauth.Result{OK: true, User: "admin"}
	}
	return f.res
}

func TestHandleSetup_RejectsUnauthenticatedHostPackageTakeover(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Simulate fnOS zero-setup mode where no password is set and direct :8090 TCP caller has no host gateway auth
	authSvc := auth.New(st, fakeHostVerifier{
		mode: hostauth.ModeFnOS,
		res:  hostauth.Result{Reason: hostauth.ReasonNoFnOSGateway},
	})
	srv := New(Deps{
		Log:   slog.Default(),
		Store: st,
		Auth:  authSvc,
	}).Handler()

	// 1. Direct untrusted TCP caller attempting POST /api/v1/auth/setup MUST get 401
	unauthRec := httptest.NewRecorder()
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"password":"attacker_pw"}`))
	srv.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated setup in ModeHostLoginRequired, got %d %s", unauthRec.Code, unauthRec.Body.String())
	}

	// 2. Trusted host admin over gateway CAN set password cleanly
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"password":"owner_pw_123"}`))
	okReq = okReq.WithContext(hostauth.WithTrustedGateway(okReq.Context()))
	srv.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated host admin setup, got %d %s", okRec.Code, okRec.Body.String())
	}
}

func TestCSRFAndSecurityHeadersAndRateLimiting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secret.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}

	authSvc := auth.New(st, nil)
	regCli := registry.New(st, box)
	hostReg := host.NewRegistry(st, box)
	defer hostReg.Close()
	ntfSvc := notify.New(st)

	srv := New(Deps{
		Log:    slog.Default(),
		Store:  st,
		Auth:   authSvc,
		Hosts:  hostReg,
		Reg:    regCli,
		Notify: ntfSvc,
	}).Handler()

	// Setup password and capture session cookie
	setupRec := httptest.NewRecorder()
	setupReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/setup", strings.NewReader(`{"password":"password123"}`))
	srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup failed: %d", setupRec.Code)
	}
	cookies := setupRec.Result().Cookies()

	// 1. Same-IP cross-port POST (http://192.168.31.8:3000 -> http://192.168.31.8:8090) MUST be rejected with 403
	crossPortReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/hosts/keygen", strings.NewReader(`{}`))
	crossPortReq.Header.Set("Origin", "http://192.168.31.8:3000")
	crossPortReq.Header.Set("Sec-Fetch-Site", "same-site")
	for _, ck := range cookies {
		crossPortReq.AddCookie(ck)
	}
	crossPortRec := httptest.NewRecorder()
	srv.ServeHTTP(crossPortRec, crossPortReq)
	if crossPortRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for same-IP cross-port mutation, got %d %s", crossPortRec.Code, crossPortRec.Body.String())
	}

	// 2. Cross-site Sec-Fetch-Site or Origin: null MUST be rejected with 403
	nullOriginReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/hosts/keygen", strings.NewReader(`{}`))
	nullOriginReq.Header.Set("Origin", "null")
	for _, ck := range cookies {
		nullOriginReq.AddCookie(ck)
	}
	nullOriginRec := httptest.NewRecorder()
	srv.ServeHTTP(nullOriginRec, nullOriginReq)
	if nullOriginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin: null mutation, got %d", nullOriginRec.Code)
	}

	// 3. Same-origin POST succeeds (200 OK)
	sameOriginReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/hosts/keygen", strings.NewReader(`{}`))
	sameOriginReq.Header.Set("Origin", "http://192.168.31.8:8090")
	sameOriginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, ck := range cookies {
		sameOriginReq.AddCookie(ck)
	}
	sameOriginRec := httptest.NewRecorder()
	srv.ServeHTTP(sameOriginRec, sameOriginReq)
	if sameOriginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin mutation, got %d %s", sameOriginRec.Code, sameOriginRec.Body.String())
	}

	// 4. fnOS trusted Unix socket gateway (Host: localhost + Origin: https://192.168.31.18:5667 + Sec-Fetch-Site: same-origin) succeeds
	fnOSReq := httptest.NewRequest(http.MethodPost, "http://localhost/app/dkstore/api/v1/hosts/keygen", strings.NewReader(`{}`))
	fnOSReq = fnOSReq.WithContext(hostauth.WithTrustedGatewayPeer(fnOSReq.Context(), false))
	fnOSReq.Header.Set("Origin", "https://192.168.31.18:5667")
	fnOSReq.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, ck := range cookies {
		fnOSReq.AddCookie(ck)
	}
	fnOSRec := httptest.NewRecorder()
	srv.ServeHTTP(fnOSRec, fnOSReq)
	if fnOSRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for fnOS trusted gateway same-origin mutation, got %d %s", fnOSRec.Code, fnOSRec.Body.String())
	}

	// 4b. Plain HTTP LAN non-80 reverse proxy (no Sec-Fetch-Site, Host without port, X-DKStore-Lang present) succeeds
	httpProxyReq := httptest.NewRequest(http.MethodPost, "http://192.168.31.8/api/v1/hosts/keygen", strings.NewReader(`{}`))
	httpProxyReq.Header.Set("Origin", "http://192.168.31.8:8088")
	httpProxyReq.Header.Set("X-DKStore-Lang", "zh-CN")
	for _, ck := range cookies {
		httpProxyReq.AddCookie(ck)
	}
	httpProxyRec := httptest.NewRecorder()
	srv.ServeHTTP(httpProxyRec, httpProxyReq)
	if httpProxyRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for HTTP non-80 reverse proxy with X-DKStore-Lang, got %d %s", httpProxyRec.Code, httpProxyRec.Body.String())
	}

	// 4c. Plain HTTP cross-port <form> CSRF (no Sec-Fetch-Site, no X-DKStore-Lang, form Content-Type) against fnOS gateway is rejected (403)
	csrfFormReq := httptest.NewRequest(http.MethodPost, "http://localhost/app/dkstore/api/v1/hosts/keygen", strings.NewReader(`a=1`))
	csrfFormReq = csrfFormReq.WithContext(hostauth.WithTrustedGatewayPeer(csrfFormReq.Context(), false))
	csrfFormReq.Header.Set("Origin", "http://192.168.31.18:9999")
	csrfFormReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, ck := range cookies {
		csrfFormReq.AddCookie(ck)
	}
	csrfFormRec := httptest.NewRecorder()
	srv.ServeHTTP(csrfFormRec, csrfFormReq)
	if csrfFormRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain HTTP cross-port form CSRF without custom header, got %d", csrfFormRec.Code)
	}

	// 5. Non-root trusted gateway peer (e.g. fnOS www-data) MUST still be rejected (403) on root-only /api/v1/auth/device-ticket
	nonRootTicketReq := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/auth/device-ticket", strings.NewReader(`{}`))
	nonRootTicketReq = nonRootTicketReq.WithContext(hostauth.WithTrustedGatewayPeer(nonRootTicketReq.Context(), false))
	nonRootTicketRec := httptest.NewRecorder()
	srv.ServeHTTP(nonRootTicketRec, nonRootTicketReq)
	if nonRootTicketRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-root gateway peer on device-ticket, got %d", nonRootTicketRec.Code)
	}

	// 6. /api/v1/icons returns strict CSP sandbox & X-Content-Type-Options: nosniff for cached SVG
	regCli.PutCache(ctx, "icon:docker.io/library/nginx", packCachedIcon("image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)), time.Hour)
	iconReq := httptest.NewRequest(http.MethodGet, "http://192.168.31.8:8090/api/v1/icons?image=nginx:latest", nil)
	for _, ck := range cookies {
		iconReq.AddCookie(ck)
	}
	iconRec := httptest.NewRecorder()
	srv.ServeHTTP(iconRec, iconReq)
	if iconRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on cached icon, got %d", iconRec.Code)
	}
	if csp := iconRec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("expected strict CSP sandbox on /api/v1/icons, got %q", csp)
	}
	if nosniff := iconRec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options=nosniff, got %q", nosniff)
	}

	// 7. Login progressive PoW challenge + brute-force rate limit per client IP (cannot be bypassed via spoofed X-Real-IP from LAN)
	solveTestPow := func(chal string, diff int) string {
		if diff <= 0 {
			return ""
		}
		for n := 0; ; n++ {
			cand := strconv.FormatInt(int64(n), 36)
			if hasLeadingZeroBits(sha256.Sum256([]byte(chal+":"+cand)), diff) {
				return cand
			}
		}
	}
	fetchChallenge := func(remoteAddr, spoofIP string) (string, int) {
		chReq := httptest.NewRequest(http.MethodGet, "http://192.168.31.8:8090/api/v1/auth/challenge", nil)
		chReq.RemoteAddr = remoteAddr
		if spoofIP != "" {
			chReq.Header.Set("X-Real-IP", spoofIP)
		}
		chRec := httptest.NewRecorder()
		srv.ServeHTTP(chRec, chReq)
		if chRec.Code != http.StatusOK {
			t.Fatalf("expected 200 on /auth/challenge, got %d", chRec.Code)
		}
		var out struct {
			Challenge  string `json:"challenge"`
			Difficulty int    `json:"difficulty"`
		}
		if err := json.Unmarshal(chRec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode challenge: %v", err)
		}
		return out.Challenge, out.Difficulty
	}

	for i := 0; i < 8; i++ {
		chal, diff := fetchChallenge("192.168.31.50:54321", fmt.Sprintf("10.0.0.%d", i+1))
		wantDiff := loginChallengeDifficulty(i)
		if diff != wantDiff {
			t.Fatalf("attempt %d: expected challenge difficulty %d, got %d", i+1, wantDiff, diff)
		}
		if i == 1 {
			// After first failure, missing challenge/nonce must be rejected with 429
			noPow := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login", strings.NewReader(`{"password":"wrong"}`))
			noPow.RemoteAddr = "192.168.31.50:54321"
			noPowRec := httptest.NewRecorder()
			srv.ServeHTTP(noPowRec, noPow)
			if noPowRec.Code != http.StatusTooManyRequests {
				t.Fatalf("expected 429 when challenge/nonce omitted after prior failure, got %d", noPowRec.Code)
			}
		}
		nonce := solveTestPow(chal, diff)
		payload := fmt.Sprintf(`{"password":"wrong","challenge":%q,"nonce":%q}`, chal, nonce)
		badLogin := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login", strings.NewReader(payload))
		badLogin.RemoteAddr = "192.168.31.50:54321"
		badLogin.Header.Set("X-Real-IP", fmt.Sprintf("10.0.0.%d", i+1))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, badLogin)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
		if i == 1 {
			// Replaying the same consumed challenge must be rejected with 429
			replay := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login", strings.NewReader(payload))
			replay.RemoteAddr = "192.168.31.50:54321"
			replayRec := httptest.NewRecorder()
			srv.ServeHTTP(replayRec, replay)
			if replayRec.Code != http.StatusTooManyRequests {
				t.Fatalf("expected 429 on replayed challenge, got %d", replayRec.Code)
			}
		}
	}
	if _, maxDiff := fetchChallenge("192.168.31.50:54399", "10.0.0.250"); maxDiff != 16 {
		t.Fatalf("expected capped difficulty 16 after 8 failures, got %d", maxDiff)
	}
	blockedLogin := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login", strings.NewReader(`{"password":"password123"}`))
	blockedLogin.RemoteAddr = "192.168.31.50:54399"
	blockedLogin.Header.Set("X-Real-IP", "10.0.0.250")
	blockedRec := httptest.NewRecorder()
	srv.ServeHTTP(blockedRec, blockedLogin)
	if blockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 8 failed logins from 192.168.31.50 despite spoofed X-Real-IP, got %d", blockedRec.Code)
	}

	// Another client IP on LAN is unaffected and starts at difficulty 0
	if _, otherDiff := fetchChallenge("192.168.31.51:51000", ""); otherDiff != 0 {
		t.Fatalf("expected 0 difficulty for fresh LAN IP, got %d", otherDiff)
	}
	otherClientLogin := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login", strings.NewReader(`{"password":"password123"}`))
	otherClientLogin.RemoteAddr = "192.168.31.51:51000"
	otherRec := httptest.NewRecorder()
	srv.ServeHTTP(otherRec, otherClientLogin)
	if otherRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for legitimate login from different LAN IP, got %d", otherRec.Code)
	}

	// 8. Standard Docker bridge reverse proxy (e.g. Nginx/NPM/1Panel default `proxy_set_header Host $host;` stripping :8443):
	//    Allowed ONLY when Sec-Fetch-Site == "same-origin" and Host has no explicit port; rejected on same-site or missing Sec-Fetch-Site.
	proxySameOrigin := httptest.NewRequest(http.MethodPost, "http://nas.example.com/api/v1/hosts/keygen", strings.NewReader(`{}`))
	proxySameOrigin.Host = "nas.example.com"
	proxySameOrigin.RemoteAddr = "172.17.0.2:41234"
	proxySameOrigin.Header.Set("Origin", "https://nas.example.com:8443")
	proxySameOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, ck := range cookies {
		proxySameOrigin.AddCookie(ck)
	}
	proxyOkRec := httptest.NewRecorder()
	srv.ServeHTTP(proxyOkRec, proxySameOrigin)
	if proxyOkRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reverse-proxied same-origin mutation with portless Host, got %d", proxyOkRec.Code)
	}

	// Same-IP cross-port attacker sends Sec-Fetch-Site: same-site -> must be rejected (403)
	proxyCrossPort := httptest.NewRequest(http.MethodPost, "http://nas.example.com/api/v1/hosts/keygen", strings.NewReader(`{}`))
	proxyCrossPort.Host = "nas.example.com"
	proxyCrossPort.RemoteAddr = "172.17.0.2:41235"
	proxyCrossPort.Header.Set("Origin", "https://nas.example.com:9443")
	proxyCrossPort.Header.Set("Sec-Fetch-Site", "same-site")
	for _, ck := range cookies {
		proxyCrossPort.AddCookie(ck)
	}
	proxyCrossRec := httptest.NewRecorder()
	srv.ServeHTTP(proxyCrossRec, proxyCrossPort)
	if proxyCrossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-port Sec-Fetch-Site=same-site mutation, got %d", proxyCrossRec.Code)
	}

	// Port mismatch without Sec-Fetch-Site=same-origin must also be rejected (403)
	proxyNoSFS := httptest.NewRequest(http.MethodPost, "http://nas.example.com/api/v1/hosts/keygen", strings.NewReader(`{}`))
	proxyNoSFS.Host = "nas.example.com"
	proxyNoSFS.RemoteAddr = "172.17.0.2:41236"
	proxyNoSFS.Header.Set("Origin", "https://nas.example.com:8443")
	for _, ck := range cookies {
		proxyNoSFS.AddCookie(ck)
	}
	proxyNoSFSRec := httptest.NewRecorder()
	srv.ServeHTTP(proxyNoSFSRec, proxyNoSFS)
	if proxyNoSFSRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for port mismatch when Sec-Fetch-Site is absent, got %d", proxyNoSFSRec.Code)
	}

	// 9. Trusted loopback reverse proxy passing Host: localhost:8090 or Host: [::1]:8090
	for _, loopHost := range []string{"localhost:8090", "[::1]:8090"} {
		loopProxy := httptest.NewRequest(http.MethodPost, "http://"+loopHost+"/api/v1/hosts/keygen", strings.NewReader(`{}`))
		loopProxy.Host = loopHost
		loopProxy.RemoteAddr = "127.0.0.1:52345"
		loopProxy.Header.Set("Origin", "https://nas.example.com:8443")
		loopProxy.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, ck := range cookies {
			loopProxy.AddCookie(ck)
		}
		loopRec := httptest.NewRecorder()
		srv.ServeHTTP(loopRec, loopProxy)
		if loopRec.Code != http.StatusOK {
			t.Fatalf("expected 200 for trusted loopback proxy with Host=%s, got %d", loopHost, loopRec.Code)
		}
	}

	// 10. Multi-tab / shared reverse-proxy IP concurrent PoW challenges do not clobber each other (up to 4 active per IP)
	c1, _ := fetchChallenge("192.168.31.77:60001", "")
	c2, _ := fetchChallenge("192.168.31.77:60002", "")
	if c1 == "" || c2 == "" || c1 == c2 {
		t.Fatalf("expected distinct challenges for concurrent requests, c1=%q c2=%q", c1, c2)
	}
	// First trigger 1 failure so PoW challenge consumption is required (reqDiff > 0)
	fail77 := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login", strings.NewReader(`{"password":"wrong"}`))
	fail77.RemoteAddr = "192.168.31.77:60000"
	srv.ServeHTTP(httptest.NewRecorder(), fail77)

	chalA, diffA := fetchChallenge("192.168.31.77:60003", "")
	chalB, _ := fetchChallenge("192.168.31.77:60004", "")
	if chalA == "" || chalB == "" || diffA <= 0 {
		t.Fatalf("expected non-zero difficulty challenges, chalA=%q chalB=%q diffA=%d", chalA, chalB, diffA)
	}
	nonceA := solveTestPow(chalA, diffA)
	loginWithFirstChal := httptest.NewRequest(http.MethodPost, "http://192.168.31.8:8090/api/v1/auth/login",
		strings.NewReader(`{"password":"password123","challenge":"`+chalA+`","nonce":"`+nonceA+`"}`))
	loginWithFirstChal.RemoteAddr = "192.168.31.77:60003"
	recFirstChal := httptest.NewRecorder()
	srv.ServeHTTP(recFirstChal, loginWithFirstChal)
	if recFirstChal.Code != http.StatusOK {
		t.Fatalf("expected earlier concurrent challenge chalA to remain valid after chalB was issued, got %d: %s", recFirstChal.Code, recFirstChal.Body.String())
	}
}
