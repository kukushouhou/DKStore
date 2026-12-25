package checker

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/classify"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/inventory"
	"github.com/kukushouhou/DKStore/internal/notify"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
)

func newTestChecker(t *testing.T, baseURLOverride map[string]string) (*Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("master key: %v", err)
	}
	hm := host.NewRegistry(st, box)
	inv := inventory.New(st, hm)
	reg := registry.New(st, box)
	reg.BaseURLOverride = baseURLOverride
	ign := ignore.New(st)
	ntf := notify.New(st)
	return New(slog.Default(), st, hm, inv, reg, ign, ntf), st
}

func TestTrigger_MergesPendingRunAndExecutesAfterFinish(t *testing.T) {
	chk, _ := newTestChecker(t, nil)

	type call struct {
		trigger     string
		hostID      string
		bypassCache bool
	}
	var (
		mu      sync.Mutex
		calls   []call
		unblock = make(chan struct{})
		doneAll = make(chan struct{})
	)
	chk.runFn = func(ctx context.Context, trigger, hostID string, bypassCache bool) {
		mu.Lock()
		idx := len(calls)
		calls = append(calls, call{trigger: trigger, hostID: hostID, bypassCache: bypassCache})
		mu.Unlock()
		if idx == 0 {
			<-unblock
		}
		chk.finishOrRunPending()
		if idx == 1 {
			close(doneAll)
		}
	}

	// Start first run
	chk.Trigger("manual", "host-a", false)
	// Trigger two more runs while first is running: host-a + host-b should merge to "" (all hosts) and bypassCache=true
	chk.Trigger("schedule", "host-a", false)
	chk.Trigger("manual", "host-b", true)

	close(unblock)
	select {
	case <-doneAll:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pending run to execute")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected 2 runs, got %d", len(calls))
	}
	if calls[1].hostID != "" || !calls[1].bypassCache {
		t.Fatalf("expected merged pending run to have hostID='' and bypassCache=true, got %+v", calls[1])
	}
}

func TestCheckSingleService_NoRepoDigest_Distinguishes404VsRateLimit(t *testing.T) {
	statusToReturn := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusToReturn)
	}))
	defer srv.Close()

	chk, _ := newTestChecker(t, map[string]string{
		"ghcr.io": srv.URL,
	})
	ctx := context.Background()
	svc := svcRow{
		Key:           "h1:dsm_project:app:web",
		AppKey:        "h1:dsm_project:app",
		AppName:       "app",
		AppSource:     "dsm_project",
		HostID:        "h1",
		HostName:      "NAS",
		HostTransport: "dsm_api",
		Name:          "web",
		ImageRef:      "ghcr.io/org/local-only:1.0.0",
		ImageID:       "sha256:1111111111111111111111111111111111111111111111111111111111111111",
		RepoDigest:    "",
		Platform:      "linux/amd64",
	}

	// 1. 404 Not Found with empty RepoDigest -> KindUncomparable
	out, _, _, _ := chk.checkSingleService(ctx, svc, true)
	if out.Kind != classify.KindUncomparable {
		t.Fatalf("expected KindUncomparable on 404 without RepoDigest, got %s", out.Kind)
	}

	// 2. 429 Rate Limited with empty RepoDigest -> KindCheckFailed (not swallowed as uncomparable)
	statusToReturn = http.StatusTooManyRequests
	out2, errKind, _, _ := chk.checkSingleService(ctx, svc, true)
	if out2.Kind != classify.KindCheckFailed {
		t.Fatalf("expected KindCheckFailed on 429 without RepoDigest, got %s", out2.Kind)
	}
	if errKind != string(registry.ErrRateLimited) {
		t.Fatalf("expected errKind=rate_limited, got %s", errKind)
	}
}

