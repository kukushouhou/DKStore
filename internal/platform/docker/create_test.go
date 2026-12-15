package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/transport"
)

type fakeCreateTransport struct {
	files      map[string][]byte
	containers []containerSummary
}

func (f *fakeCreateTransport) Mode() transport.Mode { return transport.ModeLocal }
func (f *fakeCreateTransport) Close() error               { return nil }
func (f *fakeCreateTransport) ReadFile(_ context.Context, p string) ([]byte, error) {
	if b, ok := f.files[p]; ok {
		return b, nil
	}
	return nil, io.EOF
}
func (f *fakeCreateTransport) DoDocker(_ context.Context, path string) (*http.Response, error) {
	if path == "/containers/json?all=1" {
		b, _ := json.Marshal(f.containers)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(b)),
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewReader([]byte(`[]`))),
	}, nil
}

func TestParsePasswdUsersAndPortCheckExemption(t *testing.T) {
	passwd := []byte(`root:x:0:0:root:/root:/bin/ash
daemon:x:1:1:daemon:/sbin:/sbin/nologin
sc-Docker:x:1999:1999::/var/packages/ContainerManager:/sbin/nologin
admin:x:1026:100:Synology Admin:/var/services/homes/admin:/sbin/nologin
ubuntu:x:1000:1000:Ubuntu:/home/ubuntu:/bin/bash
`)
	users := parsePasswdUsers(passwd)
	if len(users) != 3 {
		t.Fatalf("expected 3 users (admin, ubuntu, root), got %+v", users)
	}
	if users[0].Name != "admin" || users[0].UIDGID != "1026:100" {
		t.Fatalf("expected synology admin 1026:100 first, got %+v", users[0])
	}
	if users[1].Name != "ubuntu" || users[2].Name != "root" {
		t.Fatalf("unexpected user order: %+v", users)
	}

	// /proc/net/tcp: 0x1F9A = 8090 (LISTEN 0A), 0x22B8 = 8888 (LISTEN 0A), 0x0050 = 80 (ESTABLISHED 01, non-listen)
	procTCP := []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F9A 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1 0 100 0
   1: 00000000:22B8 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12346 1 0 100 0
   2: 0100007F:0050 0100007F:C350 01 00000000:00000000 00:00000000 00000000     0        0 12347 1 0 100 0
`)
	tr := &fakeCreateTransport{
		files: map[string][]byte{
			"/proc/net/tcp": procTCP,
		},
		containers: []containerSummary{
			{
				ID:     "cid1",
				Names:  []string{"/vaultwarden"},
				Labels: map[string]string{"com.docker.compose.project": "vaultwarden"},
				Ports:  []dockerSummaryPort{{PublicPort: 8888, PrivatePort: 80, Type: "tcp"}},
			},
		},
	}
	ad := New("h1", tr)

	// 新建模式（无豁免）：8090 和 8888 均占用，9099 空闲
	resCreate, err := ad.CheckHostPorts(context.Background(), []platform.PortBinding{
		{HostPort: "8090", ContainerPort: "80", Protocol: "tcp"},
		{HostPort: "8888", ContainerPort: "80", Protocol: "tcp"},
		{HostPort: "9099", ContainerPort: "80", Protocol: "tcp"},
	}, nil)
	if err != nil {
		t.Fatalf("CheckHostPorts error: %v", err)
	}
	if !resCreate.Occupied["8090/tcp"] || !resCreate.Occupied["8888/tcp"] || resCreate.Occupied["9099/tcp"] {
		t.Fatalf("unexpected create occupancy: %+v", resCreate.Occupied)
	}

	// 更新模式（豁免 vaultwarden）：8888 自动免检，8090 仍占用
	resUpdate, err := ad.CheckHostPorts(context.Background(), []platform.PortBinding{
		{HostPort: "8090", ContainerPort: "80", Protocol: "tcp"},
		{HostPort: "8888", ContainerPort: "80", Protocol: "tcp"},
	}, []string{"vaultwarden"})
	if err != nil {
		t.Fatalf("CheckHostPorts(exempt) error: %v", err)
	}
	if !resUpdate.Occupied["8090/tcp"] || resUpdate.Occupied["8888/tcp"] {
		t.Fatalf("expected 8888 exempted and 8090 occupied, got %+v", resUpdate.Occupied)
	}
}

func TestMatchesExemptContainerNameAndStoppedContainerConflict(t *testing.T) {
	exempt := map[string]bool{
		"comfy-colab-kit": true,
		"teslamate-cn":    true,
		"iptv":            true,
	}
	mustMatch := []string{
		"comfy-colab-kit",
		"/comfy-colab-kit",
		"4db1da2f4cf4_comfy-colab-kit",
		"/e19e09998114_comfy-colab-kit",
		"teslamate-cn-grafana-1",
		"teslamate-cn-database-12",
		"iptv_rtp2httpd_1",
	}
	for _, name := range mustMatch {
		if !MatchesExemptContainerName(name, exempt) {
			t.Fatalf("expected %q to match exempt set", name)
		}
	}
	mustNotMatch := []string{
		"",
		"nothex_comfy-colab-kit",
		"12345_comfy-colab-kit", // < 6 hex chars
		"comfy-colab-kit-other", // trailing segment is not replica number
		"teslamate-cn-backup",
		"other-project-1",
	}
	for _, name := range mustNotMatch {
		if MatchesExemptContainerName(name, exempt) {
			t.Fatalf("expected %q NOT to match exempt set", name)
		}
	}

	// 已停止的容器（State: "exited"）若其历史端口 8888 (0x22B8) 当前在 /proc/net/tcp 中处于 LISTEN (0A)，说明已被其他进程抢占，不可豁免
	procTCP := []byte(`  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:22B8 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12346 1 0 100 0
`)
	tr := &fakeCreateTransport{
		files: map[string][]byte{"/proc/net/tcp": procTCP},
		containers: []containerSummary{
			{
				ID:    "cid-hash",
				Names: []string{"/4db1da2f4cf4_comfy-colab-kit"},
				State: "running",
				Ports: []dockerSummaryPort{{PublicPort: 28188, PrivatePort: 8080, Type: "tcp"}},
			},
			{
				ID:    "cid-stopped",
				Names: []string{"/stopped-web"},
				State: "exited",
				Ports: []dockerSummaryPort{{PublicPort: 8888, PrivatePort: 80, Type: "tcp"}},
			},
		},
	}
	ad := New("h2", tr)

	resHash, err := ad.CheckHostPorts(context.Background(), []platform.PortBinding{
		{HostPort: "28188", ContainerPort: "8080", Protocol: "tcp"},
	}, []string{"comfy-colab-kit"})
	if err != nil {
		t.Fatalf("CheckHostPorts(hash) error: %v", err)
	}
	if resHash.Occupied["28188/tcp"] {
		t.Fatalf("expected 4db1da2f4cf4_comfy-colab-kit port 28188 exempted, got %+v", resHash.Occupied)
	}

	resStopped, err := ad.CheckHostPorts(context.Background(), []platform.PortBinding{
		{HostPort: "8888", ContainerPort: "80", Protocol: "tcp"},
	}, []string{"stopped-web"})
	if err != nil {
		t.Fatalf("CheckHostPorts(stopped) error: %v", err)
	}
	if !resStopped.Occupied["8888/tcp"] {
		t.Fatalf("expected stopped container's taken port 8888 to report occupied, got %+v", resStopped.Occupied)
	}
}
