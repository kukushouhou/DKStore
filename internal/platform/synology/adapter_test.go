package synology

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kukushouhou/DKStore/internal/platform"
)

func TestParseSynoWebAPIProjects(t *testing.T) {
	raw := []byte(`[Line 295] Exec WebAPI:  api=SYNO.Docker.Project, version=1, method=list, param={}, runner=SYSTEM_ADMIN
{
   "data" : {
      "1f475e1a-9480-4d09-8fc2-a96af7f0a4ac" : {
         "containerIds" : [ "e0df1931b3d7f2fd9f09f3460d55e1fb49a01b785f3ddbd518e0d8170ecbe5a9" ],
         "id" : "1f475e1a-9480-4d09-8fc2-a96af7f0a4ac",
         "is_package" : false,
         "name" : "card-bill-assistant",
         "path" : "/volume1/docker/card-bill-assistant",
         "share_path" : "/docker/card-bill-assistant",
         "status" : "RUNNING"
      },
      "ec47b6ca-bc2e-42d1-b9db-09c332166025" : {
         "id" : "ec47b6ca-bc2e-42d1-b9db-09c332166025",
         "is_package" : true,
         "name" : "baiduapp",
         "path" : "/var/packages/baiduapp/target/app",
         "status" : "RUNNING"
      }
   },
   "success" : true
}`)
	projs, err := parseSynoWebAPIProjects(raw)
	if err != nil {
		t.Fatalf("parseSynoWebAPIProjects failed: %v", err)
	}
	if len(projs) != 2 {
		t.Fatalf("expected 2 projects, got %d", len(projs))
	}
}

func TestListAppsViaDSMAPI_NormalizesRepoTagAndImageIDDigest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
		case "SYNO.Docker.Project.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"proj-1": map[string]any{"id": "proj-1", "name": "iot", "path": "/volume1/docker/iot", "status": "RUNNING"},
				},
			})
		case "SYNO.Docker.Project.get":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"id":      "proj-1",
					"name":    "iot",
					"path":    "/volume1/docker/iot",
					"content": "services:\n  mosquitto:\n    image: eclipse-mosquitto:2\n",
					"containers": []map[string]any{
						{
							"Id":    "c1",
							"Name":  "/iot-mosquitto-1",
							"Image": "sha256:imgid111",
							"State": map[string]any{"Status": "running"},
							"Config": map[string]any{
								"Image":  "eclipse-mosquitto:2",
								"Labels": map[string]string{"com.docker.compose.service": "mosquitto"},
							},
						},
					},
				},
			})
		case "SYNO.Docker.Container.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"containers": []map[string]any{
						{"id": "c2", "name": "iptv", "image": "guovern/iptv-api", "ImageID": "sha256:imgid222", "status": "running"},
						{"id": "c3", "name": "customid", "image": "myalias:tagx", "ImageID": "sha256:imgid333", "status": "running"},
					},
				},
			})
		case "SYNO.Docker.Image.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"images": []map[string]any{
						{"id": "sha256:imgid111", "repository": "library/eclipse-mosquitto", "tags": []string{"2"}, "digest": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
						{"id": "sha256:imgid222", "repository": "docker.io/guovern/iptv-api", "tags": []string{"latest"}, "digest": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
						{"id": "imgid333", "repository": "realrepo/app", "tags": []string{"1.0"}, "digest": "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},
					},
				},
			})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{
		URL:      srv.URL,
		Username: "admin",
		Secret:   "pass",
	})
	defer ad.Close()

	apps, err := ad.ListApps(t.Context())
	if err != nil {
		t.Fatalf("ListApps: %v", err)
	}
	byName := make(map[string][]string)
	for _, a := range apps {
		for _, s := range a.Services {
			byName[s.Name] = s.RepoDigests
		}
	}
	if len(byName["mosquitto"]) == 0 || !strings.Contains(byName["mosquitto"][0], "sha256:aaaa") {
		t.Fatalf("expected eclipse-mosquitto:2 to match library/eclipse-mosquitto:2 digest, got %v", byName["mosquitto"])
	}
	if len(byName["iptv"]) == 0 || !strings.Contains(byName["iptv"][0], "sha256:bbbb") {
		t.Fatalf("expected guovern/iptv-api (implicit :latest) to match digest, got %v", byName["iptv"])
	}
	if len(byName["customid"]) == 0 || !strings.Contains(byName["customid"][0], "sha256:cccc") {
		t.Fatalf("expected container matched via ImageID fallback to get digest, got %v", byName["customid"])
	}
}