func TestSaveFinding_PreservesNotifiedAtAcrossCheckFailedAndGetApp(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()

	_, err := st.DB.ExecContext(ctx, `
		INSERT INTO host(id, name, kind, transport, status, created_at)
		VALUES ('h1', 'NAS', 'docker', 'local', 'online', ?)`, now)
	if err != nil {
		t.Fatalf("insert host: %v", err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO app(key, host_id, name, source, updated_at)
		VALUES ('h1:compose:stack', 'h1', 'stack', 'compose', ?)`, now)
	if err != nil {
		t.Fatalf("insert app: %v", err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES
		('h1:compose:stack:web', 'h1:compose:stack', 'web', 'running', 'nginx:1.26.0', 'sha256:aaa', 'sha256:aaa', 'linux/amd64', ?),
		('h1:compose:stack:db', 'h1:compose:stack', 'db', 'running', 'postgres:17.1', 'sha256:bbb', 'sha256:bbb', 'linux/amd64', ?)`,
		now, now)
	if err != nil {
		t.Fatalf("insert services: %v", err)
	}

	svc := svcRow{
		Key:        "h1:compose:stack:web",
		AppKey:     "h1:compose:stack",
		AppName:    "stack",
		HostID:     "h1",
		HostName:   "NAS",
		Name:       "web",
		ImageRef:   "nginx:1.26.0",
		ImageID:    "sha256:aaa",
		RepoDigest: "sha256:aaa",
	}

	updOut := classify.Output{
		Kind:           classify.KindVersionUpdate,
		Category:       classify.CategoryNormal,
		CurrentVersion: "1.26.0",
		TargetVersion:  "1.27.0",
		TargetRef:      "nginx:1.27.0",
		TargetDigest:   "sha256:ccc",
	}

	// 1. First detection -> isNew = true, then mark notified_at
	if !chk.saveFinding(ctx, 1, svc, updOut, "", "", nil) {
		t.Fatal("expected first update detection to return isNewUpdate=true")
	}
	_, _ = st.DB.ExecContext(ctx, `UPDATE finding SET notified_at=? WHERE service_key=?`, now, svc.Key)

	// 2. Transient network failure -> should NOT write 'resolved' history and should preserve notified_at
	failOut := classify.Output{Kind: classify.KindCheckFailed}
	if chk.saveFinding(ctx, 2, svc, failOut, "network", "timeout", nil) {
		t.Fatal("expected check_failed to return isNewUpdate=false")
	}
	var resolvedCount int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM finding_history WHERE service_key=? AND change='resolved'`, svc.Key).Scan(&resolvedCount)
	if resolvedCount != 0 {
		t.Fatalf("expected 0 resolved history rows on check_failed, got %d", resolvedCount)
	}

	// 3. Recovery with same target version -> should NOT trigger duplicate notification
	if chk.saveFinding(ctx, 3, svc, updOut, "", "", nil) {
		t.Fatal("expected recovery from check_failed with existing notified_at to return isNewUpdate=false")
	}

	// 4. GetApp returns all services even when one is normal and one is up_to_date
	card, err := chk.GetApp(ctx, "h1:compose:stack", i18n.ZhCN)
	if err != nil || card == nil {
		t.Fatalf("GetApp: err=%v card=%v", err, card)
	}
	if len(card.Services) != 2 {
		t.Fatalf("expected GetApp to return all 2 services, got %d", len(card.Services))
	}
}

func TestOverview_ThreeGroupsNoSlashConcatenationAndIgnoreBadges(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', '本机群晖 NAS', 'synology', 'dsm_api', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO app(key, host_id, name, source, project_json, updated_at) VALUES
		('h1/dsm_project/teslamate-cn', 'h1', 'teslamate-cn', 'dsm_project', '{"name":"teslamate-cn","dsmProjectId":"uuid-1","sourceReadable":true}', ?),
		('h1/container/chromium', 'h1', 'chromium', 'standalone', '', ?)`, now, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, labels_json, updated_at) VALUES
		('h1/dsm_project/teslamate-cn/teslamate', 'h1/dsm_project/teslamate-cn', 'teslamate', 'running', 'teslamate/teslamate:1.30.0', 'sha256:11', 'sha256:11', 'linux/amd64', '', ?),
		('h1/dsm_project/teslamate-cn/mosquitto', 'h1/dsm_project/teslamate-cn', 'mosquitto', 'running', 'eclipse-mosquitto:2', 'sha256:22', 'sha256:22', 'linux/amd64', '', ?),
		('h1/container/chromium/main', 'h1/container/chromium', 'chromium', 'running', 'linuxserver/chromium:131.0.6778.85', 'sha256:33', 'sha256:33', 'linux/amd64', '', ?)`,
		now, now, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, checked_at) VALUES
		('h1/dsm_project/teslamate-cn/teslamate', 'version_update', 'normal', '', '1.30.0', '1.31.0', 'teslamate/teslamate:1.31.0', 'sha256:11b', ?),
		('h1/dsm_project/teslamate-cn/mosquitto', 'digest_update', 'caution', 'database|Eclipse Mosquitto|mq', '2.0.18', '2.0.20', 'eclipse-mosquitto:2', 'sha256:22b', ?),
		('h1/container/chromium/main', 'version_update', 'caution', 'major_bump', '131.0.6778.85', '132.0.6834.57', 'linuxserver/chromium:132.0.6834.57', 'sha256:33b', ?)`,
		now, now, now)

	// 为 chromium 设置锁定前缀 131 -> 132.0.6834.57 应被抑制并归入 noUpdate，且带 Ignored=true & IgnorePrefix="131"
	if err := chk.ign.SetWithOptions(ctx, ignore.SetOptions{
		ServiceKeys: []string{"h1/container/chromium/main"},
		Mode:        ignore.ModePrefix,
		Prefix:      "131",
	}); err != nil {
		t.Fatal(err)
	}

	ov, err := chk.Overview(ctx, "", i18n.ZhCN)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if len(ov.Normal) != 1 || ov.Normal[0].Name != "teslamate" || ov.Normal[0].ProjectName != "teslamate-cn" || ov.Normal[0].TotalServiceCount != 2 || len(ov.Normal[0].AllServices) != 2 || !ov.Normal[0].ComposeEditable {
		t.Fatalf("unexpected normal card: %+v", ov.Normal)
	}
	if len(ov.Caution) != 1 || ov.Caution[0].Name != "mosquitto" || ov.Caution[0].ProjectName != "teslamate-cn" || ov.Caution[0].RoleKind != "mq" {
		t.Fatalf("unexpected caution card (must be 'mosquitto', not slash concat): %+v", ov.Caution)
	}
	if len(ov.NoUpdate) != 1 || ov.NoUpdate[0].Group != "no_update" || !ov.NoUpdate[0].Ignored || ov.NoUpdate[0].IgnorePrefix != "131" || ov.NoUpdate[0].SummaryCurrent != "131.0.6778.85" {
		t.Fatalf("unexpected noUpdate card: %+v", ov.NoUpdate)
	}
}

