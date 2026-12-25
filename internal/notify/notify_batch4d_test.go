package notify

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
)

func TestBatch4D_P149_DBErrorNotMaskedAsErrNoChannelAndNoLegacyZombie(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	box, err := secret.LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("secret.LoadOrCreate: %v", err)
	}
	svc := New(st)
	svc.SetCipher(box)

	// 1. Legacy config exists, but a disabled channel exists in notification_channel -> MUST NOT fallback to legacy
	if err := svc.SaveConfig(ctx, Config{Channel: "webhook", WebhookURL: "http://127.0.0.1:9/hook"}); err != nil {
		t.Fatal(err)
	}
	disabled := false
	if _, err := svc.CreateChannel(ctx, ChannelCreateInput{
		Type:    "bark",
		Name:    "MyBark",
		Enabled: &disabled,
		Config:  map[string]any{"url": "https://api.day.app/secretkey123"},
	}, i18n.ZhCN); err != nil {
		t.Fatal(err)
	}
	if svc.HasEnabledChannels(ctx) {
		t.Fatal("disabled new channel MUST NOT fall back to legacy config")
	}

	// 2. DB error (closed DB) MUST NOT be masked as ErrNoChannel
	_ = st.Close()
	err = svc.SendMessage(ctx, "t", "b", "t", "b")
	if err == nil || errors.Is(err, ErrNoChannel) {
		t.Fatalf("expected DB error to propagate instead of ErrNoChannel, got %v", err)
	}
}

func TestBatch4D_P149_P214_WeComTruncateCustomURLAndRedact(t *testing.T) {
	// 1. WeCom UTF-8 truncation <= 2048 bytes and valid UTF-8
	longText := strings.Repeat("更新提醒通知", 200) // 18*200 = 3600 bytes
	trunc := truncateUTF8Bytes(longText, wecomMaxBytes)
	if len(trunc) > wecomMaxBytes || !utf8.ValidString(trunc) || !strings.HasSuffix(trunc, "...") {
		t.Fatalf("invalid utf8 truncation: len=%d valid=%v", len(trunc), utf8.ValidString(trunc))
	}

	// 2. Custom HTTP URL path uses %20 instead of +
	rendered := renderCustomHTTPURL("https://push.local/{{title}}/send?msg={{body}}", map[string]string{
		"title": "hello world",
		"body":  "a b",
	})
	if !strings.HasPrefix(rendered, "https://push.local/hello%20world/send?msg=a+b") {
		t.Fatalf("expected PathEscape for path and QueryEscape for query, got %q", rendered)
	}

	// 3. RedactNotificationError redacts middle token path segment and does not corrupt [redacted]
	cfg := map[string]any{
		"url":  "https://api.telegram.org/bot123456:ABCDEF_SECRET/sendMessage",
		"note": "red",
	}
	redacted := RedactNotificationError(
		`Post "https://api.telegram.org/bot123456:ABCDEF_SECRET/sendMessage": dial tcp timeout`,
		cfg,
		i18n.EnUS,
	)
	if strings.Contains(redacted, "ABCDEF_SECRET") {
		t.Fatalf("expected middle token segment to be redacted, got %q", redacted)
	}
	if strings.Contains(redacted, "[[redacted]") {
		t.Fatalf("short word 'red' corrupted [redacted] mask: %q", redacted)
	}
}
