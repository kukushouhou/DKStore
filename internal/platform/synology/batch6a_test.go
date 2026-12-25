package synology

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

func TestBatch6A_P1_28_UpgradeByRepositoryPreservesThirdPartyRegistry(t *testing.T) {
	var seenRepos []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Image.upgrade_start":
			var repo string
			_ = json.Unmarshal([]byte(r.FormValue("repository")), &repo)
			seenRepos = append(seenRepos, repo)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"task_id": ""}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	cli := newDSMClient(DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer cli.closeClient()

	if err := cli.UpgradeByRepository(context.Background(), "ghcr.io/owner/app"); err != nil {
		t.Fatalf("UpgradeByRepository ghcr failed: %v", err)
	}
	if err := cli.UpgradeByRepository(context.Background(), "docker.io/library/nginx"); err != nil {
		t.Fatalf("UpgradeByRepository docker.io failed: %v", err)
	}
	if len(seenRepos) != 2 || seenRepos[0] != "ghcr.io/owner/app" || seenRepos[1] != "library/nginx" {
		t.Fatalf("unexpected upgrade_start repositories: %v", seenRepos)
	}
}

func TestBatch6A_P1_29_LifecycleProtectionAndNoCrossAppGuessing(t *testing.T) {
	var stopped []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{
				map[string]any{"id": "c-standalone", "name": "web", "is_package": false, "labels": map[string]string{}},
				map[string]any{"id": "c-self", "name": "dkstore", "is_package": false, "labels": map[string]string{"dkstore.self": "true"}},
				map[string]any{"id": "c-pkg", "name": "syno-pkg", "is_package": true, "labels": map[string]string{}},
				map[string]any{"id": "c-hex", "name": "a1b2c3d4e5f6_mybox", "is_package": false, "labels": map[string]string{}},
			}}})
		case "SYNO.Docker.Project.start", "SYNO.Docker.Project.build", "SYNO.Docker.Project.build_stream":
			write(map[string]any{"success": false, "error": map[string]any{"code": 1001}})
		case "SYNO.Docker.Container.stop":
			var name string
			_ = json.Unmarshal([]byte(r.FormValue("name")), &name)
			stopped = append(stopped, name)
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	// 1. Missing project service "web" must NOT fall back to stopping standalone container "web"
	err := ad.ControlLifecycle(context.Background(), platform.LifecycleRequest{
		AppName:     "myproj",
		Source:      platform.SourceDSMProject,
		ServiceName: "web",
		Action:      platform.ActionStop,
	})
	if err == nil || len(stopped) != 0 {
		t.Fatalf("expected error without stopping standalone 'web', err=%v stopped=%v", err, stopped)
	}

	// 2. Explicit ContainerName for dkstore.self or IsPackage must be blocked
	for _, protected := range []string{"dkstore", "syno-pkg"} {
		err = ad.ControlLifecycle(context.Background(), platform.LifecycleRequest{
			AppName:       protected,
			Source:        platform.SourceStandalone,
			ContainerName: protected,
			Action:        platform.ActionStop,
		})
		var ue *platform.UpdateError
		if !errors.As(err, &ue) || ue.Code != "vendor_managed_readonly" {
			t.Fatalf("expected vendor_managed_readonly for %s, got %v", protected, err)
		}
	}

	// 3. Standalone <12hex>_ rebuild prefix must match
	if err := ad.ControlLifecycle(context.Background(), platform.LifecycleRequest{
		AppName: "mybox",
		Source:  platform.SourceStandalone,
		Action:  platform.ActionStop,
	}); err != nil {
		t.Fatalf("expected hex-prefixed standalone stop to succeed, got %v", err)
	}
	if len(stopped) != 1 || stopped[0] != "a1b2c3d4e5f6_mybox" {
		t.Fatalf("expected a1b2c3d4e5f6_mybox stopped, got %v", stopped)
	}

	// 4. Whole-project start failure with DSMProjectID must propagate real error
	err = ad.ControlLifecycle(context.Background(), platform.LifecycleRequest{
		AppName: "myproj",
		Source:  platform.SourceDSMProject,
		Project: &platform.ProjectInfo{Name: "myproj", DSMProjectID: "pid-1"},
		Action:  platform.ActionStart,
	})
	if err == nil {
		t.Fatalf("expected project start error to propagate")
	}
}

type batch6aMirrorTransport struct {
	files        map[string][]byte
	readErr      map[string]error
	written      map[string][]byte
	dockerCalled bool
}

func (t *batch6aMirrorTransport) Mode() transport.Mode { return transport.ModeDialStdio }
func (t *batch6aMirrorTransport) Close() error         { return nil }
func (t *batch6aMirrorTransport) DoDocker(context.Context, string) (*http.Response, error) {
	t.dockerCalled = true
	return nil, errors.New("should not fall back to docker adapter")
}
func (t *batch6aMirrorTransport) ReadFile(_ context.Context, p string) ([]byte, error) {
	if err, ok := t.readErr[p]; ok {
		return nil, err
	}
	if b, ok := t.files[p]; ok {
		return b, nil
	}
	return nil, errors.New("no such file or directory")
}
func (t *batch6aMirrorTransport) RequestDocker(context.Context, string, string, io.Reader, map[string]string) (*http.Response, error) {
	t.dockerCalled = true
	return nil, errors.New("should not call docker")
}
func (t *batch6aMirrorTransport) WriteFileAtomic(_ context.Context, p string, data []byte, _ string) error {
	if t.written == nil {
		t.written = map[string][]byte{}
	}
	t.written[p] = data
	return nil
}
func (t *batch6aMirrorTransport) ExecComposeService(context.Context, string, []string, []string, string, string, bool) (string, error) {
	return "", nil
}
func (t *batch6aMirrorTransport) ExecComposeProject(context.Context, string, []string, []string, string, bool) (string, error) {
	return "", nil
}

