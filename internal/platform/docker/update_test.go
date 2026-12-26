package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

func TestReplaceServiceImageInYAML_PreservesCommentsAndSiblingDatabase(t *testing.T) {
	orig := `# Custom compose file with comments
version: "3.9"
services:
  # Database service must NEVER be modified
  db:
    image: postgres:15.4 # keep pinned postgres
    restart: always
    volumes:
      - ./pgdata:/var/lib/postgresql/data
  app:
    # Main application service
    image: ghcr.io/immich-app/immich-server:v1.98.0 # inline comment
    depends_on:
      - db
    ports:
      - "2283:3001"
`
	updated, changed := replaceServiceImageInYAML([]byte(orig), "app", "ghcr.io/immich-app/immich-server:v1.99.0")
	if !changed {
		t.Fatalf("expected changed=true")
	}
	got := string(updated)
	if !strings.Contains(got, "image: postgres:15.4 # keep pinned postgres") {
		t.Fatalf("database service image was unexpectedly altered:\n%s", got)
	}
	if !strings.Contains(got, "image: ghcr.io/immich-app/immich-server:v1.99.0 # inline comment") {
		t.Fatalf("target service image was not updated or inline comment lost:\n%s", got)
	}
	if !strings.Contains(got, "# Custom compose file with comments") {
		t.Fatalf("top comment lost:\n%s", got)
	}
}

func TestUpdateProjectCompose_RestoresOriginalOnFailure(t *testing.T) {
	origYAML := "services:\n  web:\n    image: nginx:1.26.0\n"
	newYAML := "services:\n  web:\n    image: nginx:1.27.3\n"
	var calls []bool
	tr := &fakeExecTransport{
		files: map[string][]byte{
			"/opt/app/compose.yaml": []byte(origYAML),
		},
		composeProjHandler: func(_ string, pullAndRemoveOrphans bool) (string, error) {
			calls = append(calls, pullAndRemoveOrphans)
			if pullAndRemoveOrphans {
				return "pull failed", errors.New("compose up failed")
			}
			return "restored", nil
		},
	}
	ad := New("h1", tr)
	proj := &platform.ProjectInfo{
		Name:        "app",
		WorkingDir:  "/opt/app",
		ConfigFiles: []string{"compose.yaml"},
	}
	err := ad.UpdateProjectCompose(context.Background(), "app", proj, newYAML, nil)
	if err == nil {
		t.Fatal("expected UpdateProjectCompose error on compose failure")
	}
	if string(tr.files["/opt/app/compose.yaml"]) != origYAML {
		t.Fatalf("expected original compose.yaml to be restored, got:\n%s", string(tr.files["/opt/app/compose.yaml"]))
	}
	if len(calls) != 2 || !calls[0] || calls[1] {
		t.Fatalf("expected [pull+up=true, restore_up=false], got %v", calls)
	}
}

type fakeExecTransport struct {
	doHandler          func(path string) (*http.Response, error)
	reqHandler         func(method, path string, body []byte) (*http.Response, error)
	composeSvcHandler  func(workDir, projectName, serviceName string, startContainer bool) (string, error)
	composeProjHandler func(workDir string, pullAndRemoveOrphans bool) (string, error)
	files              map[string][]byte
}

func (f *fakeExecTransport) Mode() transport.Mode { return transport.ModeLocal }
func (f *fakeExecTransport) Close() error         { return nil }
func (f *fakeExecTransport) DoDocker(_ context.Context, path string) (*http.Response, error) {
	if f.doHandler == nil {
		return nil, io.EOF
	}
	return f.doHandler(path)
}
func (f *fakeExecTransport) ReadFile(_ context.Context, path string) ([]byte, error) {
	if b, ok := f.files[path]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}
func (f *fakeExecTransport) RequestDocker(_ context.Context, method, path string, body io.Reader, _ map[string]string) (*http.Response, error) {
	var b []byte
	if body != nil {
		b, _ = io.ReadAll(body)
	}
	return f.reqHandler(method, path, b)
}
func (f *fakeExecTransport) WriteFileAtomic(_ context.Context, path string, content []byte, _ string) error {
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[path] = content
	return nil
}
func (f *fakeExecTransport) ExecComposeService(_ context.Context, workDir string, _, _ []string, projectName, serviceName string, startContainer bool) (string, error) {
	if f.composeSvcHandler != nil {
		return f.composeSvcHandler(workDir, projectName, serviceName, startContainer)
	}
	return "compose ok", nil
}
func (f *fakeExecTransport) ExecComposeProject(_ context.Context, workDir string, _, _ []string, _ string, pullAndRemoveOrphans bool) (string, error) {
	if f.composeProjHandler != nil {
		return f.composeProjHandler(workDir, pullAndRemoveOrphans)
	}
	return "compose project ok", nil
}

var _ transport.ExecutableTransport = (*fakeExecTransport)(nil)

func jsonHTTPResp(status int, payload any) *http.Response {
	b, _ := json.Marshal(payload)
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func TestPullImageStream_LayerProgress(t *testing.T) {
	streamLines := strings.Join([]string{
		`{"status":"Pulling from library/nginx","id":"1.27"}`,
		`{"status":"Pulling fs layer","id":"a1b2c3d4e5f6"}`,
		`{"status":"Pulling fs layer","id":"b2c3d4e5f6a1"}`,
		`{"status":"Downloading","id":"a1b2c3d4e5f6","progressDetail":{"current":500,"total":1000}}`,
		`{"status":"Download complete","id":"a1b2c3d4e5f6"}`,
		`{"status":"Pull complete","id":"a1b2c3d4e5f6"}`,
		`{"status":"Already exists","id":"b2c3d4e5f6a1"}`,
		`{"status":"Digest: sha256:1111111111111111111111111111111111111111111111111111111111111111"}`,
	}, "\n")

	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			return jsonHTTPResp(200, map[string]any{
				"Id":          "sha256:newimg1234567890",
				"RepoDigests": []string{"nginx@sha256:1111111111111111111111111111111111111111111111111111111111111111"},
			}), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(streamLines)),
			}, nil
		},
	}
	ad := New("local", tr)
	var events []platform.PullProgress
	imgID, digest, err := ad.pullImageStream(context.Background(), tr, "nginx:1.27", "", func(p platform.PullProgress) {
		events = append(events, p)
	})
	if err != nil {
		t.Fatalf("pullImageStream failed: %v", err)
	}
	if imgID != "sha256:newimg1234567890" {
		t.Fatalf("unexpected imgID: %s", imgID)
	}
	if !strings.HasPrefix(digest, "sha256:111111") {
		t.Fatalf("unexpected digest: %s", digest)
	}
	if len(events) == 0 {
		t.Fatalf("expected progress events")
	}
	last := events[len(events)-1]
	if last.TotalLayers != 2 || last.CompletedLayers != 2 {
		t.Fatalf("expected 2/2 layers completed, got %+v", last)
	}
	if len(last.Layers) != 2 || last.Layers[0].ID != "a1b2c3d4e5f6" || last.Layers[0].Status != "done" || last.Layers[1].Status != "done" {
		t.Fatalf("expected ordered Layers slice with done status, got %+v", last.Layers)
	}
	var allChunks strings.Builder
	for _, ev := range events {
		allChunks.WriteString(ev.LogChunk)
	}
	if !strings.Contains(allChunks.String(), "a1b2c3d4e5f6") || !strings.Contains(allChunks.String(), "\r\n") {
		t.Fatalf("expected formatted terminal LogChunk output, got %q", allChunks.String())
	}
}

func TestPullImageStreamWithSizes_ZeroStartAndAccurateManifestTotal(t *testing.T) {
	streamLines := strings.Join([]string{
		`{"status":"Pulling from homeassistant/home-assistant","id":"latest"}`,
		`{"status":"Pulling fs layer","id":"111111111111"}`,
		`{"status":"Pulling fs layer","id":"222222222222"}`,
		`{"status":"Pulling fs layer","id":"333333333333"}`,
		`{"status":"Already exists","id":"111111111111"}`,
		`{"status":"Waiting","id":"333333333333"}`,
		// 小层先下载完成并进入解压（解压大小 90MB > 压缩大小 10MB）
		`{"status":"Downloading","id":"222222222222","progressDetail":{"current":10000000,"total":10000000}}`,
		`{"status":"Download complete","id":"222222222222"}`,
		`{"status":"Extracting","id":"222222222222","progressDetail":{"current":45000000,"total":90000000}}`,
		`{"status":"Pull complete","id":"222222222222"}`,
		// 大层随后下载完成
		`{"status":"Downloading","id":"333333333333","progressDetail":{"current":95000000,"total":190000000}}`,
		`{"status":"Pull complete","id":"333333333333"}`,
	}, "\n")

	layerSizes := map[string]int64{
		"111111111111": 50_000_000,  // Already exists -> 不计入需下载体积
		"222222222222": 10_000_000,  // 待拉取小层 10MB
		"333333333333": 190_000_000, // 待拉取大层 190MB（共 200MB 待拉取）
	}

	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			return jsonHTTPResp(200, map[string]any{
				"Id":          "sha256:ha1234567890",
				"RepoDigests": []string{"homeassistant/home-assistant@sha256:2222222222222222222222222222222222222222222222222222222222222222"},
			}), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(streamLines)),
			}, nil
		},
	}

	ad := New("local", tr)
	var events []platform.PullProgress
	_, _, err := ad.pullImageStreamWithSizes(context.Background(), tr, "homeassistant/home-assistant:latest", "", layerSizes, func(p platform.PullProgress) {
		events = append(events, p)
	})
	if err != nil {
		t.Fatalf("pullImageStreamWithSizes failed: %v", err)
	}

	// 1. 尚未产生实际下载前的事件（Pulling fs layer / Waiting / Already exists）必须保持 0%
	for i := 0; i < 6; i++ {
		if events[i].Percent != 0 {
			t.Fatalf("event[%d] (%s) expected 0%% before real download starts, got %d%%", i, events[i].StatusText, events[i].Percent)
		}
	}

	// 2. 小层（10MB）进入 Extracting（90MB 解压流）及完成时：
	//    总镜像真实体积稳定锁定为 250MB（50MB 本地已复用 + 200MB 待拉取，绝不被 90MB 解压大小污染），已就绪为 60MB（50MB + 10MB）
	extractEv := events[8]
	doneSmallEv := events[9]
	if extractEv.TotalBytes != 250_000_000 || extractEv.DownloadedBytes != 60_000_000 {
		t.Fatalf("extracting must report full image bytes 60MB/250MB without extract-size pollution, got %d / %d", extractEv.DownloadedBytes, extractEv.TotalBytes)
	}
	if doneSmallEv.Percent < 15 || doneSmallEv.Percent > 30 {
		t.Fatalf("after 60MB of 250MB ready, percent should reflect ~20%%, got %d%%", doneSmallEv.Percent)
	}

	// 3. 全部层完成后到达 85%（250MB / 250MB）
	finalEv := events[len(events)-1]
	if finalEv.Percent != 85 || finalEv.DownloadedBytes != 250_000_000 || finalEv.TotalBytes != 250_000_000 {
		t.Fatalf("expected final pull 85%% (250MB/250MB), got pct=%d (%d/%d)", finalEv.Percent, finalEv.DownloadedBytes, finalEv.TotalBytes)
	}
}

