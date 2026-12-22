package updater

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/inventory"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
)

func newTestUpdater(t *testing.T, baseURLOverride map[string]string) (*Service, *store.Store) {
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
	up := New(slog.Default(), st, hm, inv, reg)
	up.SetCipher(box)
	return up, st
}

func TestVerifyRollback_LatestWithoutExactTag_Ineligible(t *testing.T) {
	up, _ := newTestUpdater(t, nil)
	ctx := context.Background()

	job := Job{
		ID:               "up_test_latest_no_tag",
		Kind:             "upgrade",
		HostID:           "local",
		HostName:         "Local",
		AppKey:           "local:standalone:app1",
		AppName:          "app1",
		ServiceKey:       "local:standalone:app1:main",
		ServiceName:      "main",
		Source:           "standalone",
		Status:           "succeeded",
		Phase:            "done",
		OldImageRef:      "nginx:latest",
		OldRepoDigest:    "sha256:aaaa1111",
		OldVersion:       "",
		TargetImageRef:   "nginx:latest",
		TargetRepoDigest: "sha256:bbbb2222",
		RollbackEligible: false,
		RollbackReason:   "no_exact_version_tag",
		StartedAt:        1700000000,
	}
	if err := up.insertJob(ctx, job); err != nil {
		t.Fatalf("insertJob: %v", err)
	}

	res, err := up.VerifyRollback(ctx, job.ID, i18n.ZhCN)
	if err != nil {
		t.Fatalf("VerifyRollback: %v", err)
	}
	if res.Eligible {
		t.Fatalf("expected Eligible=false for latest without exact version tag")
	}
	if res.ReasonCode != "no_exact_version_tag" {
		t.Fatalf("expected reasonCode=no_exact_version_tag, got %s", res.ReasonCode)
	}
}

func TestVerifyRollback_RemoteTagMatchesVsOverwritten(t *testing.T) {
	currentRemoteDigest := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", currentRemoteDigest)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"schemaVersion":2}`))
	}))
	defer srv.Close()

	up, _ := newTestUpdater(t, map[string]string{
		"ghcr.io": srv.URL,
	})

	ctx := context.Background()
	job := Job{
		ID:               "up_test_exact_tag",
		Kind:             "upgrade",
		HostID:           "local",
		HostName:         "Local",
		AppKey:           "local:compose:myapp",
		AppName:          "myapp",
		ServiceKey:       "local:compose:myapp:web",
		ServiceName:      "web",
		Source:           "compose",
		Status:           "succeeded",
		Phase:            "done",
		OldImageRef:      "ghcr.io/myorg/myapp:latest",
		OldRepoDigest:    currentRemoteDigest,
		OldVersion:       "1.4.2",
		OldMatchedTags:   []string{"1.4.2"},
		TargetImageRef:   "ghcr.io/myorg/myapp:1.5.0",
		TargetVersion:    "1.5.0",
		RollbackEligible: true,
		RollbackRef:      "ghcr.io/myorg/myapp:1.4.2",
		StartedAt:        1700000100,
	}
	if err := up.insertJob(ctx, job); err != nil {
		t.Fatalf("insertJob: %v", err)
	}

	// 1. Remote tag 1.4.2 still points to OldRepoDigest -> Eligible = true
	res, err := up.VerifyRollback(ctx, job.ID, i18n.EnUS)
	if err != nil {
		t.Fatalf("VerifyRollback: %v", err)
	}
	if !res.Eligible {
		t.Fatalf("expected Eligible=true when remote tag matches old digest, got reason=%s (%s)", res.ReasonCode, res.ReasonText)
	}
	if res.RollbackRef != "ghcr.io/myorg/myapp:1.4.2" {
		t.Fatalf("unexpected rollbackRef: %s", res.RollbackRef)
	}

	// 2. Now simulate upstream overwriting tag 1.4.2 with a different digest -> Eligible = false (tag_overwritten)
	currentRemoteDigest = "sha256:9999999999999999999999999999999999999999999999999999999999999999"
	res2, err := up.VerifyRollback(ctx, job.ID, i18n.EnUS)
	if err != nil {
		t.Fatalf("VerifyRollback after overwrite: %v", err)
	}
	if res2.Eligible {
		t.Fatalf("expected Eligible=false when remote tag was overwritten and local image missing")
	}
	if res2.ReasonCode != "tag_overwritten" {
		t.Fatalf("expected reasonCode=tag_overwritten, got %s", res2.ReasonCode)
	}
}

