package synology

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
)

func TestBatch6B_P1_31_FindImageIDAndLocalRollbackAndExpectedConflict(t *testing.T) {
	// 1. findImageID two-pass exact match prefers ghcr.io/foo/bar over earlier foo/bar
	imgs := []dsmImageListItem{
		{ID: "sha256:dockerhub", Repository: "foo/bar", Tags: []string{"1.0"}},
		{ID: "sha256:ghcr", Repository: "ghcr.io/foo/bar", Tags: []string{"1.0"}},
	}
	if got := findImageID(imgs, "ghcr.io/foo/bar", "1.0"); got != "sha256:ghcr" {
		t.Fatalf("expected sha256:ghcr from exact first pass, got %q", got)
	}

	// 2. LocalImageOnly mismatch & ExpectedImageID conflict & IsPackage protection
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Image.list":
			write(map[string]any{"success": true, "data": map[string]any{"images": []any{
				map[string]any{"id": "sha256:tampered", "repository": "nginx", "tags": []string{"1.26"}},
			}}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{
				map[string]any{"id": "c1", "name": "web", "image": "nginx:1.26", "ImageID": "sha256:actual", "is_package": false},
				map[string]any{"id": "c2", "name": "pkg-app", "image": "syno:1", "ImageID": "sha256:p1", "is_package": true},
			}}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	// HasLocalImage matches docker.io/library/nginx:1.26
	if !ad.HasLocalImage(context.Background(), "docker.io/library/nginx:1.26") {
		t.Fatalf("expected HasLocalImage to match docker.io/library/nginx:1.26")
	}

	// Project LocalImageOnly with tampered local tag ID must fail closed
	_, err := ad.UpdateService(context.Background(), platform.UpdateRequest{
		AppName:        "proj",
		ServiceName:    "web",
		Source:         platform.SourceDSMProject,
		Project:        &platform.ProjectInfo{Name: "proj", DSMProjectID: "pid-1"},
		TargetImageRef: "nginx:1.26",
		LocalImageOnly: true,
		LocalImageID:   "sha256:original",
	}, nil)
	var ue *platform.UpdateError
	if !errors.As(err, &ue) || ue.Code != "pull_failed" {
		t.Fatalf("expected pull_failed on tampered local tag ID, got %v", err)
	}

	// Standalone ExpectedImageID mismatch MUST NOT block explicit update with external_conflict
	_, err = ad.UpdateService(context.Background(), platform.UpdateRequest{
		AppName:         "web",
		Source:          platform.SourceStandalone,
		TargetImageRef:  "nginx:1.27",
		ExpectedImageID: "sha256:stale",
	}, nil)
	if errors.As(err, &ue) && ue.Code == "external_conflict" {
		t.Fatalf("did not expect external_conflict on explicit standalone update, got %v", err)
	}

	// Standalone IsPackage -> vendor_managed_readonly
	_, err = ad.UpdateService(context.Background(), platform.UpdateRequest{
		AppName:        "pkg-app",
		Source:         platform.SourceStandalone,
		TargetImageRef: "syno:2",
	}, nil)
	if !errors.As(err, &ue) || ue.Code != "vendor_managed_readonly" {
		t.Fatalf("expected vendor_managed_readonly for package container, got %v", err)
	}
}

func TestBatch6B_P1_32_ShellArgsNetworkAndShareFailClosed(t *testing.T) {
	// 1. Quote-aware shell cmd round-trip
	raw := `--flag "hello world" 'a b' plain`
	args := splitDSMShellArgs(raw)
	want := []string{"--flag", "hello world", "a b", "plain"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("splitDSMShellArgs = %#v, want %#v", args, want)
	}
	joined := joinDSMShellArgs(args)
	if !reflect.DeepEqual(splitDSMShellArgs(joined), want) {
		t.Fatalf("roundtrip joinDSMShellArgs(%q) = %#v, want %#v", joined, splitDSMShellArgs(joined), want)
	}

	// 2. container:* network rejected
	if err := validateDSMStandaloneSupported(nil, false, nil, nil, "", nil, "", nil, "container:vpn"); err == nil {
		t.Fatalf("expected container:* network mode to be rejected")
	}

	// 3. GetStandaloneConfig fails closed when listSharedFolders errors
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{
				map[string]any{"id": "c1", "name": "app"},
			}}})
		case "SYNO.Docker.Container.get":
			write(map[string]any{"success": true, "data": map[string]any{
				"profile": map[string]any{"image": "nginx:1.27", "use_host_network": true},
				"details": map[string]any{"Id": "c1", "Name": "/app"},
			}})
		case "SYNO.FileStation.List.list_share":
			write(map[string]any{"success": false, "error": map[string]any{"code": 105}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()
	if cfg, err := ad.GetStandaloneConfig(context.Background(), "app", ""); err != nil || cfg == nil {
		t.Fatalf("expected GetStandaloneConfig to degrade gracefully when listSharedFolders fails, got cfg=%v err=%v", cfg, err)
	}
}

func TestBatch6B_P1_33_And_P1_34_ParseYAMLDeleteImageRollbackAndFailClosedList(t *testing.T) {
	// 1. parseServicesFromComposeYAMLWithEnv rejects dangling colon and expands with env
	yml := "services:\n  db:\n    image: postgres:${PG_TAG}\n"
	if got := parseServicesFromComposeYAMLWithEnv(yml, nil); len(got) != 0 {
		t.Fatalf("expected unresolved postgres:${PG_TAG} skipped, got %v", got)
	}
	if got := parseServicesFromComposeYAMLWithEnv(yml, map[string]string{"PG_TAG": "16"}); got["db"] != "postgres:16" {
		t.Fatalf("expected postgres:16 with env, got %v", got)
	}

	// 2. DeleteImage skips dangling colon and tagless digest; stopped project rollback calls StopProject
	var imgDeleteCalls int
	var buildCalls int
	var stopProjectCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Image.delete":
			imgDeleteCalls++
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Project.get":
			write(map[string]any{"success": true, "data": map[string]any{
				"id": "p1", "name": "stack", "path": "/volume1/docker/stack",
				"content": "services:\n  app:\n    image: nginx:1.26\n",
				"containers": []any{
					map[string]any{
						"Id": "c1", "Name": "/stack-app-1",
						"Config": map[string]any{"Image": "nginx:1.26", "Labels": map[string]string{"com.docker.compose.service": "app"}},
						"State":  map[string]any{"Status": "exited", "Running": false},
					},
				},
			}})
		case "SYNO.Docker.Project.update":
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Project.build_stream":
			buildCalls++
			if buildCalls == 1 {
				write(map[string]any{"success": false, "error": map[string]any{"code": 1001}})
				return
			}
			_, _ = w.Write([]byte("Container stack-app-1 Started\n"))
		case "SYNO.Docker.Project.build":
			write(map[string]any{"success": false, "error": map[string]any{"code": 1001}})
		case "SYNO.Docker.Project.stop":
			stopProjectCalls++
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	cli := newDSMClient(DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer cli.closeClient()

	_ = cli.DeleteImage(context.Background(), "postgres:")
	_ = cli.DeleteImage(context.Background(), "nginx@sha256:0123456789abcdef")
	if imgDeleteCalls != 0 {
		t.Fatalf("DeleteImage must not delete malformed or tagless digest refs, calls=%d", imgDeleteCalls)
	}

	adRollback := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer adRollback.Close()
	err := adRollback.UpdateProjectComposeWithOptions(
		context.Background(),
		"stack",
		&platform.ProjectInfo{Name: "stack", DSMProjectID: "p1"},
		"services:\n  app:\n    image: nginx:1.27\n",
		platform.ComposeUpdateOptions{},
		nil,
	)
	if err == nil {
		t.Fatalf("expected UpdateProjectComposeWithOptions to fail on first build")
	}
	if stopProjectCalls != 1 {
		t.Fatalf("expected stopped project rollback to call StopProject once after rebuild, got %d", stopProjectCalls)
	}

	// 3. listAppsViaDSMAPI fails closed when GetProject fails, and Probe distinguishes network error from DSMError
	srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Project.list":
			write(map[string]any{"success": true, "data": map[string]any{
				"p1": map[string]any{"id": "p1", "name": "stack", "path": "/volume1/docker/stack"},
			}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{
				map[string]any{"id": "c1", "name": "stack-app-1"},
			}}})
		case "SYNO.Docker.Project.get":
			write(map[string]any{"success": false, "error": map[string]any{"code": 105}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srvFail.Close()

	adFail := New("h-nas", nil, DSMConfig{URL: srvFail.URL, Username: "admin", Secret: "pass"})
	defer adFail.Close()
	if _, err := adFail.listAppsViaDSMAPI(context.Background()); err != nil {
		t.Fatalf("expected listAppsViaDSMAPI to skip single broken project (e.g. 2105) without failing whole host, got %v", err)
	}

	// Probe with canceled context must NOT wrap as dsm.no_container_mgr
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, pErr := adFail.Probe(ctx)
	var he *i18n.HostError
	if errors.As(pErr, &he) && he.Key == "dsm.no_container_mgr" {
		t.Fatalf("Probe must not misreport canceled/network error as dsm.no_container_mgr: %v", pErr)
	}
}
