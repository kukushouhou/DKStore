package checker

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kukushouhou/DKStore/internal/classify"
	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
)

func TestBatch7B_P1_43_IgnoreAndClassifyScopeAndStatefulSuppression(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	ign := ignore.New(st)
	// 1. AddIgnoredVersion by concrete tag must NOT write TargetDigest
	if err := ign.AddIgnoredVersion(ctx, []string{"h1/container/app/main"}, "2.1.0", "sha256:dig210", ""); err != nil {
		t.Fatalf("AddIgnoredVersion: %v", err)
	}
	rulesMap, _ := ign.ListAll(ctx)
	r := rulesMap["h1/container/app/main"]
	if r.TargetDigest != "" || len(r.IgnoredTags) != 1 || r.IgnoredTags[0] != "2.1.0" {
		t.Fatalf("expected concrete tag ignore without TargetDigest, got %+v", r)
	}

	// 2. Prefix locking handles .ls build suffix (P2-12 ④)
	if !ignore.Matches(ignore.Rule{ServiceKey: "s1", Mode: ignore.ModePrefix, Prefix: "1.2"}, "version_update", "", "1.3.0.ls45") {
		t.Fatalf("expected prefix 1.2 to suppress 1.3.0.ls45")
	}
	if ignore.Matches(ignore.Rule{ServiceKey: "s1", Mode: ignore.ModePrefix, Prefix: "1.2"}, "version_update", "", "1.2.4.ls45") {
		t.Fatalf("expected prefix 1.2 to allow 1.2.4.ls45")
	}

	// 3. Pinned digest matching PlatformDigest must NOT report update (P2-12 ①)
	platDig := "sha256:" + strings.Repeat("a", 64)
	idxDig := "sha256:" + strings.Repeat("b", 64)
	pinRef, _ := version.ParseImageRef("nginx:1.27@" + platDig)
	pinOut := classify.Evaluate(classify.Input{
		Ref: pinRef,
		RemoteManifest: &registry.ManifestResult{
			RepoDigest:     idxDig,
			PlatformDigest: platDig,
		},
	})
	if pinOut.Kind != classify.KindNone {
		t.Fatalf("expected KindNone when pinned digest matches PlatformDigest, got %+v", pinOut)
	}

	// 4. Floating :2 tag with ignored 2.5.0 must NOT jump to 3.0.0 (P1-43)
	floatRef, _ := version.ParseImageRef("myapp:2")
	floatOut := classify.Evaluate(classify.Input{
		Ref:                floatRef,
		LocalRepoDigest:    "sha256:" + strings.Repeat("1", 64),
		CurrentMatchedTags: []string{"2.4.0"},
		RemoteManifest:     &registry.ManifestResult{RepoDigest: "sha256:" + strings.Repeat("2", 64)},
		RemoteMatchedTags:  []string{"2.5.0"},
		CandidateTags: []registry.TagDigestEntry{
			{Name: "2.4.0"},
			{Name: "2.4.1"},
			{Name: "2.5.0"},
			{Name: "3.0.0"},
		},
		IgnoredTags: []string{"2.5.0"},
	})
	if floatOut.Kind != classify.KindVersionUpdate || floatOut.TargetVersion != "2.4.1" {
		t.Fatalf("expected fallback to 2.4.1 within :2 scope (not 3.0.0), got kind=%s target=%s", floatOut.Kind, floatOut.TargetVersion)
	}

	// 5. Stateful component (postgres:16) digestChanged respects IgnoredTags and falls back in-series (P1-43)
	pgRef, _ := version.ParseImageRef("postgres:16")
	pgOut := classify.Evaluate(classify.Input{
		Ref:                pgRef,
		LocalRepoDigest:    "sha256:" + strings.Repeat("3", 64),
		CurrentMatchedTags: []string{"16.2"},
		RemoteManifest:     &registry.ManifestResult{RepoDigest: "sha256:" + strings.Repeat("4", 64)},
		RemoteMatchedTags:  []string{"16.4"},
		CandidateTags: []registry.TagDigestEntry{
			{Name: "16.2"},
			{Name: "16.3"},
			{Name: "16.4"},
			{Name: "17.0"},
		},
		IgnoredTags: []string{"16.4"},
	})
	if pgOut.Kind != classify.KindVersionUpdate || pgOut.TargetVersion != "16.3" {
		t.Fatalf("expected postgres:16 fallback to in-series 16.3 (not 17.0 or ignored 16.4), got kind=%s target=%s", pgOut.Kind, pgOut.TargetVersion)
	}
}