func TestOverview_MultiServicePartialAndFullNoUpdate_SplitsEachServiceIntoCard(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', '本机群晖 NAS', 'synology', 'dsm_api', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO app(key, host_id, name, source, project_json, updated_at) VALUES
		('h1/dsm_project/teslamate-cn', 'h1', 'teslamate-cn', 'dsm_project', '{"name":"teslamate-cn","dsmProjectId":"uuid-1","sourceReadable":true}', ?),
		('h1/dsm_project/registry-proxy', 'h1', 'registry-proxy', 'dsm_project', '{"name":"registry-proxy","dsmProjectId":"uuid-2","sourceReadable":true}', ?)`,
		now, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, ports_json, updated_at) VALUES
		('h1/dsm_project/teslamate-cn/database', 'h1/dsm_project/teslamate-cn', 'database', 'running', 'postgres:17', 'sha256:d1', 'sha256:d1', 'linux/amd64', '', ?),
		('h1/dsm_project/teslamate-cn/grafana', 'h1/dsm_project/teslamate-cn', 'grafana', 'running', 'gococonut/grafana:latest', 'sha256:g1', 'sha256:g1', 'linux/amd64', '[{"hostPort":"3000","containerPort":"3000","protocol":"tcp"}]', ?),
		('h1/dsm_project/teslamate-cn/mosquitto', 'h1/dsm_project/teslamate-cn', 'mosquitto', 'running', 'eclipse-mosquitto:2', 'sha256:m1', 'sha256:m1', 'linux/amd64', '', ?),
		('h1/dsm_project/teslamate-cn/teslamate', 'h1/dsm_project/teslamate-cn', 'teslamate', 'running', 'gococonut/teslamate:latest', 'sha256:t1', 'sha256:t1', 'linux/amd64', '[{"hostPort":"4000","containerPort":"4000","protocol":"tcp"}]', ?),
		('h1/dsm_project/registry-proxy/registry', 'h1/dsm_project/registry-proxy', 'registry', 'running', 'registry:2.8.3', 'sha256:r1', 'sha256:r1', 'linux/amd64', '', ?),
		('h1/dsm_project/registry-proxy/registry-github', 'h1/dsm_project/registry-proxy', 'registry-github', 'running', 'registry:2.8.3', 'sha256:r2', 'sha256:r2', 'linux/amd64', '', ?)`,
		now, now, now, now, now, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, checked_at) VALUES
		('h1/dsm_project/teslamate-cn/database', 'digest_update', 'caution', 'database|PostgreSQL|database', '17 (c0311c)', '17 (17.12)', 'postgres:17', 'sha256:d2', ?),
		('h1/dsm_project/teslamate-cn/grafana', 'none', '', '', 'latest', '', '', '', ?),
		('h1/dsm_project/teslamate-cn/mosquitto', 'digest_update', 'caution', 'database_cross_series|Eclipse Mosquitto|mq', '2 (35f50b)', '2 (2.1.4-alpine)', 'eclipse-mosquitto:2', 'sha256:m2', ?),
		('h1/dsm_project/teslamate-cn/teslamate', 'none', '', '', 'latest', '', '', '', ?),
		('h1/dsm_project/registry-proxy/registry', 'none', '', '', '2.8.3', '', '', '', ?),
		('h1/dsm_project/registry-proxy/registry-github', 'none', '', '', '2.8.3', '', '', '', ?)`,
		now, now, now, now, now, now)

	ov, err := chk.Overview(ctx, "", i18n.ZhCN)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if ov.TotalAppCount != 2 || ov.UpToDateCount != 1 {
		t.Fatalf("expected totalAppCount=2 and upToDateCount=1, got total=%d upToDate=%d", ov.TotalAppCount, ov.UpToDateCount)
	}
	if len(ov.Caution) != 2 || ov.Caution[0].Name != "database" || ov.Caution[1].Name != "mosquitto" {
		t.Fatalf("expected 2 caution cards (database, mosquitto), got %+v", ov.Caution)
	}
	if len(ov.NoUpdate) != 4 {
		t.Fatalf("expected 4 per-service noUpdate cards (registry, registry-github, grafana, teslamate), got %d: %+v", len(ov.NoUpdate), ov.NoUpdate)
	}
	wantNames := map[string]string{
		"registry":        "registry-proxy",
		"registry-github": "registry-proxy",
		"grafana":         "teslamate-cn",
		"teslamate":       "teslamate-cn",
	}
	for _, c := range ov.NoUpdate {
		wantProj, ok := wantNames[c.Name]
		if !ok || c.ProjectName != wantProj || len(c.Services) != 1 || c.Services[0].Name != c.Name || c.SummaryTarget != "" {
			t.Fatalf("unexpected noUpdate card: name=%q project=%q svcs=%d target=%q", c.Name, c.ProjectName, len(c.Services), c.SummaryTarget)
		}
		delete(wantNames, c.Name)
	}
	if len(wantNames) != 0 {
		t.Fatalf("missing expected noUpdate service cards: %+v", wantNames)
	}

	// GetApp 对全部无更新的多容器项目仍按主服务（非字母序首个数据库）提取摘要
	rpApp, err := chk.GetApp(ctx, "h1/dsm_project/registry-proxy", i18n.ZhCN)
	if err != nil || rpApp == nil || len(rpApp.Services) != 2 || rpApp.SummaryCurrent != "2.8.3" {
		t.Fatalf("unexpected GetApp for registry-proxy: err=%v app=%+v", err, rpApp)
	}
}

func TestRunCheck_ConcurrentAcrossRegistriesAndPerRegistryLimit(t *testing.T) {
	var (
		inFlightDocker atomic.Int32
		maxDocker      atomic.Int32
		inFlightTotal  atomic.Int32
		maxTotal       atomic.Int32
	)
	recordEnter := func(isDocker bool) func() {
		curT := inFlightTotal.Add(1)
		for {
			prev := maxTotal.Load()
			if curT <= prev || maxTotal.CompareAndSwap(prev, curT) {
				break
			}
		}
		if isDocker {
			curD := inFlightDocker.Add(1)
			for {
				prev := maxDocker.Load()
				if curD <= prev || maxDocker.CompareAndSwap(prev, curD) {
					break
				}
			}
		}
		return func() {
			if isDocker {
				inFlightDocker.Add(-1)
			}
			inFlightTotal.Add(-1)
		}
	}

	dockerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done := recordEnter(true)
		defer done()
		time.Sleep(45 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/tags/1.0.0") {
			_, _ = w.Write([]byte(`{"digest":"sha256:newdig","images":[{"os":"linux","architecture":"amd64","digest":"sha256:newdig"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"next":"","results":[{"name":"1.0.0","digest":"sha256:olddig","images":[]},{"name":"1.1.0","digest":"sha256:newdig","images":[]}]}`))
	}))
	defer dockerSrv.Close()

	makeOCISrv := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			done := recordEnter(false)
			defer done()
			time.Sleep(45 * time.Millisecond)
			if strings.HasSuffix(r.URL.Path, "/tags/list") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"tags":["1.0.0","1.2.0"]}`))
				return
			}
			w.Header().Set("Docker-Content-Digest", "sha256:oci100")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfg100"}}`))
			}
		}))
	}
	ghcrSrv := makeOCISrv()
	defer ghcrSrv.Close()
	lscrSrv := makeOCISrv()
	defer lscrSrv.Close()

	chk, st := newTestChecker(t, map[string]string{
		"docker.io":      dockerSrv.URL,
		"hub.docker.com": dockerSrv.URL,
		"ghcr.io":        ghcrSrv.URL,
		"lscr.io":        lscrSrv.URL,
	})
	ctx := context.Background()
	now := time.Now().Unix()

	// transport='ssh' without credentials fails fast in SyncHost without touching seeded services
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'ssh', 'online', ?)`, now)

	// 6 docker.io services + 3 ghcr.io services + 3 lscr.io services = 12 services across 3 registries
	for i := 0; i < 12; i++ {
		appKey := fmt.Sprintf("h1/container/app-%02d", i)
		svcKey := appKey + "/main"
		appName := fmt.Sprintf("app-%02d", i)
		var img, dig string
		switch {
		case i < 6:
			img = fmt.Sprintf("org/dk-%d:1.0.0", i)
			dig = "sha256:newdig"
		case i < 9:
			img = fmt.Sprintf("ghcr.io/org/gh-%d:1.0.0", i)
			dig = "sha256:oci100"
		default:
			img = fmt.Sprintf("lscr.io/org/ls-%d:1.0.0", i)
			dig = "sha256:oci100"
		}
		_, err := st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES (?, 'h1', ?, 'standalone', ?)`, appKey, appName, now)
		if err != nil {
			t.Fatal(err)
		}
		_, err = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at) VALUES (?, ?, ?, 'running', ?, 'sha256:id', ?, 'linux/amd64', ?)`,
			svcKey, appKey, appName, img, dig, now)
		if err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	chk.runCheck(ctx, "manual", "h1", true)
	elapsed := time.Since(start)

	// Serial execution of 12 services * 2 calls * 45ms would take > 1080ms; concurrent across 3 registries finishes much faster.
	if maxTotal.Load() < 5 {
		t.Fatalf("expected cross-registry concurrency >= 5, got maxTotal=%d (elapsed=%v)", maxTotal.Load(), elapsed)
	}
	if maxDocker.Load() > maxPerRegistryConcurrency {
		t.Fatalf("expected docker.io concurrency <= %d, got %d", maxPerRegistryConcurrency, maxDocker.Load())
	}

	p := chk.CurrentProgress()
	if p.Running || p.Phase != "done" || p.Completed != 12 || p.Total != 12 || len(p.CompletedServiceKeys) != 12 {
		t.Fatalf("unexpected final progress: %+v", p)
	}

	ov, err := chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if len(ov.Normal) != 12 {
		t.Fatalf("expected all 12 services to report version updates in Normal group, got %d (failed=%+v)", len(ov.Normal), ov.Failed)
	}
}

func TestStaleCurrentTagsClearedWhenContainerDowngradedExternally(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tags/list") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/demo","tags":["0.6.0","0.8.5"]}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/manifests/0.6.0") {
			w.Header().Set("Docker-Content-Digest", "sha256:dig060")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfg060"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/manifests/0.8.5") {
			w.Header().Set("Docker-Content-Digest", "sha256:dig085")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfg085"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	chk, st := newTestChecker(t, map[string]string{
		"ghcr.io": srv.URL,
	})
	ctx := context.Background()
	now := time.Now().Unix()

	_, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'Router', 'docker', 'ssh', 'online', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/standalone/demo', 'h1', 'demo', 'standalone', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟该容器此前曾升级到 0.8.5 导致 current_tags_json 残留 ["0.8.5"]，随后在外部被重建为 0.6.0（且本地摘要未命中任何远端标签）
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, current_tags_json, platform, updated_at)
		VALUES ('h1/standalone/demo/main', 'h1/standalone/demo', 'main', 'running', 'ghcr.io/org/demo:0.6.0', 'sha256:customid', 'sha256:customdig', '["0.8.5"]', 'linux/amd64', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}

	chk.runCheck(ctx, "manual", "h1", true)

	var curTagsRaw string
	if err := st.DB.QueryRowContext(ctx, `SELECT COALESCE(current_tags_json,'') FROM service WHERE key='h1/standalone/demo/main'`).Scan(&curTagsRaw); err != nil {
		t.Fatal(err)
	}
	if curTagsRaw != "" {
		t.Fatalf("expected stale current_tags_json cleared to NULL, got %q", curTagsRaw)
	}

	ov, err := chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Caution) != 1 {
		t.Fatalf("expected 1 caution card (0.6.0 -> 0.8.5), got %d", len(ov.Caution))
	}
	card := ov.Caution[0]
	if card.SummaryCurrent != "0.6.0" || card.SummaryTarget != "0.8.5" {
		t.Fatalf("expected 0.6.0 -> 0.8.5, got %q -> %q", card.SummaryCurrent, card.SummaryTarget)
	}
}

func TestOverview_GHCRUpstream404AndForeverIgnoreSuppressesFailedBanner(t *testing.T) {
	var ghcrURL string
	ghcrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="ghcr.io",scope="repository:su-kaka/gcli2api:pull"`, ghcrURL))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ghcrSrv.Close()
	ghcrURL = ghcrSrv.URL

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghSrv.Close()

	chk, st := newTestChecker(t, map[string]string{
		"ghcr.io":    ghcrSrv.URL,
		"github.com": ghSrv.URL,
	})
	ctx := context.Background()
	now := time.Now().Unix()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'synology_dsm', 'dsm_api', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/dsm_project/gcli2api', 'h1', 'gcli2api', 'dsm_project', ?)`, now)
	// 模拟群晖 dsm_api 模式（RepoDigest 为空，仅有 ImageID）
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES ('h1/dsm_project/gcli2api/gcli2api', 'h1/dsm_project/gcli2api', 'gcli2api', 'running', 'ghcr.io/su-kaka/gcli2api:master-ecc207f', 'sha256:1111111111111111111111111111111111111111111111111111111111111111', '', 'linux/amd64', ?)`, now)

	chk.runCheck(ctx, "manual", "h1", true)

	ov, err := chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Failed) != 1 || ov.Failed[0].ErrorKind != string(registry.ErrNotFound) {
		t.Fatalf("expected 1 failed item with errorKind=not_found, got %+v", ov.Failed)
	}

	// 开启永久忽略后，顶部 Failed 列表不再包含该服务，而下方 NoUpdate 卡片处于 Ignored 状态
	if err := chk.ign.Set(ctx, []string{"h1/dsm_project/gcli2api/gcli2api"}, "forever", ""); err != nil {
		t.Fatal(err)
	}
	ovMuted, err := chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ovMuted.Failed) != 0 {
		t.Fatalf("expected 0 failed items after forever ignore, got %+v", ovMuted.Failed)
	}
	if len(ovMuted.NoUpdate) != 1 || !ovMuted.NoUpdate[0].Ignored {
		t.Fatalf("expected NoUpdate card marked Ignored=true, got %+v", ovMuted.NoUpdate)
	}
}

func TestReevaluateLocalServices_DecoupledPrefixAndIgnoredTags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tags/list") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/app","tags":["2.8.0","2.8.1","2.8.2","2.9.0"]}`))
			return
		}
		for _, tag := range []string{"2.8.0", "2.8.1", "2.8.2", "2.9.0"} {
			if strings.HasSuffix(r.URL.Path, "/manifests/"+tag) {
				w.Header().Set("Docker-Content-Digest", "sha256:dig-"+tag)
				w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = w.Write([]byte(fmt.Sprintf(`{"config":{"digest":"sha256:cfg-%s"}}`, tag)))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	chk, st := newTestChecker(t, map[string]string{
		"ghcr.io": srv.URL,
	})
	ctx := context.Background()
	now := time.Now().Unix()
	svcKey := "h1/standalone/app/main"

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'ssh', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/standalone/app', 'h1', 'app', 'standalone', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES (?, 'h1/standalone/app', 'main', 'running', 'ghcr.io/org/app:2.8.0', 'sha256:cfg-2.8.0', 'sha256:dig-2.8.0', 'linux/amd64', ?)`, svcKey, now)

	chk.runCheck(ctx, "manual", "h1", true)

	// 1. 默认全量提醒 -> 推荐 2.9.0
	ov, err := chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Normal) != 1 || ov.Normal[0].SummaryTarget != "2.9.0" {
		t.Fatalf("expected initial target 2.9.0, got %+v", ov.Normal)
	}

	// 2. 锁定前缀 2.8 并本地重算 -> 推荐 2.8.2
	if err := chk.ign.SetPolicy(ctx, []string{svcKey}, "prefix", "2.8", ""); err != nil {
		t.Fatal(err)
	}
	chk.ReevaluateLocalServices(ctx, []string{svcKey})
	ov, err = chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Normal) != 1 || ov.Normal[0].SummaryTarget != "2.8.2" || ov.Normal[0].PolicyMode != "prefix" || ov.Normal[0].IgnorePrefix != "2.8" {
		t.Fatalf("expected locked prefix 2.8 to recommend 2.8.2, got %+v", ov.Normal)
	}

	// 3. 在锁定 2.8 的基础上忽略 2.8.2 -> 前缀 2.8 保持不变，降级推荐 2.8.1 且 IgnoredCount=1
	if err := chk.ign.AddIgnoredVersion(ctx, []string{svcKey}, "2.8.2", "sha256:dig-2.8.2", ""); err != nil {
		t.Fatal(err)
	}
	chk.ReevaluateLocalServices(ctx, []string{svcKey})
	ov, err = chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Normal) != 1 || ov.Normal[0].SummaryTarget != "2.8.1" || ov.Normal[0].IgnorePrefix != "2.8" || ov.Normal[0].IgnoredCount != 1 {
		t.Fatalf("expected target 2.8.1 with IgnorePrefix=2.8 and IgnoredCount=1, got %+v", ov.Normal)
	}

	// 4. 再忽略 2.8.1 -> 移入 NoUpdate，保持前缀 2.8 且 IgnoredCount=2
	if err := chk.ign.AddIgnoredVersion(ctx, []string{svcKey}, "2.8.1", "sha256:dig-2.8.1", ""); err != nil {
		t.Fatal(err)
	}
	chk.ReevaluateLocalServices(ctx, []string{svcKey})
	ov, err = chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Normal) != 0 || len(ov.NoUpdate) != 1 || ov.NoUpdate[0].IgnorePrefix != "2.8" || ov.NoUpdate[0].IgnoredCount != 2 {
		t.Fatalf("expected NoUpdate with IgnorePrefix=2.8 and IgnoredCount=2, got normal=%+v noUpdate=%+v", ov.Normal, ov.NoUpdate)
	}

	// 5. 取消忽略 2.8.2 -> 恢复更新推荐 2.8.2 且 IgnoredCount=1
	if err := chk.ign.RemoveIgnoredVersion(ctx, svcKey, "2.8.2"); err != nil {
		t.Fatal(err)
	}
	chk.ReevaluateLocalServices(ctx, []string{svcKey})
	ov, err = chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Normal) != 1 || ov.Normal[0].SummaryTarget != "2.8.2" || ov.Normal[0].IgnoredCount != 1 {
		t.Fatalf("expected restored target 2.8.2 with IgnoredCount=1, got %+v", ov.Normal)
	}
}

