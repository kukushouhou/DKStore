package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
)

func TestNormalizeCredentialScope(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"ghcr.io/kukushouhou/lvyou-device-manager:0.1.1", "ghcr.io/kukushouhou/lvyou-device-manager"},
		{"docker pull ghcr.io/KukuShouhou/App:v1.2.3", "ghcr.io/kukushouhou/app"},
		{"https://ghcr.io/kukushouhou/*", "ghcr.io/kukushouhou"},
		{"harbor.local:8443/TeamA/Edge-GW:1.4.0@sha256:abcdef", "harbor.local:8443/teama/edge-gw"},
		{"harbor.local:8443/*", "harbor.local:8443"},
		{"kukushouhou/private-tool:2.0", "docker.io/kukushouhou/private-tool"},
		{"nginx", "docker.io/library/nginx"},
		{"nginx:1.27.4", "docker.io/library/nginx"},
		{"redis@sha256:abcdef123456", "docker.io/library/redis"},
		{"docker.io/*", "docker.io"},
		{"localhost:5000", "localhost:5000"},
		{"crpi-123.cn-hangzhou.personal.cr.aliyuncs.com/myns/myapp:latest", "crpi-123.cn-hangzhou.personal.cr.aliyuncs.com/myns/myapp"},
	}
	for _, tc := range cases {
		if got := NormalizeCredentialScope(tc.in); got != tc.want {
			t.Errorf("NormalizeCredentialScope(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMultiAuthorScopedCredentialsLongestPrefix(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cli := New(st, box)

	// 保存同一 ghcr.io 下不同作者与单项目的多条独立凭证，验证互不覆盖且按最长前缀精确命中
	if err := cli.SaveCredential(ctx, Creds{
		Registry: "ghcr.io/kukushouhou/*",
		Username: "kukushouhou",
		Secret:   "pat-owner-all",
	}); err != nil {
		t.Fatal(err)
	}
	if err := cli.SaveCredential(ctx, Creds{
		Registry: "ghcr.io/kukushouhou/special-repo:1.0",
		Username: "special-bot",
		Secret:   "pat-owner-special",
	}); err != nil {
		t.Fatal(err)
	}
	if err := cli.SaveCredential(ctx, Creds{
		Registry: "ghcr.io/vendor-team/modem-driver-pro",
		Username: "buyer",
		Secret:   "pat-vendor",
	}); err != nil {
		t.Fatal(err)
	}

	refLvyou, _ := version.ParseImageRef("ghcr.io/kukushouhou/lvyou-device-manager:0.1.1")
	c1 := cli.CredentialForRef(ctx, refLvyou)
	if c1 == nil || c1.Username != "kukushouhou" || c1.Secret != "pat-owner-all" {
		t.Fatalf("expected kukushouhou namespace cred, got %+v", c1)
	}

	refSpecial, _ := version.ParseImageRef("ghcr.io/kukushouhou/special-repo:2.0")
	c2 := cli.CredentialForRef(ctx, refSpecial)
	if c2 == nil || c2.Username != "special-bot" || c2.Secret != "pat-owner-special" {
		t.Fatalf("expected repo-specific override cred, got %+v", c2)
	}

	refVendor, _ := version.ParseImageRef("ghcr.io/vendor-team/modem-driver-pro:2.4.0")
	c3 := cli.CredentialForRef(ctx, refVendor)
	if c3 == nil || c3.Username != "buyer" || c3.Secret != "pat-vendor" {
		t.Fatalf("expected vendor repo cred, got %+v", c3)
	}

	refUnrelated, _ := version.ParseImageRef("ghcr.io/third-author/public-tool:latest")
	if c4 := cli.CredentialForRef(ctx, refUnrelated); c4 != nil {
		t.Fatalf("expected nil credential for unrelated ghcr.io author, got %+v", c4)
	}

	// 验证编辑凭证改作用范围并复用原密钥
	if err := cli.SaveCredential(ctx, Creds{
		Registry:         "ghcr.io/vendor-team",
		OriginalRegistry: "ghcr.io/vendor-team/modem-driver-pro",
		Username:         "buyer-updated",
		Secret:           "",
	}); err != nil {
		t.Fatal(err)
	}
	list, err := cli.ListCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 credentials after rename, got %d: %+v", len(list), list)
	}
	refVendorOther, _ := version.ParseImageRef("ghcr.io/vendor-team/another-app:1.0")
	c5 := cli.CredentialForRef(ctx, refVendorOther)
	if c5 == nil || c5.Username != "buyer-updated" || c5.Secret != "pat-vendor" {
		t.Fatalf("expected renamed vendor namespace cred with preserved secret, got %+v", c5)
	}
}

func TestCheckImagesAuthAndTestCredential_PrivateGHCR(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, err := secret.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cli := New(st, box)

	var ghcrSrv *httptest.Server
	ghcrSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/token") {
			u, p, ok := r.BasicAuth()
			scope := r.URL.Query().Get("scope")
			if strings.Contains(scope, "public-org/pub-app") {
				_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok-pub"})
				return
			}
			if ok && u == "kukushouhou" && p == "ghp_valid_pat" {
				_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok-priv"})
				return
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		auth := r.Header.Get("Authorization")
		if strings.Contains(r.URL.Path, "/public-org/pub-app/manifests/") && auth == "Bearer tok-pub" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.Contains(r.URL.Path, "/kukushouhou/lvyou-device-manager/manifests/") && auth == "Bearer tok-priv" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/v2/" && auth == "Bearer tok-priv" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+ghcrSrv.URL+`/token",service="ghcr.io",scope="repository:kukushouhou/lvyou-device-manager:pull"`)
		if strings.Contains(r.URL.Path, "/public-org/pub-app/") {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+ghcrSrv.URL+`/token",service="ghcr.io",scope="repository:public-org/pub-app:pull"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ghcrSrv.Close()

	// 即使对应 GitHub 源码仓库也是私有的（匿名访问返回 404），CheckImagesAuth 也必须识别为需要凭证
	ghSrv := httptest.NewServer(http.NotFoundHandler())
	defer ghSrv.Close()

	cli.BaseURLOverride = map[string]string{
		"ghcr.io":    ghcrSrv.URL,
		"github.com": ghSrv.URL,
	}

	items := cli.CheckImagesAuth(ctx, []string{
		"ghcr.io/public-org/pub-app:1.0",
		"ghcr.io/kukushouhou/lvyou-device-manager:0.1.1",
	}, nil)
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %+v", items)
	}
	if !items[0].AuthRequired || items[0].Image != "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1" {
		t.Fatalf("expected private image to require auth, got %+v", items)
	}
	if items[1].AuthRequired {
		t.Fatalf("expected public image not to require auth, got %+v", items[1])
	}

	// 错误令牌测试应失败
	if err := cli.TestCredential(ctx, Creds{
		Registry: "ghcr.io/kukushouhou",
		Username: "kukushouhou",
		Secret:   "ghp_wrong",
	}, "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1"); err == nil {
		t.Fatal("expected TestCredential to fail with wrong PAT")
	}

	// 正确令牌测试通过后保存，再次探测应不再需要补充凭证
	if err := cli.TestCredential(ctx, Creds{
		Registry: "ghcr.io/kukushouhou",
		Username: "kukushouhou",
		Secret:   "ghp_valid_pat",
	}, "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1"); err != nil {
		t.Fatalf("expected TestCredential to pass, got %v", err)
	}
	if err := cli.SaveCredential(ctx, Creds{
		Registry: "ghcr.io/kukushouhou",
		Username: "kukushouhou",
		Secret:   "ghp_valid_pat",
	}); err != nil {
		t.Fatal(err)
	}
	itemsAfter := cli.CheckImagesAuth(ctx, []string{"ghcr.io/kukushouhou/lvyou-device-manager:0.1.1"}, nil)
	if len(itemsAfter) != 1 || itemsAfter[0].AuthRequired {
		t.Fatalf("expected auth satisfied after saving credential, got %+v", itemsAfter)
	}

	// 验证 SaveCredential / DeleteCredential 自动清除 registry_cache 表中的 up404: 缓存记录
	cli.PutCache(ctx, "up404:ghcr.io/kukushouhou/lvyou-device-manager", []byte("1"), 3600*1e9)
	if _, ok := cli.GetCache(ctx, "up404:ghcr.io/kukushouhou/lvyou-device-manager"); !ok {
		t.Fatal("expected seeded up404 cache entry")
	}
	if err := cli.DeleteCredential(ctx, "ghcr.io/kukushouhou"); err != nil {
		t.Fatal(err)
	}
	if _, ok := cli.GetCache(ctx, "up404:ghcr.io/kukushouhou/lvyou-device-manager"); ok {
		t.Fatal("expected DeleteCredential to purge up404 cache entry from registry_cache")
	}
}

func TestSelectPlatformIndex_PrefersARMv7WhenHostVariantUnspecified(t *testing.T) {
	cands := []string{"linux/amd64", "linux/arm/v5", "linux/arm/v7", "linux/arm64/v8"}
	if idx := selectPlatformIndex("linux/arm", cands); idx != 2 {
		t.Fatalf("expected linux/arm without variant to prefer linux/arm/v7 (index 2), got index %d (%s)", idx, cands[idx])
	}
	if idx := selectPlatformIndex("linux/arm/v5", cands); idx != 1 {
		t.Fatalf("expected explicit linux/arm/v5 to match index 1, got %d", idx)
	}
	candsNoVariant := []string{"linux/amd64", "linux/arm"}
	if idx := selectPlatformIndex("linux/arm/v7", candsNoVariant); idx != 1 {
		t.Fatalf("expected linux/arm/v7 to fall back to variant-less linux/arm (index 1), got %d", idx)
	}
}

func TestNormalizeCredentialScope_LocalhostPortIPv6AndBareImages(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"localhost:5000", "localhost:5000"},
		{"localhost:5000/myteam/app:1.0", "localhost:5000/myteam/app"},
		{"[::1]:5000", "[::1]:5000"},
		{"[::1]:5000/myteam/app:1.0", "[::1]:5000/myteam/app"},
		{"nginx", "docker.io/library/nginx"},
		{"nginx:1.27", "docker.io/library/nginx"},
		{"redis:7", "docker.io/library/redis"},
		{"nginx@sha256:1234567890abcdef", "docker.io/library/nginx"},
	}
	for _, tc := range cases {
		if got := NormalizeCredentialScope(tc.raw); got != tc.want {
			t.Fatalf("NormalizeCredentialScope(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestBearerRealmRejectsHTTPSToHTTPDowngradeOnSameHostname(t *testing.T) {
	ctx := context.Background()
	var tokenSrvHits int
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenSrvHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"plain-tok"}`))
	}))
	defer tokenSrv.Close()

	cli := New(nil, nil)
	creds := &Creds{Username: "alice", Secret: "s3cr3t"}

	// 1. HTTPS target receiving plain http:// realm on the SAME hostname must reject downgrade without sending credentials
	httpsTarget := strings.Replace(tokenSrv.URL, "http://", "https://", 1) + "/v2/team/app/manifests/1.0"
	wwwHeader := `Bearer realm="` + tokenSrv.URL + `/token",service="harbor-registry"`
	if _, _, err := cli.acquireBearerTokenForTarget(ctx, httpsTarget, wwwHeader, creds); err == nil {
		t.Fatal("expected HTTPS-to-HTTP bearer realm downgrade to be rejected")
	}
	if tokenSrvHits != 0 {
		t.Fatalf("expected 0 requests sent to downgraded plain HTTP realm, got %d", tokenSrvHits)
	}

	// 2. Plain HTTP target (e.g. LAN HTTP registry) with matching plain HTTP realm on same hostname is allowed
	httpTarget := tokenSrv.URL + "/v2/team/app/manifests/1.0"
	tok, _, err := cli.acquireBearerTokenForTarget(ctx, httpTarget, wwwHeader, creds)
	if err != nil || tok != "plain-tok" {
		t.Fatalf("expected plain-HTTP local registry bearer exchange to succeed, got tok=%q err=%v", tok, err)
	}
}

func TestPaidMirrorOCITagsFallbackHitsMirrorDomainNotDockerIO(t *testing.T) {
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

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer hubSrv.Close()

	dockerIOSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected OCI fallback request leaked to official docker.io: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer dockerIOSrv.Close()

	var mirrorAuthedHits int
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok {
			// Bare "Basic" without trailing space (RFC 7617)
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if u != "vipuser" || p != "viptoken" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mirrorAuthedHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"myorg/private-app","tags":["1.0.0","1.1.0"]}`))
	}))
	defer mirrorSrv.Close()

	cli := New(st, box)
	cli.BaseURLOverride = map[string]string{
		"hub.docker.com":    hubSrv.URL,
		"docker.io":         dockerIOSrv.URL,
		"docker.1ms.run":    mirrorSrv.URL,
	}
	if err := cli.SaveCredential(ctx, Creds{
		Registry: "docker.1ms.run",
		Username: "vipuser",
		Secret:   "viptoken",
	}); err != nil {
		t.Fatal(err)
	}

	ref, err := version.ParseImageRef("docker.1ms.run/myorg/private-app:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	tags, err := cli.FetchRecentTags(ctx, ref, 3, true)
	if err != nil {
		t.Fatalf("FetchRecentTags via paid mirror OCI fallback failed: %v", err)
	}
	if len(tags) != 2 || mirrorAuthedHits == 0 {
		t.Fatalf("expected 2 tags from docker.1ms.run with bare Basic challenge, got tags=%+v hits=%d", tags, mirrorAuthedHits)
	}
	if gotKey := cli.EffectiveRepoKey(ctx, ref); gotKey != "docker.1ms.run/myorg/private-app" {
		t.Fatalf("expected EffectiveRepoKey to use authenticated mirror domain, got %q", gotKey)
	}
	sampleDig := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	cli.RecordImageTags(ctx, ref, []string{sampleDig}, []string{"1.0.0"})
	if hits := cli.LookupTagsByDigestOrConfig(ctx, ref, sampleDig, "", "", "linux/amd64", nil); len(hits) != 1 || hits[0] != "1.0.0" {
		t.Fatalf("expected RecordImageTags & LookupTagsByDigestOrConfig key parity on paid mirror, got %v", hits)
	}
	if h, rp := SplitActualRegistryAndRepo("ghcr.io/MyOrg/MyApp:1.0-Alpine"); h != "ghcr.io" || rp != "myorg/myapp" {
		t.Fatalf("expected SplitActualRegistryAndRepo to lowercase repo path, got host=%q repo=%q", h, rp)
	}
}