func TestDSMProjectComposeReadAndUpdateRollback(t *testing.T) {
	origYAML := "services:\n  web:\n    image: ghcr.io/org/web:1.26.0\n"
	curContent := origYAML
	failBuild := true
	pullStartCalled := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
		case "SYNO.Docker.Project.get":
			write(map[string]any{"success": true, "data": map[string]any{"id": "p1", "name": "webstack", "path": "/volume1/docker/webstack", "content": curContent}})
		case "SYNO.Docker.Image.pull_start":
			pullStartCalled = true
			write(map[string]any{"success": false, "error": map[string]any{"code": 1202}})
		case "SYNO.Docker.Project.update":
			_ = json.Unmarshal([]byte(r.FormValue("content")), &curContent)
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Project.build_stream", "SYNO.Docker.Project.build":
			if failBuild && strings.Contains(curContent, "1.27.3") {
				write(map[string]any{"success": false, "error": map[string]any{"code": 500}})
				return
			}
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	proj := &platform.ProjectInfo{Name: "webstack", DSMProjectID: "p1"}
	gotYAML, err := ad.GetProjectCompose(t.Context(), proj)
	if err != nil || gotYAML != origYAML {
		t.Fatalf("GetProjectCompose got=%q err=%v", gotYAML, err)
	}

	newYAML := "services:\n  web:\n    image: ghcr.io/org/web:1.27.3\n"
	if err := ad.UpdateProjectCompose(t.Context(), "webstack", proj, newYAML, nil); err == nil {
		t.Fatal("expected build failure")
	}
	if curContent != origYAML {
		t.Fatalf("expected restoreProjectYAML to restore origYAML, got:\n%s", curContent)
	}
	if pullStartCalled {
		t.Fatal("UpdateProjectCompose on DSM Project must stream build_stream directly without failing on pull_start 1202")
	}
}

func TestDSMStandaloneConfigReadAndUpdateWithBackupRestore(t *testing.T) {
	curProfile := map[string]any{
		"name":  "myapp",
		"image": "ghcr.io/org/myapp:1.0.0",
		"env_variables": []any{
			map[string]any{"key": "TZ", "value": "Asia/Shanghai"},
		},
		"port_bindings": []any{
			map[string]any{"container_port": 8080, "host_port": 18080, "type": "tcp"},
		},
		"volume_bindings": []any{
			map[string]any{"host_volume_file": "/docker/myapp", "mount_point": "/data", "type": "rw"},
		},
	}
	curImgID := "sha256:old1"
	failCreateNew := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{
				"containers": []any{map[string]any{
					"id": "c-standalone", "name": "myapp", "Image": curProfile["image"], "ImageID": curImgID,
					"status": "running", "State": map[string]any{"Running": true, "Status": "running"},
				}},
			}})
		case "SYNO.Docker.Container.get":
			write(map[string]any{"success": true, "data": map[string]any{
				"profile": curProfile,
				"details": map[string]any{"State": map[string]any{"Running": true}},
			}})
		case "SYNO.Docker.Image.pull_start":
			write(map[string]any{"success": true, "data": map[string]any{"task_id": ""}})
		case "SYNO.Docker.Image.list":
			write(map[string]any{"success": true, "data": map[string]any{
				"images": []any{map[string]any{"id": "sha256:new2", "repository": "org/myapp", "tags": []string{"1.1.0"}}},
			}})
		case "SYNO.Docker.Container.stop", "SYNO.Docker.Container.delete":
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Container.create":
			var p map[string]any
			_ = json.Unmarshal([]byte(r.FormValue("profile")), &p)
			if failCreateNew && p["image"] == "ghcr.io/org/myapp:1.1.0" {
				write(map[string]any{"success": false, "error": map[string]any{"code": 1300}})
				return
			}
			curProfile = p
			if p["image"] == "ghcr.io/org/myapp:1.1.0" {
				curImgID = "sha256:new2"
			} else {
				curImgID = "sha256:old1"
			}
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	cfg, err := ad.GetStandaloneConfig(t.Context(), "myapp", "main")
	if err != nil {
		t.Fatalf("GetStandaloneConfig failed: %v", err)
	}
	if !cfg.Editable || len(cfg.Env) != 1 || cfg.Env[0].Key != "TZ" || len(cfg.Ports) != 1 || cfg.Ports[0].HostPort != "18080" || len(cfg.Volumes) != 1 {
		t.Fatalf("unexpected standalone config: %+v", cfg)
	}

	// 1. Test failure restores original profile
	failCreateNew = true
	_, err = ad.UpdateStandaloneConfig(t.Context(), platform.StandaloneUpdateRequest{
		AppName:        "myapp",
		ServiceName:    "main",
		OldImageRef:    "ghcr.io/org/myapp:1.0.0",
		TargetImageRef: "ghcr.io/org/myapp:1.1.0",
		Env:            []platform.EnvVar{{Key: "TZ", Value: "UTC"}},
		Ports:          []platform.PortBinding{{HostPort: "28080", ContainerPort: "8080", Protocol: "tcp"}},
	}, nil)
	if err == nil || curProfile["image"] != "ghcr.io/org/myapp:1.0.0" {
		t.Fatalf("expected failure and backup restore, got err=%v profile=%v", err, curProfile)
	}

	// 2. Test success updates image, env, and ports
	failCreateNew = false
	res, err := ad.UpdateStandaloneConfig(t.Context(), platform.StandaloneUpdateRequest{
		AppName:        "myapp",
		ServiceName:    "main",
		OldImageRef:    "ghcr.io/org/myapp:1.0.0",
		TargetImageRef: "ghcr.io/org/myapp:1.1.0",
		Env:            []platform.EnvVar{{Key: "TZ", Value: "UTC"}, {Key: "NEW_FLAG", Value: "1"}},
		Ports:          []platform.PortBinding{{HostPort: "28080", ContainerPort: "8080", Protocol: "tcp"}},
	}, nil)
	if err != nil || res.NewImageID != "sha256:new2" {
		t.Fatalf("UpdateStandaloneConfig failed: res=%+v err=%v", res, err)
	}
	cfgAfter, _ := ad.GetStandaloneConfig(t.Context(), "myapp", "main")
	if len(cfgAfter.Env) != 2 || cfgAfter.Ports[0].HostPort != "28080" {
		t.Fatalf("expected updated env and ports, got %+v", cfgAfter)
	}
}

