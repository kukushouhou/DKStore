package docker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

type batch1FullTransport struct {
	fakeCleanupTransport
	mode          transport.Mode
	probeFn       func(filePath string) (transport.FileAccessState, error)
	readFileFn    func(filePath string) ([]byte, error)
	listDirsFn    func(dirPath string) (*transport.DirListing, error)
	composeActFn  func(action string, services []string) (string, error)
	composeActions []struct {
		action   string
		services []string
	}
}

func (t *batch1FullTransport) Mode() transport.Mode {
	if t.mode != "" {
		return t.mode
	}
	return transport.ModeLocal
}

func (t *batch1FullTransport) ReadFile(ctx context.Context, filePath string) ([]byte, error) {
	if t.readFileFn != nil {
		return t.readFileFn(filePath)
	}
	return t.fakeCleanupTransport.ReadFile(ctx, filePath)
}

func (t *batch1FullTransport) ProbeFileAccess(_ context.Context, filePath string) (transport.FileAccessState, error) {
	if t.probeFn != nil {
		return t.probeFn(filePath)
	}
	return transport.FileAccessState{Exists: false, Readable: false, Writable: true}, nil
}

func (t *batch1FullTransport) ListDirectories(_ context.Context, dirPath string) (*transport.DirListing, error) {
	if t.listDirsFn != nil {
		return t.listDirsFn(dirPath)
	}
	return &transport.DirListing{Path: dirPath, Writable: true}, nil
}

func (t *batch1FullTransport) CreateDirectory(_ context.Context, _ string) error { return nil }

func (t *batch1FullTransport) ExecComposeAction(_ context.Context, _ string, _, _ []string, _ string, action string, services []string) (string, error) {
	t.composeActions = append(t.composeActions, struct {
		action   string
		services []string
	}{action: action, services: append([]string(nil), services...)})
	if t.composeActFn != nil {
		return t.composeActFn(action, services)
	}
	return "ok", nil
}

func (t *batch1FullTransport) ExecComposeProjectNoStart(_ context.Context, _ string, _, _ []string, _ string, _, _ bool, _ []string, _ func(string)) (string, error) {
	return "ok", nil
}

