package host

import (
	"context"
	"testing"

	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
)

func TestBatch4C_P16_DeleteCleansOrphanFindingsAndIgnoreRules(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	box, err := secret.LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("secret.LoadOrCreate: %v", err)
	}
	reg := NewRegistry(st, box)

	// Insert host, app, service, finding, ignore_rule
	_, err = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'docker', 'local', 'online', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/compose/web', 'h1', 'web', 'compose', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, image_ref, updated_at) VALUES ('h1/compose/web/svc/app', 'h1/compose/web', 'app', 'nginx:1.25', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO finding(service_key, kind, checked_at) VALUES ('h1/compose/web/svc/app', 'version_update', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO ignore_rule(service_key, mode, created_at) VALUES ('h1/compose/web/svc/app', 'forever', 1)`)
	if err != nil {
		t.Fatal(err)
	}

	if err := reg.Delete(ctx, "h1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	var fCnt, iCnt int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM finding WHERE service_key='h1/compose/web/svc/app'`).Scan(&fCnt)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM ignore_rule WHERE service_key='h1/compose/web/svc/app'`).Scan(&iCnt)
	if fCnt != 0 || iCnt != 0 {
		t.Fatalf("expected orphan finding & ignore_rule to be deleted on host unbind: finding=%d ignore=%d", fCnt, iCnt)
	}
}

func TestBatch4C_P17_PersistRefreshedDeviceTokenSkipsDeletedHost(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	box, err := secret.LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("secret.LoadOrCreate: %v", err)
	}
	reg := NewRegistry(st, box)

	// Host does not exist -> must not leak orphan row in secret table
	reg.persistRefreshedDeviceToken(ctx, "deleted-host-id", "did-token-xyz")
	var secCnt int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret`).Scan(&secCnt)
	if secCnt != 0 {
		t.Fatalf("expected 0 orphan secret rows for deleted host, got %d", secCnt)
	}
}

func TestBatch4C_P18_ParseProbeCandidatePreservesDigestRef(t *testing.T) {
	cand := parseProbeCandidateForSource("docker.io", "library/nginx@sha256:0123456789abcdef")
	if cand.RepoPath != "library/nginx" || cand.Tag != "sha256:0123456789abcdef" {
		t.Fatalf("expected digest-only ref to keep sha256 tag, got %+v", cand)
	}
	cand2 := parseProbeCandidateForSource("docker.io", "nginx:1.25@sha256:0123456789abcdef")
	if cand2.RepoPath != "library/nginx" || cand2.Tag != "1.25" {
		t.Fatalf("expected tag+digest ref to keep tag 1.25, got %+v", cand2)
	}
}