func TestRecreateContainerViaEngine_StoppedContainerStaysStopped(t *testing.T) {
	var calls []string
	var createdBody map[string]any

	tr := &fakeExecTransport{
		reqHandler: func(method, path string, body []byte) (*http.Response, error) {
			calls = append(calls, method+" "+path)
			if strings.HasPrefix(path, "/containers/create") {
				_ = json.Unmarshal(body, &createdBody)
				return jsonHTTPResp(201, map[string]any{"Id": "newcid999"}), nil
			}
			return jsonHTTPResp(204, nil), nil
		},
	}
	ad := New("local", tr)
	rawInspect := map[string]any{
		"Name": "/my-stopped-tool",
		"Config": map[string]any{
			"Image":  "busybox:1.35",
			"Env":    []string{"FOO=bar"},
			"Labels": map[string]any{"custom.label": "val"},
		},
		"HostConfig": map[string]any{
			"Binds": []string{"/host/data:/data"},
		},
		"NetworkSettings": map[string]any{
			"Networks": map[string]any{
				"bridge": map[string]any{
					"Aliases": []string{"tool-alias"},
				},
			},
		},
	}

	newID, err := ad.recreateContainerViaEngine(context.Background(), tr, "oldcid111", rawInspect, "busybox:1.36", false)
	if err != nil {
		t.Fatalf("recreateContainerViaEngine failed: %v", err)
	}
	if newID != "newcid999" {
		t.Fatalf("expected newcid999, got %s", newID)
	}
	for _, c := range calls {
		if strings.Contains(c, "/start") || strings.Contains(c, "/stop") {
			t.Fatalf("stopped container must NOT be stopped or started during recreation, got call: %s (all: %v)", c, calls)
		}
	}
	if createdBody["Image"] != "busybox:1.36" {
		t.Fatalf("expected Image=busybox:1.36 in create payload, got %v", createdBody["Image"])
	}
}

func TestRecreateContainerViaEngine_RestoresOldContainerOnStartFailure(t *testing.T) {
	var calls []string
	tr := &fakeExecTransport{
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			calls = append(calls, method+" "+path)
			if strings.HasPrefix(path, "/containers/create") {
				return jsonHTTPResp(201, map[string]any{"Id": "newcid_broken"}), nil
			}
			if path == "/containers/newcid_broken/start" {
				return jsonHTTPResp(500, map[string]any{"message": "port conflict"}), nil
			}
			return jsonHTTPResp(204, nil), nil
		},
	}
	ad := New("local", tr)
	rawInspect := map[string]any{
		"Name":   "/my-running-app",
		"Config": map[string]any{"Image": "app:1.0"},
	}
	_, err := ad.recreateContainerViaEngine(context.Background(), tr, "oldcid111", rawInspect, "app:2.0", true)
	if err == nil {
		t.Fatalf("expected error when new container fails to start")
	}
	joined := strings.Join(calls, " | ")
	if !strings.Contains(joined, "DELETE /containers/newcid_broken?force=1") {
		t.Fatalf("expected broken new container to be deleted, calls: %s", joined)
	}
	if !strings.Contains(joined, "POST /containers/oldcid111/rename?name=my-running-app") {
		t.Fatalf("expected old container name to be restored, calls: %s", joined)
	}
	if !strings.Contains(joined, "POST /containers/oldcid111/start") {
		t.Fatalf("expected old running container to be restarted, calls: %s", joined)
	}
}

func TestUpdateService_DetectsExternalConflict(t *testing.T) {
	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			if strings.HasPrefix(path, "/containers/json") {
				return jsonHTTPResp(200, []map[string]any{
					{"Id": "cid123", "Names": []string{"/web"}},
				}), nil
			}
			return jsonHTTPResp(200, map[string]any{
				"Id":    "cid123",
				"Name":  "/web",
				"Image": "sha256:actual_different_image_id",
				"State": map[string]any{"Running": true, "Status": "running"},
			}), nil
		},
	}
	ad := New("local", tr)
	_, err := ad.UpdateService(context.Background(), platform.UpdateRequest{
		Source:          platform.SourceStandalone,
		AppName:         "web",
		ServiceName:     "web",
		ExpectedImageID: "sha256:expected_old_image_id",
		TargetImageRef:  "nginx:1.27",
	}, nil)
	if err == nil {
		t.Fatalf("expected conflict error")
	}
	var ue *platform.UpdateError
	if !errors.As(err, &ue) || ue.Code != "external_conflict" {
		t.Fatalf("expected external_conflict UpdateError, got: %v", err)
	}
}

func TestStandaloneConfig_ReadDiffsImageEnvAndUpdateOverridesPorts(t *testing.T) {
	var createdBody map[string]any
	curImgID := "sha256:oldimg1"
	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			switch {
			case strings.HasPrefix(path, "/containers/json"):
				return jsonHTTPResp(200, []map[string]any{
					{"Id": "cid-sa", "Names": []string{"/jellyfin"}},
				}), nil
			case strings.HasPrefix(path, "/containers/cid-sa/json"), strings.HasPrefix(path, "/containers/cid-new/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":    "cid-sa",
					"Name":  "/jellyfin",
					"Image": curImgID,
					"State": map[string]any{"Running": true, "Status": "running"},
					"Config": map[string]any{
						"Image": "jellyfin/jellyfin:10.9.0",
						"Env":   []string{"PATH=/usr/local/bin:/usr/bin", "TZ=Asia/Shanghai", "PUID=1000"},
					},
					"HostConfig": map[string]any{
						"PortBindings": map[string]any{
							"8096/tcp": []map[string]string{{"HostIp": "0.0.0.0", "HostPort": "8096"}},
						},
					},
					"Mounts": []map[string]any{
						{"Source": "/srv/media", "Destination": "/media", "RW": false},
					},
				}), nil
			case strings.Contains(path, "oldimg1"):
				return jsonHTTPResp(200, map[string]any{
					"Id":     "sha256:oldimg1",
					"Config": map[string]any{"Env": []string{"PATH=/usr/local/bin:/usr/bin"}},
				}), nil
			default:
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:newimg2",
					"RepoDigests": []string{"jellyfin/jellyfin@sha256:2222222222222222222222222222222222222222222222222222222222222222"},
				}), nil
			}
		},
		reqHandler: func(method, path string, body []byte) (*http.Response, error) {
			if strings.HasPrefix(path, "/images/create") {
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Pull complete","id":"112233445566"}` + "\n")),
				}, nil
			}
			if strings.HasPrefix(path, "/containers/create") {
				_ = json.Unmarshal(body, &createdBody)
				curImgID = "sha256:newimg2"
				return jsonHTTPResp(201, map[string]any{"Id": "cid-new"}), nil
			}
			return jsonHTTPResp(204, nil), nil
		},
	}

	ad := New("local", tr)
	cfg, err := ad.GetStandaloneConfig(context.Background(), "jellyfin", "main")
	if err != nil {
		t.Fatalf("GetStandaloneConfig failed: %v", err)
	}
	if !cfg.Editable || len(cfg.Env) != 2 || cfg.Env[0].Key != "TZ" {
		t.Fatalf("expected image default PATH stripped and 2 user env vars returned, got %+v", cfg)
	}
	if len(cfg.Ports) != 1 || cfg.Ports[0].ContainerPort != "8096" || len(cfg.Volumes) != 1 || cfg.Volumes[0].Mode != "ro" {
		t.Fatalf("unexpected ports/volumes: %+v", cfg)
	}

	res, err := ad.UpdateStandaloneConfig(context.Background(), platform.StandaloneUpdateRequest{
		AppName:         "jellyfin",
		ServiceName:     "main",
		ExpectedImageID: "sha256:oldimg1",
		OldImageRef:     "jellyfin/jellyfin:10.9.0",
		TargetImageRef:  "jellyfin/jellyfin:10.10.0",
		Env:             []platform.EnvVar{{Key: "TZ", Value: "UTC"}},
		Ports:           []platform.PortBinding{{HostIP: "127.0.0.1", HostPort: "18096", ContainerPort: "8096", Protocol: "tcp"}},
	}, nil)
	if err != nil || res.NewImageID != "sha256:newimg2" {
		t.Fatalf("UpdateStandaloneConfig failed: res=%+v err=%v", res, err)
	}
	hc, _ := createdBody["HostConfig"].(map[string]any)
	pbs, _ := hc["PortBindings"].(map[string]any)
	if pbs == nil || pbs["8096/tcp"] == nil {
		t.Fatalf("expected overridden PortBindings in create payload, got %+v", createdBody)
	}
}

