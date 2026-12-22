package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kukushouhou/DKStore/internal/platform"
)

type fakeCleanupTransport struct {
	fakeExecTransport
	composeDownCalled bool
	removedPaths      []string
}

func (f *fakeCleanupTransport) ExecComposeDown(_ context.Context, _ string, _, _ []string, _ string, _ bool) (string, error) {
	f.composeDownCalled = true
	return "Stopped & Removed", nil
}

func (f *fakeCleanupTransport) RemoveHostPaths(_ context.Context, paths []string) error {
	f.removedPaths = append(f.removedPaths, paths...)
	return nil
}

func jsonResp(status int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(b)),
		Header:     make(http.Header),
	}
}

func TestDeleteStandaloneContainer_ImagesAndProtectedSocket(t *testing.T) {
	var deletedReqs []string
	tr := &fakeCleanupTransport{
		fakeExecTransport: fakeExecTransport{
			doHandler: func(path string) (*http.Response, error) {
				switch path {
				case "/containers/json?all=1":
					return jsonResp(http.StatusOK, []map[string]any{
						{
							"Id":     "cid1234567890",
							"Names":  []string{"/portainer"},
							"Image":  "portainer/portainer-ce:sts",
							"State":  "running",
							"Labels": map[string]string{},
						},
						{
							"Id":     "cid_other_agent",
							"Names":  []string{"/portainer-agent"},
							"Image":  "portainer/agent:sts",
							"State":  "running",
							"Labels": map[string]string{},
						},
					}), nil
				case "/containers/cid_other_agent/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "cid_other_agent",
						"Name": "/portainer-agent",
						"Mounts": []any{
							map[string]any{
								"Type":        "bind",
								"Source":      "/var/run/docker.sock",
								"Destination": "/var/run/docker.sock",
								"RW":          true,
							},
						},
					}), nil
				case "/containers/cid1234567890/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":    "cid1234567890",
						"Name":  "/portainer",
						"Image": "sha256:aaa111",
						"Config": map[string]any{
							"Image": "portainer/portainer-ce:sts",
						},
						"Mounts": []any{
							map[string]any{
								"Type":        "volume",
								"Name":        "portainer_data",
								"Destination": "/data",
								"RW":          true,
							},
							map[string]any{
								"Type":        "bind",
								"Source":      "/volume1/video",
								"Destination": "/video",
								"RW":          true,
							},
							map[string]any{
								"Type":        "bind",
								"Source":      "/var/run/docker.sock",
								"Destination": "/var/run/docker.sock",
								"RW":          true,
							},
						},
					}), nil
				default:
					return jsonResp(http.StatusNotFound, map[string]string{}), nil
				}
			},
			reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
				deletedReqs = append(deletedReqs, method+" "+path)
				return jsonResp(http.StatusNoContent, nil), nil
			},
		},
	}

	ad := New("h1", tr)
	prev, err := ad.PreviewDeleteApp(context.Background(), "portainer", platform.SourceStandalone, nil)
	if err != nil {
		t.Fatalf("PreviewDeleteApp failed: %v", err)
	}
	if prev.IsProject || len(prev.Containers) != 1 || prev.Containers[0] != "portainer" {
		t.Fatalf("unexpected preview: %+v", prev)
	}
	if len(prev.Files) != 3 {
		t.Fatalf("expected 3 files (volume + unchecked bind + referenced socket), got %+v", prev.Files)
	}
	byID := make(map[string]platform.DeleteFileItem, len(prev.Files))
	for _, f := range prev.Files {
		byID[f.ID] = f
	}
	if v := byID["volume:portainer_data"]; !v.DefaultSelect || v.Protected {
		t.Fatalf("expected volume:portainer_data defaultSelect=true protected=false, got %+v", v)
	}
	if b := byID["bind:/volume1/video"]; b.DefaultSelect || b.Protected {
		t.Fatalf("expected standalone bind:/volume1/video defaultSelect=false protected=false, got %+v", b)
	}
	if s := byID["bind:/var/run/docker.sock"]; !s.Protected || s.Reason != "referenced_by_containers" {
		t.Fatalf("expected shared docker.sock to be protected by cross-container reference, got %+v", s)
	}

	// 即使恶意传入受保护的 docker.sock ID，也绝不能被执行删除
	res, err := ad.DeleteApp(context.Background(), platform.DeleteAppRequest{
		AppName:      "portainer",
		Source:       platform.SourceStandalone,
		DeleteImages: true,
		FileIDs:      []string{"volume:portainer_data", "bind:/var/run/docker.sock"},
	})
	if err != nil {
		t.Fatalf("DeleteApp failed: %v", err)
	}
	if res.RemovedContainers != 1 || res.RemovedImages != 1 || res.RemovedFiles != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(tr.removedPaths) != 0 {
		t.Fatalf("protected socket must never reach RemoveHostPaths, got %v", tr.removedPaths)
	}
	joined := strings.Join(deletedReqs, " | ")
	if !strings.Contains(joined, "DELETE /containers/cid1234567890?force=1&v=0") ||
		!strings.Contains(joined, "DELETE /volumes/portainer_data?force=1") ||
		!strings.Contains(joined, "DELETE /images/portainer%2Fportainer-ce:sts?force=0") {
		t.Fatalf("unexpected docker engine delete calls: %s", joined)
	}
}

