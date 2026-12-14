package transport

import (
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
		"F:/docker/myapp/.env",
	}
	for _, p := range allowed {
		if _, err := ValidateFullWriteFilePath(p); err != nil {
			t.Fatalf("expected %q to be allowed, got err=%v", p, err)
		}
	}
}