type fakeOptionsExecTransport struct {
	fakeExecTransport
	recordedPull          []bool
	recordedRemoveOrphans []bool
}

func (f *fakeOptionsExecTransport) ExecComposeProjectWithOptions(
	_ context.Context,
	workDir string,
	_, _ []string,
	_ string,
	pullImages, removeOrphans bool,
	_ func(string),
) (string, error) {
	f.recordedPull = append(f.recordedPull, pullImages)
	f.recordedRemoveOrphans = append(f.recordedRemoveOrphans, removeOrphans)
	if f.composeProjHandler != nil {
		return f.composeProjHandler(workDir, removeOrphans)
	}
	return "ok", nil
}

func TestUpdateProjectCompose_ServiceRemovalGuardAndMultiFileAndRepoSwap(t *testing.T) {
	origPrimary := "services:\n  web:\n    image: repo-a.example.com/app/web:1.0\n  db:\n    image: postgres:16-alpine\n"
	tr := &fakeOptionsExecTransport{
		fakeExecTransport: fakeExecTransport{
			files: map[string][]byte{
				"/opt/stack/compose.yaml": []byte(origPrimary),
			},
			doHandler: func(path string) (*http.Response, error) {
				if path == "/containers/json?all=1" {
					return jsonResp(http.StatusOK, []map[string]any{}), nil
				}
				return jsonResp(http.StatusNotFound, map[string]any{}), nil
			},
		},
	}
	ad := New("h1", tr)
	proj := &platform.ProjectInfo{
		Name:        "stack",
		WorkingDir:  "/opt/stack",
		ConfigFiles: []string{"compose.yaml"},
	}

	// 1. 未确认时遗漏 db：必须直接拒绝，不改写文件，不调用 compose 执行
	omittedDB := "services:\n  web:\n    image: repo-a.example.com/app/web:1.1\n"
	err := ad.UpdateProjectCompose(context.Background(), "stack", proj, omittedDB, nil)
	var csrErr *platform.ComposeServicesRemovedError
	if !errors.As(err, &csrErr) {
		t.Fatalf("expected ComposeServicesRemovedError when db is omitted without confirmation, got %v", err)
	}
	if len(csrErr.RemovedServices) != 1 || csrErr.RemovedServices[0] != "db" {
		t.Fatalf("expected removed=[db], got %+v", csrErr)
	}
	if string(tr.files["/opt/stack/compose.yaml"]) != origPrimary {
		t.Fatal("compose.yaml must NOT be overwritten when service removal is unconfirmed")
	}
	if len(tr.recordedPull) != 0 {
		t.Fatalf("compose execution must NOT run when service removal is unconfirmed, got %v", tr.recordedPull)
	}

	// 2. 同一服务仅更换镜像仓库地址（repo-a -> ghcr.io）：不属于服务减少，应正常更新且不传 --remove-orphans
	repoSwapped := "services:\n  web:\n    image: ghcr.io/app/web:1.1\n  db:\n    image: postgres:16-alpine\n"
	if err := ad.UpdateProjectCompose(context.Background(), "stack", proj, repoSwapped, nil); err != nil {
		t.Fatalf("image repo swap must not be blocked: %v", err)
	}
	if len(tr.recordedPull) != 1 || !tr.recordedPull[0] || tr.recordedRemoveOrphans[0] {
		t.Fatalf("normal update must run pull=true removeOrphans=false, got pull=%v orphans=%v", tr.recordedPull, tr.recordedRemoveOrphans)
	}

	// 3. 多 Compose 文件场景：db 定义在 compose.override.yaml 中，主文件不含 db 不应误判缺失
	tr.files["/opt/stack/compose.yaml"] = []byte("services:\n  web:\n    image: ghcr.io/app/web:1.0\n")
	tr.files["/opt/stack/compose.override.yaml"] = []byte("services:\n  db:\n    image: postgres:16-alpine\n")
	multiProj := &platform.ProjectInfo{
		Name:        "stack",
		WorkingDir:  "/opt/stack",
		ConfigFiles: []string{"compose.yaml", "compose.override.yaml"},
	}
	if err := ad.UpdateProjectCompose(context.Background(), "stack", multiProj, omittedDB, nil); err != nil {
		t.Fatalf("multi-file compose with db in override must not report db removed: %v", err)
	}

	// 4. 用户显式确认移除旧服务（ConfirmRemoveServices=true）：放行更新并传递 removeOrphans=true
	tr.files["/opt/stack/compose.yaml"] = []byte(origPrimary)
	tr.recordedPull = nil
	tr.recordedRemoveOrphans = nil
	if err := ad.UpdateProjectComposeWithOptions(context.Background(), "stack", proj, omittedDB, platform.ComposeUpdateOptions{
		ConfirmRemoveServices: true,
	}, nil); err != nil {
		t.Fatalf("confirmed service removal failed: %v", err)
	}
	if len(tr.recordedPull) != 1 || !tr.recordedPull[0] || !tr.recordedRemoveOrphans[0] {
		t.Fatalf("confirmed service removal must run pull=true removeOrphans=true, got pull=%v orphans=%v", tr.recordedPull, tr.recordedRemoveOrphans)
	}
}

func TestUpdateProjectCompose_ReportsRollbackRebuildError(t *testing.T) {
	origYAML := "services:\n  web:\n    image: nginx:1.26.0\n"
	newYAML := "services:\n  web:\n    image: nginx:1.27.3\n"
	tr := &fakeExecTransport{
		files: map[string][]byte{
			"/opt/app/compose.yaml": []byte(origYAML),
		},
		composeProjHandler: func(_ string, pullAndRemoveOrphans bool) (string, error) {
			if pullAndRemoveOrphans {
				return "", errors.New("new compose up failed")
			}
			return "", errors.New("rollback up also failed")
		},
	}
	ad := New("h1", tr)
	proj := &platform.ProjectInfo{
		Name:        "app",
		WorkingDir:  "/opt/app",
		ConfigFiles: []string{"compose.yaml"},
	}
	err := ad.UpdateProjectCompose(context.Background(), "app", proj, newYAML, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "compose_rebuild_err") && !strings.Contains(err.Error(), "rollback up also failed") {
		t.Fatalf("expected rollback rebuild failure to be surfaced, got %v", err)
	}
}

func TestPullImageStream_AutoRetriesTransientEOFAndOverwritesRetryingLine(t *testing.T) {
	origDelay := pullRetryBaseDelay
	pullRetryBaseDelay = 5 * time.Millisecond
	defer func() { pullRetryBaseDelay = origDelay }()

	pullCalls := 0
	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			if strings.Contains(path, "/images/") && strings.HasSuffix(path, "/json") {
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:pulled123456",
					"RepoDigests": []string{"homeassistant/home-assistant@sha256:abcdef123456"},
				}), nil
			}
			return jsonHTTPResp(404, nil), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			if method == http.MethodPost && strings.HasPrefix(path, "/images/create") {
				pullCalls++
				if pullCalls == 1 {
					stream := strings.Join([]string{
						`{"id":"d39b05c796cb","status":"Retrying in 2 seconds"}`,
						`{"id":"d39b05c796cb","status":"Retrying in 1 second"}`,
						`{"error":"EOF"}`,
					}, "\n") + "\n"
					return &http.Response{
						StatusCode: 200,
						Body:       io.NopCloser(strings.NewReader(stream)),
					}, nil
				}
				stream := strings.Join([]string{
					`{"id":"d39b05c796cb","status":"Already exists"}`,
					`{"id":"eb516ffa6b74","status":"Pull complete"}`,
				}, "\n") + "\n"
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(stream)),
				}, nil
			}
			return jsonHTTPResp(200, nil), nil
		},
	}

	ad := New("h1", tr)
	var chunks strings.Builder
	imgID, digest, err := ad.pullImageStream(context.Background(), tr, "homeassistant/home-assistant:latest", "", func(p platform.PullProgress) {
		chunks.WriteString(p.LogChunk)
	})
	if err != nil {
		t.Fatalf("expected auto-retry to recover from transient EOF, got err=%v", err)
	}
	if pullCalls != 2 {
		t.Fatalf("expected 2 pull attempts, got %d", pullCalls)
	}
	if imgID != "sha256:pulled123456" || digest != "sha256:abcdef123456" {
		t.Fatalf("unexpected image inspect result: id=%q digest=%q", imgID, digest)
	}
	logs := chunks.String()
	if !strings.Contains(logs, "\r\x1b[2K\x1b[33md39b05c796cb\x1b[0m: Retrying in 2 seconds") {
		t.Fatalf("expected Retrying countdown to overwrite on same line, got logs=%q", logs)
	}
	if !strings.Contains(logs, "正在自动接着下载剩余镜像层") {
		t.Fatalf("expected auto-resume notice in logs, got logs=%q", logs)
	}
}

