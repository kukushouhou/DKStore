package ignore

import (
	"context"
	"testing"

	"github.com/kukushouhou/DKStore/internal/store"
)

func TestMatches(t *testing.T) {
	rForever := Rule{ServiceKey: "s1", Mode: ModeForever}
	if !Matches(rForever, "digest_update", "sha256:new", "1.2") {
		t.Fatal("forever should always match")
	}

	rDigest := Rule{ServiceKey: "s1", Mode: ModeThisVersion, TargetDigest: "sha256:d1"}
	if !Matches(rDigest, "digest_update", "sha256:d1", "检测到新镜像") {
		t.Fatal("same digest should match")
	}
	if Matches(rDigest, "digest_update", "sha256:d2", "检测到新镜像") {
		t.Fatal("new digest should wake up reminder")
	}

	rTag := Rule{ServiceKey: "s1", Mode: ModeThisVersion, TargetTag: "1.27.2"}
	if !Matches(rTag, "version_update", "sha256:x", "1.27.2") {
		t.Fatal("same version tag should match")
	}
	if Matches(rTag, "version_update", "sha256:y", "1.27.3") {
		t.Fatal("higher version tag should wake up reminder")
	}

	// Prefix 锁定规则测试（附录 D.3）
	rPref131 := Rule{ServiceKey: "s1", Mode: ModePrefix, Prefix: "131"}
	if Matches(rPref131, "version_update", "sha256:a", "131.0.6778.108") {
		t.Fatal("131.0.6778.108 is inside locked prefix 131, should NOT be filtered (allow notify)")
	}
	if !Matches(rPref131, "version_update", "sha256:b", "132.0.6834.57") {
		t.Fatal("132.0.6834.57 is outside locked prefix 131, MUST be filtered")
	}

	rPref83 := Rule{ServiceKey: "s1", Mode: ModePrefix, Prefix: "8.3"}
	if Matches(rPref83, "version_update", "sha256:c", "v8.3.9-alpine") {
		t.Fatal("v8.3.9-alpine is inside locked prefix 8.3, should NOT be filtered")
	}
	if !Matches(rPref83, "version_update", "sha256:d", "8.9.1") {
		t.Fatal("8.9.1 is outside locked prefix 8.3, MUST be filtered")
	}
	if Matches(rPref83, "digest_update", "sha256:e", "8.3 (d4e5f6)") {
		t.Fatal("digest_update on locked tag 8.3 itself should be allowed")
	}
}

func TestSetWithOptionsAndListAll(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st)
	if err := svc.SetWithOptions(ctx, SetOptions{
		ServiceKeys: []string{"h1/compose/app/web"},
		Mode:        ModePrefix,
		Prefix:      "v131.0",
	}); err != nil {
		t.Fatalf("SetWithOptions prefix: %v", err)
	}
	all, err := svc.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := all["h1/compose/app/web"]
	if got.Mode != ModePrefix || got.Prefix != "131.0" {
		t.Fatalf("unexpected stored prefix rule: %+v", got)
	}

	// 在已锁住 2.8 的基础上连续忽略 2.8.1 与 2.8.2：验证 2.8 前缀锁绝不丢失，且 2.8.3 照常提醒、2.9.0 继续抑制
	sk := "h1/container/caddy/main"
	if err := svc.SetPolicy(ctx, []string{sk}, ModePrefix, "2.8", ""); err != nil {
		t.Fatalf("SetPolicy 2.8: %v", err)
	}
	if err := svc.AddIgnoredVersion(ctx, []string{sk}, "v2.8.1", "", ""); err != nil {
		t.Fatalf("AddIgnoredVersion v2.8.1: %v", err)
	}
	if err := svc.AddIgnoredVersion(ctx, []string{sk}, "v2.8.2", "", ""); err != nil {
		t.Fatalf("AddIgnoredVersion v2.8.2: %v", err)
	}
	all, err = svc.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := all[sk]
	if r.PolicyMode() != ModePrefix || r.Prefix != "2.8" || len(r.IgnoredTags) != 2 {
		t.Fatalf("expected prefix=2.8 and 2 ignored tags, got %+v", r)
	}
	if !Matches(r, "version_update", "", "v2.8.1") || !Matches(r, "version_update", "", "2.8.2") {
		t.Fatalf("ignored versions 2.8.1 and 2.8.2 must be filtered")
	}
	if Matches(r, "version_update", "", "v2.8.3") {
		t.Fatalf("v2.8.3 inside 2.8 and not ignored must NOT be filtered")
	}
	if !Matches(r, "version_update", "", "v2.9.0") {
		t.Fatalf("v2.9.0 outside 2.8 must still be filtered")
	}

	// 移除单个已忽略版本 v2.8.2 后，v2.8.1 与 2.8 前缀锁依然保留
	if err := svc.RemoveIgnoredVersion(ctx, sk, "2.8.2"); err != nil {
		t.Fatalf("RemoveIgnoredVersion: %v", err)
	}
	all, _ = svc.ListAll(ctx)
	r = all[sk]
	if r.Prefix != "2.8" || len(r.IgnoredTags) != 1 || Matches(r, "version_update", "", "v2.8.2") {
		t.Fatalf("after removing 2.8.2, expected prefix=2.8 and 2.8.2 allowed, got %+v", r)
	}
}

func TestAddIgnoredVersion_SameVersionRebuildIgnoresDigestOnly(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sk := "h1/dsm_project/mysql84/mysql84"
	_, err = st.DB.ExecContext(ctx, `INSERT INTO host(id, name, kind, transport, status, created_at) VALUES ('h1', 'NAS', 'synology', 'dsm_api', 'online', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO app(key, host_id, name, source, updated_at) VALUES ('h1/dsm_project/mysql84', 'h1', 'mysql84', 'dsm_project', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `INSERT INTO service(key, app_key, name, image_ref, image_id, updated_at) VALUES (?, 'h1/dsm_project/mysql84', 'mysql84', 'mysql:8.4', 'sha256:33f341', 1)`, sk)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.ExecContext(ctx, `
		INSERT INTO finding(service_key, kind, category, current_version, current_resolved_tag, target_version, target_resolved_tag, target_ref, target_digest)
		VALUES (?, 'digest_update', 'caution', '8.4 (8.4.13.1)', '8.4.13.1', '8.4 (8.4.13.1)', '8.4.13.1', 'mysql:8.4', 'sha256:32e583')`, sk)
	if err != nil {
		t.Fatal(err)
	}

	svc := New(st)
	if err := svc.AddIgnoredVersion(ctx, []string{sk}, "8.4.13.1", "sha256:32e583", ""); err != nil {
		t.Fatalf("AddIgnoredVersion same-version rebuild: %v", err)
	}
	all, err := svc.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := all[sk]
	if len(r.IgnoredTags) != 0 || r.TargetTag != "" || r.TargetDigest != "sha256:32e583" {
		t.Fatalf("expected digest-only ignore without blacklisting running version 8.4.13.1, got %+v", r)
	}
	if !Matches(r, "digest_update", "sha256:32e583", "8.4 (8.4.13.1)") {
		t.Fatal("expected current rebuild digest sha256:32e583 to be matched/ignored")
	}
	if Matches(r, "digest_update", "sha256:999999", "8.4 (8.4.13.1)") {
		t.Fatal("expected a subsequent rebuild digest sha256:999999 to notify again")
	}
}