func TestReevaluateLocalServices_DSMAPIWithoutRepoDigestNeverDegradesToUncomparable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tags/list") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/router","tags":["0.5.120","0.5.123"]}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/manifests/0.5.123") {
			w.Header().Set("Docker-Content-Digest", "sha256:dig-05123")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfg-05123"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	chk, st := newTestChecker(t, map[string]string{
		"ghcr.io": srv.URL,
	})
	ctx := context.Background()
	now := time.Now().Unix()
	svcKey := "h1/dsm_project/9router/9router"

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'synology_dsm', 'dsm_api', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/dsm_project/9router', 'h1', '9router', 'dsm_project', ?)`, now)
	// dsm_api 模式：repo_digest 为空，仅有 image_id
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES (?, 'h1/dsm_project/9router', '9router', 'running', 'ghcr.io/org/router:0.5.123', 'sha256:cfg-05123', '', 'linux/amd64', ?)`, svcKey, now)

	chk.runCheck(ctx, "manual", "h1", true)

	// 模拟 manifest 缓存已过期清除，仅保留 tags 缓存（且 tags 缓存不含 RepoDigest）
	_, _ = st.DB.ExecContext(ctx, `DELETE FROM registry_cache WHERE k LIKE 'manifest:%'`)

	if err := chk.ign.SetPolicy(ctx, []string{svcKey}, "prefix", "0.5", ""); err != nil {
		t.Fatal(err)
	}
	chk.ReevaluateLocalServices(ctx, []string{svcKey})

	ov, err := chk.Overview(ctx, "h1", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.NoUpdate) != 1 || ov.NoUpdate[0].Services[0].Kind != string(classify.KindNone) {
		t.Fatalf("expected service kind to remain 'none' (not uncomparable), got %+v", ov.NoUpdate)
	}
	if ov.NoUpdate[0].PolicyMode != "prefix" || ov.NoUpdate[0].IgnorePrefix != "0.5" {
		t.Fatalf("expected PolicyMode=prefix and IgnorePrefix=0.5, got %+v", ov.NoUpdate[0])
	}
}

func TestOverviewAndGetApp_NormalizesLegacyZeroMinorReasonAndContradictoryHint(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', '本机群晖 NAS', 'synology', 'dsm_api', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/dsm_project/card-bill-assistant', 'h1', 'card-bill-assistant', 'dsm_project', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES ('h1/dsm_project/card-bill-assistant/main', 'h1/dsm_project/card-bill-assistant', 'card-bill-assistant', 'running', 'ghcr.io/org/card-bill-assistant:0.8.5', 'sha256:11', 'sha256:11', 'linux/amd64', ?)`, now)
	// 模拟升级前 SQLite 中遗留的旧 major_bump 原因与自相矛盾的 in_series_update:0.9.0 提示
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, hint, checked_at)
		VALUES ('h1/dsm_project/card-bill-assistant/main', 'version_update', 'caution', 'major_bump', '0.8.5', '0.9.0', 'ghcr.io/org/card-bill-assistant:0.9.0', 'sha256:22', 'in_series_update:0.9.0', ?)`, now)

	ov, err := chk.Overview(ctx, "", i18n.ZhCN)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if len(ov.Caution) != 1 {
		t.Fatalf("expected 1 caution card, got %d", len(ov.Caution))
	}
	c := ov.Caution[0]
	if c.Services[0].Reason != "zero_minor_bump" || !strings.Contains(c.ReasonText, "早期阶段跨中版本更新可能有较大变动") || strings.Contains(c.ReasonText, "0.8.5") || strings.Contains(c.ReasonText, "跨大版本") {
		t.Fatalf("expected normalized zero_minor_bump reasonText without inline versions, got reason=%q text=%q", c.Services[0].Reason, c.ReasonText)
	}
	if c.Services[0].Hint != "" {
		t.Fatalf("expected contradictory in_series_update:0.9.0 hint to be cleared, got %q", c.Services[0].Hint)
	}

	detail, err := chk.GetApp(ctx, "h1/dsm_project/card-bill-assistant", i18n.ZhCN)
	if err != nil || detail == nil {
		t.Fatalf("GetApp: err=%v detail=%v", err, detail)
	}
	if detail.Services[0].Reason != "zero_minor_bump" || detail.Services[0].Hint != "" {
		t.Fatalf("expected GetApp normalized zero_minor_bump + empty hint, got %+v", detail.Services[0])
	}
}

func TestFlushPendingNotifications_RealSQLiteDecodesReasonAndMarksNotified(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()

	var (
		whMu   sync.Mutex
		whReqs []string
	)
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf [4096]byte
		n, _ := r.Body.Read(buf[:])
		whMu.Lock()
		whReqs = append(whReqs, string(buf[:n]))
		whMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	if err := chk.ntf.SaveConfig(ctx, notify.Config{
		Locale:             "zh-CN",
		CheckIntervalHours: 6,
		Channel:            "webhook",
		WebhookURL:         whSrv.URL,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	_, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h-db', '书房群晖', 'synology', 'ssh', 'online', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h-db/compose/pg', 'h-db', 'pg-stack', 'compose', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES ('h-db/compose/pg/db', 'h-db/compose/pg', 'db', 'running', 'docker.fnnas.com/postgres:16.4', 'sha256:11', 'sha256:11', 'linux/amd64', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, checked_at, notified_at)
		VALUES ('h-db/compose/pg/db', 'version_update', 'caution', 'database_cross_series|PostgreSQL|database', '16.4', '17.0', 'docker.fnnas.com/postgres:17.0', 'sha256:22', ?, NULL)`, now)
	if err != nil {
		t.Fatal(err)
	}

	chk.FlushPendingNotifications(ctx)

	whMu.Lock()
	count1 := len(whReqs)
	var payload1 string
	if count1 > 0 {
		payload1 = whReqs[0]
	}
	whMu.Unlock()

	if count1 != 1 {
		t.Fatalf("expected 1 deferred notification webhook delivery, got %d", count1)
	}
	if !strings.Contains(payload1, "PostgreSQL") || strings.Contains(payload1, "major_bump|PostgreSQL") {
		t.Fatalf("expected decoded database name without raw pipe reason, got payload: %s", payload1)
	}

	var notifiedAt *int64
	if err := st.DB.QueryRowContext(ctx, `SELECT notified_at FROM finding WHERE service_key='h-db/compose/pg/db'`).Scan(&notifiedAt); err != nil {
		t.Fatal(err)
	}
	if notifiedAt == nil || *notifiedAt <= 0 {
		t.Fatalf("expected notified_at to be populated after FlushPendingNotifications, got %v", notifiedAt)
	}

	// Second call must be a no-op (no duplicate push)
	chk.FlushPendingNotifications(ctx)
	whMu.Lock()
	count2 := len(whReqs)
	whMu.Unlock()
	if count2 != 1 {
		t.Fatalf("expected second FlushPendingNotifications to send 0 duplicates, got total=%d", count2)
	}
}