func TestListRuntimeAppsViaDSMAPI_FastModeSkipsStatsAndProjectGet(t *testing.T) {
	var projGetHits, statsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-rt"}})
		case "SYNO.Docker.Project.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"p1": map[string]any{
						"id":           "p1",
						"name":         "immich",
						"path":         "/volume1/docker/immich",
						"status":       "RUNNING",
						"containerIds": []string{"cid1111111111111", "cid2222222222222"},
					},
				},
			})
		case "SYNO.Docker.Project.get":
			projGetHits.Add(1)
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"containers": []map[string]any{
						{
							"id":     "cid1111111111111",
							"name":   "immich-server",
							"Image":  "ghcr.io/immich-app/immich-server:release",
							"status": "running",
							"Labels": map[string]string{"com.docker.compose.project": "immich", "com.docker.compose.service": "immich-server"},
							"State":  map[string]any{"Running": true, "Status": "running"},
						},
						{
							"id":     "cid2222222222222",
							"name":   "immich-redis",
							"Image":  "redis:7-alpine",
							"status": "running",
							"Labels": map[string]string{"com.docker.compose.project": "immich", "com.docker.compose.service": "redis"},
							"State":  map[string]any{"Running": true, "Status": "running"},
						},
					},
				},
			})
		case "SYNO.Docker.Container.stats":
			hit := statsHits.Add(1)
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"immich-server": map[string]any{
						"cpu_stats": map[string]any{
							"cpu_usage":        map[string]any{"total_usage": uint64(hit) * 40_000_000},
							"system_cpu_usage": uint64(hit) * 1_000_000_000,
							"online_cpus":      2,
						},
						"memory_stats": map[string]any{"usage": uint64(128 * 1024 * 1024), "limit": uint64(2048 * 1024 * 1024)},
					},
				},
			})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	// Fast mode (withStats=false): 0 stats hits, 0 Project.get hits!
	fast, err := ad.ListRuntimeAppsWithOptions(t.Context(), false)
	if err != nil || len(fast) != 1 || len(fast[0].Containers) != 2 {
		t.Fatalf("unexpected fast result: len=%d err=%v", len(fast), err)
	}
	if fast[0].StatsReady || statsHits.Load() != 0 || projGetHits.Load() != 0 {
		t.Fatalf("expected 0 statsHits & 0 projGetHits, got stats=%d projGet=%d", statsHits.Load(), projGetHits.Load())
	}

	// Full stats mode: populates stats without N+1 Project.get, and warm call uses only 1 stats RPC
	full1, err := ad.ListRuntimeAppsWithOptions(t.Context(), true)
	if err != nil || !full1[0].StatsReady || full1[0].CPUPercent <= 0 || projGetHits.Load() != 0 {
		t.Fatalf("unexpected full1: %+v projGet=%d err=%v", full1, projGetHits.Load(), err)
	}
	hitsAfterCold := statsHits.Load()
	full2, err := ad.ListRuntimeAppsWithOptions(t.Context(), true)
	if err != nil || statsHits.Load() != hitsAfterCold+1 || full2[0].CPUPercent <= 0 {
		t.Fatalf("expected warm call to do only 1 stats RPC, before=%d after=%d cpu=%v err=%v", hitsAfterCold, statsHits.Load(), full2[0].CPUPercent, err)
	}
}