func TestPullImageStream_CachedPrefixNeverFlashes100Percent(t *testing.T) {
	streamLines := strings.Join([]string{
		`{"status":"Pulling from decolua/9router","id":"0.5.131"}`,
		`{"status":"Already exists","id":"881fc932939e"}`,
		`{"status":"Already exists","id":"2a9491572f6e"}`,
		`{"status":"Already exists","id":"df11f9b3da94"}`,
		`{"status":"Already exists","id":"071409a40254"}`,
		`{"status":"Pulling fs layer","id":"401a0f2278eb"}`,
		`{"status":"Pulling fs layer","id":"4f4fb700ef54"}`,
		`{"status":"Pulling fs layer","id":"91b2382d0a83"}`,
		`{"status":"Pulling fs layer","id":"7dd59e6ad496"}`,
		`{"status":"Waiting","id":"7dd59e6ad496"}`,
		`{"status":"Downloading","id":"401a0f2278eb","progressDetail":{"current":50,"total":100}}`,
		`{"status":"Pull complete","id":"401a0f2278eb"}`,
		`{"status":"Pull complete","id":"4f4fb700ef54"}`,
		`{"status":"Pull complete","id":"91b2382d0a83"}`,
		`{"status":"Pull complete","id":"7dd59e6ad496"}`,
		`{"status":"Status: Downloaded newer image for ghcr.io/decolua/9router:0.5.131"}`,
	}, "\n")

	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			return jsonHTTPResp(200, map[string]any{
				"Id":          "sha256:9router05131",
				"RepoDigests": []string{"ghcr.io/decolua/9router@sha256:3333333333333333333333333333333333333333333333333333333333333333"},
			}), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(streamLines)),
			}, nil
		},
	}

	ad := New("local", tr)
	var events []platform.PullProgress
	_, _, err := ad.pullImageStream(context.Background(), tr, "ghcr.io/decolua/9router:0.5.131", "", func(p platform.PullProgress) {
		events = append(events, p)
	})
	if err != nil {
		t.Fatalf("pullImageStream failed: %v", err)
	}

	// 前 5 个事件（标题 + 4 条 Already exists）及随后 4 条未刷完的 Pulling fs layer 严禁暴露半截 Layers（如 1/1、4/4 或 4/5）
	for i := 0; i < 9; i++ {
		if len(events[i].Layers) != 0 || events[i].TotalLayers != 0 {
			t.Fatalf("event[%d] (%s) leaked partial layers %d/%d before registration completed", i, events[i].StatusText, events[i].CompletedLayers, events[i].TotalLayers)
		}
	}
	// 第 10 个事件（Waiting，即第二阶段首个事件）一次性完整展开 4/8，绝无回缩
	if events[9].TotalLayers != 8 || events[9].CompletedLayers != 4 || len(events[9].Layers) != 8 {
		t.Fatalf("expected first visible layer snapshot to open cleanly at 4/8, got %d/%d", events[9].CompletedLayers, events[9].TotalLayers)
	}
}

func TestPullImageWithMirrorPairs_PreservesDigestAndSkipsStaleMirror(t *testing.T) {
	staleDigest := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	wantDigest := "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	var pulledRefs []string
	var deletedMirrorTag bool

	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			if strings.Contains(path, "stale.mirror.example") {
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:oldimg",
					"RepoDigests": []string{"stale.mirror.example/owner/app@" + staleDigest},
				}), nil
			}
			if strings.Contains(path, "fresh.mirror.example") {
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:newimg",
					"RepoDigests": []string{"fresh.mirror.example/owner/app@" + wantDigest},
				}), nil
			}
			// Simulate Docker stripping mirror RepoDigests after retag + rmi of mirror tag
			return jsonHTTPResp(200, map[string]any{
				"Id":          "sha256:newimg",
				"RepoDigests": []string{},
			}), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			if method == http.MethodPost && strings.HasPrefix(path, "/images/create?") {
				pulledRefs = append(pulledRefs, path)
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Status: Image is up to date"}` + "\n")),
				}, nil
			}
			if method == http.MethodDelete && strings.Contains(path, "stale.mirror.example") {
				deletedMirrorTag = true
			}
			return jsonHTTPResp(200, map[string]any{}), nil
		},
	}

	ad := New("local", tr)
	pairs := []platform.MirrorPair{
		{Source: "ghcr.io", URLs: []string{"https://stale.mirror.example", "https://fresh.mirror.example"}},
	}
	imgID, repoDigest, err := ad.pullImageWithMirrorPairs(
		context.Background(),
		tr,
		"ghcr.io/owner/app:1.2.0",
		"",
		nil,
		pairs,
		nil,
		"ghcr.io/owner/app@"+wantDigest,
	)
	if err != nil {
		t.Fatalf("pullImageWithMirrorPairs failed: %v", err)
	}
	if imgID != "sha256:newimg" {
		t.Fatalf("expected sha256:newimg, got %q", imgID)
	}
	if !deletedMirrorTag {
		t.Fatal("expected stale mirror tag to be cleaned up when digest mismatches expected target")
	}
	if len(pulledRefs) != 2 {
		t.Fatalf("expected stale mirror then fresh mirror (2 pulls), got %v", pulledRefs)
	}
	if repoDigest != wantDigest {
		t.Fatalf("expected preserved digest %q even after Docker stripped mirror RepoDigests, got %q", wantDigest, repoDigest)
	}
}

func TestUpdateStandaloneConfig_VerifyFailureRollsBackToBackupContainer(t *testing.T) {
	var calls []string
	activeCID := "cid-orig"
	activeImg := "sha256:oldimg"
	healthStatus := "healthy"

	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			switch {
			case strings.HasPrefix(path, "/containers/json"):
				return jsonHTTPResp(200, []map[string]any{
					{"Id": activeCID, "Names": []string{"/redis-prod"}},
				}), nil
			case strings.HasPrefix(path, "/containers/"+activeCID+"/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":    activeCID,
					"Name":  "/redis-prod",
					"Image": activeImg,
					"State": map[string]any{
						"Running": true,
						"Status":  "running",
						"Health":  map[string]any{"Status": healthStatus},
					},
					"Config":     map[string]any{"Image": "redis:7.2"},
					"HostConfig": map[string]any{},
				}), nil
			case strings.Contains(path, "oldimg"):
				return jsonHTTPResp(200, map[string]any{"Id": "sha256:oldimg", "Config": map[string]any{}}), nil
			default:
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:newimg",
					"RepoDigests": []string{"redis@sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"},
				}), nil
			}
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			calls = append(calls, method+" "+path)
			switch {
			case method == http.MethodPost && strings.HasPrefix(path, "/images/create?"):
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Pull complete"}` + "\n")),
				}, nil
			case method == http.MethodPost && strings.HasPrefix(path, "/containers/create?"):
				activeCID = "cid-new-broken"
				activeImg = "sha256:newimg"
				// Simulate container crashing right after start so verifyUpdatedService sees Running=false
				return jsonHTTPResp(201, map[string]any{"Id": "cid-new-broken"}), nil
			case method == http.MethodPost && path == "/containers/cid-new-broken/start":
				return jsonHTTPResp(204, nil), nil
			case method == http.MethodDelete && strings.HasPrefix(path, "/containers/cid-new-broken"):
				activeCID = "cid-orig"
				activeImg = "sha256:oldimg"
				return jsonHTTPResp(204, nil), nil
			default:
				return jsonHTTPResp(204, nil), nil
			}
		},
	}

	// Override container inspect for cid-new-broken to simulate immediate crash after start (Running=false)
	origDo := tr.doHandler
	tr.doHandler = func(path string) (*http.Response, error) {
		if strings.HasPrefix(path, "/containers/cid-new-broken/json") {
			return jsonHTTPResp(200, map[string]any{
				"Id":    "cid-new-broken",
				"Name":  "/redis-prod",
				"Image": "sha256:newimg",
				"State": map[string]any{"Running": false, "Status": "exited"},
			}), nil
		}
		return origDo(path)
	}

	ad := New("local", tr)
	_, err := ad.UpdateStandaloneConfig(context.Background(), platform.StandaloneUpdateRequest{
		AppName:         "redis-prod",
		ServiceName:     "redis-prod",
		ExpectedImageID: "sha256:oldimg",
		OldImageRef:     "redis:7.2",
		TargetImageRef:  "redis:7.4",
	}, nil)
	if err == nil {
		t.Fatal("expected verify_failed when new container exits immediately after start")
	}
	joined := strings.Join(calls, " | ")
	if strings.Contains(joined, "DELETE /containers/cid-orig") {
		t.Fatalf("backup container cid-orig MUST NOT be deleted before verifyUpdatedService succeeds! calls: %s", joined)
	}
	if !strings.Contains(joined, "DELETE /containers/cid-new-broken?force=1") {
		t.Fatalf("expected failed new container cid-new-broken to be removed on verify failure, calls: %s", joined)
	}
	if !strings.Contains(joined, "POST /containers/cid-orig/rename?name=redis-prod") || !strings.Contains(joined, "POST /containers/cid-orig/start") {
		t.Fatalf("expected backup container cid-orig to be renamed back and restarted on verify failure, calls: %s", joined)
	}
}

