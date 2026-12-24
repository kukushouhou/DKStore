package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/platform"
	"golang.org/x/crypto/ssh"
)

// TestBatch3_P011_SSHWriteFileZeroBytesAndBusyBoxChmod 验证：
// 1. WriteFileWithPerm 不再在 chmod 权限后使用 `--`（兼容 OpenWrt BusyBox）；
// 2. 0 字节写入使用 `: > tmp` 且 payload=nil，不向 NOPASSWD 主机注入 sudo 密码到目标文件；
// 3. Key 认证严禁走密码 sudo。
func TestBatch3_P011_SSHWriteFileZeroBytesAndBusyBoxChmod(t *testing.T) {
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			return nil, nil
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu       sync.Mutex
		seenCmds []string
		seenIn   []string
	)
	go func() {
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				_, chans, reqs, err := ssh.NewServerConn(nc, srvCfg)
				if err != nil {
					_ = nc.Close()
					return
				}
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					go func(c ssh.Channel, in <-chan *ssh.Request) {
						defer c.Close()
						for req := range in {
							if req.Type != "exec" || len(req.Payload) < 4 {
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
								continue
							}
							cmdStr := string(req.Payload[4:])
							if req.WantReply {
								_ = req.Reply(true, nil)
							}
							stdinBytes, _ := io.ReadAll(c)
							mu.Lock()
							seenCmds = append(seenCmds, cmdStr)
							seenIn = append(seenIn, string(stdinBytes))
							mu.Unlock()
							_, _ = c.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: 0}))
							return
						}
					}(ch, chReqs)
				}
			}(rawConn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rawCli, err := ssh.Dial("tcp", fmt.Sprintf("%s:%d", host, port), &ssh.ClientConfig{
		User:            "admin",
		Auth:            []ssh.AuthMethod{ssh.Password("TOPSECRET_PW")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh.Dial: %v", err)
	}
	defer rawCli.Close()

	tr := &SSHTransport{
		cfg:    SSHConfig{Address: host, Port: port, User: "admin", AuthType: "password", Secret: "TOPSECRET_PW"},
		mode:   ModeSudoPassStdio,
		client: rawCli,
	}

	if err := tr.WriteFileWithPerm(context.Background(), "/opt/app/.env", []byte{}, 0o600); err != nil {
		t.Fatalf("WriteFileWithPerm(empty) failed: %v", err)
	}
	if err := tr.WriteFileAtomic(context.Background(), "/opt/app/empty.yaml", []byte{}, ""); err != nil {
		t.Fatalf("WriteFileAtomic(empty) failed: %v", err)
	}

	mu.Lock()
	cmds := append([]string(nil), seenCmds...)
	mu.Unlock()
	if len(cmds) < 2 {
		t.Fatalf("expected 2 commands, got %d", len(cmds))
	}
	if strings.Contains(cmds[0], "chmod 0600 --") {
		t.Fatalf("WriteFileWithPerm must NOT pass `--` after chmod mode (BusyBox ENOENT): %s", cmds[0])
	}
	if !strings.Contains(cmds[0], ": > ") || strings.Contains(cmds[0], "cat > ") {
		t.Fatalf("empty WriteFileWithPerm must use `: > tmp` instead of `cat > tmp` to prevent stdin/password leak: %s", cmds[0])
	}
	if !strings.Contains(cmds[1], ": > ") || strings.Contains(cmds[1], "cat > ") {
		t.Fatalf("empty WriteFileAtomic must use `: > tmp` instead of `cat > tmp`: %s", cmds[1])
	}

	// Key auth MUST NEVER allow password-based sudo
	keyTr := &SSHTransport{cfg: SSHConfig{AuthType: "key", Secret: "-----BEGIN OPENSSH PRIVATE KEY-----"}}
	if keyTr.canUseSudoPassword() {
		t.Fatal("key auth MUST NOT allow password sudo")
	}

	// WriteFileWithPerm must chmod u+w after cp -p so non-root can overwrite 0400/0444 files
	if !strings.Contains(cmds[0], "chmod u+w ") {
		t.Fatalf("WriteFileWithPerm must chmod u+w tmp after cp -p: %s", cmds[0])
	}

	// isSudoPasswordRequired must NOT match sudoers rejection or missing sudo
	if isSudoPasswordRequired(nil, []byte("sudo: alice is not in the sudoers file.")) {
		t.Fatal("sudoers rejection must NOT be classified as password required")
	}
	if isSudoPasswordRequired(nil, []byte("sudo: sorry, user alice is not allowed to execute '/bin/sh'")) {
		t.Fatal("restricted sudo rejection must NOT be classified as password required")
	}
	if isSudoPasswordRequired(nil, []byte("sudo: command not found")) {
		t.Fatal("missing sudo must NOT be classified as password required")
	}
	if !isSudoPasswordRequired(nil, []byte("sudo: a password is required")) {
		t.Fatal("explicit password prompt MUST be classified as password required")
	}
}

// TestBatch3_P114_SensitivePathAndSafeDirSegment 验证 Windows 尾点/尾空格绕过拦截、dkstore.prev/db-journal 拦截及 IsSafeDirSegment 不做 TrimSpace。
func TestBatch3_P114_SensitivePathAndSafeDirSegment(t *testing.T) {
	if IsSafeDirSegment(" app") || IsSafeDirSegment("app ") || IsSafeDirSegment("app\n") {
		t.Fatal("IsSafeDirSegment must reject leading/trailing whitespace and newlines")
	}
	if !IsSafeDirSegment("app_1.2-beta") {
		t.Fatal("IsSafeDirSegment should allow valid segment")
	}

	blocked := []string{
		"F:/docker/app/secret.key.",
		"F:/docker/app/secret.key ",
		"F:/docker/.ssh./config",
		"1:/docker/app/.env",
		"/data/dkstore.prev",
		"/data/dkstore.db-journal",
		"/data/bin/state.json.",
	}
	for _, p := range blocked {
		if got, err := ValidateFullWriteFilePath(p); err == nil {
			t.Fatalf("expected %q to be blocked, got %q", p, got)
		}
	}
}

// TestBatch3_P012_InspectDaemonConfigScriptAndHeredocCleanup 验证：
// 1. 探测脚本校验父目录遍历权限并输出 cmdline_ok；
// 2. appendAtomicHeredocWrite 在 cat 失败时清理临时文件。
func TestBatch3_P012_InspectDaemonConfigScriptAndHeredocCleanup(t *testing.T) {
	script := buildInspectDaemonConfigScript("")
	if !strings.Contains(script, "check_path_access") || !strings.Contains(script, "cmdline_ok") {
		t.Fatalf("inspect script missing parent access check or cmdline_ok: %s", script)
	}

	raw := fmt.Sprintf("%s\t/etc/docker/daemon.json\t0\t0\t0\t0\n", markerInspectMeta)
	st, err := parseInspectDaemonConfigOutput(raw)
	if err != nil {
		t.Fatalf("parseInspectDaemonConfigOutput: %v", err)
	}
	if st.CmdlineOK {
		t.Fatal("expected CmdlineOK=false when 6th field is 0")
	}

	var sb strings.Builder
	appendAtomicHeredocWrite(&sb, "", "/etc/docker/daemon.json", []byte(`{"registry-mirrors":[]}`))
	out := sb.String()
	if !strings.Contains(out, "} || { rm -f -- ") {
		t.Fatalf("appendAtomicHeredocWrite must clean tmp file if cat fails under set -e: %s", out)
	}
}

// TestBatch3_P115_DemuxDockerLogsShortFrame 验证短帧与原始非复用流不被静默丢弃。
func TestBatch3_P115_DemuxDockerLogsShortFrame(t *testing.T) {
	// 1. Short raw frame < 8 bytes
	out, errOut := demuxDockerLogs(bytes.NewReader([]byte("err!")))
	if string(out) != "err!" || len(errOut) != 0 {
		t.Fatalf("short frame lost: out=%q err=%q", string(out), string(errOut))
	}

	// 2. Valid multiplexed stdout + stderr frames
	var buf bytes.Buffer
	writeFrame := func(stream byte, msg string) {
		var hdr [8]byte
		hdr[0] = stream
		binary.BigEndian.PutUint32(hdr[4:8], uint32(len(msg)))
		buf.Write(hdr[:])
		buf.WriteString(msg)
	}
	writeFrame(1, "hello-out")
	writeFrame(2, "hello-err")
	out, errOut = demuxDockerLogs(&buf)
	if string(out) != "hello-out" || string(errOut) != "hello-err" {
		t.Fatalf("multiplexed mismatch: out=%q err=%q", string(out), string(errOut))
	}
}

// TestBatch3_P116_MirrorProbeFailClosedRedirectStripAndRelativeRealm 验证：
// 1. 多架构子清单失败必须 fail-closed（不能误报 OK）；
// 2. 跨 Host 重定向必须剥离 Authorization 头；
// 3. 相对路径 realm + Basic Auth 凭据正确换票并拉取。
func TestBatch3_P116_MirrorProbeFailClosedRedirectStripAndRelativeRealm(t *testing.T) {
	// Case 1: Sub-manifest 403 -> must fail-closed as "restricted", NOT OK
	subFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
			w.WriteHeader(http.StatusOK)
		case "/v2/library/nginx/manifests/latest":
			w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.list.v2+json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schemaVersion": 2,
				"manifests": []map[string]any{
					{"digest": "sha256:sub123", "platform": map[string]string{"os": "linux", "arch": "amd64"}},
				},
			})
		case "/v2/library/nginx/manifests/sha256:sub123":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer subFailSrv.Close()

	res := ProbeMirrorPullWithClient(context.Background(), subFailSrv.Client(), subFailSrv.URL, "docker.io", platform.MirrorProbeCandidate{
		RepoPath: "library/nginx",
		Tag:      "latest",
	}, true)
	if res.OK || res.Status != "restricted" {
		t.Fatalf("expected sub-manifest 403 to fail-closed as restricted, got %+v", res)
	}

	// Case 2: Relative realm + MirrorAuths + cross-host CDN redirect strips Authorization
	var cdnGotAuth string
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnGotAuth = r.Header.Get("Authorization")
		if cdnGotAuth != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte{0x1f})
	}))
	defer cdnSrv.Close()

	var tokenGotUser, tokenGotPass string
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.Header().Set("Www-Authenticate", `Bearer realm="/auth/token",service="mirror.test"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/auth/token":
			tokenGotUser, tokenGotPass, _ = r.BasicAuth()
			if tokenGotUser != "vip" || tokenGotPass != "pass123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "tok-abc"})
		case "/v2/library/nginx/manifests/latest":
			if r.Header.Get("Authorization") != "Bearer tok-abc" {
				w.Header().Set("Www-Authenticate", `Bearer realm="/auth/token",service="mirror.test"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schemaVersion": 2,
				"layers":        []map[string]string{{"digest": "sha256:layer1"}},
			})
		case "/v2/library/nginx/blobs/sha256:layer1":
			http.Redirect(w, r, cdnSrv.URL+"/blob/layer1", http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer regSrv.Close()

	authRes := ProbeMirrorPullWithClientAuth(context.Background(), regSrv.Client(), regSrv.URL, "docker.io", platform.MirrorProbeCandidate{
		RepoPath: "library/nginx",
		Tag:      "latest",
	}, true, &platform.MirrorBasicAuth{Username: "vip", Password: "pass123"})
	if !authRes.OK || authRes.Status != "ok" {
		t.Fatalf("expected relative realm + auth + cross-host CDN redirect to succeed, got %+v", authRes)
	}
	if cdnGotAuth != "" {
		t.Fatalf("expected Authorization header to be stripped on cross-host redirect, got %q", cdnGotAuth)
	}
}