func TestVerifyRollback_EmptyRepoDigestRequiresConfigDigestMatch(t *testing.T) {
	configDigest := "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:2222222222222222222222222222222222222222222222222222222222222222")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"schemaVersion":2,"config":{"digest":"` + configDigest + `"}}`))
	}))
	defer srv.Close()

	up, _ := newTestUpdater(t, map[string]string{
		"ghcr.io": srv.URL,
	})
	ctx := context.Background()

	// 1. OldRepoDigest is empty and OldImageID matches remote ConfigDigest -> Eligible = true
	jobMatch := Job{
		ID:               "up_test_empty_digest_match",
		Kind:             "upgrade",
		HostID:           "local",
		HostName:         "Local",
		AppKey:           "local:dsm_project:myapp",
		AppName:          "myapp",
		ServiceKey:       "local:dsm_project:myapp:web",
		ServiceName:      "web",
		Source:           "dsm_project",
		Status:           "succeeded",
		Phase:            "done",
		OldImageRef:      "ghcr.io/myorg/myapp:1.4.2",
		OldImageID:       configDigest,
		OldRepoDigest:    "",
		OldVersion:       "1.4.2",
		TargetImageRef:   "ghcr.io/myorg/myapp:1.4.2",
		RollbackEligible: true,
		RollbackRef:      "ghcr.io/myorg/myapp:1.4.2",
		StartedAt:        1700000200,
	}
	if err := up.insertJob(ctx, jobMatch); err != nil {
		t.Fatalf("insertJob: %v", err)
	}
	resMatch, err := up.VerifyRollback(ctx, jobMatch.ID, i18n.ZhCN)
	if err != nil {
		t.Fatalf("VerifyRollback match: %v", err)
	}
	if !resMatch.Eligible {
		t.Fatalf("expected Eligible=true when OldImageID matches remote ConfigDigest, got %+v", resMatch)
	}

	// 2. OldRepoDigest is empty and OldImageID does NOT match remote ConfigDigest -> Eligible = false
	jobMismatch := jobMatch
	jobMismatch.ID = "up_test_empty_digest_mismatch"
	jobMismatch.OldImageID = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if err := up.insertJob(ctx, jobMismatch); err != nil {
		t.Fatalf("insertJob mismatch: %v", err)
	}
	resMismatch, err := up.VerifyRollback(ctx, jobMismatch.ID, i18n.ZhCN)
	if err != nil {
		t.Fatalf("VerifyRollback mismatch: %v", err)
	}
	if resMismatch.Eligible {
		t.Fatalf("expected Eligible=false when OldRepoDigest is empty and OldImageID mismatches ConfigDigest")
	}
	if resMismatch.ReasonCode != "tag_overwritten" {
		t.Fatalf("expected reasonCode=tag_overwritten, got %s", resMismatch.ReasonCode)
	}
}

func TestNew_RecoversInterruptedJobs(t *testing.T) {
	up, st := newTestUpdater(t, nil)
	ctx := context.Background()

	job := Job{
		ID:             "up_test_interrupted",
		Kind:           "upgrade",
		HostID:         "local",
		HostName:       "Local",
		AppKey:         "local:standalone:app1",
		AppName:        "app1",
		ServiceKey:     "local:standalone:app1:main",
		ServiceName:    "main",
		Source:         "standalone",
		Status:         "running",
		Phase:          "pulling",
		OldImageRef:    "nginx:1.26",
		TargetImageRef: "nginx:1.27",
		StartedAt:      1700000300,
	}
	if err := up.insertJob(ctx, job); err != nil {
		t.Fatalf("insertJob: %v", err)
	}

	// Re-initialize updater service to simulate restart recovery
	up2 := New(slog.Default(), st, up.hosts, up.inv, up.reg)
	got, err := up2.GetJob(ctx, job.ID, i18n.EnUS)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if got.Status != "failed" || got.ErrorCode != "interrupted" {
		t.Fatalf("expected status=failed and errorCode=interrupted, got status=%s code=%s", got.Status, got.ErrorCode)
	}
}

func TestJobProgressTracker_MonotonicPercentLiveMemoryLogsAndErrorFormatting(t *testing.T) {
	up, _ := newTestUpdater(t, nil)
	ctx := context.Background()

	subCh, unsub := up.Subscribe()
	defer unsub()

	job := Job{
		ID:             "up_test_live_stream",
		Kind:           "upgrade",
		HostID:         "local",
		HostName:       "Local",
		AppKey:         "local/dsm_project/demo",
		AppName:        "demo",
		ServiceKey:     "local/dsm_project/demo/app",
		ServiceName:    "app",
		Source:         "dsm_project",
		Status:         "running",
		Phase:          "precheck",
		Progress:       platform.PullProgress{Phase: "precheck", StatusText: "Preparing", Percent: 0},
		OldImageRef:    "ghcr.io/org/demo:1.0",
		TargetImageRef: "ghcr.io/org/demo:1.1",
		StartedAt:      1700000400,
	}
	initHdr := formatJobHeader(job)
	job.Logs = initHdr
	job.LogOffset = len(initHdr)
	if err := up.insertJob(ctx, job); err != nil {
		t.Fatalf("insertJob: %v", err)
	}

	tracker := newJobProgressTracker(up, &job)
	if job.Progress.Percent != 0 {
		t.Fatalf("expected initial precheck percent to stay at 0, got %d", job.Progress.Percent)
	}

	// Emit a pulling event with Percent: 0 while waiting -> must remain honestly at 0%
	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:       "pulling",
		StatusText:  "Pulling fs layer",
		Percent:     0,
		TotalLayers: 1,
		Layers:      []platform.LayerProgress{{ID: "a1b2c3d4", Status: "waiting", Percent: 0}},
		LogChunk:    "a1b2c3d4: Pulling fs layer\r\n",
	})
	if job.Progress.Percent != 0 {
		t.Fatalf("expected 0 percent before any download starts, got %d", job.Progress.Percent)
	}

	// Verify GetJob returns live in-memory accumulated logs while running
	liveJob, err := up.GetJob(ctx, job.ID, i18n.EnUS)
	if err != nil {
		t.Fatalf("GetJob while active: %v", err)
	}
	if !strings.Contains(liveJob.Logs, "a1b2c3d4: Pulling fs layer") || liveJob.LogOffset != len(liveJob.Logs) {
		t.Fatalf("expected live accumulated logs & offset, got logs=%q offset=%d", liveJob.Logs, liveJob.LogOffset)
	}

	// Advance to 45%, then try to emit 20% -> must stay at 45%
	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:           "pulling",
		StatusText:      "Downloading",
		Percent:         45,
		TotalLayers:     1,
		CompletedLayers: 0,
		DownloadedBytes: 15_000_000,
		TotalBytes:      30_000_000,
		Layers:          []platform.LayerProgress{{ID: "a1b2c3d4", Status: "downloading", Percent: 50}},
		LogChunk:        "\r\x1b[2Ka1b2c3d4: Downloading 50%",
	})
	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:      "precheck", // lower phase must be clamped to pulling
		StatusText: "Retrying",
		Percent:    20,
	})
	if job.Progress.Percent != 45 || job.Phase != "pulling" || job.Progress.DownloadedBytes != 15_000_000 || job.Progress.TotalBytes != 30_000_000 {
		t.Fatalf("expected monotonic phase=pulling pct=45 bytes=15M/30M, got phase=%s pct=%d bytes=%d/%d",
			job.Phase, job.Progress.Percent, job.Progress.DownloadedBytes, job.Progress.TotalBytes)
	}

	// Fail the job -> humanized error must be appended in ANSI red to Logs and persisted to SQLite
	tracker.fail(job, "pull_failed", "unauthorized: authentication required")

	persisted, err := up.GetJob(ctx, job.ID, i18n.EnUS)
	if err != nil {
		t.Fatalf("GetJob after failure: %v", err)
	}
	if persisted.Status != "failed" || !strings.Contains(persisted.Logs, "\x1b[31m✖ ") || !strings.Contains(persisted.ErrorMsg, "authentication required") {
		t.Fatalf("expected ANSI error persisted in logs_text and localized ErrorMsg, got logs=%q err=%q", persisted.Logs, persisted.ErrorMsg)
	}

	// Drain SSE events to confirm LogChunk was broadcast
	sawChunk := false
	for len(subCh) > 0 {
		ev := <-subCh
		if strings.Contains(ev.LogChunk, "✖ ") {
			sawChunk = true
		}
	}
	if !sawChunk {
		t.Fatal("expected SSE broadcast to include terminal error LogChunk")
	}
}

func TestNormalizeOldDockerZstdError(t *testing.T) {
	cases := []struct {
		ver  string
		want bool
	}{
		{"19.03.13", true},
		{"20.10.6", true},
		{"20.10.9", true},
		{"20.10.10", false},
		{"24.0.7", false},
		{"27.3.1", false},
		{"Container Manager (DSM WebAPI)", false},
	}
	for _, c := range cases {
		if got := isDockerBeforeZstd(c.ver); got != c.want {
			t.Errorf("isDockerBeforeZstd(%q) = %v, want %v", c.ver, got, c.want)
		}
	}

	raw := "failed to register layer: ApplyLayer exit status 1 stdout:  stderr: archive/tar: invalid tar header"
	code, msg := normalizeUpdateError("pull_failed", raw, &host.Host{
		Info: &platform.HostInfo{DockerVersion: "20.10.6"},
	})
	if code != "docker_old_zstd" {
		t.Fatalf("code = %q, want docker_old_zstd", code)
	}
	zh := i18n.FormatUpdateError(i18n.ZhCN, code, msg)
	en := i18n.FormatUpdateError(i18n.EnUS, code, msg)
	if !strings.Contains(zh, "20.10.6") || !strings.Contains(zh, "zstd") {
		t.Fatalf("unexpected zh error: %q", zh)
	}
	if !strings.Contains(en, "20.10.6") || !strings.Contains(en, "zstd") {
		t.Fatalf("unexpected en error: %q", en)
	}

	// Legacy unencoded ApplyLayer error stored in SQLite should also localize cleanly
	legacyZh := i18n.FormatUpdateError(i18n.ZhCN, "pull_failed", raw)
	if !strings.Contains(legacyZh, "zstd") || strings.Contains(legacyZh, "invalid tar header") {
		t.Fatalf("unexpected legacy zh error: %q", legacyZh)
	}
}

func TestFailedJobErrorCodeFrozenAcrossSubsequentMirrorChanges(t *testing.T) {
	up, st := newTestUpdater(t, nil)
	ctx := context.Background()

	_, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h-router', '软路由模拟器', 'docker', 'ssh', 'online', 1700000000)`)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 未配置镜像源时任务失败：收尾时定性为 pull_registry_unreachable
	job1 := Job{
		ID:             "job-unconfigured-1",
		Kind:           "upgrade",
		HostID:         "h-router",
		HostName:       "软路由模拟器",
		AppKey:         "h-router/standalone/uptime-kuma",
		AppName:        "uptime-kuma",
		ServiceKey:     "h-router/standalone/uptime-kuma/main",
		ServiceName:    "main",
		Source:         "standalone",
		Status:         "running",
		Phase:          "pulling",
		OldImageRef:    "louislam/uptime-kuma:2.5.11",
		TargetImageRef: "louislam/uptime-kuma:2.5.12",
		StartedAt:      1700000010,
	}
	if err := up.insertJob(ctx, job1); err != nil {
		t.Fatal(err)
	}
	tracker1 := newJobProgressTracker(up, &job1)
	tracker1.fail(job1, "pull_failed", `Get "https://registry-1.docker.io/v2/": dial tcp 199.59.148.20:443: connection refused`)

	// 2. 用户随后在该设备上保存了镜像源
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO host_mirror(host_id, pairs_json, updated_at)
		VALUES ('h-router', '[{"source":"docker.io","urls":["https://docker.1ms.run"]}]', 1700000020)`)
	if err != nil {
		t.Fatal(err)
	}

	// 3. 重新通过 GetJob 与 ListJobs 查询旧失败记录，必须保持当时的诊断（无镜像源异常提示、无 mirror 动作）
	got1, err := up.GetJob(ctx, job1.ID, i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if got1.ErrorCode != "pull_registry_unreachable" || got1.ErrorAction != "" || got1.ErrorDetail != "请检查设备网络连接，或稍后重试" {
		t.Fatalf("expected job1 error frozen after mirror added, got code=%q action=%q detail=%q", got1.ErrorCode, got1.ErrorAction, got1.ErrorDetail)
	}
	got1En, err := up.GetJob(ctx, job1.ID, i18n.EnUS)
	if err != nil {
		t.Fatal(err)
	}
	if got1En.ErrorAction != "" || !strings.Contains(got1En.ErrorDetail, "try again later") {
		t.Fatalf("expected English localization to remain mirror-free, got %+v", got1En)
	}

	list, err := up.ListJobs(ctx, 10, i18n.ZhCN)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListJobs err=%v len=%d", err, len(list))
	}
	if list[0].ErrorAction != "" || list[0].ErrorDetail != "请检查设备网络连接，或稍后重试" {
		t.Fatalf("expected ListJobs to keep frozen error without querying current host mirrors, got %+v", list[0])
	}

	// 4. 发起携带镜像源的新任务仍失败时，新任务定性为 pull_registry_unreachable_mirror
	job2 := job1
	job2.ID = "job-configured-2"
	job2.StartedAt = 1700000030
	job2.configuredMirrors = []string{"https://docker.1ms.run"}
	if err := up.insertJob(ctx, job2); err != nil {
		t.Fatal(err)
	}
	tracker2 := newJobProgressTracker(up, &job2)
	tracker2.fail(job2, "pull_failed", `Get "https://docker.1ms.run/v2/": dial tcp: connection refused`)

	got2, err := up.GetJob(ctx, job2.ID, i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if got2.ErrorCode != "pull_registry_unreachable_mirror" || got2.ErrorAction != "mirror" || got2.ErrorDetail != "请检查设备网络连接，也可能是已配置的镜像源异常" {
		t.Fatalf("expected job2 to record mirror failure code, got code=%q action=%q detail=%q", got2.ErrorCode, got2.ErrorAction, got2.ErrorDetail)
	}
}

func TestStructuredResolvedTagRollbackAndLegacyBackfill(t *testing.T) {
	up, st := newTestUpdater(t, nil)
	ctx := context.Background()

	_, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'synology', 'dsm_api', 'online', 1700000000)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/dsm_project/iptv', 'h1', 'iptv', 'dsm_project', 1700000000)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, image_ref, image_id, platform, current_tags_json, updated_at)
		VALUES ('h1/dsm_project/iptv/rtp2httpd', 'h1/dsm_project/iptv', 'rtp2httpd', 'ghcr.nju.edu.cn/stackia/rtp2httpd:latest', 'sha256:573910c7', 'linux/amd64', '["latest"]', 1700000000)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, current_version, current_resolved_tag, target_version, target_resolved_tag, target_ref)
		VALUES ('h1/dsm_project/iptv/rtp2httpd', 'digest_update', 'normal', 'latest (3.8.3)', '3.8.3', 'latest (3.17.2)', '3.17.2', 'ghcr.io/stackia/rtp2httpd:latest')`)
	if err != nil {
		t.Fatal(err)
	}

	j1, _, _, err := up.prepareUpgradeJob(ctx, UpdateItemRequest{ServiceKey: "h1/dsm_project/iptv/rtp2httpd"}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("prepareUpgradeJob: %v", err)
	}
	if !j1.RollbackEligible || j1.RollbackRef != "ghcr.nju.edu.cn/stackia/rtp2httpd:3.8.3" || j1.OldResolvedTag != "3.8.3" {
		t.Fatalf("expected structured rollback eligible to :3.8.3, got eligible=%v ref=%q oldResolved=%q", j1.RollbackEligible, j1.RollbackRef, j1.OldResolvedTag)
	}

	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, image_ref, image_id, repo_digest, platform, current_tags_json, updated_at)
		VALUES ('h1/dsm_project/iptv/ha', 'h1/dsm_project/iptv', 'ha', 'homeassistant/home-assistant:latest', 'sha256:13894a', 'sha256:fccef878', 'linux/amd64', '["latest"]', 1700000000)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, current_version, current_resolved_tag, target_version, target_resolved_tag, target_ref)
		VALUES ('h1/dsm_project/iptv/ha', 'digest_update', 'normal', 'latest (fccef8)', '', 'latest (2026.11.1)', '2026.11.1', 'homeassistant/home-assistant:latest')`)
	if err != nil {
		t.Fatal(err)
	}
	j2, _, _, err := up.prepareUpgradeJob(ctx, UpdateItemRequest{ServiceKey: "h1/dsm_project/iptv/ha"}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("prepareUpgradeJob ha: %v", err)
	}
	if j2.RollbackEligible || j2.RollbackReason != "no_exact_version_tag" {
		t.Fatalf("expected floating latest without resolved tag to be ineligible, got eligible=%v reason=%q", j2.RollbackEligible, j2.RollbackReason)
	}

	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO update_job(
			id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
			status, phase, old_image_ref, old_version, target_image_ref, target_version,
			rollback_eligible, rollback_ref, rollback_reason, started_at, finished_at
		) VALUES (
			'up_legacy_rtp', 'upgrade', 'h1', 'NAS', 'h1/dsm_project/iptv', 'iptv', 'h1/dsm_project/iptv/rtp2httpd', 'rtp2httpd', 'dsm_project',
			'succeeded', 'done', 'ghcr.nju.edu.cn/stackia/rtp2httpd:latest', 'latest (3.8.3)',
			'ghcr.nju.edu.cn/stackia/rtp2httpd:latest', 'latest (3.17.2)',
			0, '', 'no_exact_version_tag', 1700000500, 1700000600
		)`)
	if err != nil {
		t.Fatal(err)
	}
	up.backfillLegacyResolvedTags()
	repaired, err := up.GetJob(ctx, "up_legacy_rtp", i18n.ZhCN)
	if err != nil {
		t.Fatalf("GetJob repaired: %v", err)
	}
	if !repaired.RollbackEligible || repaired.RollbackRef != "ghcr.nju.edu.cn/stackia/rtp2httpd:3.8.3" || repaired.OldResolvedTag != "3.8.3" {
		t.Fatalf("expected legacy row repaired to eligible :3.8.3, got %+v", repaired)
	}

	// 4. 数据库系列浮动标签 mysql:8.4 未解析出更细旧版本时（old_resolved_tag="8.4"），绝不能误判为可回退到 mysql:8.4；
	//    且历史遗留的 rollback_eligible=1 (rollback_ref="mysql:8.4") 启动时自动修正为不可回退，同时历史成功任务的 new_image_id 反查缓存自愈补齐
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO service(key, app_key, name, image_ref, image_id, platform, current_tags_json, updated_at)
		VALUES ('h1/dsm_project/iptv/mysql84', 'h1/dsm_project/iptv', 'mysql84', 'mysql:8.4', 'sha256:33f341bb4280', 'linux/amd64', '["8.4"]', 1700000000)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, current_version, current_resolved_tag, target_version, target_resolved_tag, target_ref)
		VALUES ('h1/dsm_project/iptv/mysql84', 'digest_update', 'caution', '8.4 (45f1b9)', '8.4', '8.4 (8.4.13.1)', '8.4.13.1', 'mysql:8.4')`)
	if err != nil {
		t.Fatal(err)
	}
	jMySQL, _, _, err := up.prepareUpgradeJob(ctx, UpdateItemRequest{ServiceKey: "h1/dsm_project/iptv/mysql84"}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("prepareUpgradeJob mysql84: %v", err)
	}
	if jMySQL.RollbackEligible || jMySQL.RollbackReason != "no_exact_version_tag" {
		t.Fatalf("expected mysql:8.4 without concrete old patch tag to be ineligible, got eligible=%v ref=%q reason=%q",
			jMySQL.RollbackEligible, jMySQL.RollbackRef, jMySQL.RollbackReason)
	}

	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO update_job(
			id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
			status, phase, old_image_ref, old_image_id, old_version, old_resolved_tag,
			target_image_ref, target_version, target_resolved_tag, target_matched_tags_json,
			new_image_id, new_repo_digest,
			rollback_eligible, rollback_ref, rollback_reason, started_at, finished_at
		) VALUES (
			'up_legacy_mysql84', 'upgrade', 'h1', 'NAS', 'h1/dsm_project/iptv', 'mysql84', 'h1/dsm_project/iptv/mysql84', 'mysql84', 'dsm_project',
			'succeeded', 'done', 'mysql:8.4', 'sha256:45f1b9da918e', '8.4 (45f1b9)', '8.4',
			'mysql:8.4', '8.4 (8.4.13.1)', '8.4.13.1', '["8.4.13.1","8.4"]',
			'sha256:33f341bb4280', 'sha256:dda33f32f0a2',
			1, 'mysql:8.4', '', 1700000700, 1700000800
		)`)
	if err != nil {
		t.Fatal(err)
	}
	up.backfillLegacyResolvedTags()
	up.backfillJobDigestTagCache()

	repairedMySQL, err := up.GetJob(ctx, "up_legacy_mysql84", i18n.ZhCN)
	if err != nil {
		t.Fatalf("GetJob up_legacy_mysql84: %v", err)
	}
	if repairedMySQL.RollbackEligible || repairedMySQL.RollbackRef != "" || repairedMySQL.RollbackReason != "no_exact_version_tag" {
		t.Fatalf("expected legacy mysql:8.4 false rollback eligibility cleared, got %+v", repairedMySQL)
	}

	refMySQL, _ := version.ParseImageRef("mysql:8.4")
	healedTags := up.reg.LookupTagsByDigestOrConfig(ctx, refMySQL, "", "", "sha256:33f341bb4280", "linux/amd64", nil)
	if best := version.SelectBestDisplayTag("8.4", healedTags); best != "8.4.13.1" {
		t.Fatalf("expected new_image_id sha256:33f341bb4280 backfilled to 8.4.13.1, got %v", healedTags)
	}
}