func TestDeleteComposeProject_PreservesUncheckedSubdirAndExternalBind(t *testing.T) {
	tr := &fakeCleanupTransport{
		fakeExecTransport: fakeExecTransport{
			files: map[string][]byte{
				"/vol1/1000/docker/immich/compose.yaml": []byte("services:\n  server:\n    image: ghcr.io/immich-app/immich-server:v1.131.3\n  redis:\n    image: redis:6.2-alpine\n"),
				"/vol1/1000/docker/immich/.env":         []byte("DB_PASSWORD=secret\n"),
			},
			doHandler: func(path string) (*http.Response, error) {
				switch path {
				case "/containers/json?all=1":
					return jsonResp(http.StatusOK, []map[string]any{
						{
							"Id":    "c_srv",
							"Names": []string{"/immich_server"},
							"Image": "ghcr.io/immich-app/immich-server:v1.131.3",
							"Labels": map[string]string{
								"com.docker.compose.project":             "immich",
								"com.docker.compose.service":             "server",
								"com.docker.compose.project.working_dir": "/vol1/1000/docker/immich",
							},
						},
						{
							"Id":    "c_redis",
							"Names": []string{"/immich_redis"},
							"Image": "redis:6.2-alpine",
							"Labels": map[string]string{
								"com.docker.compose.project": "immich",
								"com.docker.compose.service": "redis",
							},
						},
					}), nil
				case "/containers/c_srv/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "c_srv",
						"Name": "/immich_server",
						"Config": map[string]any{
							"Image": "ghcr.io/immich-app/immich-server:v1.131.3",
						},
						"Mounts": []any{
							map[string]any{
								"Type":        "bind",
								"Source":      "/vol1/1000/docker/immich/pgdata",
								"Destination": "/var/lib/postgresql/data",
								"RW":          true,
							},
							map[string]any{
								"Type":        "bind",
								"Source":      "/vol1/1000/Photos",
								"Destination": "/usr/src/app/upload",
								"RW":          true,
							},
						},
					}), nil
				case "/containers/c_redis/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "c_redis",
						"Name": "/immich_redis",
						"Config": map[string]any{
							"Image": "redis:6.2-alpine",
						},
					}), nil
				case "/networks":
					return jsonResp(http.StatusOK, []map[string]any{
						{
							"Id":     "net_immich",
							"Name":   "immich_default",
							"Labels": map[string]string{"com.docker.compose.project": "immich"},
						},
					}), nil
				default:
					return jsonResp(http.StatusNotFound, map[string]string{}), nil
				}
			},
			reqHandler: func(method, path string, _ []byte) (*http.Response, error) {
				if strings.Contains(path, "redis:6.2-alpine") && method == http.MethodDelete {
					// 模拟 redis 镜像被其他容器共用返回 409 Conflict
					return jsonResp(http.StatusConflict, map[string]string{"message": "image is being used"}), nil
				}
				return jsonResp(http.StatusNoContent, nil), nil
			},
		},
	}

	ad := New("h1", tr)
	proj := &platform.ProjectInfo{
		Name:        "immich",
		WorkingDir:  "/vol1/1000/docker/immich",
		ConfigFiles: []string{"compose.yaml"},
	}

	prev, err := ad.PreviewDeleteApp(context.Background(), "immich", platform.SourceCompose, proj)
	if err != nil {
		t.Fatalf("PreviewDeleteApp failed: %v", err)
	}
	if !prev.IsProject || len(prev.Containers) != 2 {
		t.Fatalf("expected project with 2 containers, got %+v", prev)
	}
	// 外部共享目录 /vol1/1000/Photos 默认不应自动选中
	var foundExternal bool
	for _, f := range prev.Files {
		if f.Path == "/vol1/1000/Photos" {
			foundExternal = true
			if f.DefaultSelect {
				t.Fatalf("external bind /vol1/1000/Photos must have DefaultSelect=false")
			}
		}
	}
	if !foundExternal {
		t.Fatalf("expected /vol1/1000/Photos in preview files: %+v", prev.Files)
	}

	// 用户只勾选了 project_dir，但取消了子目录 pgdata：应仅删除 compose.yaml 与 .env，不得整目录 rm -rf
	res, err := ad.DeleteApp(context.Background(), platform.DeleteAppRequest{
		AppName:      "immich",
		Source:       platform.SourceCompose,
		Project:      proj,
		DeleteImages: true,
		FileIDs:      []string{"project_dir:/vol1/1000/docker/immich"},
	})
	if err != nil {
		t.Fatalf("DeleteApp failed: %v", err)
	}
	if !tr.composeDownCalled {
		t.Fatal("expected ExecComposeDown to be called")
	}
	if res.RemovedContainers != 2 || res.RemovedImages != 1 || len(res.SkippedImages) != 1 {
		t.Fatalf("unexpected delete result: %+v", res)
	}
	for _, p := range tr.removedPaths {
		if p == "/vol1/1000/docker/immich" || p == "/vol1/1000/docker/immich/pgdata" {
			t.Fatalf("must not rm -rf project root when child pgdata is unchecked, got %v", tr.removedPaths)
		}
	}
	if len(tr.removedPaths) != 2 {
		t.Fatalf("expected compose.yaml and .env to be removed, got %v", tr.removedPaths)
	}
}

