package transport

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestGenerateEd25519KeyPair(t *testing.T) {
	priv, pub, err := GenerateEd25519KeyPair("dkstore-test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(priv, "BEGIN OPENSSH PRIVATE KEY") {
		t.Fatalf("unexpected private key format: %s", priv)
	}
	if !strings.HasPrefix(pub, "ssh-ed25519 ") || !strings.HasSuffix(pub, "dkstore-test") {
		t.Fatalf("unexpected authorized key: %s", pub)
	}
	if _, err := ssh.ParsePrivateKey([]byte(priv)); err != nil {
		t.Fatalf("ParsePrivateKey failed: %v", err)
	}
}

func TestValidateFullWriteFilePath_BlocksSensitiveAndSystemPaths(t *testing.T) {
	blocked := []string{
		"/root/.ssh/authorized_keys",
		"/root/.ssh/config",
		"/home/alice/.ssh/id_ed25519",
		"/volume1/homes/admin/.ssh/id_rsa",
		"/var/apps/dkstore/var/secret.key",
		"/vol1/@appcenter/dkstore/config",
		"/var/lib/dkstore/dkstore.db",
		"/data/secret.key",
		"/data/dkstore.db",
		"/etc/passwd",
		"/etc/ssh/sshd_config",
		"/etc/systemd/system/evil.service",
		"/etc/cron.d/backdoor",
		"/etc/crontabs/root",
		"/etc/config/network",
		"/etc/dkstore/dkstore.db",
		"/etc/dkstore/custom.env",
		"/data/bin/dkstore",
		"/data/bin/dkstore.exe",
		"/data/bin/state.json",
		"/usr/bin/dkstore",
		"/usr/syno/etc/www/DSM.json",
		"/boot/grub/grub.cfg",
		"C:/Windows/System32/drivers/etc/hosts",
		"C:/Users/admin/.ssh/id_rsa",
		"F:/docker/app/secret.key",
	}
	for _, p := range blocked {
		if got, err := ValidateFullWriteFilePath(p); err == nil {
			t.Fatalf("expected %q to be blocked, got clean=%q", p, got)
		}
	}

	allowed := []string{
		"/volume1/docker/lvyou-production/.env",
		"/root/stacks/immich/.env",
		"/home/alice/compose/app/config.yaml",
		"/vol1/1000/docker/jellyfin/.env",
		"/usr/local/docker/stacks/nginx/compose.yaml",
		"/etc/docker/compose/portainer/compose.yaml",
		"/boot/config/plugins/compose.manager/projects/plex/docker-compose.yml",
		"/srv/app:prod/compose.yaml",
		"F:/docker/myapp/.env",
	}
	for _, p := range allowed {
		if _, err := ValidateFullWriteFilePath(p); err != nil {
			t.Fatalf("expected %q to be allowed, got err=%v", p, err)
		}
	}
}