func TestP0_1_SharedComposeSelfContainerProtection(t *testing.T) {
	var deletedTargets []string
	tr := &batch1FullTransport{
		fakeCleanupTransport: fakeCleanupTransport{
			fakeExecTransport: fakeExecTransport{
				doHandler: func(path string) (*http.Response, error) {
					switch path {
					case "/containers/json?all=1":
						return jsonResp(http.StatusOK, []map[string]any{
							{
								"Id":    "self_cid_111111",
								"Names": []string{"/dkstore"},
								"Image": "ghcr.io/kukushouhou/dkstore:latest",
								"State": "running",
								"Labels": map[string]string{
									"dkstore.self":                    "true",
									"com.docker.compose.project":      "infra",
									"com.docker.compose.service":      "dkstore",
									"com.docker.compose.project.working_dir": "/opt/infra",
								},
							},
							{
								"Id":    "helper_cid_2222",
								"Names": []string{"/socket-proxy"},
								"Image": "tecnativa/docker-socket-proxy:latest",
								"State": "running",
								"Labels": map[string]string{
									"com.docker.compose.project":      "infra",
									"com.docker.compose.service":      "proxy",
									"com.docker.compose.project.working_dir": "/opt/infra",
								},
							},
						}), nil
					case "/containers/self_cid_111111/json":
						return jsonResp(http.StatusOK, map[string]any{
							"Id":   "self_cid_111111",
							"Name": "/dkstore",
							"Config": map[string]any{
								"Labels": map[string]any{
									"dkstore.self":               "true",
									"com.docker.compose.project": "infra",
									"com.docker.compose.service": "dkstore",
								},
							},
							"Mounts": []any{
								map[string]any{"Type": "bind", "Source": "/opt/infra/data", "Destination": "/data", "RW": true},
							},
						}), nil
					case "/containers/helper_cid_2222/json":
						return jsonResp(http.StatusOK, map[string]any{
							"Id":     "helper_cid_2222",
							"Name":   "/socket-proxy",
							"Config": map[string]any{"Image": "tecnativa/docker-socket-proxy:latest"},
						}), nil
					case "/networks":
						return jsonResp(http.StatusOK, []map[string]any{
							{"Id": "net_infra_1", "Name": "infra_default", "Labels": map[string]string{"com.docker.compose.project": "infra"}},
						}), nil
					}
					return jsonResp(http.StatusNotFound, map[string]any{}), nil
				},
				reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
					deletedTargets = append(deletedTargets, method+" "+path)
					return jsonResp(http.StatusNoContent, nil), nil
				},
			},
		},
	}

	ad := New("h1", tr)
	proj := &platform.ProjectInfo{Name: "infra", WorkingDir: "/opt/infra", ConfigFiles: []string{"/opt/infra/compose.yaml"}}

	// 1) ControlLifecycle 整项目停止时，只传 ["proxy"] 给 ExecComposeAction，绝不传 nil 误停 dkstore 自身
	if err := ad.ControlLifecycle(context.Background(), platform.LifecycleRequest{
		AppName: "infra",
		Source:  platform.SourceCompose,
		Project: proj,
		Action:  platform.ActionStop,
	}); err != nil {
		t.Fatalf("ControlLifecycle failed: %v", err)
	}
	if len(tr.composeActions) != 1 || len(tr.composeActions[0].services) != 1 || tr.composeActions[0].services[0] != "proxy" {
		t.Fatalf("expected ExecComposeAction only on [proxy], got %+v", tr.composeActions)
	}

	// 2) DeleteApp 卸载共享项目时，跳过 ExecComposeDown、不删网络、绝不删 self_cid_111111
	_, err := ad.DeleteApp(context.Background(), platform.DeleteAppRequest{
		AppName: "infra",
		Source:  platform.SourceCompose,
		Project: proj,
	})
	if err != nil {
		t.Fatalf("DeleteApp failed: %v", err)
	}
	if tr.composeDownCalled {
		t.Fatalf("ExecComposeDown must NOT be called when project contains dkstore.self=true")
	}
	for _, call := range deletedTargets {
		if strings.Contains(call, "self_cid_111111") || strings.Contains(call, "net_infra_1") {
			t.Fatalf("must NOT delete dkstore self container or shared network, got call: %s", call)
		}
	}
}

func TestP0_1_LocalSelfDataDirProtected(t *testing.T) {
	platform.SetLocalSelfDataDir("/var/packages/dkstore/var")
	t.Cleanup(func() { platform.SetLocalSelfDataDir("") })

	tr := &batch1FullTransport{
		mode: transport.ModeLocal,
		fakeCleanupTransport: fakeCleanupTransport{
			fakeExecTransport: fakeExecTransport{
				doHandler: func(path string) (*http.Response, error) {
					if path == "/containers/json?all=1" {
						return jsonResp(http.StatusOK, []map[string]any{}), nil
					}
					return jsonResp(http.StatusNotFound, map[string]any{}), nil
				},
			},
		},
	}
	ad := New("local", tr)

	chk, err := ad.CheckComposeSaveDir(context.Background(), "", nil, "/var/packages/dkstore/var", "")
	if err != nil {
		t.Fatalf("CheckComposeSaveDir failed: %v", err)
	}
	if chk.ExistKind != "other_running" || !strings.Contains(chk.Owner, "dkstore") {
		t.Fatalf("expected local DataDir to be protected as other_running by dkstore, got %+v", chk)
	}

	if _, err := ad.CleanHostResidualDir(context.Background(), "/var/packages/dkstore", nil); err == nil {
		t.Fatalf("CleanHostResidualDir must refuse deleting parent of local DataDir")
	}
	if len(tr.removedPaths) != 0 {
		t.Fatalf("expected 0 removedPaths, got %v", tr.removedPaths)
	}
}

