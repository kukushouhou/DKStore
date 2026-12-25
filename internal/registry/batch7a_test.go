package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
	"github.com/kukushouhou/DKStore/rules"
)

func TestBatch7A_P1_39_And_P2_11_RefAndTagAndRules(t *testing.T) {
	// 1. ParseImageRef rejects malformed refs (:latest, nginx:, nginx@)
	for _, bad := range []string{":latest", "nginx:", "nginx@"} {
		if _, err := version.ParseImageRef(bad); err == nil {
			t.Fatalf("expected ParseImageRef(%q) to fail", bad)
		}
	}

	// 2. WithTag preserves 3rd-party mirror domain (e.g., docker.1ms.run)
	pr, err := version.ParseImageRef("docker.1ms.run/nginx:1.25")
	if err != nil {
		t.Fatalf("ParseImageRef mirror failed: %v", err)
	}
	if got := pr.WithTag("1.27"); got != "docker.1ms.run/nginx:1.27" {
		t.Fatalf("expected WithTag to preserve docker.1ms.run, got %q", got)
	}

	// 3. SelectBestDisplayTag avoids single-arch alias beating multi-arch
	if got := version.SelectBestDisplayTag("latest", []string{"1.2.3-amd64", "1.2.3"}); got != "1.2.3" {
		t.Fatalf("expected multi-arch 1.2.3 over 1.2.3-amd64, got %q", got)
	}

	// 4. rules.ResolveContainerLinks does not strip hugo.dev or pkg.go.dev
	links := rules.Default().ResolveContainerLinks("ghcr.io", "gohugoio/hugo", map[string]string{
		"org.opencontainers.image.url":           "https://gohugo.io",
		"org.opencontainers.image.documentation": "https://pkg.go.dev/github.com/gohugoio/hugo",
	}, "")
	if links.Docs != "https://pkg.go.dev/github.com/gohugoio/hugo" {
		t.Fatalf("expected pkg.go.dev preserved, got %+v", links)
	}
}

func TestBatch7A_P1_38_HeadOnlyCacheAndModalCandidatesLocalDigest(t *testing.T) {
	// 1. computeModalCandidates must NOT use remote floating tag's digest as local baseTag
	ref, _ := version.ParseImageRef("nginx:latest")
	digNew := "sha256:" + strings.Repeat("a", 64)
	digOld := "sha256:" + strings.Repeat("b", 64)
	rawPool := []TagDigestEntry{
		{Name: "latest", RepoDigest: digNew},
		{Name: "1.27.0", RepoDigest: digNew},
		{Name: "1.26.0", RepoDigest: digOld},
	}
	dg := map[string][]string{
		digNew: {"latest", "1.27.0"},
		digOld: {"1.26.0"},
	}
	cands := computeModalCandidates(rawPool, rawPool, ref, "", digOld, dg)
	if cands == nil || cands.Count() == 0 {
		t.Fatalf("expected candidates computed from local_old (1.26.0), got nil")
	}
	// If localDigest is empty, must NOT fall back to remote latest (1.27.0)
	if candsNil := computeModalCandidates(rawPool, rawPool, ref, "", "", dg); candsNil != nil {
		t.Fatalf("expected nil candidates when localDigest is empty, got %+v", candsNil)
	}
}