func TestLocalTransport_ReadFileSizeLimitAndWriteFileWithPerm(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	tr := NewLocal("")

	target := filepath.ToSlash(filepath.Join(dir, "stack", ".env"))
	if err := tr.WriteFileWithPerm(ctx, target, []byte("DB_PASS=secret\n"), 0o600); err != nil {
		t.Fatalf("WriteFileWithPerm failed: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.FromSlash(target) + ".dkstore*.tmp"); len(matches) > 0 {
		t.Fatalf("expected temporary .dkstore.*.tmp files to be cleaned up, found %v", matches)
	}
	got, err := tr.ReadFile(ctx, target)
	if err != nil || string(got) != "DB_PASS=secret\n" {
		t.Fatalf("ReadFile mismatch: err=%v got=%q", err, string(got))
	}

	// File exceeding 2 MiB maxFileSize must return an explicit error instead of silent truncation
	hugePath := filepath.Join(dir, "huge.yaml")
	if err := os.WriteFile(hugePath, make([]byte, maxFileSize+10), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.ReadFile(ctx, hugePath); err == nil {
		t.Fatal("expected LocalTransport.ReadFile to reject file > 2 MiB instead of silently truncating")
	}
}

func TestIsSudoEscalationFailure_DistinguishesSudoRejectionFromRealDockerErrors(t *testing.T) {
	if !isSudoEscalationFailure(nil, []byte("sudo: a password is required")) {
		t.Fatal("expected sudo password prompt to be detected as escalation failure")
	}
	if !isSudoEscalationFailure(nil, []byte("alice is not in the sudoers file. This incident will be reported.")) {
		t.Fatal("expected sudoers rejection to be detected as escalation failure")
	}
	if !isSudoEscalationFailure(nil, []byte("sh: sudo: not found")) {
		t.Fatal("expected missing sudo binary to be detected as escalation failure")
	}
	if isSudoEscalationFailure(nil, []byte("Error response from daemon: pull access denied for ghcr.io/acme/private, repository does not exist or may require 'docker login'")) {
		t.Fatal("real docker compose pull error after successful sudo escalation MUST NOT be misclassified as sudo escalation failure")
	}
	if isSudoEscalationFailure(nil, []byte("Error response from daemon: driver failed programming external connectivity: Bind for 0.0.0.0:8080 failed: port is already allocated")) {
		t.Fatal("real docker port conflict after successful sudo escalation MUST NOT be misclassified as sudo escalation failure")
	}

	// Registry "pull access denied" must NOT trigger shell/socket permission-denied sudo retry
	if isShellPermissionDenied(nil, []byte("Error response from daemon: pull access denied for ghcr.io/acme/private, repository does not exist or may require 'docker login'")) {
		t.Fatal("docker registry pull access denied must NOT be misclassified as host shell permission denied")
	}
	if !isShellPermissionDenied(nil, []byte("open /opt/portal/.env: permission denied")) {
		t.Fatal("host filesystem .env permission denied MUST trigger sudo escalation")
	}
	if !isShellPermissionDenied(nil, []byte("permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock: Get \"http://%2Fvar%2Frun%2Fdocker.sock/v1.45/containers/json\": dial unix /var/run/docker.sock: connect: permission denied")) {
		t.Fatal("docker.sock connect permission denied MUST trigger sudo escalation")
	}
}

func TestRandomAtomicTmpPath_FormatAndConcurrentAtomicWrites(t *testing.T) {
	re := regexp.MustCompile(`^/opt/app/compose\.yaml\.dkstore\.[0-9a-f]{8}\.tmp$`)
	p1 := randomAtomicTmpPath("/opt/app/compose.yaml")
	p2 := randomAtomicTmpPath("/opt/app/compose.yaml")
	if !re.MatchString(p1) || !re.MatchString(p2) {
		t.Fatalf("unexpected random tmp path format: p1=%q p2=%q", p1, p2)
	}
	if p1 == p2 {
		t.Fatalf("expected distinct random hex suffixes, both were %q", p1)
	}

	script := writeFileScript("/opt/app/compose.yaml")
	if strings.Contains(script, ".dkstore.tmp'") || !strings.Contains(script, ".dkstore.") {
		t.Fatalf("expected writeFileScript to use random hex tmp suffix, got: %s", script)
	}

	ctx := context.Background()
	dir := t.TempDir()
	tr := NewLocal("")
	target := filepath.ToSlash(filepath.Join(dir, "compose.yaml"))

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("services:\n  app:\n    image: nginx:1.%d\n", idx))
			if err := tr.WriteFileAtomic(ctx, target, payload, ""); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent WriteFileAtomic failed: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(leftovers) > 0 {
		t.Fatalf("expected zero leftover .tmp files, found %v", leftovers)
	}
}

func TestSSHTransport_RequestDockerCancelsBlockedStreamImmediately(t *testing.T) {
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
			if c.User() == "admin" && string(pass) == "secret" {
				return nil, nil
			}
			return nil, errors.New("rejected")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	serverChanClosed := make(chan struct{})
	var closeOnce sync.Once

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
					if newCh.ChannelType() != "direct-streamlocal@openssh.com" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					go ssh.DiscardRequests(chReqs)
					go func(c ssh.Channel) {
						defer c.Close()
						var reqBuf [1024]byte
						n, _ := c.Read(reqBuf[:])
						reqText := string(reqBuf[:n])
						if strings.Contains(reqText, "/_ping") {
							_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK")
							return
						}
						// 模拟拉取镜像流式响应：先发响应头与首条 JSON 进度，随后卡住不再发送后续块
						firstChunk := "{\"status\":\"Pulling from library/nginx\"}\n"
						_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(firstChunk), firstChunk)
						// 阻塞等待客户端因 ctx 取消关闭底层 SSH channel
						_, _ = io.Copy(io.Discard, c)
						closeOnce.Do(func() { close(serverChanClosed) })
					}(ch)
				}
			}(rawConn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	tr, err := DialSSH(context.Background(), SSHConfig{
		Address:       host,
		Port:          port,
		User:          "admin",
		AuthType:      "password",
		Secret:        "secret",
		AllowTOFU:     true,
		PreferredMode: ModeStreamLocal,
	})
	if err != nil {
		t.Fatalf("DialSSH: %v", err)
	}
	defer tr.Close()

	pullCtx, cancelPull := context.WithCancel(context.Background())
	defer cancelPull()

	resp, err := tr.RequestDocker(pullCtx, http.MethodPost, "/images/create?fromImage=nginx&tag=latest", nil, nil)
	if err != nil {
		t.Fatalf("RequestDocker: %v", err)
	}
	defer resp.Body.Close()

	buf := make([]byte, 256)
	n, err := resp.Body.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "Pulling") {
		t.Fatalf("expected initial pull progress chunk, n=%d err=%v data=%q", n, err, string(buf[:n]))
	}

	readErrCh := make(chan error, 1)
	go func() {
		_, rErr := resp.Body.Read(buf)
		readErrCh <- rErr
	}()

	time.Sleep(40 * time.Millisecond)
	cancelStart := time.Now()
	cancelPull()

	select {
	case rErr := <-readErrCh:
		if !errors.Is(rErr, context.Canceled) {
			t.Fatalf("expected Read to unblock with context.Canceled, got %v", rErr)
		}
		if elapsed := time.Since(cancelStart); elapsed > 500*time.Millisecond {
			t.Fatalf("expected Read to unblock immediately on ctx cancel, took %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RequestDocker stream Read hung after ctx cancellation")
	}

	select {
	case <-serverChanClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected underlying SSH channel to close promptly on ctx cancellation")
	}
}