func TestP0_2_VerifyUpdatedServiceRejectsRestartingAndUnhealthy(t *testing.T) {
	cases := []struct {
		name       string
		state      map[string]any
		wantErrSub string
	}{
		{
			name: "restarting crash loop with Running=true",
			state: map[string]any{
				"Status":     "restarting",
				"Running":    true,
				"Restarting": true,
			},
			wantErrSub: "未处于运行状态",
		},
		{
			name: "already unhealthy on first probe",
			state: map[string]any{
				"Status":     "running",
				"Running":    true,
				"Restarting": false,
				"Health":     map[string]any{"Status": "unhealthy"},
			},
			wantErrSub: "unhealthy",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := &batch1FullTransport{
				fakeCleanupTransport: fakeCleanupTransport{
					fakeExecTransport: fakeExecTransport{
						doHandler: func(path string) (*http.Response, error) {
							switch path {
							case "/containers/json?all=1":
								return jsonResp(http.StatusOK, []map[string]any{
									{"Id": "cid_new", "Names": []string{"/myapp"}, "State": "running", "Labels": map[string]string{}},
								}), nil
							case "/containers/cid_new/json":
								return jsonResp(http.StatusOK, map[string]any{
									"Id":    "cid_new",
									"Image": "sha256:newimg",
									"State": tc.state,
								}), nil
							}
							return jsonResp(http.StatusNotFound, map[string]any{}), nil
						},
					},
				},
			}
			ad := New("h1", tr)
			_, err := ad.verifyUpdatedService(context.Background(), platform.UpdateRequest{
				AppName:     "myapp",
				ServiceName: "myapp",
				Source:      platform.SourceStandalone,
			}, "sha256:newimg", "sha256:dig", true)
			if err == nil {
				t.Fatalf("expected verifyUpdatedService to fail for %s, got nil", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("expected error containing %q for %s, got %q", tc.wantErrSub, tc.name, err.Error())
			}
		})
	}
}

func TestP0_3_ReconcileMigrationBackupAndBusyCheck(t *testing.T) {
	var calls []string
	tr := &batch1FullTransport{
		fakeCleanupTransport: fakeCleanupTransport{
			fakeExecTransport: fakeExecTransport{
				doHandler: func(path string) (*http.Response, error) {
					if path == "/containers/json?all=1" {
						return jsonResp(http.StatusOK, []map[string]any{
							{
								"Id":     "bak_old_standalone",
								"Names":  []string{"/jellyfin-dkstore-bak-mr-1234"},
								"State":  "exited",
								"Labels": map[string]string{},
							},
							{
								"Id":     "new_compose_ctr",
								"Names":  []string{"/jellyfin-web-1"},
								"State":  "running",
								"Labels": map[string]string{"com.docker.compose.project": "jellyfin", "com.docker.compose.service": "web"},
							},
						}), nil
					}
					return jsonResp(http.StatusNotFound, map[string]any{}), nil
				},
				reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
					calls = append(calls, method+" "+path)
					return jsonResp(http.StatusNoContent, nil), nil
				},
			},
		},
	}
	ad := New("h1", tr)

	// 1) 当宿主变为忙碌时，不执行任何删除或改名
	busyReads := 0
	if err := ad.ReconcileBackupContainersIfIdle(context.Background(), func() bool {
		busyReads++
		return busyReads >= 2 // 列表请求完成后瞬间变忙
	}); err != nil {
		t.Fatalf("ReconcileBackupContainersIfIdle error: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("expected 0 docker mutations when host turns busy, got %v", calls)
	}

	// 2) 空闲时检测到 jellyfin-web-1 已运行，仅删除备份容器，绝不把旧单容器改回 jellyfin 启动
	if err := ad.ReconcileBackupContainersIfIdle(context.Background(), func() bool { return false }); err != nil {
		t.Fatalf("ReconcileBackupContainersIfIdle error: %v", err)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "DELETE /containers/bak_old_standalone") {
		t.Fatalf("expected single DELETE on migration backup container, got %v", calls)
	}
}

