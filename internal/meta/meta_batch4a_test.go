package meta

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/store"
)

func TestBatch4A_P21_DeleteByAppCaseSensitiveAndSpecialStorePath(t *testing.T) {
	ctx := context.Background()
	// Also verify store.Open handles `#` and `%` in directory path
	dir := filepath.Join(t.TempDir(), "data#1%test")
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open with # and %% failed: %v", err)
	}
	defer st.Close()

	if _, err := st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('local', 'Local', 'docker', 'local', 'online', 1)`); err != nil {
		t.Fatalf("insert host: %v", err)
	}
	if err := SaveBatch(ctx, st, []Entry{
		{TargetKey: "local/compose/App/svc/web", HostID: "local", Meta: platform.LocalMeta{Alias: "UpperApp"}},
		{TargetKey: "local/compose/app/svc/web", HostID: "local", Meta: platform.LocalMeta{Alias: "LowerApp"}},
	}); err != nil {
		t.Fatalf("SaveBatch: %v", err)
	}

	if err := DeleteByApp(ctx, st, "local/compose/App"); err != nil {
		t.Fatalf("DeleteByApp: %v", err)
	}

	var cntUpper, cntLower int
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_meta WHERE target_key='local/compose/App/svc/web'`).Scan(&cntUpper)
	_ = st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM local_meta WHERE target_key='local/compose/app/svc/web'`).Scan(&cntLower)
	if cntUpper != 0 || cntLower != 1 {
		t.Fatalf("expected case-sensitive delete: upper=%d lower=%d", cntUpper, cntLower)
	}
}
