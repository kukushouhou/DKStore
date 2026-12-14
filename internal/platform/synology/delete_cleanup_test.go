package synology

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/platform"
)

func TestDSMWebAPI_DeletePreviewAndSelectiveCleanup_ProtectsShareRootAndSharedRefs(t *testing.T) {
	origPoll := taskPollInterval
	taskPollInterval = 10 * time.Millisecond
	defer func() { taskPollInterval = origPoll }()

	var mu sync.Mutex
	var updatedYAML string
	var cleanVolumesParams []string
	var deletedProjects []string
	var deletedFSPaths []string

	targetYAML := `services:
  app:
    image: ghcr.io/example/lvyou:1.0
    volumes:
      - audio-data:/app/storage/audio
      - skin-data:/app/storage/skins
      - /volume1/docker/shared-certs:/certs:ro
  db:
    image: mysql:8.4
    volumes:
      - db-data:/var/lib/mysql
      - common-vol:/common
volumes:
  db-data:
  audio-data:
  skin-data:
  common-vol:
`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		if apiName == "" {
			apiName = r.URL.Query().Get("api")
		}
		method := r.FormValue("method")
		if method == "" {
			method = r.URL.Query().Get("method")
		}
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }

		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-test"}})

		case "SYNO.FileStation.List.list_share":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"shares": []map[string]any{
						{
							"name": "docker",
							"path": "/docker",
							"additional": map[string]any{
								"real_path": "/volume1/docker",
							},
						},
					},
				},
			})

		case "SYNO.FileStation.List.getinfo":
			var paths []string
			_ = json.Unmarshal([]byte(r.FormValue("path")), &paths)
			if len(paths) == 0 {
				_ = json.Unmarshal([]byte(r.URL.Query().Get("path")), &paths)
			}
			var files []map[string]any
			for _, p := range paths {
				exists := p == "/docker/lvyou-device-manager/.env" ||
					p == "/docker/lvyou-device-manager/compose.yaml" ||
					p == "/docker/lvyou-device-manager"
				code := 408
				isDir := p == "/docker/lvyou-device-manager"
				if exists {
					code = 0
				}
				files = append(files, map[string]any{
					"path":  p,
					"isdir": isDir,
					"code":  code,
				})
			}
			write(map[string]any{"success": true, "data": map[string]any{"files": files}})

		case "SYNO.FileStation.Download.download":
			w.Header().Set("Content-Disposition", `attachment; filename=".env"`)
			_, _ = w.Write([]byte("DB_PASSWORD=secret123\n"))

		case "SYNO.Docker.Project.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"proj-old": map[string]any{
						"id":     "proj-old",
						"name":   "lvyou-device-manager",
						"path":   "/volume1/docker/lvyou-device-manager",
						"status": "RUNNING",
					},
					"proj-keep": map[string]any{
						"id":     "proj-keep",
						"name":   "lvyou-trial-20261214",
						"path":   "/volume1/docker/lvyou-trial-20261214",
						"status": "RUNNING",
					},
				},
			})

		case "SYNO.Docker.Project.get":
			var id string
			_ = json.Unmarshal([]byte(r.FormValue("id")), &id)
			if id == "proj-old" {
				rwTrue := true
				rwFalse := false
				write(map[string]any{
					"success": true,
					"data": map[string]any{
						"id":      "proj-old",
						"name":    "lvyou-device-manager",
						"path":    "/volume1/docker/lvyou-device-manager",
						"content": targetYAML,
						"containers": []map[string]any{
							{
								"Id":    "c-app",
								"Name":  "/lvyou-manager-app",
								"Image": "sha256:aaa",
								"Config": map[string]any{
									"Image":  "ghcr.io/example/lvyou:1.0",
									"Labels": map[string]string{"com.docker.compose.service": "app"},
								},
								"Mounts": []map[string]any{
									{"Type": "volume", "Name": "lvyou-device-manager_audio-data", "Destination": "/app/storage/audio", "RW": rwTrue},
									{"Type": "volume", "Name": "lvyou-device-manager_skin-data", "Destination": "/app/storage/skins", "RW": rwTrue},
									{"Type": "bind", "Source": "/volume1/docker/shared-certs", "Destination": "/certs", "RW": rwFalse},
								},
							},
							{
								"Id":    "c-db",
								"Name":  "/lvyou-manager-db",
								"Image": "sha256:bbb",
								"Config": map[string]any{
									"Image":  "mysql:8.4",
									"Labels": map[string]string{"com.docker.compose.service": "db"},
								},
								"Mounts": []map[string]any{
									{"Type": "volume", "Name": "lvyou-device-manager_db-data", "Destination": "/var/lib/mysql", "RW": rwTrue},
									{"Type": "volume", "Name": "lvyou-device-manager_common-vol", "Destination": "/common", "RW": rwTrue},
								},
							},
						},
					},
				})
				return
			}
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"id":      "proj-keep",
					"name":    "lvyou-trial-20261214",
					"path":    "/volume1/docker/lvyou-trial-20261214",
					"content": "services:\n  app:\n    image: ghcr.io/example/lvyou:1.0\n",
					"containers": []map[string]any{
						{
							"Id":   "c-trial",
							"Name": "/lvyou-trial-app",
							"Config": map[string]any{
								"Image":  "ghcr.io/example/lvyou:1.0",
								"Labels": map[string]string{"com.docker.compose.service": "app"},
							},
							"Mounts": []map[string]any{
								{"Type": "volume", "Name": "lvyou-device-manager_common-vol", "Destination": "/common"},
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
						{"id": "c-mysql84", "name": "mysql84", "image": "mysql:8.4", "status": "running"},
					},
				},
			})

		case "SYNO.Docker.Container.get":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"profile": map[string]any{
						"name":  "mysql84",
						"image": "mysql:8.4",
						"volume_bindings": []map[string]any{
							{"host_volume_file": "/docker/shared-certs", "mount_point": "/certs", "type": "ro"},
							{"host_volume_file": "/docker/mysql84/data", "mount_point": "/var/lib/mysql", "type": "rw"},
						},
					},
					"details": map[string]any{
						"Id":   "c-mysql84",
						"Name": "/mysql84",
					},
				},
			})

		case "SYNO.Docker.Project.update":
			var content string
			_ = json.Unmarshal([]byte(r.FormValue("content")), &content)
			mu.Lock()
			updatedYAML = content
			mu.Unlock()
			write(map[string]any{"success": true, "data": map[string]any{}})

		case "SYNO.Docker.Project.clean_stream":
			mu.Lock()
			cleanVolumesParams = append(cleanVolumesParams, r.FormValue("volumes"))
			mu.Unlock()
			_, _ = w.Write([]byte("Container lvyou-manager-app Removed\nExit status: 0\n"))

		case "SYNO.Docker.Project.delete":
			var id string
			_ = json.Unmarshal([]byte(r.FormValue("id")), &id)
			mu.Lock()
			deletedProjects = append(deletedProjects, id)
			mu.Unlock()
			write(map[string]any{"success": true, "data": map[string]any{}})

		case "SYNO.FileStation.Delete.start":
			var ps []string
			_ = json.Unmarshal([]byte(r.FormValue("path")), &ps)
			mu.Lock()
			deletedFSPaths = append(deletedFSPaths, ps...)
			mu.Unlock()
			write(map[string]any{"success": true, "data": map[string]any{"taskid": "del-task-1"}})

		case "SYNO.FileStation.Delete.status":
			write(map[string]any{"success": true, "data": map[string]any{"finished": true, "errors": []any{}}})

		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-syno", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	proj := &platform.ProjectInfo{
		Name:         "lvyou-device-manager",
		DSMProjectID: "proj-old",
		WorkingDir:   "/volume1/docker/lvyou-device-manager",
	}

	prev, err := ad.PreviewDeleteApp(t.Context(), "lvyou-device-manager", platform.SourceDSMProject, proj)
	if err != nil {
		t.Fatalf("PreviewDeleteApp: %v", err)
	}

	byID := make(map[string]platform.DeleteFileItem)
	for _, f := range prev.Files {
		byID[f.ID] = f
	}

	// 1. 项目子目录 /volume1/docker/lvyou-device-manager 必须可清理且默认勾选
	projDirItem, ok := byID["project_dir:/volume1/docker/lvyou-device-manager"]
	if !ok || projDirItem.Protected || !projDirItem.DefaultSelect {
		t.Fatalf("expected project_dir cleanable & defaultSelect=true, got %+v (ok=%v)", projDirItem, ok)
	}
	// 2. 三个专属命名卷必须全部识别为可清理且默认勾选
	for _, vn := range []string{
		"lvyou-device-manager_db-data",
		"lvyou-device-manager_audio-data",
		"lvyou-device-manager_skin-data",
	} {
		vi, ok := byID["volume:"+vn]
		if !ok || vi.Protected || !vi.DefaultSelect {
			t.Fatalf("expected volume %s cleanable & defaultSelect=true, got %+v (ok=%v)", vn, vi, ok)
		}
	}
	// 3. 被 lvyou-trial-20261214 引用的共用卷必须强制保护
	sharedVol := byID["volume:lvyou-device-manager_common-vol"]
	if !sharedVol.Protected || sharedVol.Reason != "referenced_by_containers" {
		t.Fatalf("expected shared volume protected with referenced_by_containers, got %+v", sharedVol)
	}
	// 4. 被独立容器 mysql84 挂载的目录必须强制保护
	sharedBind := byID["bind:/volume1/docker/shared-certs"]
	if !sharedBind.Protected || sharedBind.Reason != "referenced_by_containers" {
		t.Fatalf("expected shared bind protected by mysql84 reference, got %+v", sharedBind)
	}

	// 执行删除：勾选项目目录及 db-data、audio-data，特意保留 skin-data 不勾选
	res, err := ad.DeleteApp(t.Context(), platform.DeleteAppRequest{
		AppName:      "lvyou-device-manager",
		Source:       platform.SourceDSMProject,
		Project:      proj,
		DeleteImages: false,
		FileIDs: []string{
			"project_dir:/volume1/docker/lvyou-device-manager",
			"volume:lvyou-device-manager_db-data",
			"volume:lvyou-device-manager_audio-data",
			"volume:lvyou-device-manager_common-vol", // 受保护项即使传入也必须被后端拦截跳过
		},
	})
	if err != nil {
		t.Fatalf("DeleteApp: %v", err)
	}
	if len(res.FailedFiles) != 0 {
		t.Fatalf("expected 0 failedFiles, got %+v", res.FailedFiles)
	}
	if res.RemovedFiles != 3 { // 2 个勾选卷 + 1 个项目子目录
		t.Fatalf("expected 3 removedFiles, got %d", res.RemovedFiles)
	}

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(updatedYAML, "external: true") || !strings.Contains(updatedYAML, "lvyou-device-manager_skin-data") {
		t.Fatalf("expected unselected skin-data patched to external:true before clean_stream, got:\n%s", updatedYAML)
	}
	if len(cleanVolumesParams) != 1 || cleanVolumesParams[0] != "true" {
		t.Fatalf("expected clean_stream called with volumes=true, got %v", cleanVolumesParams)
	}
	if len(deletedProjects) != 1 || deletedProjects[0] != "proj-old" {
		t.Fatalf("expected proj-old deleted, got %v", deletedProjects)
	}
	if len(deletedFSPaths) != 1 || deletedFSPaths[0] != "/docker/lvyou-device-manager" {
		t.Fatalf("expected FileStation recursive delete on /docker/lvyou-device-manager, got %v", deletedFSPaths)
	}
}