func TestP0_4_FailClosedOnContainerListError(t *testing.T) {
	var mutations []string
	tr := &batch1FullTransport{
		listDirsFn: func(dirPath string) (*transport.DirListing, error) {
			return &transport.DirListing{Path: dirPath, Writable: true, Dirs: []string{"app1"}}, nil
		},
		fakeCleanupTransport: fakeCleanupTransport{
			fakeExecTransport: fakeExecTransport{
				doHandler: func(path string) (*http.Response, error) {
					return nil, errors.New("ssh session timeout")
				},
				reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
					mutations = append(mutations, method+" "+path)
					return jsonResp(http.StatusNoContent, nil), nil
				},
			},
		},
	}
	ad := New("h1", tr)

	// 1) CreateComposeProject CleanResiduals 遇到列表失败立即报错且 0 删除
	_, err := ad.CreateComposeProject(context.Background(), platform.CreateProjectRequest{
		ProjectName:      "demo",
		ComposePath:      "/opt/demo/compose.yaml",
		Content:          "services:\n  web:\n    image: nginx:1.27\n",
		CleanResiduals:   true,
		CleanVolumeNames: []string{"demo_data"},
	}, nil)
	if err == nil {
		t.Fatalf("CreateComposeProject must fail-closed when /containers/json fails")
	}
	if len(tr.removedPaths) != 0 || len(mutations) != 0 {
		t.Fatalf("must not delete paths/volumes on precheck failure: paths=%v mutations=%v", tr.removedPaths, mutations)
	}

	// 2) CheckComposeSaveDir 遇到列表失败直接报错
	if _, err := ad.CheckComposeSaveDir(context.Background(), "demo", nil, "/opt/demo", ""); err == nil {
		t.Fatalf("CheckComposeSaveDir must fail-closed when /containers/json fails")
	}

	// 3) ListComposeHostDirs 遇到列表失败绝不标记 CanDelete=true
	dirs, err := ad.ListComposeHostDirs(context.Background(), "/opt")
	if err != nil {
		t.Fatalf("ListComposeHostDirs unexpected error: %v", err)
	}
	if len(dirs.Entries) != 1 || dirs.Entries[0].CanDelete {
		t.Fatalf("expected CanDelete=false when container list fails, got %+v", dirs.Entries)
	}

	// 4) executeComposeRemovalCleanup 遇到列表失败立即中止清理
	ad.executeComposeRemovalCleanup(context.Background(), tr, &inspectedDeletePlan{
		preview: &platform.DeleteAppPreview{
			Files: []platform.DeleteFileItem{
				{ID: "volume:v1", Kind: platform.DeleteFileVolume, Path: "v1"},
				{ID: "bind:/opt/demo/data", Kind: platform.DeleteFileBindMount, Path: "/opt/demo/data"},
			},
		},
		workDir: "/opt/demo",
	}, false, []string{"volume:v1", "bind:/opt/demo/data"})
	if len(tr.removedPaths) != 0 || len(mutations) != 0 {
		t.Fatalf("executeComposeRemovalCleanup must abort on /containers/json failure")
	}
}

func TestP0_5_UnrelatedDirDoesNotPullCurrentProjectOrphanVolumes(t *testing.T) {
	tr := &batch1FullTransport{
		fakeCleanupTransport: fakeCleanupTransport{
			fakeExecTransport: fakeExecTransport{
				doHandler: func(path string) (*http.Response, error) {
					switch path {
					case "/containers/json?all=1":
						return jsonResp(http.StatusOK, []map[string]any{}), nil
					case "/volumes":
						return jsonResp(http.StatusOK, map[string]any{
							"Volumes": []map[string]any{
								{"Name": "immich_backups", "Labels": map[string]string{"com.docker.compose.project": "immich"}},
							},
						}), nil
					}
					return jsonResp(http.StatusNotFound, map[string]any{}), nil
				},
			},
		},
	}
	ad := New("h1", tr)

	chk, err := ad.CheckComposeSaveDir(context.Background(), "immich", &platform.ProjectInfo{Name: "immich"}, "/opt/old-nginx", "")
	if err != nil {
		t.Fatalf("CheckComposeSaveDir failed: %v", err)
	}
	if len(chk.OrphanVolumes) != 0 {
		t.Fatalf("unrelated dir /opt/old-nginx must NOT pull in immich_backups, got %+v", chk.OrphanVolumes)
	}
}