func TestApplyStandaloneOverrides_AnonymousVolsTmpfsHostNetAndRetryCount(t *testing.T) {
	payload := map[string]any{
		"Image": "redis:7.4",
		"ExposedPorts": map[string]any{
			"6379/tcp": map[string]any{},
			"9121/tcp": map[string]any{}, // container-only exposed port
		},
		"HostConfig": map[string]any{
			"PortBindings": map[string]any{
				"6379/tcp": []map[string]string{{"HostIp": "", "HostPort": "6379"}},
			},
			"Mounts": []any{
				map[string]any{"Type": "tmpfs", "Target": "/run"},
				map[string]any{"Type": "bind", "Source": "/old", "Target": "/data"},
			},
			"RestartPolicy": map[string]any{"Name": "on-failure", "MaximumRetryCount": 5},
		},
	}

	vols := []platform.VolumeBinding{
		{HostPath: "", ContainerPath: "/data", Mode: "rw"}, // anonymous volume
	}
	ports := []platform.PortBinding{
		{HostPort: "16379", ContainerPort: "6379", Protocol: "tcp"},
	}
	rp := "on-failure"
	applyStandaloneOverrides(payload, nil, &standaloneOverrides{
		ports:         &ports,
		volumes:       &vols,
		restartPolicy: &rp,
	})

	// 1. Anonymous volume placed in payload["Volumes"]["/data"], NOT bare "/data" in HostConfig.Binds
	pVols, _ := payload["Volumes"].(map[string]any)
	if _, ok := pVols["/data"]; !ok {
		t.Fatalf("expected anonymous volume /data in payload[Volumes], got %+v", payload["Volumes"])
	}
	hc := payload["HostConfig"].(map[string]any)
	if binds := toStringSlice(hc["Binds"]); len(binds) != 0 {
		t.Fatalf("expected empty HostConfig.Binds for pure anonymous volume, got %v", binds)
	}

	// 2. tmpfs mount preserved in HostConfig.Mounts
	keptMounts, _ := hc["Mounts"].([]any)
	if len(keptMounts) != 1 {
		t.Fatalf("expected 1 preserved tmpfs mount, got %+v", hc["Mounts"])
	}

	// 3. Container-only ExposedPort 9121/tcp preserved alongside updated 6379/tcp
	exp, _ := payload["ExposedPorts"].(map[string]any)
	if _, ok := exp["9121/tcp"]; !ok {
		t.Fatalf("expected container-only ExposedPort 9121/tcp preserved, got %+v", exp)
	}

	// 4. RestartPolicy MaximumRetryCount=5 preserved when keeping on-failure
	rpMap, _ := hc["RestartPolicy"].(map[string]any)
	if rpMap["Name"] != "on-failure" || rpMap["MaximumRetryCount"] != 5 {
		t.Fatalf("expected on-failure MaximumRetryCount=5 preserved, got %+v", rpMap)
	}

	// 5. Switching to host network clears PortBindings
	nmHost := "host"
	applyStandaloneOverrides(payload, nil, &standaloneOverrides{networkMode: &nmHost})
	if _, exists := hc["PortBindings"]; exists {
		t.Fatalf("expected PortBindings cleared when switching to host network, got %+v", hc["PortBindings"])
	}
}

func TestBackupContainerFilteredDuringComposeVerifyAndListings(t *testing.T) {
	if !isDKStoreBackupContainerName("/myapp-web-1-dkstore-bak-4821") || !isDKStoreBackupContainerName("redis-dkstore-bak-0") {
		t.Fatal("expected valid -dkstore-bak-<digits> names to be recognized")
	}
	if isDKStoreBackupContainerName("myapp-dkstore-bak-prod") || isDKStoreBackupContainerName("-dkstore-bak-12") {
		t.Fatal("expected user containers without trailing backup digits not to be falsely skipped")
	}

	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			switch {
			case strings.HasPrefix(path, "/containers/json"):
				// Simulate stopped backup container appearing BEFORE the newly recreated running container,
				// both carrying identical com.docker.compose.project & service labels.
				return jsonHTTPResp(200, []map[string]any{
					{
						"Id":     "cid-old-bak-0001",
						"Names":  []string{"/portal-web-1-dkstore-bak-9182"},
						"Image":  "nginx:1.26",
						"State":  "exited",
						"Status": "Exited (0) 1 second ago",
						"Labels": map[string]string{
							"com.docker.compose.project": "portal",
							"com.docker.compose.service": "web",
						},
					},
					{
						"Id":     "cid-new-live-0002",
						"Names":  []string{"/portal-web-1"},
						"Image":  "nginx:1.27",
						"State":  "running",
						"Status": "Up 1 second",
						"Labels": map[string]string{
							"com.docker.compose.project": "portal",
							"com.docker.compose.service": "web",
						},
					},
				}), nil
			case strings.HasPrefix(path, "/containers/cid-new-live-0002/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":    "cid-new-live-0002",
					"Name":  "/portal-web-1",
					"Image": "sha256:new127",
					"State": map[string]any{"Running": true, "Status": "running"},
					"Config": map[string]any{
						"Image": "nginx:1.27",
						"Labels": map[string]string{
							"com.docker.compose.project": "portal",
							"com.docker.compose.service": "web",
						},
					},
				}), nil
			case strings.HasPrefix(path, "/images/"):
				return jsonHTTPResp(200, map[string]any{"Id": "sha256:new127"}), nil
			default:
				return jsonHTTPResp(404, map[string]any{"message": "not found"}), nil
			}
		},
	}

	ad := New("local", tr)
	ctx := context.Background()

	// 1. findTargetContainer (used by verifyUpdatedService) must pick cid-new-live-0002, NOT stopped cid-old-bak-0001
	gotID, _, running, err := ad.findTargetContainer(ctx, platform.UpdateRequest{
		Source:      platform.SourceCompose,
		AppName:     "portal",
		ServiceName: "web",
		Project:     &platform.ProjectInfo{Name: "portal"},
	})
	if err != nil || gotID != "cid-new-live-0002" || !running {
		t.Fatalf("expected findTargetContainer to skip -dkstore-bak- and find running cid-new-live-0002, got id=%q running=%v err=%v", gotID, running, err)
	}

	// 2. ListRuntimeAppsWithOptions must only expose 1 container (portal-web-1), hiding the transient backup container
	trees, err := ad.ListRuntimeAppsWithOptions(ctx, false)
	if err != nil || len(trees) != 1 || len(trees[0].Containers) != 1 || trees[0].Containers[0].Name != "portal-web-1" {
		t.Fatalf("expected ListRuntimeAppsWithOptions to hide transient backup container, got err=%v trees=%+v", err, trees)
	}

	// 3. ListApps must also skip the transient backup container
	apps, err := ad.ListApps(ctx)
	if err != nil || len(apps) != 1 || len(apps[0].Services) != 1 || len(apps[0].Services[0].ContainerIDs) != 1 {
		t.Fatalf("expected ListApps to hide transient backup container, got err=%v apps=%+v", err, apps)
	}
}

func TestExtractDockerVolumes_SkipsTmpfsAndRebuiltAnonymousHexVolumes(t *testing.T) {
	anonHex := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	mounts := []any{
		map[string]any{
			"Type":        "tmpfs",
			"Source":      "",
			"Destination": "/run",
			"RW":          true,
		},
		map[string]any{
			"Type":        "volume",
			"Name":        anonHex,
			"Source":      "/var/lib/docker/volumes/" + anonHex + "/_data",
			"Destination": "/data",
			"RW":          true,
		},
		map[string]any{
			"Type":        "volume",
			"Name":        "redis_named_vol",
			"Source":      "/var/lib/docker/volumes/redis_named_vol/_data",
			"Destination": "/cache",
			"RW":          false,
		},
		map[string]any{
			"Type":        "bind",
			"Source":      "/volume1/docker/redis/conf",
			"Destination": "/etc/redis",
			"RW":          true,
		},
	}
	// Even after a previous rebuild attached "<64-hex>:/data" into HostConfig.Binds,
	// extractDockerVolumes MUST NOT leak "/var/lib/docker/volumes/<64-hex>/_data" or "/run" tmpfs.
	hostCfg := map[string]any{
		"Binds": []any{
			anonHex + ":/data",
			"redis_named_vol:/cache:ro",
			"/volume1/docker/redis/conf:/etc/redis",
		},
	}
	got := extractDockerVolumes(mounts, hostCfg)
	if len(got) != 2 {
		t.Fatalf("expected 2 user-visible mounts (named volume + bind), got %d: %+v", len(got), got)
	}
	if got[0].HostPath != "redis_named_vol" || got[0].ContainerPath != "/cache" || got[0].Mode != "ro" {
		t.Fatalf("unexpected named volume entry: %+v", got[0])
	}
	if got[1].HostPath != "/volume1/docker/redis/conf" || got[1].ContainerPath != "/etc/redis" || got[1].Mode != "rw" {
		t.Fatalf("unexpected bind volume entry: %+v", got[1])
	}
}

