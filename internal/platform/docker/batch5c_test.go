package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
	"gopkg.in/yaml.v3"
)

type batch5cReadOnlyTransport struct{}

func (t *batch5cReadOnlyTransport) Mode() transport.Mode { return transport.ModeLocal }
func (t *batch5cReadOnlyTransport) Close() error         { return nil }
func (t *batch5cReadOnlyTransport) DoDocker(context.Context, string) (*http.Response, error) {
	return nil, errors.New("not executable")
}
func (t *batch5cReadOnlyTransport) ReadFile(context.Context, string) ([]byte, error) {
	return nil, errors.New("not found")
}

type batch5cDeleteTransport struct {
	containers     []containerSummary
	inspectByID    map[string]map[string]any
	files          map[string][]byte
	deletedCIDs    []string
	deletedPaths   []string
	deletedVolumes []string
}

func (t *batch5cDeleteTransport) Mode() transport.Mode { return transport.ModeDialStdio }
func (t *batch5cDeleteTransport) Close() error         { return nil }
func (t *batch5cDeleteTransport) DoDocker(ctx context.Context, path string) (*http.Response, error) {
	return t.RequestDocker(ctx, http.MethodGet, path, nil, nil)
}
func (t *batch5cDeleteTransport) ReadFile(_ context.Context, p string) ([]byte, error) {
	if b, ok := t.files[p]; ok {
		return b, nil
	}
	return nil, errors.New("no such file or directory")
}
func (t *batch5cDeleteTransport) WriteFileAtomic(_ context.Context, p string, data []byte, _ string) error {
	if t.files == nil {
		t.files = map[string][]byte{}
	}
	t.files[p] = data
	return nil
}
func (t *batch5cDeleteTransport) ExecComposeService(context.Context, string, []string, []string, string, string, bool) (string, error) {
	return "", nil
}
func (t *batch5cDeleteTransport) ExecComposeProject(context.Context, string, []string, []string, string, bool) (string, error) {
	return "", nil
}
func (t *batch5cDeleteTransport) ExecComposeDown(context.Context, string, []string, []string, string, bool) (string, error) {
	return "", nil
}
func (t *batch5cDeleteTransport) RemoveHostPaths(_ context.Context, paths []string) error {
	t.deletedPaths = append(t.deletedPaths, paths...)
	return nil
}
func (t *batch5cDeleteTransport) RequestDocker(_ context.Context, method, path string, _ io.Reader, _ map[string]string) (*http.Response, error) {
	makeResp := func(status int, body any) *http.Response {
		var raw []byte
		switch v := body.(type) {
		case string:
			raw = []byte(v)
		default:
			raw, _ = json.Marshal(v)
		}
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(bytes.NewReader(raw)),
			Header:     make(http.Header),
		}
	}
	switch {
	case method == http.MethodGet && path == "/containers/json?all=1":
		return makeResp(http.StatusOK, t.containers), nil
	case method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		if raw, ok := t.inspectByID[id]; ok {
			return makeResp(http.StatusOK, raw), nil
		}
		return makeResp(http.StatusNotFound, "no such container"), nil
	case method == http.MethodGet && path == "/networks":
		return makeResp(http.StatusOK, []any{}), nil
	case method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
		id := strings.TrimPrefix(path, "/containers/")
		if idx := strings.Index(id, "?"); idx >= 0 {
			id = id[:idx]
		}
		t.deletedCIDs = append(t.deletedCIDs, id)
		return makeResp(http.StatusNoContent, ""), nil
	case method == http.MethodDelete && strings.HasPrefix(path, "/volumes/"):
		vol := strings.TrimPrefix(path, "/volumes/")
		if idx := strings.Index(vol, "?"); idx >= 0 {
			vol = vol[:idx]
		}
		t.deletedVolumes = append(t.deletedVolumes, vol)
		return makeResp(http.StatusNoContent, ""), nil
	default:
		return makeResp(http.StatusNotFound, "not found"), nil
	}
}