func TestBatch6A_P1_30_MirrorsPriorityAndZeroByteDockerdJSON(t *testing.T) {
	// 1. 0-byte dockerd.json handled symmetrically by both GetDockerHubMirrors and ApplyMirrorPairs
	tr := &batch6aMirrorTransport{
		files: map[string][]byte{
			"/var/packages/ContainerManager/etc/dockerd.json": []byte(""),
		},
	}
	ad := New("h1", tr, DSMConfig{})
	urls, err := ad.GetDockerHubMirrors(context.Background())
	if err != nil || len(urls) != 0 {
		t.Fatalf("expected empty mirrors for 0-byte dockerd.json, got urls=%v err=%v", urls, err)
	}
	if _, err := ad.ApplyMirrorPairs(context.Background(), []platform.MirrorPair{
		{Source: "docker.io", URLs: []string{"https://mirror.example.com"}},
	}); err != nil {
		t.Fatalf("ApplyMirrorPairs on 0-byte dockerd.json failed: %v", err)
	}
	if _, ok := tr.written["/var/packages/ContainerManager/etc/dockerd.json"]; !ok {
		t.Fatalf("expected write to /var/packages/ContainerManager/etc/dockerd.json, wrote %v", tr.written)
	}

	// 2. Non-NotExist read error must NOT fall back to a.dock
	trErr := &batch6aMirrorTransport{
		readErr: map[string]error{
			"/var/packages/ContainerManager/etc/dockerd.json": errors.New("permission denied"),
		},
	}
	adErr := New("h2", trErr, DSMConfig{})
	if _, err := adErr.GetDockerHubMirrors(context.Background()); err == nil || trErr.dockerCalled {
		t.Fatalf("expected permission denied error without falling back to a.dock: err=%v dockerCalled=%v", err, trErr.dockerCalled)
	}
}

func TestBatch6A_P2_9_CooldownResetCoresRetryAndHTTPRegistryReuse(t *testing.T) {
	// 1. SyncDeviceToken clears prior auth cooldown
	sess := NewSharedDSMSession(DSMConfig{URL: "http://127.0.0.1:5000", Username: "admin", Secret: "pass"})
	sess.cli.authFailCount = 2
	sess.cli.cooldownUntil = time.Now().Add(5 * time.Minute)
	sess.cli.lastAuthErr = &DSMAuthError{Kind: "need_otp"}
	sess.SyncDeviceToken("new-did-token")
	if sess.cli.deviceToken != "new-did-token" || !sess.cli.cooldownUntil.IsZero() || sess.cli.authFailCount != 0 {
		t.Fatalf("expected SyncDeviceToken to clear cooldown, got fail=%d until=%v", sess.cli.authFailCount, sess.cli.cooldownUntil)
	}

	// 2. GetHostMetrics retries CPU core probe after initial failure, and ensureRegistryRegistered reuses http:// registry
	infoCalls := 0
	regAddCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Core.System.Utilization.get":
			write(map[string]any{"success": true, "data": map[string]any{
				"cpu":    map[string]any{"user_load": 10},
				"memory": map[string]any{"total_real": 1024, "avail_real": 512},
			}})
		case "SYNO.Core.System.info":
			if r.FormValue("type") == "storage" {
				write(map[string]any{"success": true, "data": map[string]any{"vol_info": []any{}}})
				return
			}
			infoCalls++
			if infoCalls == 1 {
				write(map[string]any{"success": false, "error": map[string]any{"code": 105}})
				return
			}
			write(map[string]any{"success": true, "data": map[string]any{"cpu_cores": "4"}})
		case "SYNO.Docker.Registry.get":
			write(map[string]any{"success": true, "data": map[string]any{"registries": []any{
				map[string]any{"name": "nas:5000", "url": "http://nas:5000"},
			}}})
		case "SYNO.Docker.Registry.add":
			regAddCalls++
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	cli := newDSMClient(DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer cli.closeClient()

	m1, err := cli.GetHostMetrics(context.Background())
	if err != nil || m1.CPUCores != 0 {
		t.Fatalf("first GetHostMetrics expected 0 cores, got m1=%+v err=%v", m1, err)
	}
	m2, err := cli.GetHostMetrics(context.Background())
	if err != nil || m2.CPUCores != 4 {
		t.Fatalf("second GetHostMetrics expected retry to succeed with 4 cores, got m2=%+v err=%v", m2, err)
	}

	cli.ensureRegistryRegistered(context.Background(), "https://nas:5000")
	if regAddCalls != 0 {
		t.Fatalf("expected existing http://nas:5000 registry to be reused without duplicate add, regAddCalls=%d", regAddCalls)
	}
}
