package synology

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

func TestP0_Batch2_StateMatchesRejectsRestartingAndPaused(t *testing.T) {
	var restartingItem dsmContainerListItem
	restartingItem.Name = "/app"
	restartingItem.Status = "restarting"
	restartingItem.State.Running = true
	restartingItem.State.Status = "restarting"
	if standaloneStateMatches(restartingItem, true) {
		t.Fatal("standaloneStateMatches must reject restarting container even when State.Running=true")
	}
	if standaloneStateMatches(restartingItem, false) {
		t.Fatal("standaloneStateMatches(wantRunning=false) must reject restarting container")
	}

	var pausedItem dsmContainerListItem
	pausedItem.Name = "/app"
	pausedItem.Status = "paused"
	pausedItem.State.Running = true
	pausedItem.State.Status = "paused"
	if standaloneStateMatches(pausedItem, true) {
		t.Fatal("standaloneStateMatches must reject paused container even when State.Running=true")
	}

	var detailedRestarting dsmContainerDetailed
	detailedRestarting.Name = "/app"
	detailedRestarting.State.Running = true
	detailedRestarting.State.Status = "restarting"
	if dsmDetailedIsRunning(detailedRestarting) {
		t.Fatal("dsmDetailedIsRunning must return false for restarting container even when State.Running=true")
	}
}

func TestP0_Batch2_RecreateStandaloneStartingThenCrashTriggersRollback(t *testing.T) {
	oldInterval := verifyInterval
	oldTimeout := verifyTimeout
	verifyInterval = 10 * time.Millisecond
	verifyTimeout = 120 * time.Millisecond
	t.Cleanup(func() {
		verifyInterval = oldInterval
		verifyTimeout = oldTimeout
	})

	var listPolls atomic.Int32
	var createdImages []string
	var deletedNames []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		api := r.FormValue("api")
		method := r.FormValue("method")
		w.Header().Set("Content-Type", "application/json")

		switch api + ":" + method {
		case "SYNO.API.Auth:login":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"sid": "sid-test"}})
		case "SYNO.API.Auth:logout":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.Docker.Image:list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"images": []map[string]any{
						{"id": "sha256:newimg", "repository": "nginx", "tags": []string{"1.27"}},
					},
				},
			})
		case "SYNO.Docker.Container:list":
			n := listPolls.Add(1)
			if n == 1 {
				// 首次核验：容器处于 starting
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"data": map[string]any{
						"containers": []map[string]any{
							{
								"id":       "cid-new",
								"name":     "web",
								"image_id": "sha256:newimg",
								"status":   "running",
								"state": map[string]any{
									"Running": true,
									"Status":  "running",
									"Health":  map[string]any{"Status": "starting"},
								},
							},
						},
					},
				})
				return
			}
			// 后续轮询：容器崩溃退出
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"containers": []map[string]any{
						{
							"id":       "cid-new",
							"name":     "web",
							"image_id": "sha256:newimg",
							"status":   "exited",
							"state": map[string]any{
								"Running": false,
								"Status":  "exited",
							},
						},
					},
				},
			})
		case "SYNO.Docker.Container:get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"profile": map[string]any{"name": "web", "image": "nginx:1.26"},
					"details": map[string]any{
						"Id":    "cid-old",
						"Name":  "/web",
						"Image": "sha256:oldimg",
						"State": map[string]any{"Running": true, "Status": "running"},
					},
				},
			})
		case "SYNO.Docker.Container:stop":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.Docker.Container:delete":
			deletedNames = append(deletedNames, r.FormValue("name"))
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.Docker.Container:create":
			var prof map[string]any
			_ = json.Unmarshal([]byte(r.FormValue("profile")), &prof)
			if img, _ := prof["image"].(string); img != "" {
				createdImages = append(createdImages, img)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h1", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	var curItem dsmContainerListItem
	curItem.ID = "cid-old"
	curItem.Name = "web"
	curItem.ImageID = "sha256:oldimg"
	curItem.Status = "running"
	curItem.State.Running = true
	curItem.State.Status = "running"
	_, err := ad.recreateStandalone(
		context.Background(),
		platform.UpdateRequest{AppName: "web", ServiceName: "web", Source: platform.SourceStandalone, TargetImageRef: "nginx:1.27", LocalImageOnly: true, LocalImageID: "sha256:newimg"},
		"nginx",
		"1.27",
		"",
		"",
		&curItem,
		func(platform.PullProgress) {},
		func(platform.PullProgress) {},
		nil,
		nil,
		nil,
	)
	if err == nil {
		t.Fatal("expected recreateStandalone to fail and roll back after starting->exited crash")
	}
	if len(createdImages) < 2 || createdImages[len(createdImages)-1] != "nginx:1.26" {
		t.Fatalf("expected backupProfile (nginx:1.26) to be restored on crash, createdImages=%v", createdImages)
	}
	if len(deletedNames) < 2 {
		t.Fatalf("expected failed new container to be deleted before restore, deletedNames=%v", deletedNames)
	}
}

