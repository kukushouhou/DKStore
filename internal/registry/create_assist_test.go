package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveDefaultTagLatestVsStableFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/repositories/library/nginx/tags/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"latest","digest":"sha256:1111111111111111111111111111111111111111111111111111111111111111"}`))
		case "/v2/repositories/library/nginx/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"name":"latest"},{"name":"1.27.4"},{"name":"1.27.3"}]}`))
		case "/v2/org/no-latest/manifests/latest":
			w.WriteHeader(http.StatusNotFound)
		case "/v2/org/no-latest/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/no-latest","tags":["v2.4.0-rc.1","v2.3.5","v2.3.4","v1.9.0"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := New(nil, nil)
	cli.BaseURLOverride = map[string]string{
		"hub.docker.com": srv.URL,
		"docker.io":      srv.URL,
		"ghcr.io":        srv.URL,
	}

	// 1. 仓库存在 :latest 时自动选中 latest
	res1, err := cli.ResolveDefaultTag(context.Background(), "nginx", "linux/amd64", nil)
	if err != nil {
		t.Fatalf("ResolveDefaultTag(nginx) error: %v", err)
	}
	if res1.SelectedTag != "latest" || !res1.LatestExists || res1.Reason != "latest_exists" {
		t.Fatalf("unexpected nginx resolution: %+v", res1)
	}

	// 2. 仓库不存在 :latest (404) 时自动跳过 rc.1 选中最高正式版 v2.3.5
	res2, err := cli.ResolveDefaultTag(context.Background(), "ghcr.io/org/no-latest", "linux/amd64", nil)
	if err != nil {
		t.Fatalf("ResolveDefaultTag(no-latest) error: %v", err)
	}
	if res2.SelectedTag != "v2.3.5" || res2.LatestExists || res2.Reason != "matched_stable" {
		t.Fatalf("expected v2.3.5 matched_stable, got %+v", res2)
	}
}

func TestInspectImageDefaultsExtractsPortsVolumesEnv(t *testing.T) {
	const cfgDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/vaultwarden/server/manifests/latest":
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = w.Write([]byte(`{"schemaVersion":2,"config":{"digest":"` + cfgDigest + `"}}`))
		case "/v2/vaultwarden/server/blobs/" + cfgDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.config.v1+json")
			_, _ = w.Write([]byte(`{
				"config": {
					"ExposedPorts": {"80/tcp": {}, "3012/tcp": {}},
					"Volumes": {"/data": {}},
					"Env": ["PATH=/usr/local/bin:/usr/bin", "ROCKET_PORT=80", "NGINX_VERSION=1.27.4"]
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := New(nil, nil)
	cli.BaseURLOverride = map[string]string{
		"docker.io": srv.URL,
	}

	defs := cli.InspectImageDefaults(context.Background(), "vaultwarden/server:latest", "linux/amd64", nil)
	if len(defs.ExposedPorts) != 2 || defs.ExposedPorts[0].ContainerPort != "80" || defs.ExposedPorts[1].ContainerPort != "3012" {
		t.Fatalf("unexpected exposed ports: %+v", defs.ExposedPorts)
	}
	if len(defs.Volumes) != 1 || defs.Volumes[0] != "/data" {
		t.Fatalf("unexpected volumes: %+v", defs.Volumes)
	}
	if len(defs.Env) != 1 || defs.Env[0].Key != "ROCKET_PORT" || defs.Env[0].Value != "80" {
		t.Fatalf("unexpected filtered env: %+v", defs.Env)
	}
}