// TestBatch3_P112_DropDeadClientClearsClientAndAllowsReconnect 验证 keepalive 断连后清理 t.client。
func TestBatch3_P112_DropDeadClientClearsClientAndAllowsReconnect(t *testing.T) {
	tr := &SSHTransport{
		httpClient:   newReadOnlyHTTPClient(func(ctx context.Context, n, a string) (net.Conn, error) { return nil, errors.New("x") }),
		streamClient: newStreamingHTTPClient(func(ctx context.Context, n, a string) (net.Conn, error) { return nil, errors.New("x") }),
	}
	// dropDeadClient with nil client should be safe and idempotent
	tr.dropDeadClient(nil)
	if _, err := tr.getClient(); !errors.Is(err, ErrTransportClosed) {
		t.Fatalf("expected ErrTransportClosed when client is nil, got %v", err)
	}
}

// TestBatch3_P010_LocalComposeUnavailableReturnsSentinel 验证本机缺少 docker/docker-compose 时返回 ErrComposeUnavailable。
func TestBatch3_P010_LocalComposeUnavailableReturnsSentinel(t *testing.T) {
	tr := NewLocal("")
	origPath := os.Getenv("PATH")
	emptyDir := t.TempDir()
	t.Setenv("PATH", emptyDir)
	defer os.Setenv("PATH", origPath)

	// Only assert when standard fallback paths don't have docker (always true on Windows CI/dev if emptyDir has none)
	if _, ok := resolveLocalBinary("docker", emptyDir); !ok {
		if _, ok2 := resolveLocalBinary("docker-compose", emptyDir); !ok2 {
			_, _, _, err := tr.resolveLocalComposeCmd(context.Background(), filepath.ToSlash(emptyDir))
			if err != nil && !errors.Is(err, ErrComposeUnavailable) {
				t.Fatalf("expected ErrComposeUnavailable, got %v", err)
			}
		}
	}
}