func TestBatch5C_P1_25_DeletePlanSafetyAndBackupSymmetry(t *testing.T) {
	tr := &batch5cDeleteTransport{
		containers: []containerSummary{
			{
				ID:     "cid-main",
				Names:  []string{"/myappprod-web-1"},
				Image:  "nginx:1.27",
				Labels: map[string]string{"com.docker.compose.project": "myappprod", "com.docker.compose.service": "web"},
			},
			{
				ID:     "cid-own-bak",
				Names:  []string{"/myappprod-web-1-dkstore-bak-r-1700000000"},
				Image:  "nginx:1.26",
				Labels: map[string]string{"com.docker.compose.project": "myappprod", "com.docker.compose.service": "web"},
			},
			{
				ID:    "cid-other-bak",
				Names: []string{"/otherapp-dkstore-bak-r-1700000001"},
				Image: "redis:7",
			},
		},
		inspectByID: map[string]map[string]any{
			"cid-main": {
				"Name":   "/myappprod-web-1",
				"Config": map[string]any{"Image": "nginx:1.27", "Labels": map[string]any{"com.docker.compose.project": "myappprod", "com.docker.compose.project.working_dir": "/opt/myapp", "com.docker.compose.project.config_files": "/opt/myapp/compose.yaml", "com.docker.compose.project.environment_file": "/etc/shared/app.env"}},
				"Mounts": []any{
					map[string]any{"Type": "bind", "Source": "/opt/myapp/data", "Destination": "/data", "RW": true},
					map[string]any{"Type": "bind", "Source": "/opt/shared", "Destination": "/shared", "RW": true},
					map[string]any{"Type": "bind", "Source": "/etc/localtime", "Destination": "/etc/localtime", "RW": false},
					map[string]any{"Type": "bind", "Source": "/etc/timezone", "Destination": "/etc/timezone", "RW": false},
				},
			},
			"cid-own-bak": {
				"Name":   "/myappprod-web-1-dkstore-bak-r-1700000000",
				"Config": map[string]any{"Image": "nginx:1.26", "Labels": map[string]any{"com.docker.compose.project": "myappprod"}},
				"Mounts": []any{},
			},
			"cid-other-bak": {
				"Name":   "/otherapp-dkstore-bak-r-1700000001",
				"Config": map[string]any{"Image": "redis:7"},
				"Mounts": []any{
					map[string]any{"Type": "bind", "Source": "/opt/shared", "Destination": "/shared", "RW": true},
				},
			},
		},
		files: map[string][]byte{
			"/opt/myapp/compose.yaml": []byte("services:\n  web:\n    image: nginx:${MISSING_TAG}\n"),
			"/opt/myapp/.env":         []byte("FOO=bar\n"),
			"/etc/shared/app.env":     []byte("SECRET=1\n"),
		},
	}

	ad := New("h1", tr)
	proj := &platform.ProjectInfo{
		Name:        "MyApp.Prod", // tests NormalizeComposeProjectPrefix fallback
		WorkingDir:  "/opt/myapp",
		ConfigFiles: []string{"/opt/myapp/compose.yaml"},
		EnvFiles:    []string{"/etc/shared/app.env"},
	}

	prev, err := ad.PreviewDeleteApp(context.Background(), "MyApp.Prod", platform.SourceCompose, proj)
	if err != nil {
		t.Fatalf("PreviewDeleteApp failed: %v", err)
	}
	// 1. Both main container and own backup container matched
	if len(prev.Containers) != 2 {
		t.Fatalf("expected 2 containers (main + own backup), got %v", prev.Containers)
	}
	// 2. Incomplete variable image nginx:${MISSING_TAG} must be filtered out
	for _, img := range prev.Images {
		if strings.Contains(img, "$") {
			t.Fatalf("expected incomplete variable image to be filtered, got %v", prev.Images)
		}
	}
	// 3. /etc/localtime and /etc/timezone must be skipped; /opt/shared must be protected by cid-other-bak
	var sharedProtected bool
	for _, f := range prev.Files {
		if f.Path == "/etc/localtime" || f.Path == "/etc/timezone" {
			t.Fatalf("timezone path %s must not appear in delete preview", f.Path)
		}
		if f.Path == "/opt/shared" {
			sharedProtected = f.Protected && f.Reason == "referenced_by_containers"
		}
	}
	if !sharedProtected {
		t.Fatalf("expected /opt/shared to be protected by other app's backup container, files=%+v", prev.Files)
	}

	// 4. DeleteApp: select ONLY project_dir:/opt/myapp (uncheck /opt/myapp/data and uncheck external /etc/shared/app.env)
	_, err = ad.DeleteApp(context.Background(), platform.DeleteAppRequest{
		AppName: "MyApp.Prod",
		Source:  platform.SourceCompose,
		Project: proj,
		FileIDs: []string{"project_dir:/opt/myapp"},
	})
	if err != nil {
		t.Fatalf("DeleteApp failed: %v", err)
	}
	// Both main and own backup container must be deleted
	if len(tr.deletedCIDs) != 2 {
		t.Fatalf("expected 2 deleted containers, got %v", tr.deletedCIDs)
	}
	// External /etc/shared/app.env MUST NOT be deleted; /opt/myapp/data MUST NOT be deleted
	for _, dp := range tr.deletedPaths {
		if dp == "/etc/shared/app.env" || dp == "/opt/myapp/data" || dp == "/opt/myapp" {
			t.Fatalf("unexpected deleted path %q when child mount & external env were unchecked (deletedPaths=%v)", dp, tr.deletedPaths)
		}
	}
}