func TestDSMProjectCompose_RejectsUnconfirmedServiceRemovalAndCleansWhenConfirmed(t *testing.T) {
	origYAML := "services:\n  web:\n    image: nginx:1.26.0\n  db:\n    image: postgres:16-alpine\n"
	curContent := origYAML
	var updateCalled, buildCalled bool
	var stoppedContainers, deletedContainers []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
		case "SYNO.Docker.Project.get":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"id":      "p1",
					"name":    "webstack",
					"path":    "/volume1/docker/webstack",
					"content": curContent,
					"containers": []any{
						map[string]any{
							"Id":     "c-db",
							"Name":   "/webstack-db-1",
							"Config": map[string]any{"Image": "postgres:16-alpine", "Labels": map[string]string{"com.docker.compose.service": "db"}},
							"State":  map[string]any{"Running": true, "Status": "running"},
						},
					},
				},
			})
		case "SYNO.Docker.Container.list":
			write(map[string]any{"success": true, "data": map[string]any{"containers": []any{}}})
		case "SYNO.Docker.Project.update":
			updateCalled = true
			_ = json.Unmarshal([]byte(r.FormValue("content")), &curContent)
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Project.build_stream", "SYNO.Docker.Project.build":
			buildCalled = true
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Container.stop":
			var n string
			_ = json.Unmarshal([]byte(r.FormValue("name")), &n)
			stoppedContainers = append(stoppedContainers, n)
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Container.delete":
			var n string
			_ = json.Unmarshal([]byte(r.FormValue("name")), &n)
			deletedContainers = append(deletedContainers, n)
			write(map[string]any{"success": true, "data": map[string]any{}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	proj := &platform.ProjectInfo{Name: "webstack", DSMProjectID: "p1"}
	omittedDB := "services:\n  web:\n    image: nginx:1.27.3\n"

	// 1. 未确认移除时必须拦截，不得发起 SYNO.Docker.Project update / build_stream
	err := ad.UpdateProjectCompose(t.Context(), "webstack", proj, omittedDB, nil)
	var csrErr *platform.ComposeServicesRemovedError
	if !errors.As(err, &csrErr) || len(csrErr.RemovedServices) != 1 || csrErr.RemovedServices[0] != "db" {
		t.Fatalf("expected ComposeServicesRemovedError for db, got %v", err)
	}
	if updateCalled || buildCalled {
		t.Fatalf("DSM WebAPI update/build_stream must NOT be called before confirmation (update=%v build=%v)", updateCalled, buildCalled)
	}

	// 2. 确认后允许更新，并对残留旧服务容器执行确定性停止与删除
	if err := ad.UpdateProjectComposeWithOptions(t.Context(), "webstack", proj, omittedDB, platform.ComposeUpdateOptions{
		ConfirmRemoveServices: true,
	}, nil); err != nil {
		t.Fatalf("confirmed DSM compose update failed: %v", err)
	}
	if !updateCalled || !buildCalled {
		t.Fatalf("expected update & build_stream after confirmation")
	}
	if len(stoppedContainers) != 1 || stoppedContainers[0] != "webstack-db-1" || len(deletedContainers) != 1 || deletedContainers[0] != "webstack-db-1" {
		t.Fatalf("expected leftover db container to be stopped & deleted, got stopped=%v deleted=%v", stoppedContainers, deletedContainers)
	}
}

func TestExtractDSMDockerVersion(t *testing.T) {
	cases := map[string]string{
		"24.0.2-1535":                         "24.0.2",
		"20.10.23-1437":                       "20.10.23",
		"20.10.3-1308":                        "20.10.3",
		"Docker version 24.0.2, build 65301c": "24.0.2",
		"v20.10.6":                            "20.10.6",
		"":                                    "",
		"Container Manager (DSM WebAPI)":      "",
	}
	for in, want := range cases {
		if got := extractDSMDockerVersion(in); got != want {
			t.Fatalf("extractDSMDockerVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProbeDSMWebAPI_ExtractsRealDockerVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-probe"}})
		case "SYNO.DSM.Info.getinfo":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"model":          "DS920+",
					"version_string": "DSM 7.2.2-72806",
					"cpu_vendor":     "INTEL",
				},
			})
		case "SYNO.Docker.Project.list":
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Core.Package.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"packages": []map[string]any{
						{"id": "AudioStation", "version": "7.1.0-3905"},
						{"id": "ContainerManager", "version": "24.0.2-1535"},
					},
				},
			})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	info, err := ad.Probe(t.Context())
	if err != nil {
		t.Fatalf("Probe failed: %v", err)
	}
	if info.DockerVersion != "24.0.2" {
		t.Fatalf("expected DockerVersion=24.0.2, got %q", info.DockerVersion)
	}
	if info.PlatformVersion != "DSM 7.2.2-72806 (DS920+)" {
		t.Fatalf("unexpected PlatformVersion: %q", info.PlatformVersion)
	}
}