func TestPreviewComposeServiceRemoval_DisablesDirectoriesReferencedByNewConfigOrOtherApps(t *testing.T) {
	origYAML := `services:
  web:
    image: ghcr.io/immich-app/immich-server:v1.118.0
    volumes:
      - /volume1/docker/immich/upload:/usr/src/app/upload
  redis:
    image: redis:7-alpine
    volumes:
      - /volume1/docker/immich/redis:/data
  db:
    image: postgres:16-alpine
    volumes:
      - /volume1/docker/immich/pgdata:/var/lib/postgresql/data
      - /volume1/docker/immich/upload/thumbs:/thumbs
      - /volume1/shared/media:/media
`
	// 新配置移除了 redis 与 db，但新增了 postgres 引用 pgdata，且 web 仍引用父目录 upload；同主机独立容器 jellyfin 引用 /volume1/shared/media
	newYAML := `services:
  web:
    image: ghcr.io/immich-app/immich-server:v1.119.0
    volumes:
      - /volume1/docker/immich/upload:/usr/src/app/upload
  postgres:
    image: postgres:16-alpine
    volumes:
      - ./pgdata:/var/lib/postgresql/data
`
	tr := &fakeCleanupTransport{
		fakeExecTransport: fakeExecTransport{
			files: map[string][]byte{
				"/volume1/docker/immich/compose.yaml": []byte(origYAML),
			},
			doHandler: func(path string) (*http.Response, error) {
				switch path {
				case "/containers/json?all=1":
					return jsonResp(http.StatusOK, []map[string]any{
						{
							"Id":    "c_web",
							"Names": []string{"/immich-web-1"},
							"Image": "ghcr.io/immich-app/immich-server:v1.118.0",
							"Labels": map[string]string{
								"com.docker.compose.project": "immich",
								"com.docker.compose.service": "web",
							},
						},
						{
							"Id":    "c_redis",
							"Names": []string{"/immich-redis-1"},
							"Image": "redis:7-alpine",
							"Labels": map[string]string{
								"com.docker.compose.project": "immich",
								"com.docker.compose.service": "redis",
							},
						},
						{
							"Id":    "c_db",
							"Names": []string{"/immich-db-1"},
							"Image": "postgres:16-alpine",
							"Labels": map[string]string{
								"com.docker.compose.project": "immich",
								"com.docker.compose.service": "db",
							},
						},
						{
							"Id":     "c_jellyfin",
							"Names":  []string{"/jellyfin"},
							"Image":  "jellyfin/jellyfin:latest",
							"Labels": map[string]string{},
						},
					}), nil
				case "/containers/c_web/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "c_web",
						"Name": "/immich-web-1",
						"Mounts": []any{
							map[string]any{"Type": "bind", "Source": "/volume1/docker/immich/upload", "Destination": "/usr/src/app/upload", "RW": true},
						},
					}), nil
				case "/containers/c_redis/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "c_redis",
						"Name": "/immich-redis-1",
						"Mounts": []any{
							map[string]any{"Type": "bind", "Source": "/volume1/docker/immich/redis", "Destination": "/data", "RW": true},
						},
					}), nil
				case "/containers/c_db/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "c_db",
						"Name": "/immich-db-1",
						"Mounts": []any{
							map[string]any{"Type": "bind", "Source": "/volume1/docker/immich/pgdata", "Destination": "/var/lib/postgresql/data", "RW": true},
							map[string]any{"Type": "bind", "Source": "/volume1/docker/immich/upload/thumbs", "Destination": "/thumbs", "RW": true},
							map[string]any{"Type": "bind", "Source": "/volume1/shared/media", "Destination": "/media", "RW": true},
						},
					}), nil
				case "/containers/c_jellyfin/json":
					return jsonResp(http.StatusOK, map[string]any{
						"Id":   "c_jellyfin",
						"Name": "/jellyfin",
						"Mounts": []any{
							map[string]any{"Type": "bind", "Source": "/volume1/shared/media", "Destination": "/media", "RW": true},
						},
					}), nil
				default:
					return jsonResp(http.StatusNotFound, map[string]string{}), nil
				}
			},
		},
	}

	ad := New("h1", tr)
	proj := &platform.ProjectInfo{
		Name:        "immich",
		WorkingDir:  "/volume1/docker/immich",
		ConfigFiles: []string{"compose.yaml"},
	}

	prev, err := ad.PreviewComposeServiceRemoval(context.Background(), platform.ComposeRemovalPreviewRequest{
		AppName:         "immich",
		Source:          platform.SourceCompose,
		Project:         proj,
		NewYAML:         newYAML,
		RemovedServices: []string{"redis", "db"},
	})
	if err != nil {
		t.Fatalf("PreviewComposeServiceRemoval failed: %v", err)
	}
	if len(prev.Containers) != 2 {
		t.Fatalf("expected 2 removed containers, got %v", prev.Containers)
	}

	byPath := make(map[string]platform.DeleteFileItem)
	for _, f := range prev.Files {
		byPath[f.Path] = f
	}
	// 1. /volume1/docker/immich/redis 未被任何容器引用 -> 可清理
	if item, ok := byPath["/volume1/docker/immich/redis"]; !ok || item.Protected {
		t.Fatalf("expected /volume1/docker/immich/redis to be cleanable, got %+v", item)
	}
	// 2. /volume1/docker/immich/pgdata 已被新配置中的 postgres 引用 -> 禁用并标注 immich / postgres
	if item, ok := byPath["/volume1/docker/immich/pgdata"]; !ok || !item.Protected || item.Reason != "referenced_by_containers" || strings.Join(item.ReferencedBy, ",") != "immich / postgres" {
		t.Fatalf("expected pgdata protected with ReferencedBy=[immich / postgres], got %+v", item)
	}
	// 3. 子目录 /volume1/docker/immich/upload/thumbs 的父目录已被 web 引用 -> 禁用并标注 immich / web
	if item, ok := byPath["/volume1/docker/immich/upload/thumbs"]; !ok || !item.Protected || item.Reason != "referenced_by_containers" || strings.Join(item.ReferencedBy, ",") != "immich / web" {
		t.Fatalf("expected upload/thumbs protected with ReferencedBy=[immich / web], got %+v", item)
	}
	// 4. /volume1/shared/media 已被同主机独立容器 jellyfin 引用 -> 禁用并标注 jellyfin
	if item, ok := byPath["/volume1/shared/media"]; !ok || !item.Protected || item.Reason != "referenced_by_containers" || strings.Join(item.ReferencedBy, ",") != "jellyfin" {
		t.Fatalf("expected /volume1/shared/media protected with ReferencedBy=[jellyfin], got %+v", item)
	}
}