func TestClearJobs_FailedVsAll(t *testing.T) {
	up, _ := newTestUpdater(t, nil)
	ctx := context.Background()

	mk := func(id, status string, ts int64) Job {
		return Job{
			ID:             id,
			Kind:           "upgrade",
			HostID:         "h1",
			HostName:       "NAS",
			AppKey:         "app/" + id,
			AppName:        id,
			ServiceKey:     "svc/" + id,
			ServiceName:    "main",
			Source:         "standalone",
			Status:         status,
			Phase:          "done",
			OldImageRef:    "nginx:1.26",
			TargetImageRef: "nginx:1.27",
			StartedAt:      ts,
		}
	}
	_ = up.insertJob(ctx, mk("j_ok", "succeeded", 100))
	_ = up.insertJob(ctx, mk("j_fail1", "failed", 200))
	_ = up.insertJob(ctx, mk("j_fail2", "failed", 300))
	_ = up.insertJob(ctx, mk("j_run", "running", 400))

	nFailed, err := up.ClearJobs(ctx, "failed")
	if err != nil || nFailed != 2 {
		t.Fatalf("ClearJobs(failed) = %d, %v; want 2, nil", nFailed, err)
	}
	rem1, _ := up.ListJobs(ctx, 50, i18n.ZhCN)
	if len(rem1) != 2 {
		t.Fatalf("expected 2 remaining jobs (succeeded + running), got %d", len(rem1))
	}

	nAll, err := up.ClearJobs(ctx, "all")
	if err != nil || nAll != 1 {
		t.Fatalf("ClearJobs(all) = %d, %v; want 1 (preserving running), nil", nAll, err)
	}
	rem2, _ := up.ListJobs(ctx, 50, i18n.ZhCN)
	if len(rem2) != 1 || rem2[0].ID != "j_run" {
		t.Fatalf("expected only running job preserved, got %+v", rem2)
	}
}