func TestUpdateService_ComposeExecFailureRestoresYAMLAndRebuildsWithoutEngineFallback(t *testing.T) {
	origYAML := "services:\n  web:\n    image: nginx:1.26.0\n"
	composePath := "/opt/app/compose.yaml"
	var composeCalls []string
	var engineMutated bool

	tr := &fakeExecTransport{
		files: map[string][]byte{composePath: []byte(origYAML)},
		doHandler: func(path string) (*http.Response, error) {
			switch {
			case strings.HasPrefix(path, "/containers/json"):
				return jsonHTTPResp(200, []map[string]any{{
					"Id":    "old-cid-1234567890",
					"Names": []string{"/app-web-1"},
					"Image": "nginx:1.26.0",
					"State": "running",
					"Labels": map[string]string{
						"com.docker.compose.project": "app",
						"com.docker.compose.service": "web",
					},
				}}), nil
			case strings.HasPrefix(path, "/containers/old-cid-1234567890/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":    "old-cid-1234567890",
					"Name":  "/app-web-1",
					"Image": "sha256:oldimg111111",
					"State": map[string]any{"Running": true, "Status": "running"},
					"Config": map[string]any{
						"Image": "nginx:1.26.0",
					},
					"HostConfig": map[string]any{},
				}), nil
			case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:newimg222222",
					"RepoDigests": []string{"nginx@sha256:222222"},
				}), nil
			default:
				return jsonHTTPResp(404, map[string]string{"message": "not found"}), nil
			}
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			if strings.HasPrefix(path, "/images/create") {
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Status: Downloaded newer image for nginx:1.27.0"}` + "\n")),
				}, nil
			}
			if strings.Contains(path, "/containers/") {
				engineMutated = true
			}
			return jsonHTTPResp(200, map[string]any{}), nil
		},
		composeSvcHandler: func(_, _, svc string, start bool) (string, error) {
			composeCalls = append(composeCalls, svc+":"+string(trFileImage(origYAML)))
			if len(composeCalls) == 1 {
				return "port already allocated", errors.New("exit status 1")
			}
			if !start {
				t.Fatalf("expected rollback compose up to preserve wasRunning=true")
			}
			return "restored", nil
		},
	}

	ad := New("h1", tr)
	_, err := ad.UpdateService(context.Background(), platform.UpdateRequest{
		AppName:        "app",
		Source:         platform.SourceCompose,
		ServiceName:    "web",
		OldImageRef:    "nginx:1.26.0",
		TargetImageRef: "nginx:1.27.0",
		Project: &platform.ProjectInfo{
			Name:        "app",
			WorkingDir:  "/opt/app",
			ConfigFiles: []string{"compose.yaml"},
		},
	}, nil)
	if err == nil {
		t.Fatal("expected error when compose exec fails")
	}
	if engineMutated {
		t.Fatal("compose execution failure must NOT fall back to Engine API container mutation")
	}
	if len(composeCalls) != 2 {
		t.Fatalf("expected 2 compose calls (initial + rollback), got %d", len(composeCalls))
	}
	if string(tr.files[composePath]) != origYAML {
		t.Fatalf("expected compose.yaml to be restored, got:\n%s", string(tr.files[composePath]))
	}
	if !strings.Contains(err.Error(), "docker.compose_restored") {
		t.Fatalf("expected compose_restored error detail, got: %v", err)
	}
}

func trFileImage(s string) string { return strings.TrimSpace(s) }

func TestUpdateService_ComposeVerifyFailureRollsBackFloatingTag(t *testing.T) {
	origYAML := "services:\n  web:\n    image: nginx:latest\n"
	composePath := "/opt/app/compose.yaml"
	var composeCalls int
	var retagPath string

	tr := &fakeExecTransport{
		files: map[string][]byte{composePath: []byte(origYAML)},
		doHandler: func(path string) (*http.Response, error) {
			switch {
			case strings.HasPrefix(path, "/containers/json"):
				// First call is findTargetContainer (running old image); subsequent calls are verifyUpdatedService (unhealthy new container).
				if composeCalls == 0 {
					return jsonHTTPResp(200, []map[string]any{{
						"Id":    "old-cid-1234567890",
						"Names": []string{"/app-web-1"},
						"Image": "nginx:latest",
						"State": "running",
						"Labels": map[string]string{
							"com.docker.compose.project": "app",
							"com.docker.compose.service": "web",
						},
					}}), nil
				}
				return jsonHTTPResp(200, []map[string]any{{
					"Id":    "new-cid-9876543210",
					"Names": []string{"/app-web-1"},
					"Image": "nginx:latest",
					"State": "exited",
					"Labels": map[string]string{
						"com.docker.compose.project": "app",
						"com.docker.compose.service": "web",
					},
				}}), nil
			case strings.HasPrefix(path, "/containers/old-cid-1234567890/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":         "old-cid-1234567890",
					"Name":       "/app-web-1",
					"Image":      "sha256:oldimg111111",
					"State":      map[string]any{"Running": true, "Status": "running"},
					"Config":     map[string]any{"Image": "nginx:latest"},
					"HostConfig": map[string]any{},
				}), nil
			case strings.HasPrefix(path, "/containers/new-cid-9876543210/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":     "new-cid-9876543210",
					"Name":   "/app-web-1",
					"Image":  "sha256:newimg222222",
					"State":  map[string]any{"Running": false, "Status": "exited", "ExitCode": 1},
					"Config": map[string]any{"Image": "nginx:latest"},
				}), nil
			case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:newimg222222",
					"RepoDigests": []string{"nginx@sha256:222222"},
				}), nil
			default:
				return jsonHTTPResp(404, map[string]string{"message": "not found"}), nil
			}
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			if strings.HasPrefix(path, "/images/create") {
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Status: Downloaded newer image for nginx:latest"}` + "\n")),
				}, nil
			}
			if method == http.MethodPost && strings.Contains(path, "/tag?") {
				retagPath = path
			}
			return jsonHTTPResp(200, map[string]any{}), nil
		},
		composeSvcHandler: func(_, _, _ string, start bool) (string, error) {
			composeCalls++
			if composeCalls == 2 && !start {
				t.Fatalf("expected rollback compose call to start restored service")
			}
			return "ok", nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ad := New("h1", tr)
	_, err := ad.UpdateService(ctx, platform.UpdateRequest{
		AppName:        "app",
		Source:         platform.SourceCompose,
		ServiceName:    "web",
		OldImageRef:    "nginx:latest",
		TargetImageRef: "nginx:latest",
		Project: &platform.ProjectInfo{
			Name:        "app",
			WorkingDir:  "/opt/app",
			ConfigFiles: []string{"compose.yaml"},
		},
	}, nil)
	if err == nil {
		t.Fatal("expected verify error when updated container exited")
	}
	if composeCalls != 2 {
		t.Fatalf("expected 2 compose calls (update + rollback), got %d", composeCalls)
	}
	if !strings.Contains(retagPath, "sha256:oldimg111111/tag?") || !strings.Contains(retagPath, "repo=nginx") || !strings.Contains(retagPath, "tag=latest") {
		t.Fatalf("expected floating tag rollback to retag previous image, got path: %q", retagPath)
	}
}