func TestBatch5C_P1_25_StandaloneHexAndBackupMatch(t *testing.T) {
	tr := &batch5cDeleteTransport{
		containers: []containerSummary{
			{ID: "c1", Names: []string{"/a1b2c3d4e5f6_mybox"}, Image: "alpine:3.20"},
			{ID: "c2", Names: []string{"/mybox-dkstore-bak-s-1700000000"}, Image: "alpine:3.19"},
			{ID: "c3", Names: []string{"/112233445566_mybox"}, Image: "alpine:3.20", Labels: map[string]string{"com.docker.compose.project": "otherproj"}},
		},
		inspectByID: map[string]map[string]any{
			"c1": {"Name": "/a1b2c3d4e5f6_mybox", "Config": map[string]any{"Image": "alpine:3.20"}},
			"c2": {"Name": "/mybox-dkstore-bak-s-1700000000", "Config": map[string]any{"Image": "alpine:3.19"}},
			"c3": {"Name": "/112233445566_mybox", "Config": map[string]any{"Image": "alpine:3.20", "Labels": map[string]any{"com.docker.compose.project": "otherproj"}}},
		},
	}
	ad := New("h1", tr)
	prev, err := ad.PreviewDeleteApp(context.Background(), "mybox", platform.SourceStandalone, nil)
	if err != nil {
		t.Fatalf("PreviewDeleteApp standalone failed: %v", err)
	}
	if len(prev.Containers) != 2 {
		t.Fatalf("expected both standalone hex-prefixed and backup containers matched (and compose container skipped), got %v", prev.Containers)
	}
}

func TestBatch5C_P1_26_ComposeRemovalCustomAndExternalVolumesAndWindowsBinds(t *testing.T) {
	// 1. Windows HostConfig.Binds parsing via SplitComposeColonFields
	paths, vols := extractMountsFromRawInspect(map[string]any{
		"HostConfig": map[string]any{
			"Binds": []any{`C:\Users\app\data:/data:ro`, `myvol:/vol:rw`},
		},
	})
	if len(paths) != 1 || paths[0] != "C:/Users/app/data" {
		t.Fatalf("expected Windows bind path C:/Users/app/data, got %v", paths)
	}
	if len(vols) != 1 || vols[0] != "myvol" {
		t.Fatalf("expected volume myvol, got %v", vols)
	}

	// 2. PreviewComposeServiceRemoval with custom name: volume, external volume, override file, and incomplete var image
	tr := &batch5cDeleteTransport{
		files: map[string][]byte{
			"/opt/proj/compose.yaml": []byte(`services:
  web:
    image: nginx:1.27
  oldsvc:
    image: busybox:${UNSET_VER}
    volumes:
      - custom_v:/data
      - ext_v:/ext
volumes:
  custom_v:
    name: my_custom_named_vol
  ext_v:
    external: true
`),
			"/opt/proj/compose.override.yaml": []byte(`services:
  oldsvc:
    volumes:
      - ./extra:/extra
`),
		},
	}
	ad := New("h1", tr)
	prev, err := ad.PreviewComposeServiceRemoval(context.Background(), platform.ComposeRemovalPreviewRequest{
		AppName: "proj",
		Source:  platform.SourceCompose,
		Project: &platform.ProjectInfo{
			Name:        "proj",
			WorkingDir:  "/opt/proj",
			ConfigFiles: []string{"/opt/proj/compose.yaml", "/opt/proj/compose.override.yaml"},
		},
		NewYAML:         "services:\n  web:\n    image: nginx:1.27\n",
		RemovedServices: []string{"oldsvc"},
	})
	if err != nil {
		t.Fatalf("PreviewComposeServiceRemoval failed: %v", err)
	}
	if len(prev.Images) != 0 {
		t.Fatalf("expected incomplete var image busybox:${UNSET_VER} filtered out, got %v", prev.Images)
	}
	var foundCustom, foundExt, foundOverrideBind bool
	for _, f := range prev.Files {
		switch f.Path {
		case "my_custom_named_vol":
			foundCustom = f.Kind == platform.DeleteFileVolume && f.DefaultSelect && !f.Protected
		case "ext_v":
			foundExt = f.Kind == platform.DeleteFileVolume && !f.DefaultSelect && f.Reason == "external_bind"
		case "/opt/proj/extra":
			foundOverrideBind = f.Kind == platform.DeleteFileBindMount
		}
	}
	if !foundCustom || !foundExt || !foundOverrideBind {
		t.Fatalf("unexpected removal preview files: custom=%v ext=%v overrideBind=%v files=%+v", foundCustom, foundExt, foundOverrideBind, prev.Files)
	}
}