func TestRetryJob_PreservesTargetAndRefreshesCurrentImage(t *testing.T) {
	up, st := newTestUpdater(t, nil)
	ctx := context.Background()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h_retry', '软路由模拟器', 'docker', 'ssh', 'online', 1700000000)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h_retry/standalone/ha', 'h_retry', 'home-assistant', 'standalone', 1700000000)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, image_ref, image_id, repo_digest, updated_at) VALUES ('h_retry/standalone/ha/main', 'h_retry/standalone/ha', 'main', 'homeassistant/home-assistant:latest', 'sha256:curimg999', 'sha256:curdig999', 1700000000)`)

	failedOrig := Job{
		ID:                "up_failed_eof",
		Kind:              "upgrade",
		HostID:            "h_retry",
		HostName:          "软路由模拟器",
		AppKey:            "h_retry/standalone/ha",
		AppName:           "home-assistant",
		ServiceKey:        "h_retry/standalone/ha/main",
		ServiceName:       "main",
		Source:            "standalone",
		Status:            "failed",
		Phase:             "done",
		OldImageRef:       "homeassistant/home-assistant:latest",
		OldImageID:        "sha256:oldimg111",
		OldVersion:        "latest (fccef8)",
		TargetImageRef:    "homeassistant/home-assistant:latest",
		TargetVersion:     "latest (2026.11.1)",
		TargetResolvedTag: "2026.11.1",
		StartedAt:         1700000100,
	}
	if err := up.insertJob(ctx, failedOrig); err != nil {
		t.Fatal(err)
	}

	subCh, unsub := up.Subscribe()
	defer unsub()

	retried, err := up.RetryJob(ctx, failedOrig.ID, i18n.ZhCN)
	if err != nil {
		t.Fatalf("RetryJob failed: %v", err)
	}
	if retried.ID == failedOrig.ID || retried.TargetImageRef != "homeassistant/home-assistant:latest" || retried.TargetVersion != "latest (2026.11.1)" {
		t.Fatalf("unexpected retried job: %+v", retried)
	}
	if retried.OldImageID != "sha256:curimg999" {
		t.Fatalf("expected refreshed OldImageID sha256:curimg999, got %q", retried.OldImageID)
	}

	// 等待后台协程完成收尾，避免 TempDir 关闭竞态
	for ev := range subCh {
		if ev.ID == retried.ID && (ev.Status == "failed" || ev.Status == "succeeded") {
			break
		}
	}
}

func TestListAndGetJobs_OnlyLatestFailedPerServiceIsRetryable(t *testing.T) {
	up, _ := newTestUpdater(t, nil)
	ctx := context.Background()

	mk := func(id, status string, ts int64) Job {
		return Job{
			ID:             id,
			Kind:           "upgrade",
			HostID:         "h1",
			HostName:       "软路由模拟器",
			AppKey:         "h1/standalone/home-assistant",
			AppName:        "home-assistant",
			ServiceKey:     "h1/standalone/home-assistant/main",
			ServiceName:    "main",
			Source:         "standalone",
			Status:         status,
			Phase:          "done",
			OldImageRef:    "homeassistant/home-assistant:latest",
			TargetImageRef: "homeassistant/home-assistant:latest",
			StartedAt:      ts,
		}
	}

	if err := up.insertJob(ctx, mk("j_old_fail", "failed", 1000)); err != nil {
		t.Fatal(err)
	}
	if err := up.insertJob(ctx, mk("j_new_fail", "failed", 2000)); err != nil {
		t.Fatal(err)
	}

	list1, err := up.ListJobs(ctx, 50, i18n.ZhCN)
	if err != nil || len(list1) != 2 {
		t.Fatalf("ListJobs len=%d err=%v", len(list1), err)
	}
	if !list1[0].Retryable || list1[0].ID != "j_new_fail" {
		t.Fatalf("expected newest failed job to be retryable, got %+v", list1[0])
	}
	if list1[1].Retryable || list1[1].ID != "j_old_fail" {
		t.Fatalf("expected older failed job to NOT be retryable, got %+v", list1[1])
	}

	gotOld, err := up.GetJob(ctx, "j_old_fail", i18n.ZhCN)
	if err != nil || gotOld.Retryable {
		t.Fatalf("expected GetJob(j_old_fail).Retryable=false, got %+v err=%v", gotOld, err)
	}
	gotNew, err := up.GetJob(ctx, "j_new_fail", i18n.ZhCN)
	if err != nil || !gotNew.Retryable {
		t.Fatalf("expected GetJob(j_new_fail).Retryable=true, got %+v err=%v", gotNew, err)
	}

	// 一旦同一服务后续已有成功记录，此前的所有失败记录均不再可重试
	if err := up.insertJob(ctx, mk("j_later_ok", "succeeded", 3000)); err != nil {
		t.Fatal(err)
	}
	list2, err := up.ListJobs(ctx, 50, i18n.ZhCN)
	if err != nil || len(list2) != 3 {
		t.Fatalf("ListJobs after success len=%d err=%v", len(list2), err)
	}
	for _, item := range list2 {
		if item.Retryable {
			t.Fatalf("expected no retryable jobs after later success, got %+v", item)
		}
	}
	gotNewAfterOK, err := up.GetJob(ctx, "j_new_fail", i18n.ZhCN)
	if err != nil || gotNewAfterOK.Retryable {
		t.Fatalf("expected j_new_fail Retryable=false after later success, got %+v err=%v", gotNewAfterOK, err)
	}
}

func TestTerminalLogCompactionAndLegacyCleanup(t *testing.T) {
	ctx := context.Background()
	up, _ := newTestUpdater(t, nil)

	job := Job{
		ID:             "up_compact_live",
		Kind:           "upgrade",
		HostID:         "h1",
		HostName:       "NAS",
		AppKey:         "h1:compose:ha",
		AppName:        "home-assistant",
		ServiceKey:     "h1:compose:ha:main",
		ServiceName:    "home-assistant",
		Source:         string(platform.SourceCompose),
		Status:         "running",
		Phase:          "pulling",
		OldImageRef:    "homeassistant/home-assistant:latest",
		TargetImageRef: "homeassistant/home-assistant:latest",
		StartedAt:      1000,
	}
	initHdr := formatJobHeader(job)
	job.Logs = initHdr
	job.LogOffset = len(initHdr)
	if err := up.insertJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	tracker := newJobProgressTracker(up, &job)
	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:    "pulling",
		Percent:  10,
		LogChunk: "\r\x1b[2K\x1b[36m29b457564b10\x1b[0m: Downloading 15.97 MB / 83.50 MB (19%)",
	})
	off1 := job.LogOffset
	if !strings.Contains(job.Logs, "(19%)") {
		t.Fatalf("expected active uncommitted line (19%%) in Logs, got %q", job.Logs)
	}

	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:    "pulling",
		Percent:  50,
		LogChunk: "\r\x1b[2K\x1b[36m29b457564b10\x1b[0m: Downloading 45.88 MB / 83.50 MB (54%)",
	})
	off2 := job.LogOffset
	if off2 <= off1 {
		t.Fatalf("expected stream LogOffset to keep increasing (%d -> %d)", off1, off2)
	}
	if strings.Contains(job.Logs, "(19%)") || !strings.Contains(job.Logs, "(54%)") {
		t.Fatalf("expected (19%%) overwritten in-place by (54%%), got %q", job.Logs)
	}

	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:    "pulling",
		Percent:  85,
		LogChunk: "\r\x1b[2K\x1b[32m✔\x1b[0m \x1b[36m29b457564b10\x1b[0m: Pull complete\r\n",
	})
	tracker.succeed(&job, nil)

	if strings.Contains(job.Logs, "Downloading") || strings.Contains(job.Logs, "\x1b[2K") {
		t.Fatalf("expected all intermediate Downloading frames and \\x1b[2K stripped, got %q", job.Logs)
	}
	if !strings.Contains(job.Logs, "Pull complete") || !strings.Contains(job.Logs, "Update completed successfully") {
		t.Fatalf("expected final milestone lines preserved, got %q", job.Logs)
	}

	// 验证历史遗留脏日志（含裸 \x1b[2K 或 \r\x1b[2K 过程帧）在启动时自动归并清理
	legacyRaw := "header\r\n\x1b[2K762464acc1fd: Downloading 16%\x1b[2K762464acc1fd: Downloading 99%\x1b[2K\x1b[36m762464acc1fd\x1b[0m: Verifying Checksum\r\n\x1b[36m762464acc1fd\x1b[0m: Download complete\r\n"
	_, err := up.st.DB.ExecContext(ctx, `
		INSERT INTO update_job(
			id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
			status, phase, old_image_ref, target_image_ref, logs_text, started_at, finished_at
		) VALUES ('up_legacy_dirty', 'upgrade', 'h1', 'NAS', 'a', 'ha', 's', 'ha', 'compose', 'succeeded', 'done', 'img:1', 'img:2', ?, 100, 120)`,
		legacyRaw,
	)
	if err != nil {
		t.Fatal(err)
	}

	up.compactLegacyJobLogs()

	cleanedJob, err := up.GetJob(ctx, "up_legacy_dirty", i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cleanedJob.Logs, "Downloading") || strings.Contains(cleanedJob.Logs, "\x1b[2K") {
		t.Fatalf("expected legacy dirty logs compacted, got %q", cleanedJob.Logs)
	}
	if !strings.Contains(cleanedJob.Logs, "Verifying Checksum") || !strings.Contains(cleanedJob.Logs, "Download complete") {
		t.Fatalf("expected final status lines retained in compacted legacy logs, got %q", cleanedJob.Logs)
	}
}

func TestJobProgressTracker_QuietWindowFlushesPendingLayers(t *testing.T) {
	ctx := context.Background()
	up, _ := newTestUpdater(t, nil)

	subCh, cancelSub := up.Subscribe()
	defer cancelSub()

	job := Job{
		ID:             "up_quiet_timer",
		Kind:           "upgrade",
		HostID:         "h1",
		HostName:       "NAS",
		AppKey:         "h1:compose:demo",
		AppName:        "demo",
		ServiceKey:     "h1:compose:demo:app",
		ServiceName:    "app",
		Source:         "compose",
		Status:         "running",
		Phase:          "pulling",
		OldImageRef:    "demo:1",
		TargetImageRef: "demo:2",
		StartedAt:      2000,
	}
	if err := up.insertJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	tracker := newJobProgressTracker(up, &job)
	tracker.handleProgress(ctx, &job, platform.PullProgress{
		Phase:      "pulling",
		StatusText: "bbb: waiting",
		Percent:    0,
		PendingLayers: []platform.LayerProgress{
			{ID: "aaa111222333", Status: "done", Percent: 100, Cached: true},
			{ID: "bbb444555666", Status: "waiting", Percent: 0},
		},
	})
	if len(job.Progress.Layers) != 0 {
		t.Fatalf("expected immediate frame to keep Layers hidden while pending, got %+v", job.Progress.Layers)
	}

	// 等待静默定时器（150ms）触发主动广播 1/2 分层
	deadline := time.After(900 * time.Millisecond)
	var unlocked *Job
	for unlocked == nil {
		select {
		case ev := <-subCh:
			if ev.ID == job.ID && len(ev.Progress.Layers) == 2 {
				cp := ev
				unlocked = &cp
			}
		case <-deadline:
			t.Fatal("timed out waiting for 150ms quiet window to broadcast pending layers")
		}
	}
	if unlocked.Progress.TotalLayers != 2 || unlocked.Progress.CompletedLayers != 1 {
		t.Fatalf("expected 1/2 layers after quiet window flush, got %+v", unlocked.Progress)
	}
	tracker.succeed(&job, nil)
	if len(job.Progress.Layers) != 2 || job.Progress.CompletedLayers != 2 {
		t.Fatalf("expected 2/2 layers on succeed, got %+v", job.Progress)
	}
}

func TestComposeCreateRequiredVarsPayloadEncryptionAndLogRedaction(t *testing.T) {
	up, st := newTestUpdater(t, nil)
	box, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	up.SetCipher(box)
	ctx := context.Background()

	composeYAML := `services:
  app:
    image: ghcr.io/kukushouhou/lvyou-device-manager:${APP_VERSION:-0.1.1}
    environment:
      ENCRYPTION_KEY: ${ENCRYPTION_KEY:?请在 .env 中设置 ENCRYPTION_KEY}
      JWT_SECRET: ${JWT_SECRET:?请在 .env 中设置 JWT_SECRET}