func TestUpdateService_ComposeUnavailableFallsBackToEngineAPI(t *testing.T) {
	origYAML := "services:\n  web:\n    image: nginx:1.26.0\n"
	composePath := "/opt/app/compose.yaml"
	var composeCalls int
	var engineCreated bool

	tr := &fakeExecTransport{
		files: map[string][]byte{composePath: []byte(origYAML)},
		doHandler: func(path string) (*http.Response, error) {
			switch {
			case strings.HasPrefix(path, "/containers/json"):
				id := "old-cid-1234567890"
				img := "nginx:1.26.0"
				if engineCreated {
					id = "new-cid-9876543210"
					img = "nginx:1.27.0"
				}
				return jsonHTTPResp(200, []map[string]any{{
					"Id":    id,
					"Names": []string{"/app-web-1"},
					"Image": img,
					"State": "running",
					"Labels": map[string]string{
						"com.docker.compose.project": "app",
						"com.docker.compose.service": "web",
					},
				}}), nil
			case strings.HasPrefix(path, "/containers/old-cid-1234567890/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":         "old-cid-1234567890",
					"Name":       "/app-web-1",
					"Image":      "sha256:oldimg111111",
					"State":      map[string]any{"Running": true, "Status": "running"},
					"Config":     map[string]any{"Image": "nginx:1.26.0"},
					"HostConfig": map[string]any{},
				}), nil
			case strings.HasPrefix(path, "/containers/new-cid-9876543210/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":     "new-cid-9876543210",
					"Name":   "/app-web-1",
					"Image":  "sha256:newimg222222",
					"State":  map[string]any{"Running": true, "Status": "running"},
					"Config": map[string]any{"Image": "nginx:1.27.0"},
				}), nil
			case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
				return jsonHTTPResp(200, map[string]any{
					"Id":          "sha256:newimg222222",
					"RepoDigests": []string{"nginx@sha256:222222"},
				}), nil
			default:
				return jsonHTTPResp(404, map[string]string{"message": "not found"}), nil
			}
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			if strings.HasPrefix(path, "/images/create") {
				return &http.Response{
					StatusCode: 200,
					Body:       io.NopCloser(strings.NewReader(`{"status":"Status: Downloaded newer image for nginx:1.27.0"}` + "\n")),
				}, nil
			}
			if method == http.MethodPost && strings.HasPrefix(path, "/containers/create") {
				engineCreated = true
				return jsonHTTPResp(201, map[string]any{"Id": "new-cid-9876543210"}), nil
			}
			return jsonHTTPResp(204, nil), nil
		},
		composeSvcHandler: func(_, _, _ string, _ bool) (string, error) {
			composeCalls++
			return "", transport.ErrComposeUnavailable
		},
	}

	ad := New("h1", tr)
	res, err := ad.UpdateService(context.Background(), platform.UpdateRequest{
		AppName:        "app",
		Source:         platform.SourceCompose,
		ServiceName:    "web",
		OldImageRef:    "nginx:1.26.0",
		TargetImageRef: "nginx:1.27.0",
		Project: &platform.ProjectInfo{
			Name:        "app",
			WorkingDir:  "/opt/app",
			ConfigFiles: []string{"compose.yaml"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("expected fallback to Engine API to succeed, got: %v", err)
	}
	if composeCalls != 1 || !engineCreated || res.NewContainerID != "new-cid-9876543210" {
		t.Fatalf("unexpected fallback outcome: composeCalls=%d engineCreated=%v res=%+v", composeCalls, engineCreated, res)
	}
}

func TestParseDKStoreBackupContainerName_StateEncoding(t *testing.T) {
	orig, wasRunning, ok := parseDKStoreBackupContainerName("/jellyfin-dkstore-bak-r-4821")
	if !ok || orig != "jellyfin" || !wasRunning {
		t.Fatalf("expected running backup parse, got orig=%q wasRunning=%v ok=%v", orig, wasRunning, ok)
	}
	orig, wasRunning, ok = parseDKStoreBackupContainerName("/redis-dkstore-bak-s-0")
	if !ok || orig != "redis" || wasRunning {
		t.Fatalf("expected stopped backup parse, got orig=%q wasRunning=%v ok=%v", orig, wasRunning, ok)
	}
	orig, wasRunning, ok = parseDKStoreBackupContainerName("legacy-dkstore-bak-99")
	if !ok || orig != "legacy" || wasRunning {
		t.Fatalf("expected legacy backup parse as stopped, got orig=%q wasRunning=%v ok=%v", orig, wasRunning, ok)
	}
	if _, _, ok := parseDKStoreBackupContainerName("app-dkstore-bak-x-12"); ok {
		t.Fatal("unexpected match for unknown state marker")
	}
}

func TestReconcileBackupContainers_RestoresByPriorStateAndCleansDuplicates(t *testing.T) {
	var actions []string
	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			if strings.HasPrefix(path, "/containers/json") {
				return jsonHTTPResp(200, []map[string]any{
					{
						"Id":    "bak-running-id",
						"Names": []string{"/jellyfin-dkstore-bak-r-1001"},
						"State": "exited",
					},
					{
						"Id":    "bak-stopped-id",
						"Names": []string{"/worker-dkstore-bak-s-1002"},
						"State": "exited",
					},
					{
						"Id":    "live-nginx-id",
						"Names": []string{"/nginx"},
						"State": "running",
					},
					{
						"Id":    "bak-dup-nginx-id",
						"Names": []string{"/nginx-dkstore-bak-r-1003"},
						"State": "exited",
					},
				}), nil
			}
			return jsonHTTPResp(404, map[string]string{"message": "not found"}), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			actions = append(actions, method+" "+path)
			return jsonHTTPResp(204, nil), nil
		},
	}

	ad := New("h1", tr)
	if err := ad.ReconcileBackupContainers(context.Background()); err != nil {
		t.Fatalf("ReconcileBackupContainers failed: %v", err)
	}

	got := strings.Join(actions, "\n")
	if !strings.Contains(got, "POST /containers/bak-running-id/rename?name=jellyfin") ||
		!strings.Contains(got, "POST /containers/bak-running-id/start") {
		t.Fatalf("expected running backup to be renamed and started, got:\n%s", got)
	}
	if !strings.Contains(got, "POST /containers/bak-stopped-id/rename?name=worker") ||
		strings.Contains(got, "POST /containers/bak-stopped-id/start") {
		t.Fatalf("expected stopped backup to be renamed without starting, got:\n%s", got)
	}
	if !strings.Contains(got, "DELETE /containers/bak-dup-nginx-id?force=1&v=0") {
		t.Fatalf("expected duplicate backup next to running live container to be deleted without removing volumes, got:\n%s", got)
	}
}

func TestRecreateContainerViaEngineDeferred_ReportsRollbackError(t *testing.T) {
	t.Run("remove new fails skips rename and start of old backup", func(t *testing.T) {
		var oldRestored bool
		tr := &fakeExecTransport{
			reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
				switch {
				case method == http.MethodPost && strings.Contains(path, "/containers/old-1/stop"):
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodPost && strings.Contains(path, "/containers/old-1/rename?name=app-dkstore-bak-r-"):
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodPost && strings.HasPrefix(path, "/containers/create?name=app"):
					return jsonHTTPResp(201, map[string]any{"Id": "new-2"}), nil
				case method == http.MethodPost && path == "/containers/new-2/start":
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodDelete && strings.HasPrefix(path, "/containers/new-2"):
					return jsonHTTPResp(500, map[string]string{"message": "daemon busy"}), nil
				case method == http.MethodPost && (path == "/containers/old-1/rename?name=app" || path == "/containers/old-1/start"):
					oldRestored = true
					return jsonHTTPResp(409, map[string]string{"message": "name in use"}), nil
				default:
					return jsonHTTPResp(204, nil), nil
				}
			},
		}

		ad := New("h1", tr)
		_, _, rollback, err := ad.recreateContainerViaEngineDeferred(context.Background(), tr, "old-1", map[string]any{
			"Id":         "old-1",
			"Name":       "/app",
			"Config":     map[string]any{"Image": "nginx:1.26"},
			"HostConfig": map[string]any{},
		}, "nginx:1.27", true, true, nil)
		if err != nil {
			t.Fatalf("unexpected recreate error: %v", err)
		}
		rbErr := rollback()
		if rbErr == nil || !strings.Contains(rbErr.Error(), "remove new container") {
			t.Fatalf("expected rollback to report remove new container error, got: %v", rbErr)
		}
		if oldRestored {
			t.Fatalf("expected rollback not to rename or start old backup when removeNew failed")
		}
	})

	t.Run("rename backup fails skips start of old backup", func(t *testing.T) {
		var oldStarted bool
		tr := &fakeExecTransport{
			reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
				switch {
				case method == http.MethodPost && strings.Contains(path, "/containers/old-1/stop"):
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodPost && strings.Contains(path, "/containers/old-1/rename?name=app-dkstore-bak-r-"):
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodPost && strings.HasPrefix(path, "/containers/create?name=app"):
					return jsonHTTPResp(201, map[string]any{"Id": "new-2"}), nil
				case method == http.MethodPost && path == "/containers/new-2/start":
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodDelete && strings.HasPrefix(path, "/containers/new-2"):
					return jsonHTTPResp(204, nil), nil
				case method == http.MethodPost && path == "/containers/old-1/rename?name=app":
					return jsonHTTPResp(409, map[string]string{"message": "name in use"}), nil
				case method == http.MethodPost && path == "/containers/old-1/start":
					oldStarted = true
					return jsonHTTPResp(204, nil), nil
				default:
					return jsonHTTPResp(204, nil), nil
				}
			},
		}

		ad := New("h1", tr)
		_, _, rollback, err := ad.recreateContainerViaEngineDeferred(context.Background(), tr, "old-1", map[string]any{
			"Id":         "old-1",
			"Name":       "/app",
			"Config":     map[string]any{"Image": "nginx:1.26"},
			"HostConfig": map[string]any{},
		}, "nginx:1.27", true, true, nil)
		if err != nil {
			t.Fatalf("unexpected recreate error: %v", err)
		}
		rbErr := rollback()
		if rbErr == nil || !strings.Contains(rbErr.Error(), "rename backup") {
			t.Fatalf("expected rollback to report rename backup error, got: %v", rbErr)
		}
		if oldStarted {
			t.Fatalf("expected rollback not to start old backup when rename failed")
		}
	})
}

type fakeMigrateDirTransport struct {
	*fakeExecTransport
}

func (f *fakeMigrateDirTransport) ProbeFileAccess(_ context.Context, p string) (transport.FileAccessState, error) {
	_, exists := f.files[p]
	return transport.FileAccessState{Exists: exists, Readable: exists, Writable: true}, nil
}
func (f *fakeMigrateDirTransport) ListDirectories(_ context.Context, p string) (*transport.DirListing, error) {
	return &transport.DirListing{Path: p, Writable: true}, nil
}
func (f *fakeMigrateDirTransport) CreateDirectory(_ context.Context, _ string) error { return nil }
func (f *fakeMigrateDirTransport) CheckDirectories(_ context.Context, paths []string) ([]transport.DirExistState, error) {
	out := make([]transport.DirExistState, 0, len(paths))
	for _, p := range paths {
		out = append(out, transport.DirExistState{Path: p, Exists: true})
	}
	return out, nil
}
func (f *fakeMigrateDirTransport) EnsureDirectoryPath(_ context.Context, _ string) error { return nil }