func TestSSHTransport_RunPrivilegedCmdStreamFallsBackWhenSudoRestrictedToDocker(t *testing.T) {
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
			if c.User() == "deployer" && string(pass) == "pw123" {
				return nil, nil
			}
			return nil, errors.New("rejected")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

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
							_, _ = io.Copy(io.Discard, c)
							if strings.HasPrefix(cmdStr, "sudo ") {
								_, _ = io.WriteString(c.Stderr(), "Sorry, user deployer is not allowed to execute '/bin/sh' as root on nas.\n")
								_, _ = c.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: 1}))
								return
							}
							if strings.Contains(cmdStr, "/missing-compose.yaml") {
								_, _ = io.WriteString(c.Stderr(), "cat: /home/deployer/missing-compose.yaml: No such file or directory\n")
								_, _ = c.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: 1}))
								return
							}
							_, _ = io.WriteString(c, "plain-user-write-ok")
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

	sshCfg := ssh.ClientConfig{
		User:            "deployer",
		Auth:            []ssh.AuthMethod{ssh.Password("pw123")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	}
	rawCli, err := ssh.Dial("tcp", fmt.Sprintf("%s:%d", host, port), &sshCfg)
	if err != nil {
		t.Fatalf("ssh.Dial: %v", err)
	}
	defer rawCli.Close()

	for _, mode := range []Mode{ModeSudoStdio, ModeSudoPassStdio} {
		tr := &SSHTransport{
			cfg:    SSHConfig{Address: host, Port: port, User: "deployer", AuthType: "password", Secret: "pw123"},
			mode:   mode,
			client: rawCli,
		}
		out, err := tr.runPrivilegedCmdStream(context.Background(), "sh -c 'echo ok'", []byte("payload"), nil)
		if err != nil || string(out) != "plain-user-write-ok" {
			t.Fatalf("mode=%s expected fallback to plain user command when sudo restricted, got out=%q err=%v", mode, string(out), err)
		}
		_, rErr := tr.ReadFile(context.Background(), "/home/deployer/missing-compose.yaml")
		if !IsNotExistError(rErr) {
			t.Fatalf("mode=%s expected ReadFile missing path to preserve IsNotExistError instead of sudo escalation error, got %v", mode, rErr)
		}
	}
}