func TestBatch7A_P1_40_And_P2_10_CredsAndGitHubAndSearchAndScope(t *testing.T) {
	// 1. NormalizeCredentialScope preserves http://nas:5000 as host:port
	if got := NormalizeCredentialScope("http://nas:5000"); got != "nas:5000" {
		t.Fatalf("expected nas:5000, got %q", got)
	}
	// 2. extractExplicitMirrorHostRepo lowercases repo and adds library/ for Docker Hub mirrors
	h, r := extractExplicitMirrorHostRepo("docker.1ms.run/Nginx:1.27")
	if h != "docker.1ms.run" || r != "library/nginx" {
		t.Fatalf("expected (docker.1ms.run, library/nginx), got (%q, %q)", h, r)
	}
	// 3. ensureOrReplacePlaceholderBearerScope replaces placeholder scope=""
	gotWWW := ensureOrReplacePlaceholderBearerScope(`Bearer realm="https://ghcr.io/token",service="ghcr.io",scope=""`, "repository:owner/__dkstore_probe__:pull")
	if !strings.Contains(gotWWW, `scope="repository:owner/__dkstore_probe__:pull"`) {
		t.Fatalf("expected placeholder scope replaced, got %q", gotWWW)
	}
	// 4. SearchPublicRepositories skips ghcr.io / private registries without calling Docker Hub
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	box, _ := secret.LoadOrCreate(filepath.Join(t.TempDir(), "secret.key"))
	cli := New(st, box)
	if items := cli.SearchPublicRepositories(context.Background(), "ghcr.io/owner/app", nil); len(items) != 0 {
		t.Fatalf("expected empty search results for ghcr.io, got %+v", items)
	}

	// 5. SaveCredential & DeleteCredential transactional + removes legacy raw duplicate
	if err := cli.SaveCredential(context.Background(), Creds{
		Registry: "ghcr.io/Owner/App",
		Username: "u1",
		Secret:   "p1",
	}); err != nil {
		t.Fatalf("SaveCredential: %v", err)
	}
	if err := cli.SaveCredential(context.Background(), Creds{
		OriginalRegistry: "ghcr.io/Owner/App",
		Registry:         "ghcr.io/owner",
		Username:         "u1",
		Secret:           "",
	}); err != nil {
		t.Fatalf("SaveCredential rename: %v", err)
	}
	list, err := cli.ListCredentials(context.Background())
	if err != nil || len(list) != 1 || list[0].Registry != "ghcr.io/owner" {
		t.Fatalf("expected single renamed credential ghcr.io/owner, got %+v err=%v", list, err)
	}

	// 6. isGitHubUpstreamNotFound checks /orgs/ too and requires ALL URLs to be 404
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/orgs/myorg/") {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ghSrv.Close()
	cli.BaseURLOverride = map[string]string{"github.com": ghSrv.URL}
	if cli.isGitHubUpstreamNotFound(context.Background(), "ghcr.io", "myorg/pkg", "", true) {
		t.Fatalf("expected false when /orgs/myorg/ returns 200 even if /users/myorg/ returns 404")
	}

	// 7. normalizeMirrorEndpoint preserves http:// for LAN mirrors
	mh, base := normalizeMirrorEndpoint("http://192.168.1.2:5000")
	if mh != "192.168.1.2:5000" || base != "http://192.168.1.2:5000" {
		t.Fatalf("expected http://192.168.1.2:5000 preserved, got (%q, %q)", mh, base)
	}

	// 8. CheckManifestEx HeadOnly cache must NOT be reused by a different localDigest
	digA := "sha256:" + strings.Repeat("1", 64)
	digOld2 := "sha256:" + strings.Repeat("2", 64)
	cfgA := "sha256:" + strings.Repeat("3", 64)
	var getCalls int
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Docker-Content-Digest", digA)
			w.WriteHeader(http.StatusOK)
			return
		}
		getCalls++
		w.Header().Set("Docker-Content-Digest", digA)
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"config": map[string]any{"digest": cfgA},
		})
	}))
	defer regSrv.Close()
	cli.BaseURLOverride["reg.local"] = regSrv.URL
	refLocal, _ := version.ParseImageRef("reg.local/app:1.0")
	// First call: localDig == digA -> HEAD short-circuit (HeadOnly=true)
	res1, err := cli.CheckManifestEx(context.Background(), refLocal, ManifestCheckOptions{LocalRepoDigest: digA})
	if err != nil || !res1.HeadOnly || getCalls != 0 {
		t.Fatalf("expected HeadOnly short-circuit, res1=%+v err=%v getCalls=%d", res1, err, getCalls)
	}
	// Second call: different localDig -> must NOT reuse HeadOnly cache, must issue GET
	res2, err := cli.CheckManifestEx(context.Background(), refLocal, ManifestCheckOptions{LocalRepoDigest: digOld2})
	if err != nil || res2.HeadOnly || getCalls != 1 || res2.ConfigDigest != cfgA {
		t.Fatalf("expected full GET when localDig differs from HeadOnly cache, res2=%+v err=%v getCalls=%d", res2, err, getCalls)
	}
}