`
	emptyEnv := "APP_VERSION=0.1.1\n"
	_, err = up.StartCreateCompose(ctx, CreateComposeSubmitRequest{
		HostID:      "local",
		ProjectName: "lvyou-device-manager",
		ComposePath: "/volume1/docker/lvyou-device-manager",
		Content:     composeYAML,
		EnvContent:  &emptyEnv,
	}, i18n.ZhCN)
	if err == nil || !strings.Contains(i18n.LocalizeError(i18n.ZhCN, err), "ENCRYPTION_KEY") {
		t.Fatalf("expected missing required vars error mentioning ENCRYPTION_KEY, got %v", err)
	}

	// 验证重试载荷 AES-256-GCM 密文落库与旧明文迁移
	secretToken := "super_secret_encryption_key_998877"
	rawPayload := `{"mode":"compose","compose":{"envContent":"ENCRYPTION_KEY=` + secretToken + `"}}`
	j := Job{
		ID:             "up_enc_test",
		Kind:           "create",
		HostID:         "local",
		HostName:       "Local",
		AppKey:         "local/compose/lvyou",
		AppName:        "lvyou",
		ServiceKey:     "local/compose/lvyou/app",
		ServiceName:    "app",
		Source:         "compose",
		Status:         "failed",
		Phase:          "done",
		TargetImageRef: "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1",
		redactSecrets:  []string{secretToken},
		StartedAt:      3000,
	}
	if err := up.insertCreateJob(ctx, j, rawPayload); err != nil {
		t.Fatal(err)
	}
	var dbStored string
	if err := st.DB.QueryRowContext(ctx, `SELECT create_payload_json FROM update_job WHERE id=?`, j.ID).Scan(&dbStored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dbStored, "enc:v1:") || strings.Contains(dbStored, secretToken) {
		t.Fatalf("expected encrypted create_payload_json without plaintext secret, got %q", dbStored)
	}
	dec, err := up.decryptCreatePayload(dbStored)
	if err != nil || dec != rawPayload {
		t.Fatalf("decrypt roundtrip mismatch: err=%v dec=%q", err, dec)
	}

	// 验证日志脱敏不会泄露敏感密钥
	tracker := newJobProgressTracker(up, &j)
	tracker.handleProgress(ctx, &j, platform.PullProgress{
		Phase:      "recreating",
		StatusText: "Applying ENCRYPTION_KEY=" + secretToken,
		LogChunk:   "env ENCRYPTION_KEY=" + secretToken + "\r\n",
		Percent:    60,
	})
	if strings.Contains(j.Logs, secretToken) || !strings.Contains(j.Logs, "******") {
		t.Fatalf("expected job logs to redact secretToken, got %q", j.Logs)
	}
}

func TestMatchFailedComposeImageRef_PrefixBoundary(t *testing.T) {
	errMsg := "Error response from daemon: pull access denied for acme/portal-private, repository does not exist or may require 'docker login'"
	candsA := []string{"acme/portal:1.0.0", "acme/portal-private:2.0.0"}
	candsB := []string{"acme/portal-private:2.0.0", "acme/portal:1.0.0"}
	if got := matchFailedComposeImageRef(errMsg, candsA); got != "acme/portal-private:2.0.0" {
		t.Fatalf("expected acme/portal-private:2.0.0 for order A, got %q", got)
	}
	if got := matchFailedComposeImageRef(errMsg, candsB); got != "acme/portal-private:2.0.0" {
		t.Fatalf("expected acme/portal-private:2.0.0 for order B, got %q", got)
	}

	errShort := "Error response from daemon: pull access denied for acme/portal, repository does not exist"
	if got := matchFailedComposeImageRef(errShort, candsB); got != "acme/portal:1.0.0" {
		t.Fatalf("expected acme/portal:1.0.0 when error names exact short prefix with comma boundary, got %q", got)
	}
}

func TestStartStandaloneConfigUpdate_NewRepoCheckAndRetryPayloadPreserved(t *testing.T) {
	var requestedPaths []string
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.Path)
		if strings.Contains(r.URL.Path, "/valkey/valkey/manifests/8.0.1") {
			w.Header().Set("Docker-Content-Digest", "sha256:8018018018018018018018018018018018018018018018018018018018018018")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfg801"}}`))
			return
		}
		if strings.Contains(r.URL.Path, "/valkey/valkey/manifests/latest") {
			w.Header().Set("Docker-Content-Digest", "sha256:9999999999999999999999999999999999999999999999999999999999999999")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfglatest"}}`))
			return
		}
		if strings.Contains(r.URL.Path, "/library/nginx/manifests/sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789") {
			w.Header().Set("Docker-Content-Digest", "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"config":{"digest":"sha256:cfgnginx"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer regSrv.Close()

	up, st := newTestUpdater(t, map[string]string{"docker.io": regSrv.URL})
	ctx := context.Background()
	now := time.Now().Unix()

	// unreachable ssh host so background execute fails fast at connect_failed, allowing RetryJob inspection
	_, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, address, port, ssh_user, status, created_at) VALUES ('h-sa', 'NAS', 'docker', 'ssh', '127.0.0.1', 1, 'root', 'online', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h-sa/container/cache', 'h-sa', 'cache', 'standalone', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, image_id, platform, updated_at) VALUES ('h-sa/container/cache/main', 'h-sa/container/cache', 'cache', 'running', 'redis:7.2.4', 'sha256:oldredis', 'linux/amd64', ?)`, now)

	// 1. Policy error (prefix mode with empty prefix if ign is attached) or unknown tag on NEW repo must NOT leave orphaned activeJobs
	_, badErr := up.StartStandaloneConfigUpdate(ctx, StandaloneConfigUpdateRequest{
		ServiceKey:     "h-sa/container/cache/main",
		TargetImageRef: "valkey/valkey:9.9.9-missing",
	}, i18n.ZhCN)
	if badErr == nil {
		t.Fatal("expected missing tag error on valkey/valkey:9.9.9-missing")
	}
	if up.HasActiveJobs() {
		t.Fatal("failed precheck must not leave orphaned activeJobs")
	}

	// 2. Switching redis:7.2.4 -> valkey/valkey:8.0.1 checks valkey/valkey (NOT library/redis) and stores encrypted standalone_config retry payload
	rp := "no"
	job, err := up.StartStandaloneConfigUpdate(ctx, StandaloneConfigUpdateRequest{
		ServiceKey:     "h-sa/container/cache/main",
		TargetImageRef: "valkey/valkey:8.0.1",
		RestartPolicy:  &rp,
		Env:            []platform.EnvVar{{Key: "CACHE_SECRET", Value: "top_secret_val_999"}},
		Ports:          []platform.PortBinding{{HostPort: "6380", ContainerPort: "6379", Protocol: "tcp"}},
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("StartStandaloneConfigUpdate failed: %v", err)
	}
	for _, p := range requestedPaths {
		if strings.Contains(p, "library/redis") {
			t.Fatalf("must not check new tag against old library/redis repo, saw request path %q", p)
		}
	}
	if job.TargetImageRef != "docker.io/valkey/valkey:8.0.1" && job.TargetImageRef != "valkey/valkey:8.0.1" {
		t.Fatalf("unexpected job.TargetImageRef: %q", job.TargetImageRef)
	}

	// Wait for background job to fail on unreachable port 1
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && up.HasActiveJobs() {
		time.Sleep(20 * time.Millisecond)
	}

	var storedEnc string
	if err := st.DB.QueryRowContext(ctx, `SELECT COALESCE(create_payload_json,'') FROM update_job WHERE id=?`, job.ID).Scan(&storedEnc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(storedEnc, "enc:v1:") || strings.Contains(storedEnc, "top_secret_val_999") {
		t.Fatalf("expected encrypted standalone_config payload, got %q", storedEnc)
	}

	// 3. RetryJob dispatches back to StartStandaloneConfigUpdate preserving valkey/valkey:8.0.1 and custom config
	retried, err := up.RetryJob(ctx, job.ID, i18n.ZhCN)
	if err != nil {
		t.Fatalf("RetryJob standalone_config failed: %v", err)
	}
	if retried.TargetImageRef != job.TargetImageRef {
		t.Fatalf("expected retried TargetImageRef=%q, got %q", job.TargetImageRef, retried.TargetImageRef)
	}
	for time.Now().Before(time.Now().Add(2*time.Second)) && up.HasActiveJobs() {
		time.Sleep(20 * time.Millisecond)
	}

	// 4. Multi-service ComposeUpdate stores compose_update payload and RetryJob preserves edited YAML/.env instead of overwriting service 1 with service 2's image
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, project_json, updated_at) VALUES ('h-sa/compose/portal', 'h-sa', 'portal', 'compose', '{"name":"portal","workingDir":"/opt/portal","configFiles":["/opt/portal/compose.yaml"]}', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, updated_at) VALUES ('h-sa/compose/portal/web', 'h-sa/compose/portal', 'web', 'running', 'nginx:1.27.0', ?)`, now)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, state, image_ref, updated_at) VALUES ('h-sa/compose/portal/worker', 'h-sa/compose/portal', 'worker', 'running', 'ghcr.io/acme/worker:1.0.0', ?)`, now)

	envVal := "WORKER_TAG=2.0.0\nAPI_TOKEN=super_secret_compose_tok\n"
	composeYAML := "services:\n  web:\n    image: nginx:1.27.4\n  worker:\n    image: ghcr.io/acme/worker:${WORKER_TAG}\n"
	cJob, err := up.StartComposeUpdate(ctx, ComposeUpdateRequest{
		AppKey:     "h-sa/compose/portal",
		Content:    composeYAML,
		EnvPath:    "/opt/portal/.env",
		EnvContent: &envVal,
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("StartComposeUpdate failed: %v", err)
	}
	for time.Now().Before(time.Now().Add(2*time.Second)) && up.HasActiveJobs() {
		time.Sleep(20 * time.Millisecond)
	}
	// Simulate multi-service pull failing on service 2 (worker), rewriting TargetImageRef on failed job
	_, _ = st.DB.ExecContext(ctx, `UPDATE update_job SET target_image_ref='ghcr.io/acme/worker:2.0.0' WHERE id=?`, cJob.ID)

	cRetried, err := up.RetryJob(ctx, cJob.ID, i18n.ZhCN)
	if err != nil {
		t.Fatalf("RetryJob compose_update failed: %v", err)
	}
	for time.Now().Before(time.Now().Add(2*time.Second)) && up.HasActiveJobs() {
		time.Sleep(20 * time.Millisecond)
	}
	var retriedEnc string
	if err := st.DB.QueryRowContext(ctx, `SELECT COALESCE(create_payload_json,'') FROM update_job WHERE id=?`, cRetried.ID).Scan(&retriedEnc); err != nil {
		t.Fatal(err)
	}
	decCompose, err := up.decryptCreatePayload(retriedEnc)
	if err != nil || !strings.Contains(decCompose, `"mode":"compose_update"`) || !strings.Contains(decCompose, "nginx:1.27.4") || !strings.Contains(decCompose, "super_secret_compose_tok") {
		t.Fatalf("expected retried compose_update job to preserve full YAML and .env payload, got err=%v dec=%q", err, decCompose)
	}

	// 5. Digest-pinned TargetImageRef (e.g. nginx@sha256:... or nginx:1.27@sha256:...) preserves exact @sha256:... instead of falling back to :latest
	pinnedDigest := "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	pinnedRef := "nginx@" + pinnedDigest
	dJob, err := up.StartStandaloneConfigUpdate(ctx, StandaloneConfigUpdateRequest{
		ServiceKey:     "h-sa/container/cache/main",
		TargetTag:      "7.2.4", // stale tag from old image must not overwrite explicit @sha256:...
		TargetImageRef: pinnedRef,
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("StartStandaloneConfigUpdate with digest-pinned TargetImageRef failed: %v", err)
	}
	if dJob.TargetImageRef != pinnedRef || dJob.TargetRepoDigest != pinnedDigest {
		t.Fatalf("expected digest-pinned TargetImageRef=%q and TargetRepoDigest=%q preserved, got ref=%q digest=%q",
			pinnedRef, pinnedDigest, dJob.TargetImageRef, dJob.TargetRepoDigest)
	}
	for time.Now().Before(time.Now().Add(2*time.Second)) && up.HasActiveJobs() {
		time.Sleep(20 * time.Millisecond)
	}

	// 6. Tagless TargetImageRef (e.g. "valkey/valkey") must resolve to :latest rather than being clobbered by a stale TargetTag ("7.2.4")
	taglessJob, err := up.StartStandaloneConfigUpdate(ctx, StandaloneConfigUpdateRequest{
		ServiceKey:     "h-sa/container/cache/main",
		TargetTag:      "7.2.4",
		TargetImageRef: "valkey/valkey",
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("StartStandaloneConfigUpdate with tagless TargetImageRef failed: %v", err)
	}
	if taglessJob.TargetImageRef != "valkey/valkey:latest" && taglessJob.TargetImageRef != "docker.io/valkey/valkey:latest" {
		t.Fatalf("expected tagless valkey/valkey to resolve to valkey/valkey:latest, got %q", taglessJob.TargetImageRef)
	}
	for time.Now().Before(time.Now().Add(2*time.Second)) && up.HasActiveJobs() {
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStartupBackfillPersistsDoneInSettingAndStandaloneMigrationCarriesMetaAndIgnore(t *testing.T) {
	up, st := newTestUpdater(t, nil)
	ctx := context.Background()

	// 1. Verify runStartupBackfillOnce wrote job_backfill_v1_done='1' into real SQLite setting(k, v) table
	var backfillDone string
	if err := st.DB.QueryRowContext(ctx, `SELECT v FROM setting WHERE k='job_backfill_v1_done'`).Scan(&backfillDone); err != nil || backfillDone != "1" {
		t.Fatalf("expected job_backfill_v1_done='1' in real SQLite setting(k, v) table, got val=%q err=%v", backfillDone, err)
	}

	// 2. Verify standalone -> Compose migration carries over local_meta and ignore_rule on real SQLite tables
	now := time.Now().Unix()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, updated_at) VALUES ('h-mig', 'NAS', 'synology', 'dsm_api', ?)`, now); err != nil {
		// 0001_init.sql host table has created_at, not updated_at
		if _, err2 := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport) VALUES ('h-mig', 'NAS', 'synology', 'dsm_api')`); err2 != nil {
			t.Fatalf("insert host: %v", err2)
		}
	}
	oldAppKey := "h-mig/container/cd2"
	oldSvcKey := "h-mig/container/cd2/main"
	newAppKey := "h-mig/dsm_project/cd2"
	newSvcKey := "h-mig/dsm_project/cd2/cd2"

	for _, q := range []string{
		`INSERT INTO app(key, host_id, name, source, gone_at, updated_at) VALUES ('` + oldAppKey + `', 'h-mig', 'cd2', 'standalone', 1700000100, 1700000100)`,
		`INSERT INTO service(key, app_key, name, image_ref, gone_at, updated_at) VALUES ('` + oldSvcKey + `', '` + oldAppKey + `', 'main', 'cloudnas/clouddrive2:0.7.0', 1700000100, 1700000100)`,
		`INSERT INTO app(key, host_id, name, source, gone_at, updated_at) VALUES ('` + newAppKey + `', 'h-mig', 'cd2', 'dsm_project', NULL, 1700000200)`,
		`INSERT INTO service(key, app_key, name, image_ref, gone_at, updated_at) VALUES ('` + newSvcKey + `', '` + newAppKey + `', 'cd2', 'cloudnas/clouddrive2:0.7.0', NULL, 1700000200)`,
		`INSERT INTO local_meta(target_key, host_id, alias, tags_json, access_mode, custom_url, note, updated_at) VALUES ('` + oldAppKey + `', 'h-mig', '我的网盘', '["存储"]', 'custom', 'http://192.168.31.8:19798', '重要', 1700000050)`,
		`INSERT INTO ignore_rule(service_key, mode, prefix, ignored_tags_json) VALUES ('` + oldSvcKey + `', 'prefix', '0.7', '["0.8.0-beta"]')`,
	} {
		if _, err := st.DB.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed query failed (%s): %v", q, err)
		}
	}

	up.migrateStandaloneMetaAndIgnoreRules(ctx, "h-mig", "cd2", oldAppKey, oldSvcKey)

	var gotAlias, gotURL string
	if err := st.DB.QueryRowContext(ctx, `SELECT alias, custom_url FROM local_meta WHERE target_key=?`, newAppKey).Scan(&gotAlias, &gotURL); err != nil {
		t.Fatalf("expected local_meta migrated to %s: %v", newAppKey, err)
	}
	if gotAlias != "我的网盘" || gotURL != "http://192.168.31.8:19798" {
		t.Fatalf("unexpected migrated local_meta: alias=%q url=%q", gotAlias, gotURL)
	}
	var oldMetaCount int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_meta WHERE target_key=?`, oldAppKey).Scan(&oldMetaCount)
	if oldMetaCount != 0 {
		t.Fatalf("expected old standalone local_meta cleaned up, count=%d", oldMetaCount)
	}

	var gotMode, gotPrefix string
	if err := st.DB.QueryRowContext(ctx, `SELECT mode, COALESCE(prefix,'') FROM ignore_rule WHERE service_key=?`, newSvcKey).Scan(&gotMode, &gotPrefix); err != nil {
		t.Fatalf("expected ignore_rule migrated to %s: %v", newSvcKey, err)
	}
	if gotMode != "prefix" || gotPrefix != "0.7" {
		t.Fatalf("unexpected migrated ignore_rule: mode=%q prefix=%q", gotMode, gotPrefix)
	}
}