func TestBatch5C_P1_27_BuildSelectiveProjectCleanYAML(t *testing.T) {
	origYAML := []byte(`services:
  app:
    image: nginx:1.27
    volumes:
      - data:/data
      - implicit_keep:/keep
volumes:
  data:
  unmounted_sel:
`)
	patched, needsPatch := BuildSelectiveProjectCleanYAML(
		origYAML,
		"MyApp",
		nil,
		[]string{"MyApp_data", "myapp_unmounted_sel"},
	)
	if !needsPatch {
		t.Fatalf("expected needsPatch=true")
	}
	var doc struct {
		Services map[string]struct {
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
		Volumes map[string]struct {
			Name     string `yaml:"name"`
			External bool   `yaml:"external"`
		} `yaml:"volumes"`
	}
	if err := yaml.Unmarshal(patched, &doc); err != nil {
		t.Fatalf("patched YAML invalid: %v\n%s", err, string(patched))
	}
	// 1. Implicit unselected volume must be declared external: true
	if keep, ok := doc.Volumes["implicit_keep"]; !ok || !keep.External {
		t.Fatalf("expected implicit_keep declared with external:true, got %+v\n%s", doc.Volumes, string(patched))
	}
	// 2. Case-unfolded mounted volume MyApp_data must NOT generate duplicate dkstore_vc_0
	// 3. Unmounted top-level volume unmounted_sel must reuse its existing key instead of duplicating
	for k := range doc.Volumes {
		if strings.HasPrefix(k, "dkstore_vc_") {
			t.Fatalf("unexpected duplicate top-level volume key %q in:\n%s", k, string(patched))
		}
	}
	helper, ok := doc.Services["dkstore-volclean-helper"]
	if !ok || len(helper.Volumes) != 1 || !strings.HasPrefix(helper.Volumes[0], "unmounted_sel:") {
		t.Fatalf("expected helper service to mount only unmounted_sel, got %+v\n%s", helper, string(patched))
	}
}

func TestBatch5C_P2_8_DeclaredResourcesAndCleanKeyCollisionAndDeleteError(t *testing.T) {
	// 1. COMPOSE_PROJECT_NAME fallback & ~/ mount skipped
	y := []byte(`services:
  app:
    image: nginx:1.27
    volumes:
      - dbdata:/var/lib/data
      - ~/local:/local
volumes:
  dbdata:
`)
	vols, binds, proj := ParseComposeDeclaredResources(y, "/opt/work", "", map[string]string{"COMPOSE_PROJECT_NAME": "EnvProj"})
	if proj != "EnvProj" {
		t.Fatalf("expected project name EnvProj from COMPOSE_PROJECT_NAME, got %q", proj)
	}
	if len(vols) != 1 || vols[0].VolumeName != "envproj_dbdata" {
		t.Fatalf("expected envproj_dbdata, got %+v", vols)
	}
	if len(binds) != 0 {
		t.Fatalf("expected ~/local bind mount to be skipped rather than joined with workDir, got %+v", binds)
	}

	// 2. BuildVolumeCleanYAML fallback key collision avoidance
	cleanYAML := BuildVolumeCleanYAML("scratch", false, []VolumeCleanSpec{
		{Key: "v1", VolumeName: "vol_a"},
		{Key: "", VolumeName: "vol_b"},
	})
	var parsed struct {
		Volumes map[string]any `yaml:"volumes"`
	}
	if err := yaml.Unmarshal([]byte(cleanYAML), &parsed); err != nil {
		t.Fatalf("BuildVolumeCleanYAML produced invalid YAML: %v\n%s", err, cleanYAML)
	}
	if len(parsed.Volumes) != 2 {
		t.Fatalf("expected 2 distinct volume keys without collision, got %+v\n%s", parsed.Volumes, cleanYAML)
	}

	// 3. DeleteApp on non-executable transport returns MsgDeleteUnsupported EngineError (not capability_unsupported UpdateError)
	ad := New("h1", &batch5cReadOnlyTransport{})
	_, err := ad.DeleteApp(context.Background(), platform.DeleteAppRequest{
		AppName: "demo",
		Source:  platform.SourceStandalone,
	})
	var ee *i18n.EngineError
	if !errors.As(err, &ee) || ee.Key != i18n.MsgDeleteUnsupported {
		t.Fatalf("expected EngineError(MsgDeleteUnsupported), got %T: %v", err, err)
	}
	var ue *platform.UpdateError
	if errors.As(err, &ue) {
		t.Fatalf("must not return UpdateError(capability_unsupported) for DeleteApp, got %+v", ue)
	}
}
