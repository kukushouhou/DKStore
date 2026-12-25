package synology

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
)

func TestBatch6C_P1_36_CheckHostPortsAndDirsFailClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": false, "error": map[string]any{"code": 105}})
		case "SYNO.FileStation.List.list_share":
			write(map[string]any{"success": false, "error": map[string]any{"code": 105}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	if _, err := ad.CheckHostPorts(context.Background(), []platform.PortBinding{{HostPort: "8080", Protocol: "tcp"}}, nil); err == nil {
		t.Fatalf("expected CheckHostPorts to fail closed on ListContainers error")
	}
	if items, err := ad.CheckHostDirs(context.Background(), []string{"/volume1/docker/app"}); err != nil || len(items) != 0 {
		t.Fatalf("expected CheckHostDirs to degrade gracefully on listSharedFolders error, got items=%v err=%v", items, err)
	}
}

func TestBatch6C_P1_34_And_P1_35_SnapshotHexDedupAndNormalizedNameConflict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.FileStation.List.list_share":
			write(map[string]any{"success": true, "data": map[string]any{"shares": []any{
				map[string]any{"name": "docker", "path": "/docker", "additional": map[string]any{"real_path": "/volume1/docker"}},
			}}})
		case "SYNO.Docker.Project.list":
			write(map[string]any{"success": true, "data": map[string]any{
				"p1": map[string]any{"id": "p1", "name": "myappprod", "path": "/volume1/docker/myapp"},
			}})
		case "SYNO.Docker.Project.get":
			write(map[string]any{"success": true, "data": map[string]any{
				"id": "p1", "name": "myappprod", "path": "/volume1/docker/myapp",
				"containers": []any{
					map[string]any{"Id": "cid-1", "Name": "/myappprod-web-1"},
				},
			}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{
				// Container list returns recreated <12hex>_ prefix name for the same project container
				map[string]any{"id": "cid-1", "name": "a1b2c3d4e5f6_myappprod-web-1"},
			}}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	// 1. Snapshot must deduplicate <12hex>_ project container out of snap.standalone
	snap, err := ad.fetchDSMWorkloadSnapshotStrict(context.Background())
	if err != nil {
		t.Fatalf("fetchDSMWorkloadSnapshotStrict failed: %v", err)
	}
	if len(snap.standalone) != 0 {
		t.Fatalf("expected 0 standalone containers after hex-prefix dedup, got %+v", snap.standalone)
	}

	// 2. CreateComposeProject rejects normalized name collision with MsgCreateNameExists (not external_conflict)
	_, err = ad.CreateComposeProject(context.Background(), platform.CreateProjectRequest{
		ProjectName: "MyApp.Prod",
		ComposePath: "/volume1/docker/newapp",
		Content:     "services:\n  web:\n    image: nginx:1.27\n",
	}, nil)
	var ee *i18n.EngineError
	if !errors.As(err, &ee) || ee.Key != i18n.MsgCreateNameExists {
		t.Fatalf("expected EngineError(MsgCreateNameExists), got %T: %v", err, err)
	}
}

func TestBatch6C_P1_37_ExternalRefsUpdatingVsOtherStoppedAndKeepDirNoOverwrite(t *testing.T) {
	var sh dsmShareEntry
	sh.Name = "docker"
	sh.Path = "/docker"
	sh.Additional.RealPath = "/volume1/docker"
	shares := []dsmShareEntry{sh}
	snap := dsmWorkloadSnapshot{
		projects: []dsmProjectWithDetail{
			{
				summary: dsmProject{ID: "p-cur", Name: "curproj", Path: "/volume1/docker/curproj"},
				detail: &dsmProjectDetail{
					ID: "p-cur", Name: "curproj", Path: "/volume1/docker/curproj",
					Content: "services:\n  keep:\n    image: nginx:1.27\n    volumes:\n      - ./keep:/keep\n  rem:\n    image: redis:7\n    volumes:\n      - ./rem:/rem\n",
					Containers: []dsmContainerDetailed{
						{
							ID: "c-keep", Name: "/curproj-keep-1",
							Mounts: []struct {
								Type        string `json:"Type"`
								Name        string `json:"Name"`
								Source      string `json:"Source"`
								Destination string `json:"Destination"`
								RW          *bool  `json:"RW"`
							}{{Type: "bind", Source: "/volume1/docker/curproj/keep", Destination: "/keep"}},
						},
						{
							ID: "c-rem", Name: "/curproj-rem-1",
							Mounts: []struct {
								Type        string `json:"Type"`
								Name        string `json:"Name"`
								Source      string `json:"Source"`
								Destination string `json:"Destination"`
								RW          *bool  `json:"RW"`
							}{{Type: "bind", Source: "/volume1/docker/curproj/rem", Destination: "/rem"}},
						},
					},
				},
			},
			{
				// Stopped project with NO containers, only YAML referencing /volume1/docker/shared-by-stopped
				summary: dsmProject{ID: "p-stopped", Name: "stoppedproj", Path: "/volume1/docker/stoppedproj"},
				detail: &dsmProjectDetail{
					ID: "p-stopped", Name: "stoppedproj", Path: "/volume1/docker/stoppedproj",
					Content: "services:\n  app:\n    image: alpine:3.20\n    volumes:\n      - /volume1/docker/shared-by-stopped:/data\n",
				},
			},
		},
	}

	ad := New("h-nas", nil, DSMConfig{URL: "http://127.0.0.1:5000", Username: "admin", Secret: "pass"})
	defer ad.Close()

	refs := ad.collectDSMExternalMountRefsFromSnapshot(
		context.Background(),
		shares,
		snap,
		"p-cur",
		"curproj",
		false, // service removal (NOT whole project delete)
		map[string]bool{"curproj-rem-1": true},
	)
	var sawCurProjDir, sawStoppedShared bool
	for _, r := range refs {
		for _, hp := range r.HostPaths {
			if hp == "/volume1/docker/curproj" {
				sawCurProjDir = true
			}
			if hp == "/volume1/docker/shared-by-stopped" {
				sawStoppedShared = true
			}
		}
	}
	if sawCurProjDir {
		t.Fatalf("updating project's own root dir must NOT be added to refs (would lock all sub-mounts): %+v", refs)
	}
	if !sawStoppedShared {
		t.Fatalf("other stopped project's YAML bind mount must STILL be protected when skipContainers is non-empty: %+v", refs)
	}

	// 2. DeleteApp keeping project_dir while deleting only 1 of 2 volumes must NOT overwrite compose.yaml via Project.update
	var projectUpdateCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.FormValue("api") + "." + r.FormValue("method") {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "s1"}})
		case "SYNO.FileStation.List.list_share":
			write(map[string]any{"success": true, "data": map[string]any{"shares": []any{
				map[string]any{"name": "docker", "path": "/docker", "additional": map[string]any{"real_path": "/volume1/docker"}},
			}}})
		case "SYNO.Docker.Project.list":
			write(map[string]any{"success": true, "data": map[string]any{
				"p1": map[string]any{"id": "p1", "name": "demo", "path": "/volume1/docker/demo"},
			}})
		case "SYNO.Docker.Project.get":
			write(map[string]any{"success": true, "data": map[string]any{
				"id": "p1", "name": "demo", "path": "/volume1/docker/demo",
				"content": "services:\n  app:\n    image: nginx:1.27\n    volumes:\n      - v1:/v1\n      - v2:/v2\nvolumes:\n  v1:\n  v2:\n",
			}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{}}})
		case "SYNO.Docker.Project.update":
			projectUpdateCalls++
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	adDel := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer adDel.Close()

	_, err := adDel.DeleteApp(context.Background(), platform.DeleteAppRequest{
		AppName: "demo",
		Source:  platform.SourceDSMProject,
		Project: &platform.ProjectInfo{Name: "demo", DSMProjectID: "p1"},
		FileIDs: []string{"volume:demo_v1"}, // keep project_dir and keep demo_v2
	})
	if err != nil {
		t.Fatalf("DeleteApp failed: %v", err)
	}
	if projectUpdateCalls != 0 {
		t.Fatalf("DeleteApp must NOT call SYNO.Docker.Project.update to overwrite compose.yaml when project_dir is kept, calls=%d", projectUpdateCalls)
	}
}