func TestListRuntimeAppsWithOptions_ExtractsUnhealthyDetailsAcrossDSMBranches(t *testing.T) {
	longTail := strings.Repeat("x", 300)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		method := r.FormValue("method")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-rt"}})
		case "SYNO.Docker.Project.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"proj-1": map[string]any{
						"id":     "proj-1",
						"name":   "lvyou-production",
						"path":   "/volume1/docker/lvyou-production",
						"status": "RUNNING",
					},
				},
			})
		case "SYNO.Docker.Project.get":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"id":   "proj-1",
					"name": "lvyou-production",
					"path": "/volume1/docker/lvyou-production",
					"containers": []map[string]any{
						{
							"Id":   "cid-proj-app-123456",
							"Name": "/lvyou-production-app",
							"Config": map[string]any{
								"Image":  "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1",
								"Labels": map[string]string{"com.docker.compose.service": "app"},
							},
							// Project.get returns only Status without Log, testing fallback from Container.list
							"State": map[string]any{
								"Status":  "running",
								"Running": true,
								"Health":  map[string]any{"Status": "unhealthy"},
							},
						},
					},
				},
			})
		case "SYNO.Docker.Container.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"containers": []map[string]any{
						{
							"id":        "cid-proj-app-123456",
							"name":      "lvyou-production-app",
							"image":     "ghcr.io/kukushouhou/lvyou-device-manager:0.1.1",
							"status":    "running",
							"up_status": "Up 4 minutes (unhealthy)",
							"State": map[string]any{
								"Status":  "running",
								"Running": true,
								"Health": map[string]any{
									"Status":        "unhealthy",
									"FailingStreak": 5,
									"Log": []map[string]any{
										{"ExitCode": 1, "Output": "connect ECONNREFUSED 127.0.0.1:13081\n" + longTail},
									},
								},
							},
						},
						{
							"id":        "cid-standalone-999999",
							"name":      "mqtt-edge",
							"image":     "eclipse-mosquitto:2",
							"status":    "running",
							"up_status": "Up 2 minutes (unhealthy)",
							"State": map[string]any{
								"Status":  "running",
								"Running": true,
								"Health": map[string]any{
									"Status":        "unhealthy",
									"FailingStreak": 3,
									"Log": []map[string]any{
										{"ExitCode": 7, "Output": "  "},
									},
								},
							},
						},
					},
				},
			})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	trees, err := ad.ListRuntimeAppsWithOptions(t.Context(), false)
	if err != nil || len(trees) != 2 {
		t.Fatalf("ListRuntimeAppsWithOptions failed: len=%d err=%v", len(trees), err)
	}

	byKey := make(map[string]platform.ContainerRuntimeStat)
	for _, tr := range trees {
		byKey[tr.Name] = tr.Containers[0]
	}

	projCtr := byKey["lvyou-production"]
	if projCtr.Health != "unhealthy" || projCtr.HealthFailingStreak != 5 || projCtr.HealthExitCode == nil || *projCtr.HealthExitCode != 1 {
		t.Fatalf("unexpected project unhealthy fields: %+v", projCtr)
	}
	if !strings.HasPrefix(projCtr.HealthLog, "connect ECONNREFUSED 127.0.0.1:13081 ") || !strings.HasSuffix(projCtr.HealthLog, "…") {
		t.Fatalf("expected sanitized & truncated HealthLog, got %q", projCtr.HealthLog)
	}
	if len([]rune(projCtr.HealthLog)) != 241 {
		t.Fatalf("expected 240 runes + ellipsis (241), got %d", len([]rune(projCtr.HealthLog)))
	}

	stdCtr := byKey["mqtt-edge"]
	if stdCtr.Health != "unhealthy" || stdCtr.HealthFailingStreak != 3 || stdCtr.HealthExitCode == nil || *stdCtr.HealthExitCode != 7 || stdCtr.HealthLog != "" {
		t.Fatalf("unexpected standalone unhealthy fields: %+v", stdCtr)
	}
}