func TestBatch7B_P1_44_And_P2_12_FallbackTagCheckFailedRecoveryAndRoleNotify(t *testing.T) {
	// 1. fallbackCurrentResolvedTag must NOT trust unverified OCI label
	if got := fallbackCurrentResolvedTag("myapp:latest", nil, `{"org.opencontainers.image.version":"3.18.4"}`); got != "" {
		t.Fatalf("expected empty fallbackCurrentResolvedTag for unverified OCI label, got %q", got)
	}

	// 2. evaluateServiceIgnoreState must NOT show stale pure-digest ignore when !isUpd
	ignored, _, _, _, count := evaluateServiceIgnoreState(
		ignore.Rule{Mode: ignore.ModeThisVersion, TargetDigest: "sha256:old"},
		true,
		string(classify.KindNone),
		"1.0.0",
		"",
		"",
	)
	if ignored || count != 0 {
		t.Fatalf("expected stale pure-digest ignore cleared when !isUpd, got ignored=%v count=%d", ignored, count)
	}

	// 3. saveFinding preserves target across check_failed and re-notifies if a NEW version appears on recovery
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, created_at) VALUES ('h1','nas','linux','local',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/container/web','h1','web','standalone',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, image_ref, image_id, repo_digest, updated_at) VALUES ('h1/container/web/main','h1/container/web','main','nginx:1.26.0','img1','dig1',1)`)

	svc := &Service{st: st}
	rec := svcRow{Key: "h1/container/web/main", ImageRef: "nginx:1.26.0", ImageID: "img1", RepoDigest: "dig1"}

	// First: v1.27.0 discovered -> isNew=true, mark notified_at
	isNew1 := svc.saveFinding(ctx, 0, rec, classify.Output{
		Kind:          classify.KindVersionUpdate,
		Category:      classify.CategoryNormal,
		TargetVersion: "1.27.0",
		TargetDigest:  "sha256:d127",
	}, "", "", nil)
	if !isNew1 {
		t.Fatalf("expected first discovery to be new")
	}
	_, _ = st.DB.ExecContext(ctx, `UPDATE finding SET notified_at=1700000000 WHERE service_key=?`, rec.Key)

	// Transient check_failed -> preserves notified_at and previous target
	_ = svc.saveFinding(ctx, 0, rec, classify.Output{Kind: classify.KindCheckFailed}, "network", "timeout", nil)

	// Recovery with SAME version 1.27.0 -> must NOT re-notify
	isNewSame := svc.saveFinding(ctx, 0, rec, classify.Output{
		Kind:          classify.KindVersionUpdate,
		Category:      classify.CategoryNormal,
		TargetVersion: "1.27.0",
		TargetDigest:  "sha256:d127",
	}, "", "", nil)
	if isNewSame {
		t.Fatalf("expected recovery with same target NOT to re-notify")
	}

	// Transient check_failed again -> recovery with NEW version 1.28.0 -> MUST re-notify!
	_ = svc.saveFinding(ctx, 0, rec, classify.Output{Kind: classify.KindCheckFailed}, "network", "timeout", nil)
	isNewNext := svc.saveFinding(ctx, 0, rec, classify.Output{
		Kind:          classify.KindVersionUpdate,
		Category:      classify.CategoryNormal,
		TargetVersion: "1.28.0",
		TargetDigest:  "sha256:d128",
	}, "", "", nil)
	if !isNewNext {
		t.Fatalf("expected recovery with NEW version 1.28.0 after check_failed to trigger notification")
	}

	// 4. FormatNotification respects RoleKind="mq" (does not call RabbitMQ a database)
	_, body := i18n.FormatNotification(i18n.ZhCN, []i18n.NotifyItem{
		{
			HostName:       "nas",
			AppName:        "mq",
			ServiceName:    "rabbitmq",
			Category:       "caution",
			CurrentVersion: "3.12",
			TargetVersion:  "3.13",
			Reason:         "database",
			DatabaseName:   "RabbitMQ",
			RoleKind:       "mq",
		},
	})
	if !strings.Contains(body, "消息队列") || strings.Contains(body, "数据库") {
		t.Fatalf("expected mq RoleKind to be described as 消息队列 (not 数据库), got:\n%s", body)
	}
}