func TestDSMWebAPI_ResidualDirInspectAndClean_ProtectsShareRootAndActiveContainers(t *testing.T) {
	origPoll := taskPollInterval
	taskPollInterval = 10 * time.Millisecond
	defer func() { taskPollInterval = origPoll }()

	var mu sync.Mutex
	var createdTempProjName string
	var createdTempProjYAML string
	var cleanedTempProjVols bool
	var deletedFSPaths []string

	residualCompose := `services:
  app:
    image: nginx:alpine
    volumes:
      - web-data:/usr/share/nginx/html
      - shared-db:/db
volumes:
  web-data:
  shared-db:
    name: mysql84_shared_data
`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		apiName := r.FormValue("api")
		if apiName == "" {
			apiName = r.URL.Query().Get("api")
		}
		method := r.FormValue("method")
		if method == "" {
			method = r.URL.Query().Get("method")
		}
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }

		switch apiName + "." + method {
		case "SYNO.API.Auth.login":
			write(map[string]any{"success": true, "data": map[string]any{"sid": "sid-2"}})
		case "SYNO.FileStation.List.list_share":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"shares": []map[string]any{
						{"name": "docker", "path": "/docker", "additional": map[string]any{"real_path": "/volume1/docker"}},
					},
				},
			})
		case "SYNO.FileStation.List.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"files": []map[string]any{
						{"name": "mysql84", "path": "/docker/mysql84", "isdir": true, "additional": map[string]any{"real_path": "/volume1/docker/mysql84"}},
						{"name": "old-residual", "path": "/docker/old-residual", "isdir": true, "additional": map[string]any{"real_path": "/volume1/docker/old-residual"}},
					},
				},
			})
		case "SYNO.FileStation.List.getinfo":
			var paths []string
			_ = json.Unmarshal([]byte(r.FormValue("path")), &paths)
			if len(paths) == 0 {
				_ = json.Unmarshal([]byte(r.URL.Query().Get("path")), &paths)
			}
			var files []map[string]any
			for _, p := range paths {
				exists := p == "/docker/old-residual/compose.yaml" ||
					p == "/docker/old-residual/.env" ||
					p == "/docker/old-residual" ||
					strings.HasPrefix(p, "/docker/dkstore-vc-")
				code := 408
				if exists {
					code = 0
				}
				files = append(files, map[string]any{
					"path":  p,
					"isdir": !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".env"),
					"code":  code,
				})
			}
			write(map[string]any{"success": true, "data": map[string]any{"files": files}})
		case "SYNO.FileStation.Download.download":
			var ps []string
			_ = json.Unmarshal([]byte(r.URL.Query().Get("path")), &ps)
			w.Header().Set("Content-Disposition", `attachment; filename="file"`)
			if len(ps) > 0 && strings.HasSuffix(ps[0], ".env") {
				_, _ = w.Write([]byte("FOO=bar\n"))
			} else {
				_, _ = w.Write([]byte(residualCompose))
			}
		case "SYNO.Docker.Project.list":
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.Docker.Container.list":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"containers": []map[string]any{
						{"id": "c-mysql", "name": "mysql84", "image": "mysql:8.4", "status": "running"},
					},
				},
			})
		case "SYNO.Docker.Container.get":
			write(map[string]any{
				"success": true,
				"data": map[string]any{
					"profile": map[string]any{
						"name": "mysql84",
						"volume_bindings": []map[string]any{
							{"host_volume_file": "/docker/mysql84/data", "mount_point": "/var/lib/mysql", "type": "rw"},
						},
					},
					"details": map[string]any{
						"Id":   "c-mysql",
						"Name": "/mysql84",
						"Mounts": []map[string]any{
							{"Type": "volume", "Name": "mysql84_shared_data", "Destination": "/shared"},
						},
					},
				},
			})
		case "SYNO.Docker.Project.create":
			var pName, content string
			_ = json.Unmarshal([]byte(r.FormValue("name")), &pName)
			_ = json.Unmarshal([]byte(r.FormValue("content")), &content)
			mu.Lock()
			createdTempProjName = pName
			createdTempProjYAML = content
			mu.Unlock()
			write(map[string]any{"success": true, "data": map[string]any{"id": "tmp-vc-id"}})
		case "SYNO.Docker.Project.clean_stream":
			if r.FormValue("volumes") == "true" {
				mu.Lock()
				cleanedTempProjVols = true
				mu.Unlock()
			}
			_, _ = w.Write([]byte("Volume old-residual_web-data Removed\nExit status: 0\n"))
		case "SYNO.Docker.Project.delete":
			write(map[string]any{"success": true, "data": map[string]any{}})
		case "SYNO.FileStation.Delete.start":
			var ps []string
			_ = json.Unmarshal([]byte(r.FormValue("path")), &ps)
			mu.Lock()
			deletedFSPaths = append(deletedFSPaths, ps...)
			mu.Unlock()
			write(map[string]any{"success": true, "data": map[string]any{"taskid": "t-del"}})
		case "SYNO.FileStation.Delete.status":
			write(map[string]any{"success": true, "data": map[string]any{"finished": true, "errors": []any{}}})
		default:
			write(map[string]any{"success": true, "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	ad := New("h-syno", nil, DSMConfig{URL: srv.URL, Username: "admin", Secret: "pass"})
	defer ad.Close()

	// 1. 严禁清理共享文件夹根目录 /volume1/docker
	if _, err := ad.CleanHostResidualDir(t.Context(), "/volume1/docker", nil); err == nil {
		t.Fatalf("expected CleanHostResidualDir to reject shared folder root /volume1/docker")
	}

	// 2. 严禁清理正被独立容器 mysql84 挂载数据目录占用的父目录 /volume1/docker/mysql84
	if _, err := ad.CleanHostResidualDir(t.Context(), "/volume1/docker/mysql84", nil); err == nil {
		t.Fatalf("expected CleanHostResidualDir to reject occupied folder /volume1/docker/mysql84")
	}

	// 3. 目录浏览摘要应准确标记 mysql84 占用不可删，old-residual 空闲且含残留配置
	dirList, err := ad.ListComposeHostDirs(t.Context(), "/volume1/docker")
	if err != nil {
		t.Fatalf("ListComposeHostDirs: %v", err)
	}
	entryMap := make(map[string]platform.ComposeDirEntry)
	for _, en := range dirList.Entries {
		entryMap[en.Name] = en
	}
	if en := entryMap["mysql84"]; en.CanDelete || en.InUseBy != "mysql84" {
		t.Fatalf("expected mysql84 entry marked inUseBy=mysql84 & canDelete=false, got %+v", en)
	}
	if en := entryMap["old-residual"]; !en.CanDelete || !en.HasCompose || !en.HasEnv {
		t.Fatalf("expected old-residual entry canDelete=true & hasCompose/hasEnv=true, got %+v", en)
	}

	// 4. 检查残留目录应发现孤立卷 old-residual_web-data，并保护仍被 mysql84 引用的 mysql84_shared_data
	chk, err := ad.CheckComposeSaveDir(t.Context(), "old-residual", nil, "/volume1/docker/old-residual", "")
	if err != nil {
		t.Fatalf("CheckComposeSaveDir: %v", err)
	}
	if chk.ExistKind != "same" || !chk.HasCompose || !chk.HasEnv || len(chk.OrphanVolumes) != 2 {
		t.Fatalf("unexpected CheckComposeSaveDir result: %+v", chk)
	}
	for _, ov := range chk.OrphanVolumes {
		if ov.Path == "mysql84_shared_data" && (!ov.Protected || ov.Reason != "referenced_by_containers") {
			t.Fatalf("expected mysql84_shared_data protected in OrphanVolumes, got %+v", ov)
		}
		if ov.Path == "old-residual_web-data" && (ov.Protected || !ov.DefaultSelect) {
			t.Fatalf("expected old-residual_web-data cleanable & defaultSelect=true, got %+v", ov)
		}
	}

	// 5. 执行残留目录与孤立卷清理
	cleanRes, err := ad.CleanHostResidualDir(t.Context(), "/volume1/docker/old-residual", []string{"old-residual_web-data"})
	if err != nil {
		t.Fatalf("CleanHostResidualDir: %v", err)
	}
	if cleanRes.RemovedFiles != 2 || len(cleanRes.FailedFiles) != 0 {
		t.Fatalf("expected 2 removedFiles and 0 failedFiles, got %+v", cleanRes)
	}

	mu.Lock()
	defer mu.Unlock()
	if !cleanedTempProjVols || createdTempProjName != "old-residual" ||
		!strings.Contains(createdTempProjYAML, "web-data:/v0") ||
		!strings.Contains(createdTempProjYAML, `"old-residual_web-data"`) {
		t.Fatalf("expected orphan volume old-residual_web-data cleaned via project old-residual (got name=%q), yaml:\n%s", createdTempProjName, createdTempProjYAML)
	}
	foundResidualDirDel := false
	foundTempDirDel := false
	for _, p := range deletedFSPaths {
		if p == "/docker/old-residual" {
			foundResidualDirDel = true
		}
		if strings.HasPrefix(p, "/docker/dkstore-vc-") {
			foundTempDirDel = true
		}
	}
	if !foundResidualDirDel || !foundTempDirDel {
		t.Fatalf("expected both /docker/old-residual and temp volclean dir deleted via FileStation, got %v", deletedFSPaths)
	}
}
