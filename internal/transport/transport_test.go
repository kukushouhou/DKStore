package transport

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if _, err := os.Stat(filepath.FromSlash(target + ".dkstore.tmp")); !os.IsNotExist(err) {
		t.Fatal("expected temporary .dkstore.tmp file to be cleaned up")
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