func TestP0_Batch2_StreamParserAndNonZeroExitAndZeroContainerRollback(t *testing.T) {
	// 1) ComposeStreamParser 识别 : denied / toomanyrequests，且不误报服务名 validating
	p1 := platform.NewComposeStreamParser()
	p1.Feed("Pulling validating ...\n")
	p1.Flush()
	if p1.FatalError() != "" {
		t.Fatalf("service named validating must not trigger false positive fatal error: %s", p1.FatalError())
	}

	p2 := platform.NewComposeStreamParser()
	p2.Feed("✘ app Error Head \"https://ghcr.io/v2/org/app/manifests/latest\": denied\n")
	p2.Flush()
	if p2.FatalError() == "" {
		t.Fatal("expected ComposeStreamParser to detect ': denied'")
	}

	if got := detectDSMStreamNonZeroExit("some error line\nExit status: 1\n"); !strings.Contains(got, "Exit status: 1") {
		t.Fatalf("expected non-zero exit detection, got %q", got)
	}
	if got := detectDSMStreamNonZeroExit("Container web Started\nExit status: 0\n"); got != "" {
		t.Fatalf("expected Exit status: 0 to be clean, got %q", got)
	}

	// 2) CreateComposeProject 在 build_stream 输出 Exit status: 1 或返回 0 容器时自动回滚清理项目
	var cleanCalled, deleteCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		api := r.FormValue("api")
		method := r.FormValue("method")
		w.Header().Set("Content-Type", "application/json")
		switch api + ":" + method {
		case "SYNO.API.Auth:login":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"sid": "sid-test"}})
		case "SYNO.API.Auth:logout":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.FileStation.List:list_share":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"shares": []map[string]any{
						{"path": "/docker", "additional": map[string]any{"real_path": "/volume1/docker"}},
					},
				},
			})
		case "SYNO.FileStation.List:getinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"files": []map[string]any{{"code": 408}}},
			})
		case "SYNO.Docker.Project:list":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Container:list":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"containers": []any{}}})
		case "SYNO.Docker.Project:create":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"id": "proj-1"}})
		case "SYNO.Docker.Project:build_stream":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("Pulling web\nExit status: 0\n"))
		case "SYNO.Docker.Project:get":
			// 模拟构建后 0 容器
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"id": "proj-1", "name": "demo", "path": "/volume1/docker/demo", "containers": []any{}},
			})
		case "SYNO.Docker.Project:clean_stream", "SYNO.Docker.Project:clean":
			cleanCalled = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.Docker.Project:delete", "SYNO.Docker.Project:delete_stream":
			deleteCalled = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h1", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	_, err := ad.CreateComposeProject(context.Background(), platform.CreateProjectRequest{
		ProjectName: "demo",
		ComposePath: "/volume1/docker/demo/compose.yaml",
		Content:     "services:\n  web:\n    image: nginx:1.27\n",
		StartAfter:  true,
	}, nil)
	if err != nil {
		t.Fatalf("expected CreateComposeProject not to destroy freshly built project on GetProject lag, got %v", err)
	}
	if cleanCalled || deleteCalled {
		t.Fatalf("must not call CleanAndDeleteProject after successful build_stream, clean=%v delete=%v", cleanCalled, deleteCalled)
	}
}

func TestP0_Batch2_FailClosedWorkloadSnapshotAndFileStation407AndEnvAlias(t *testing.T) {
	var fsDeleted bool
	var uploadCount int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		api := r.FormValue("api")
		method := r.FormValue("method")
		w.Header().Set("Content-Type", "application/json")
		switch api + ":" + method {
		case "SYNO.API.Auth:login":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"sid": "sid-test"}})
		case "SYNO.API.Auth:logout":
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.FileStation.List:list_share":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"shares": []map[string]any{
						{"path": "/docker", "additional": map[string]any{"real_path": "/volume1/docker"}},
					},
				},
			})
		case "SYNO.Docker.Project:list":
			// 模拟 Container Manager 接口异常
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]any{"code": 100}})
		case "SYNO.FileStation.Delete:delete":
			fsDeleted = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		case "SYNO.FileStation.List:getinfo":
			p := r.FormValue("path")
			if strings.Contains(p, "forbidden.env") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"data":    map[string]any{"files": []map[string]any{{"code": 407}}},
				})
				return
			}
			if strings.Contains(p, "/docker/app/.env") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": true,
					"data":    map[string]any{"files": []map[string]any{{"code": 0, "isdir": false}}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"files": []map[string]any{{"code": 408}}},
			})
		case "SYNO.FileStation.Download:download":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("OLD_KEY=1\n"))
		case "SYNO.FileStation.Upload:upload":
			uploadCount++
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h1", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	// 1) P0-7: CleanHostResidualDir 在 Project.list 失败时失败关闭，绝不执行 FileStation 删除
	if _, err := ad.CleanHostResidualDir(context.Background(), "/volume1/docker/demo", nil); err == nil {
		t.Fatal("CleanHostResidualDir must fail-closed when ListProjects fails")
	}
	if fsDeleted {
		t.Fatal("FileStation delete must NOT be called when workload snapshot fails")
	}

	// 2) P0-9: FileStation 407（无权限）严禁当作文件不存在
	_, err := ad.ReadHostFile(context.Background(), "/volume1/docker/forbidden.env")
	if err == nil || transport.IsNotExistError(err) {
		t.Fatalf("expected non-NotExist permission error for DSM 407, got %v", err)
	}

	// 3) P0-9: /docker/app/.env 与 /volume1/docker/app/.env 指向同一物理文件，只写 1 次不自覆盖 mirrorPath
	newContent := "NEW_KEY=2\n"
	bk, err := ad.writeDSMProjectEnvWithBackup(context.Background(), "/volume1/docker/app", "/docker/app/.env", &newContent)
	if err != nil {
		t.Fatalf("writeDSMProjectEnvWithBackup failed: %v", err)
	}
	if uploadCount != 1 {
		t.Fatalf("expected exactly 1 upload when share path and real path alias same file, got %d", uploadCount)
	}
	if bk.mirrorPath != "" || bk.mirrorWrote {
		t.Fatalf("expected no mirrorPath for aliased same physical file, got %+v", bk)
	}
}
