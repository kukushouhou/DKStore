package updater

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
)

func TestBatch7C_P1_45_VerifyRollbackRejectsNonUpgradeAndTransientDoesNotClearEligible(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, created_at) VALUES ('h1','nas','linux','local',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/container/web','h1','web','standalone',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, image_ref, updated_at) VALUES ('h1/container/web/main','h1/container/web','main','nginx:1.27.0',1)`)

	// 1. Failed upgrade job must NOT be rollback-eligible
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO update_job(id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
			status, phase, old_image_ref, target_image_ref, rollback_eligible, rollback_ref, started_at)
		VALUES ('j-fail','upgrade','h1','nas','h1/container/web','web','h1/container/web/main','main','standalone',
			'failed','done','nginx:1.26.0','nginx:1.27.0',1,'nginx:1.26.0',10)`)

	// 2. Succeeded upgrade job with transient unreachable registry must NOT permanently write rollback_eligible=0
	_, _ = st.DB.ExecContext(ctx, `
		INSERT INTO update_job(id, kind, host_id, host_name, app_key, app_name, service_key, service_name, source,
			status, phase, old_image_ref, old_repo_digest, target_image_ref, rollback_eligible, rollback_ref, started_at)
		VALUES ('j-ok','upgrade','h1','nas','h1/container/web','web','h1/container/web/main','main','standalone',
			'succeeded','done','reg.test/web:1.26.0','sha256:0000000000000000000000000000000000000000000000000000000000000001','reg.test/web:1.27.0',1,'reg.test/web:1.26.0',20)`)

	// 500 server simulates transient outage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	box, _ := secret.LoadOrCreate(filepath.Join(t.TempDir(), "secret.key"))
	reg := registry.New(st, box)
	reg.BaseURLOverride = map[string]string{"reg.test": srv.URL}

	svc := &Service{
		st:         st,
		reg:        reg,
		box:        box,
		activeJobs: map[string]Job{},
	}

	resFail, err := svc.VerifyRollback(ctx, "j-fail", i18n.ZhCN)
	if err != nil || resFail.Eligible {
		t.Fatalf("expected failed job not eligible for rollback, got res=%+v err=%v", resFail, err)
	}

	resTrans, err := svc.VerifyRollback(ctx, "j-ok", i18n.ZhCN)
	if err != nil || resTrans.Eligible || resTrans.ReasonCode != "target_unreachable" {
		t.Fatalf("expected target_unreachable, got res=%+v err=%v", resTrans, err)
	}
	var elig int
	_ = st.DB.QueryRowContext(ctx, `SELECT rollback_eligible FROM update_job WHERE id='j-ok'`).Scan(&elig)
	if elig != 1 {
		t.Fatalf("transient target_unreachable must NOT overwrite rollback_eligible=0 in DB, got %d", elig)
	}
}

func TestBatch7C_P1_46_And_P1_47_BackfillTargetRefAndPurgeLocalMeta(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, created_at) VALUES ('h1','nas','linux','local',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/compose/demo','h1','demo','compose',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, image_ref, updated_at) VALUES ('h1/compose/demo/web','h1/compose/demo','web','nginx:1.25.0',1)`)
	_, _ = st.DB.ExecContext(ctx, `INSERT INTO finding(service_key, kind, target_ref, target_version) VALUES ('h1/compose/demo/web','version_update','nginx:1.27.0','1.27.0')`)
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO local_meta(target_key, host_id, note, updated_at) VALUES ('h1/compose/demo','h1','app note',1),('h1/compose/demo/web','h1','svc note',1),('h1/compose/demo2','h1','other',1)`); err != nil {
		t.Fatalf("insert local_meta: %v", err)
	}

	svc := &Service{st: st, activeJobs: map[string]Job{}}
	svc.backfillLegacyResolvedTags()

	var curRes, tgtRes string
	_ = st.DB.QueryRowContext(ctx, `SELECT COALESCE(current_resolved_tag,''), COALESCE(target_resolved_tag,'') FROM finding WHERE service_key='h1/compose/demo/web'`).Scan(&curRes, &tgtRes)
	if curRes != "1.25.0" || tgtRes != "1.27.0" {
		t.Fatalf("expected backfill cur=1.25.0 tgt=1.27.0 (from target_ref, not image_ref), got cur=%q tgt=%q", curRes, tgtRes)
	}

	// purgeDeletedAppState atomically removes local_meta for appKey and appKey/* without touching demo2
	svc.purgeDeletedAppState(ctx, "h1", "h1/compose/demo")
	var cntDemo, cntOther int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_meta WHERE target_key='h1/compose/demo' OR target_key='h1/compose/demo/web'`).Scan(&cntDemo)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_meta WHERE target_key='h1/compose/demo2'`).Scan(&cntOther)
	if cntDemo != 0 || cntOther != 1 {
		t.Fatalf("expected demo local_meta purged and demo2 kept, got cntDemo=%d cntOther=%d", cntDemo, cntOther)
	}
}