func TestDSMProjectUpdateGracefulStopBeforeBuildAndRollback(t *testing.T) {
	t.Run("prepull_succeeds_stops_container_after_yaml_update_and_before_build", func(t *testing.T) {
		curYAML := "services:\n  comfy-gate:\n    image: ghcr.io/org/comfy:0.7.7\n"
		curImgID := "sha256:old077"
		pulled := false
		var order []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			apiName := r.FormValue("api")
			method := r.FormValue("method")
			write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
			switch apiName + "." + method {
			case "SYNO.API.Auth.login":
				write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
			case "SYNO.Docker.Image.list":
				imgs := []any{
					map[string]any{"id": "sha256:old077", "repository": "ghcr.io/org/comfy", "tags": []string{"0.7.7"}},
				}
				if pulled {
					imgs = append(imgs, map[string]any{"id": "sha256:new080", "repository": "ghcr.io/org/comfy", "tags": []string{"0.8.0"}})
				}
				write(map[string]any{"success": true, "data": map[string]any{"images": imgs}})
			case "SYNO.Docker.Image.pull_start":
				order = append(order, "pull")
				pulled = true
				write(map[string]any{"success": true, "data": map[string]any{"task_id": ""}})
			case "SYNO.Docker.Project.get":
				write(map[string]any{"success": true, "data": map[string]any{
					"id": "p1", "name": "comfy-colab-kit", "path": "/volume1/docker/comfy-colab-kit", "content": curYAML,
					"containers": []any{map[string]any{
						"Id": "c1", "Name": "/comfy-colab-kit", "Image": curImgID,
						"Config": map[string]any{"Image": "ghcr.io/org/comfy:0.7.7", "Labels": map[string]string{"com.docker.compose.service": "comfy-gate"}},
						"State":  map[string]any{"Status": "running", "Running": true},
					}},
				}})
			case "SYNO.Docker.Project.update":
				order = append(order, "update")
				_ = json.Unmarshal([]byte(r.FormValue("content")), &curYAML)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Container.stop":
				var name string
				_ = json.Unmarshal([]byte(r.FormValue("name")), &name)
				order = append(order, "stop:"+name)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Project.build_stream":
				order = append(order, "build_stream")
				curImgID = "sha256:new080"
				_, _ = w.Write([]byte("Container comfy-colab-kit Started\n"))
			default:
				write(map[string]any{"success": true, "data": map[string]any{}})
			}
		}))
		defer srv.Close()

		ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
		defer ad.Close()

		res, err := ad.UpdateService(t.Context(), platform.UpdateRequest{
			AppName:        "comfy-colab-kit",
			ServiceName:    "comfy-gate",
			Source:         platform.SourceDSMProject,
			Project:        &platform.ProjectInfo{Name: "comfy-colab-kit", DSMProjectID: "p1"},
			OldImageRef:    "ghcr.io/org/comfy:0.7.7",
			TargetImageRef: "ghcr.io/org/comfy:0.8.0",
		}, nil)
		if err != nil {
			t.Fatalf("UpdateService failed: %v", err)
		}
		if res.NewImageID != "sha256:new080" {
			t.Fatalf("expected NewImageID=sha256:new080, got %s", res.NewImageID)
		}
		want := "pull,update,stop:comfy-colab-kit,build_stream"
		if got := strings.Join(order, ","); got != want {
			t.Fatalf("call order = %q, want %q", got, want)
		}
	})

	t.Run("prepull_dsm_error_skips_early_stop_and_delegates_to_build_stream", func(t *testing.T) {
		curYAML := "services:\n  comfy-gate:\n    image: custom.reg.local/org/comfy:0.7.7\n"
		curImgID := "sha256:old077"
		stopCalled := false

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			apiName := r.FormValue("api")
			method := r.FormValue("method")
			write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
			switch apiName + "." + method {
			case "SYNO.API.Auth.login":
				write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
			case "SYNO.Docker.Image.list":
				write(map[string]any{"success": true, "data": map[string]any{"images": []any{
					map[string]any{"id": curImgID, "repository": "custom.reg.local/org/comfy", "tags": []string{"0.8.0"}},
				}}})
			case "SYNO.Docker.Image.pull_start":
				write(map[string]any{"success": false, "error": map[string]any{"code": 1202}})
			case "SYNO.Docker.Project.get":
				write(map[string]any{"success": true, "data": map[string]any{
					"id": "p1", "name": "comfy-colab-kit", "path": "/volume1/docker/comfy-colab-kit", "content": curYAML,
					"containers": []any{map[string]any{
						"Id": "c1", "Name": "/comfy-colab-kit", "Image": curImgID,
						"Config": map[string]any{"Image": "custom.reg.local/org/comfy:0.7.7", "Labels": map[string]string{"com.docker.compose.service": "comfy-gate"}},
						"State":  map[string]any{"Status": "running", "Running": true},
					}},
				}})
			case "SYNO.Docker.Project.update":
				_ = json.Unmarshal([]byte(r.FormValue("content")), &curYAML)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Container.stop":
				stopCalled = true
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Project.build_stream":
				curImgID = "sha256:new080"
				_, _ = w.Write([]byte("Container comfy-colab-kit Started\n"))
			default:
				write(map[string]any{"success": true, "data": map[string]any{}})
			}
		}))
		defer srv.Close()

		ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
		defer ad.Close()

		// 使用同标签 digest_update 触发 pull_start 返回 1202
		res, err := ad.UpdateService(t.Context(), platform.UpdateRequest{
			AppName:        "comfy-colab-kit",
			ServiceName:    "comfy-gate",
			Source:         platform.SourceDSMProject,
			Project:        &platform.ProjectInfo{Name: "comfy-colab-kit", DSMProjectID: "p1"},
			OldImageRef:    "custom.reg.local/org/comfy:0.7.7",
			TargetImageRef: "custom.reg.local/org/comfy:0.7.7",
		}, nil)
		if err != nil {
			t.Fatalf("UpdateService fallback failed: %v", err)
		}
		if res.NewImageID != "sha256:new080" {
			t.Fatalf("expected NewImageID=sha256:new080, got %s", res.NewImageID)
		}
		if stopCalled {
			t.Fatal("must not stop old container early when pre-pull failed and build_stream handles pulling")
		}
	})

	t.Run("same_tag_build_failure_restarts_stopped_container", func(t *testing.T) {
		curYAML := "services:\n  db:\n    image: mysql:8.4\n"
		var stopped, started []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			apiName := r.FormValue("api")
			method := r.FormValue("method")
			write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
			switch apiName + "." + method {
			case "SYNO.API.Auth.login":
				write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
			case "SYNO.Docker.Image.pull_start":
				write(map[string]any{"success": true, "data": map[string]any{"task_id": ""}})
			case "SYNO.Docker.Project.get":
				write(map[string]any{"success": true, "data": map[string]any{
					"id": "p-db", "name": "mysql84", "path": "/volume1/docker/mysql84", "content": curYAML,
					"containers": []any{map[string]any{
						"Id": "c1", "Name": "/mysql84", "Image": "sha256:old",
						"Config": map[string]any{"Image": "mysql:8.4", "Labels": map[string]string{"com.docker.compose.service": "db"}},
						"State":  map[string]any{"Status": "running", "Running": true},
					}},
				}})
			case "SYNO.Docker.Container.stop":
				var name string
				_ = json.Unmarshal([]byte(r.FormValue("name")), &name)
				stopped = append(stopped, name)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Container.start":
				var name string
				_ = json.Unmarshal([]byte(r.FormValue("name")), &name)
				started = append(started, name)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Project.build_stream", "SYNO.Docker.Project.build":
				write(map[string]any{"success": false, "error": map[string]any{"code": 500}})
			default:
				write(map[string]any{"success": true, "data": map[string]any{}})
			}
		}))
		defer srv.Close()

		ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
		defer ad.Close()

		_, err := ad.UpdateService(t.Context(), platform.UpdateRequest{
			AppName:        "mysql84",
			ServiceName:    "db",
			Source:         platform.SourceDSMProject,
			Project:        &platform.ProjectInfo{Name: "mysql84", DSMProjectID: "p-db"},
			OldImageRef:    "mysql:8.4",
			TargetImageRef: "mysql:8.4",
		}, nil)
		if err == nil {
			t.Fatal("expected build failure")
		}
		if strings.Join(stopped, ",") != "mysql84" || strings.Join(started, ",") != "mysql84" {
			t.Fatalf("expected stopped=[mysql84] and restarted=[mysql84] on failure, got stopped=%v started=%v", stopped, started)
		}
	})

	t.Run("compose_update_only_stops_changed_running_services_when_images_local", func(t *testing.T) {
		beforeYAML := "services:\n  app:\n    image: nginx:1.26\n    environment:\n      - FOO=1\n  db:\n    image: postgres:16\n"
		afterYAML := "services:\n  app:\n    image: nginx:1.26\n    environment:\n      - FOO=2\n  db:\n    image: postgres:16\n"
		curYAML := beforeYAML
		var order []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			apiName := r.FormValue("api")
			method := r.FormValue("method")
			write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
			switch apiName + "." + method {
			case "SYNO.API.Auth.login":
				write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-1"}})
			case "SYNO.Docker.Image.list":
				write(map[string]any{"success": true, "data": map[string]any{"images": []any{
					map[string]any{"id": "sha256:n1", "repository": "nginx", "tags": []string{"1.26"}},
					map[string]any{"id": "sha256:p1", "repository": "postgres", "tags": []string{"16"}},
				}}})
			case "SYNO.Docker.Project.get":
				write(map[string]any{"success": true, "data": map[string]any{
					"id": "p-multi", "name": "stack", "path": "/volume1/docker/stack", "content": curYAML,
					"containers": []any{
						map[string]any{
							"Id": "c1", "Name": "/stack-app-1", "Image": "sha256:n1",
							"Config": map[string]any{"Image": "nginx:1.26", "Labels": map[string]string{"com.docker.compose.service": "app"}},
							"State":  map[string]any{"Status": "running", "Running": true},
						},
						map[string]any{
							"Id": "c2", "Name": "/stack-db-1", "Image": "sha256:p1",
							"Config": map[string]any{"Image": "postgres:16", "Labels": map[string]string{"com.docker.compose.service": "db"}},
							"State":  map[string]any{"Status": "running", "Running": true},
						},
					},
				}})
			case "SYNO.Docker.Project.update":
				order = append(order, "update")
				_ = json.Unmarshal([]byte(r.FormValue("content")), &curYAML)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Container.stop":
				var name string
				_ = json.Unmarshal([]byte(r.FormValue("name")), &name)
				order = append(order, "stop:"+name)
				write(map[string]any{"success": true, "data": map[string]any{}})
			case "SYNO.Docker.Project.build_stream":
				order = append(order, "build_stream")
				_, _ = w.Write([]byte("Container stack-app-1 Started\n"))
			default:
				write(map[string]any{"success": true, "data": map[string]any{}})
			}
		}))
		defer srv.Close()

		ad := New("h-nas", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
		defer ad.Close()

		proj := &platform.ProjectInfo{Name: "stack", DSMProjectID: "p-multi"}
		if err := ad.UpdateProjectCompose(t.Context(), "stack", proj, afterYAML, nil); err != nil {
			t.Fatalf("UpdateProjectCompose failed: %v", err)
		}
		want := "update,stop:stack-app-1,build_stream"
		if got := strings.Join(order, ","); got != want {
			t.Fatalf("call order = %q, want %q (must not stop unchanged db)", got, want)
		}
	})
}