func TestFlushPendingNotifications_SeparatesQuietHoursFromBackoffAndResetsOnTargetChange(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()

	curTime := time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local)
	chk.nowFn = func() time.Time { return curTime }
	now := curTime.Unix()

	var (
		hits       atomic.Int32
		shouldFail atomic.Bool
	)
	shouldFail.Store(true)
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if shouldFail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'ssh', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/standalone/nginx', 'h1', 'nginx', 'standalone', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at)
		VALUES ('h1/standalone/nginx/main', 'h1/standalone/nginx', 'main', 'running', 'nginx:1.26.0', 'sha256:11', 'sha256:11', 'linux/amd64', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, checked_at, notified_at)
		VALUES ('h1/standalone/nginx/main', 'version_update', 'normal', '', '1.26.0', '1.27.0', 'nginx:1.27.0', 'sha256:22', ?, NULL)`, now)

	// 1. 免打扰时段暂缓：不发起 HTTP 请求，且不计入失败退避（动态包裹当前分钟，避免 23:59 边界偶发抖动）
	wallNow := time.Now()
	_ = chk.ntf.SaveConfig(ctx, notify.Config{
		Locale:          "zh-CN",
		Channel:         "webhook",
		WebhookURL:      whSrv.URL,
		QuietHoursStart: wallNow.Add(-1 * time.Hour).Format("15:04"),
		QuietHoursEnd:   wallNow.Add(1 * time.Hour).Format("15:04"),
	})
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 0 {
		t.Fatalf("expected 0 hits during quiet hours, got %d", hits.Load())
	}

	// 2. 免打扰结束后下一分钟立即尝试发送；若返回真实推送失败，按 5m -> 15m -> 1h -> 6h 退避
	_ = chk.ntf.SaveConfig(ctx, notify.Config{
		Locale:     "zh-CN",
		Channel:    "webhook",
		WebhookURL: whSrv.URL,
	})
	curTime = curTime.Add(1 * time.Minute)
	chk.FlushPendingNotifications(ctx) // 第 1 次失败 -> 等 5m
	if hits.Load() != 1 {
		t.Fatalf("expected immediate attempt after quiet hours ended, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(4 * time.Minute)
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 1 {
		t.Fatalf("expected backoff to suppress retry at +4m, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(1 * time.Minute) // +5m：第 2 次失败 -> 等 15m
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 2 {
		t.Fatalf("expected 2nd attempt at +5m, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(14 * time.Minute)
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 2 {
		t.Fatalf("expected backoff to suppress retry at +14m after 2nd failure, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(1 * time.Minute) // +15m：第 3 次失败 -> 等 1h
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 3 {
		t.Fatalf("expected 3rd attempt at +15m, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(59 * time.Minute)
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 3 {
		t.Fatalf("expected backoff to suppress retry at +59m after 3rd failure, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(1 * time.Minute) // +1h：第 4 次失败 -> 等 6h
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 4 {
		t.Fatalf("expected 4th attempt at +1h, got hits=%d", hits.Load())
	}

	curTime = curTime.Add(5*time.Hour + 59*time.Minute)
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 4 {
		t.Fatalf("expected 6h backoff after 4th failure, got hits=%d", hits.Load())
	}

	// 3. 退避窗口内目标版本/摘要变化：立即清零退避并发送
	_, _ = st.DB.ExecContext(ctx, `UPDATE finding SET target_version='1.27.1', target_digest='sha256:33' WHERE service_key='h1/standalone/nginx/main'`)
	shouldFail.Store(false)
	curTime = curTime.Add(1 * time.Minute)
	chk.FlushPendingNotifications(ctx)
	if hits.Load() != 5 {
		t.Fatalf("expected immediate retry when target version changed, got hits=%d", hits.Load())
	}
	var notifiedAt *int64
	_ = st.DB.QueryRowContext(ctx, `SELECT notified_at FROM finding WHERE service_key='h1/standalone/nginx/main'`).Scan(&notifiedAt)
	if notifiedAt == nil || *notifiedAt <= 0 {
		t.Fatalf("expected notified_at populated after successful retry, got %v", notifiedAt)
	}
}

func TestRunCheck_SkipsStaleSnapshotWhenServiceUpdatedOrDeletedConcurrently(t *testing.T) {
	inManifest := make(chan struct{})
	releaseManifest := make(chan struct{})
	var notifyOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tags/list") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/app","tags":["1.0.0","1.1.0"]}`))
			return
		}
		if strings.Contains(r.URL.Path, "/org/upgraded/manifests/") {
			notifyOnce.Do(func() { close(inManifest) })
			<-releaseManifest
		}
		w.Header().Set("Docker-Content-Digest", "sha256:dig-100")
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfg-100"}}`))
	}))
	defer srv.Close()

	chk, st := newTestChecker(t, map[string]string{"ghcr.io": srv.URL})
	ctx := context.Background()
	now := time.Now().Unix()

	var pushedPayloads []string
	var pushMu sync.Mutex
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf [4096]byte
		n, _ := r.Body.Read(buf[:])
		pushMu.Lock()
		pushedPayloads = append(pushedPayloads, string(buf[:n]))
		pushMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()
	_ = chk.ntf.SaveConfig(ctx, notify.Config{Locale: "zh-CN", Channel: "webhook", WebhookURL: whSrv.URL})

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'ssh', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO app(key, host_id, name, source, updated_at) VALUES
		('h1/standalone/upgraded', 'h1', 'upgraded-app', 'standalone', ?),
		('h1/standalone/deleted', 'h1', 'deleted-app', 'standalone', ?),
		('h1/standalone/normal', 'h1', 'normal-app', 'standalone', ?)`, now, now, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at) VALUES
		('h1/standalone/upgraded/main', 'h1/standalone/upgraded', 'main', 'running', 'ghcr.io/org/upgraded:1.0.0', 'sha256:cfg-100', 'sha256:dig-100', 'linux/amd64', ?),
		('h1/standalone/deleted/main', 'h1/standalone/deleted', 'main', 'running', 'ghcr.io/org/upgraded:1.0.0', 'sha256:cfg-100', 'sha256:dig-100', 'linux/amd64', ?),
		('h1/standalone/normal/main', 'h1/standalone/normal', 'main', 'running', 'ghcr.io/org/normal:1.0.0', 'sha256:cfg-100', 'sha256:dig-100', 'linux/amd64', ?)`, now, now, now)

	done := make(chan struct{})
	go func() {
		defer close(done)
		chk.runCheck(ctx, "manual", "h1", true)
	}()

	<-inManifest
	// 巡检进行中：模拟并发更新任务将 upgraded 升级为 1.1.0，并将 deleted 标记删除
	_, _ = st.DB.ExecContext(ctx, `
		UPDATE service SET image_ref='ghcr.io/org/upgraded:1.1.0', image_id='sha256:cfg-110', repo_digest='sha256:dig-110', current_tags_json='["1.1.0"]'
		WHERE key='h1/standalone/upgraded/main'`)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, current_version, checked_at)
		VALUES ('h1/standalone/upgraded/main', 'none', '1.1.0', ?)`, now+1)
	_, _ = st.DB.ExecContext(ctx, `UPDATE service SET gone_at=? WHERE key='h1/standalone/deleted/main'`, now+1)
	close(releaseManifest)
	<-done

	var upgKind, upgCurVer string
	_ = st.DB.QueryRowContext(ctx, `SELECT kind, current_version FROM finding WHERE service_key='h1/standalone/upgraded/main'`).Scan(&upgKind, &upgCurVer)
	if upgKind != "none" || upgCurVer != "1.1.0" {
		t.Fatalf("expected upgraded service finding not overwritten by stale check, got kind=%q ver=%q", upgKind, upgCurVer)
	}
	var delFindingCnt int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM finding WHERE service_key='h1/standalone/deleted/main'`).Scan(&delFindingCnt)
	if delFindingCnt != 0 {
		t.Fatalf("expected deleted service finding skipped, got %d rows", delFindingCnt)
	}

	pushMu.Lock()
	defer pushMu.Unlock()
	if len(pushedPayloads) != 1 || !strings.Contains(pushedPayloads[0], "normal-app") || strings.Contains(pushedPayloads[0], "upgraded-app") || strings.Contains(pushedPayloads[0], "deleted-app") {
		t.Fatalf("expected notification ONLY for normal-app, got %+v", pushedPayloads)
	}
}