func TestReconcileBackupContainers_CreatedCrashRestoresAndExitedCleansBackup(t *testing.T) {
	var actions []string
	tr := &fakeExecTransport{
		doHandler: func(path string) (*http.Response, error) {
			if strings.HasPrefix(path, "/containers/json") {
				return jsonHTTPResp(200, []map[string]any{
					{
						"Id":    "live-created-id",
						"Names": []string{"/jellyfin"},
						"State": "created",
					},
					{
						"Id":    "bak-jellyfin-id",
						"Names": []string{"/jellyfin-dkstore-bak-r-2001"},
						"State": "exited",
					},
					{
						"Id":    "live-exited-id",
						"Names": []string{"/oneshot"},
						"State": "exited",
					},
					{
						"Id":    "bak-oneshot-id",
						"Names": []string{"/oneshot-dkstore-bak-r-2002"},
						"State": "exited",
					},
				}), nil
			}
			return jsonHTTPResp(404, map[string]string{"message": "not found"}), nil
		},
		reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
			actions = append(actions, method+" "+path)
			return jsonHTTPResp(204, nil), nil
		},
	}

	ad := New("h1", tr)
	if err := ad.ReconcileBackupContainers(context.Background()); err != nil {
		t.Fatalf("ReconcileBackupContainers failed: %v", err)
	}
	got := strings.Join(actions, "\n")
	if !strings.Contains(got, "DELETE /containers/live-created-id?force=1&v=0") ||
		!strings.Contains(got, "POST /containers/bak-jellyfin-id/rename?name=jellyfin") ||
		!strings.Contains(got, "POST /containers/bak-jellyfin-id/start") {
		t.Fatalf("expected unstarted 'created' live container to be removed and backup restored+started, got:\n%s", got)
	}
	if !strings.Contains(got, "DELETE /containers/bak-oneshot-id?force=1&v=0") {
		t.Fatalf("expected backup next to settled 'exited' live container to be cleaned up, got:\n%s", got)
	}
}

func TestMigrateStandaloneToCompose_PrechecksAndRollbackOnPartialComposeFailure(t *testing.T) {
	ctx := context.Background()
	validYAML := "services:\n  clouddrive:\n    image: cloudnas/clouddrive2:latest\n    container_name: clouddrive\n"

	// 1. Precheck failure (existing Compose project with same name) must abort BEFORE stopping or renaming old standalone container
	var precheckActions []string
	preTr := &fakeMigrateDirTransport{
		fakeExecTransport: &fakeExecTransport{
			doHandler: func(path string) (*http.Response, error) {
				if strings.HasPrefix(path, "/containers/json") {
					return jsonHTTPResp(200, []map[string]any{
						{"Id": "old-cd2", "Names": []string{"/clouddrive"}, "State": "running"},
						{"Id": "existing-proj", "Names": []string{"/clouddrive-1"}, "State": "running", "Labels": map[string]string{"com.docker.compose.project": "clouddrive"}},
					}), nil
				}
				if strings.HasPrefix(path, "/containers/old-cd2/json") {
					return jsonHTTPResp(200, map[string]any{
						"Id":    "old-cd2",
						"Name":  "/clouddrive",
						"State": map[string]any{"Running": true, "Status": "running"},
					}), nil
				}
				return jsonHTTPResp(404, nil), nil
			},
			reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
				precheckActions = append(precheckActions, method+" "+path)
				return jsonHTTPResp(204, nil), nil
			},
		},
	}
	adPre := New("h1", preTr)
	_, err := adPre.MigrateStandaloneToCompose(ctx, "clouddrive", platform.CreateProjectRequest{
		ProjectName: "clouddrive",
		ComposePath: "/opt/clouddrive/compose.yaml",
		Content:     validYAML,
		StartAfter:  true,
	}, nil)
	if err == nil || len(precheckActions) != 0 {
		t.Fatalf("expected duplicate project precheck to abort with 0 stop/rename mutations, err=%v actions=%v", err, precheckActions)
	}

	// 2. Partial compose up failure when a draft compose.yaml already existed on disk:
	//    Compose creates half-new-id occupying /clouddrive then fails -> rollback must delete half-new-id, rename old-cd2 back, and start old-cd2.
	var actions []string
	halfCreated := false
	oldCurrentName := "/clouddrive"
	failTr := &fakeMigrateDirTransport{
		fakeExecTransport: &fakeExecTransport{
			files: map[string][]byte{
				"/opt/clouddrive/compose.yaml": []byte("services:\n  draft:\n    image: alpine\n"),
			},
			doHandler: func(path string) (*http.Response, error) {
				if strings.HasPrefix(path, "/containers/json") {
					items := []map[string]any{
						{
							"Id":    "old-cd2",
							"Names": []string{oldCurrentName},
							"State": "running",
							"Mounts": []map[string]any{
								{"Type": "bind", "Source": "/opt/clouddrive/config", "Destination": "/Config"},
							},
						},
					}
					if halfCreated {
						items = append(items, map[string]any{
							"Id":     "half-new-id",
							"Names":  []string{"/clouddrive"},
							"State":  "created",
							"Labels": map[string]string{"com.docker.compose.project": "clouddrive"},
						})
					}
					return jsonHTTPResp(200, items), nil
				}
				if strings.HasPrefix(path, "/containers/old-cd2/json") {
					return jsonHTTPResp(200, map[string]any{
						"Id":    "old-cd2",
						"Name":  oldCurrentName,
						"State": map[string]any{"Running": true, "Status": "running"},
					}), nil
				}
				return jsonHTTPResp(404, nil), nil
			},
			reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
				actions = append(actions, method+" "+path)
				if method == http.MethodPost && strings.Contains(path, "/containers/old-cd2/rename?name=clouddrive-dkstore-bak-") {
					oldCurrentName = "/clouddrive-dkstore-bak-r-1234"
					return jsonHTTPResp(204, nil), nil
				}
				if method == http.MethodDelete && strings.HasPrefix(path, "/containers/half-new-id") {
					halfCreated = false
					return jsonHTTPResp(204, nil), nil
				}
				if method == http.MethodPost && path == "/containers/old-cd2/rename?name=clouddrive" {
					if halfCreated {
						return jsonHTTPResp(409, map[string]string{"message": "name conflict"}), nil
					}
					oldCurrentName = "/clouddrive"
					return jsonHTTPResp(204, nil), nil
				}
				return jsonHTTPResp(204, nil), nil
			},
			composeProjHandler: func(_ string, _ bool) (string, error) {
				halfCreated = true
				return "port already allocated", errors.New("compose up failed: port conflict")
			},
		},
	}
	adFail := New("h1", failTr)
	_, migErr := adFail.MigrateStandaloneToCompose(ctx, "clouddrive", platform.CreateProjectRequest{
		ProjectName: "clouddrive",
		ComposePath: "/opt/clouddrive/compose.yaml",
		Content:     validYAML,
		StartAfter:  true,
	}, nil)
	if migErr == nil {
		t.Fatal("expected migration error when compose up fails")
	}
	if oldCurrentName != "/clouddrive" || halfCreated {
		t.Fatalf("expected conflict container removed and original container renamed back to /clouddrive, oldName=%q halfCreated=%v actions=%v", oldCurrentName, halfCreated, actions)
	}
	got := strings.Join(actions, "\n")
	if !strings.Contains(got, "DELETE /containers/half-new-id?force=1&v=0") ||
		!strings.Contains(got, "POST /containers/old-cd2/rename?name=clouddrive") ||
		!strings.Contains(got, "POST /containers/old-cd2/start") {
		t.Fatalf("incomplete rollback sequence:\n%s", got)
	}
}

func TestDKStoreSelfProtectedInOccupantsAndNormalizedComposeMountPrefix(t *testing.T) {
	ctx := context.Background()
	tr := &fakeMigrateDirTransport{
		fakeExecTransport: &fakeExecTransport{
			doHandler: func(path string) (*http.Response, error) {
				if strings.HasPrefix(path, "/containers/json") {
					return jsonHTTPResp(200, []map[string]any{
						{
							"Id":    "self-cid",
							"Names": []string{"/dkstore"},
							"State": "running",
							"Labels": map[string]string{
								"dkstore.self":                       "true",
								"com.docker.compose.project":         "dkstore",
								"com.docker.compose.project.working_dir": "/opt/dkstore",
							},
							"Mounts": []map[string]any{
								{"Type": "bind", "Source": "/opt/dkstore/data", "Destination": "/data"},
							},
						},
					}), nil
				}
				if strings.HasPrefix(path, "/containers/self-cid/json") {
					return jsonHTTPResp(200, map[string]any{
						"Id":   "self-cid",
						"Name": "/dkstore",
						"Mounts": []map[string]any{
							{"Type": "bind", "Source": "/opt/dkstore/data", "Destination": "/data"},
							{"Type": "volume", "Name": "shared_certs", "Destination": "/certs"},
						},
					}), nil
				}
				return jsonHTTPResp(404, nil), nil
			},
		},
	}
	ad := New("h1", tr)
	chk, err := ad.CheckComposeSaveDir(ctx, "other-app", nil, "/opt/dkstore", "")
	if err != nil {
		t.Fatalf("CheckComposeSaveDir error: %v", err)
	}
	if chk.ExistKind != "other_running" {
		t.Fatalf("expected dkstore.self live directory to be protected as other_running, got %+v", chk)
	}
	refs := ad.collectOtherContainerMountRefs(ctx, []containerSummary{
		{ID: "self-cid", Names: []string{"/dkstore"}, Labels: map[string]string{"dkstore.self": "true"}},
	}, nil)
	if len(refs) == 0 {
		t.Fatal("expected dkstore.self mounts to be collected for cross-container delete protection")
	}

	mounts := ParseComposeServiceMounts([]byte("services:\n  db:\n    image: postgres:17\n    volumes:\n      - pgdata:/var/lib/postgresql/data\nvolumes:\n  pgdata:\n"), "/opt/app", "MyApp.Prod", nil)
	foundNorm := false
	for _, v := range mounts["db"].Volumes {
		if v == "myappprod_pgdata" {
			foundNorm = true
		}
	}
	if !foundNorm {
		t.Fatalf("expected normalized volume name myappprod_pgdata in %+v", mounts["db"].Volumes)
	}
}