func TestP0_6_InspectProjectComposeEditFailClosedOnProbeOrReadError(t *testing.T) {
	// 1) ProbeFileAccess 返回 I/O 错误时报错，绝不降级反推（即使 Docker API 仍可列出运行中容器）
	tr1 := &batch1FullTransport{
		fakeCleanupTransport: fakeCleanupTransport{
			fakeExecTransport: fakeExecTransport{
				doHandler: func(path string) (*http.Response, error) {
					switch path {
					case "/containers/json?all=1":
						return jsonResp(http.StatusOK, []map[string]any{
							{
								"Id":     "cid1",
								"Names":  []string{"/myapp-web-1"},
								"State":  "running",
								"Labels": map[string]string{"com.docker.compose.project": "myapp", "com.docker.compose.service": "web"},
							},
						}), nil
					case "/containers/cid1/json":
						return jsonResp(http.StatusOK, map[string]any{
							"Id":     "cid1",
							"Name":   "/myapp-web-1",
							"Config": map[string]any{"Image": "nginx:1.27", "Labels": map[string]string{"com.docker.compose.project": "myapp", "com.docker.compose.service": "web"}},
							"State":  map[string]any{"Status": "running", "Running": true},
						}), nil
					}
					return jsonResp(http.StatusNotFound, map[string]any{}), nil
				},
			},
		},
		probeFn: func(string) (transport.FileAccessState, error) {
			return transport.FileAccessState{}, errors.New("ssh channel broken")
		},
	}
	ad1 := New("h1", tr1)
	proj := &platform.ProjectInfo{Name: "myapp", WorkingDir: "/opt/myapp", ConfigFiles: []string{"/opt/myapp/compose.yaml"}}
	if _, err := ad1.InspectProjectComposeEdit(context.Background(), "myapp", proj); err == nil || !strings.Contains(err.Error(), "ssh channel broken") {
		t.Fatalf("expected ssh channel broken error when ProbeFileAccess fails, got %v", err)
	}

	// 2) 文件存在且可读但 ReadFile 报错时报错，绝不返回 PathMissing=false 的反推 YAML
	tr2 := &batch1FullTransport{
		probeFn: func(string) (transport.FileAccessState, error) {
			return transport.FileAccessState{Exists: true, Readable: true, Writable: true}, nil
		},
		readFileFn: func(string) ([]byte, error) {
			return nil, errors.New("file exceeds 2 MiB")
		},
	}
	ad2 := New("h1", tr2)
	if _, err := ad2.InspectProjectComposeEdit(context.Background(), "myapp", proj); err == nil {
		t.Fatalf("expected error when ReadFile fails on readable compose.yaml")
	}

	// 3) .env 遇到权限不足时降级返回空 EnvContent，不阻断 compose.yaml 编辑器打开
	tr3 := &batch1FullTransport{
		probeFn: func(string) (transport.FileAccessState, error) {
			return transport.FileAccessState{Exists: true, Readable: true, Writable: true}, nil
		},
		readFileFn: func(p string) ([]byte, error) {
			if strings.HasSuffix(p, "compose.yaml") {
				return []byte("services:\n  web:\n    image: nginx:1.27\n"), nil
			}
			return nil, os.ErrPermission
		},
	}
	ad3 := New("h1", tr3)
	if ins, err := ad3.InspectProjectComposeEdit(context.Background(), "myapp", proj); err != nil || ins == nil {
		t.Fatalf("expected graceful degradation when .env ReadFile returns permission denied, got ins=%v err=%v", ins, err)
	}
}