func TestTrigger_AtomicPendingHandoffNeverSpawnsParallelCheckGoroutines(t *testing.T) {
	chk, _ := newTestChecker(t, nil)
	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		totalRuns   atomic.Int32
	)
	chk.runFn = func(ctx context.Context, trigger, hostID string, bypassCache bool) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		totalRuns.Add(1)
		time.Sleep(3 * time.Millisecond)
		inFlight.Add(-1)
		chk.finishRunWithProgress(&Progress{Phase: "done"})
	}

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				chk.Trigger("manual", fmt.Sprintf("h-%d", id), i%2 == 0)
				time.Sleep(1 * time.Millisecond)
			}
		}(g)
	}
	wg.Wait()

	deadline := time.Now().Add(3 * time.Second)
	for chk.CurrentProgress().Running && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if chk.CurrentProgress().Running {
		t.Fatal("expected checker to become idle after all triggers complete")
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("expected strictly 1 concurrent check goroutine at all times, got maxInFlight=%d", maxInFlight.Load())
	}
	if totalRuns.Load() < 2 {
		t.Fatalf("expected multiple sequential handoff runs, got %d", totalRuns.Load())
	}
}

func TestReevaluateLocalServices_PreservesDigestUpdateAfterManifestExpiryAndResetsNotifiedAtOnTargetChange(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'ssh', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO app(key, host_id, name, source, updated_at) VALUES
		('h1/standalone/repub', 'h1', 'repub', 'standalone', ?),
		('h1/standalone/unlock', 'h1', 'unlock', 'standalone', ?)`, now, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, image_id, repo_digest, platform, updated_at) VALUES
		('h1/standalone/repub/main', 'h1/standalone/repub', 'main', 'running', 'ghcr.io/org/repub:1.4.0', 'sha256:id-old', 'sha256:dig-old', 'linux/amd64', ?),
		('h1/standalone/unlock/main', 'h1/standalone/unlock', 'main', 'running', 'ghcr.io/org/unlock:2.8.0', 'sha256:id-280', 'sha256:dig-280', 'linux/amd64', ?)`, now, now)

	// 仅保留 OCI tags 列表缓存（无单标签 Digest，模拟 30 分钟 Manifest 缓存已过期）
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO registry_cache(k, v, expires_at) VALUES
		('tags:ghcr.io/org/repub', '[{"name":"1.4.0"}]', ?),
		('tags:ghcr.io/org/unlock', '[{"name":"2.8.0","repoDigest":"sha256:dig-280"},{"name":"2.8.2","repoDigest":"sha256:dig-282"},{"name":"2.9.0","repoDigest":"sha256:dig-290"}]', ?)`,
		now+3600, now+3600)

	// 1. repub 原本已检出同版本重推 digest_update 且已推送通知
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, checked_at, notified_at)
		VALUES ('h1/standalone/repub/main', 'digest_update', 'normal', 'republished', '1.4.0', '1.4.0', 'ghcr.io/org/repub:1.4.0', 'sha256:dig-repub-new', ?, ?)`,
		now, now-60)

	chk.ReevaluateLocalServices(ctx, []string{"h1/standalone/repub/main"})

	var repubKind, repubDigest string
	var repubNotified *int64
	_ = st.DB.QueryRowContext(ctx, `SELECT kind, target_digest, notified_at FROM finding WHERE service_key='h1/standalone/repub/main'`).Scan(&repubKind, &repubDigest, &repubNotified)
	if repubKind != string(classify.KindDigestUpdate) || repubDigest != "sha256:dig-repub-new" {
		t.Fatalf("expected expired-manifest digest_update preserved, got kind=%q digest=%q", repubKind, repubDigest)
	}
	if repubNotified == nil || *repubNotified != now-60 {
		t.Fatalf("expected unchanged target to preserve notified_at, got %v", repubNotified)
	}

	// 2. unlock 原本锁定 2.8 前缀并已通知过 2.8.2；解除前缀锁定后露出 2.9.0，应将 notified_at 重置为 NULL
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, reason, current_version, target_version, target_ref, target_digest, checked_at, notified_at)
		VALUES ('h1/standalone/unlock/main', 'version_update', 'normal', '', '2.8.0', '2.8.2', 'ghcr.io/org/unlock:2.8.2', 'sha256:dig-282', ?, ?)`,
		now, now-120)

	chk.ReevaluateLocalServices(ctx, []string{"h1/standalone/unlock/main"})

	var unlockKind, unlockVer string
	var unlockNotified *int64
	_ = st.DB.QueryRowContext(ctx, `SELECT kind, target_version, notified_at FROM finding WHERE service_key='h1/standalone/unlock/main'`).Scan(&unlockKind, &unlockVer, &unlockNotified)
	if unlockKind != string(classify.KindVersionUpdate) || unlockVer != "2.9.0" {
		t.Fatalf("expected target 2.9.0 after prefix unlock, got kind=%q ver=%q", unlockKind, unlockVer)
	}
	if unlockNotified != nil {
		t.Fatalf("expected notified_at reset to NULL when target_version changed from 2.8.2 to 2.9.0, got %v", *unlockNotified)
	}
}

func TestRunCheck_PrunesExpiredRegistryCacheAndOldGoneRecordsSafely(t *testing.T) {
	chk, st := newTestChecker(t, nil)
	ctx := context.Background()
	now := time.Now().Unix()
	oldGone := now - 31*24*3600
	recentGone := now - 5*24*3600

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'ssh', 'online', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO registry_cache(k, v, expires_at) VALUES
		('expired-key', 'old', ?),
		('valid-key', 'fresh', ?)`, now-10, now+3600)

	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO app(key, host_id, name, source, gone_at, updated_at) VALUES
		('h1/standalone/old-gone', 'h1', 'old-gone', 'standalone', ?, ?),
		('h1/standalone/recent-gone', 'h1', 'recent-gone', 'standalone', ?, ?)`,
		oldGone, oldGone, recentGone, recentGone)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, state, image_ref, gone_at, updated_at) VALUES
		('h1/standalone/old-gone/main', 'h1/standalone/old-gone', 'main', 'exited', 'alpine:3.19', ?, ?),
		('h1/standalone/recent-gone/main', 'h1/standalone/recent-gone', 'main', 'exited', 'alpine:3.20', ?, ?)`,
		oldGone, oldGone, recentGone, recentGone)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO finding(service_key, kind, checked_at) VALUES ('h1/standalone/old-gone/main', 'none', ?)`, oldGone)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO ignore_rule(service_key, mode, created_at) VALUES ('h1/standalone/old-gone/main', 'forever', ?)`, oldGone)
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO update_job(id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source, status, phase, old_image_ref, target_image_ref, started_at)
		VALUES ('job-1', 'upgrade', 'h1', 'NAS', 'h1/standalone/old-gone', 'old-gone', 'h1/standalone/old-gone/main', 'main', 'standalone', 'succeeded', 'done', 'alpine:3.18', 'alpine:3.19', ?)`, oldGone)

	chk.runCheck(ctx, "schedule", "h1", false)

	var expiredCnt, validCnt int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM registry_cache WHERE k='expired-key'`).Scan(&expiredCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM registry_cache WHERE k='valid-key'`).Scan(&validCnt)
	if expiredCnt != 0 || validCnt != 1 {
		t.Fatalf("expected expired cache deleted and valid cache kept, got expired=%d valid=%d", expiredCnt, validCnt)
	}

	var oldAppCnt, oldSvcCnt, oldFindingCnt, oldIgnoreCnt, recentAppCnt, recentSvcCnt, jobCnt int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM app WHERE key='h1/standalone/old-gone'`).Scan(&oldAppCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM service WHERE key='h1/standalone/old-gone/main'`).Scan(&oldSvcCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM finding WHERE service_key='h1/standalone/old-gone/main'`).Scan(&oldFindingCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM ignore_rule WHERE service_key='h1/standalone/old-gone/main'`).Scan(&oldIgnoreCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM app WHERE key='h1/standalone/recent-gone'`).Scan(&recentAppCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM service WHERE key='h1/standalone/recent-gone/main'`).Scan(&recentSvcCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM update_job WHERE id='job-1'`).Scan(&jobCnt)

	if oldAppCnt != 0 || oldSvcCnt != 0 || oldFindingCnt != 0 || oldIgnoreCnt != 0 {
		t.Fatalf("expected >30d gone records cleaned up, got app=%d svc=%d finding=%d ignore=%d", oldAppCnt, oldSvcCnt, oldFindingCnt, oldIgnoreCnt)
	}
	if recentAppCnt != 1 || recentSvcCnt != 1 || jobCnt != 1 {
		t.Fatalf("expected <30d gone records and update_job history retained, got recentApp=%d recentSvc=%d job=%d", recentAppCnt, recentSvcCnt, jobCnt)
	}
}
