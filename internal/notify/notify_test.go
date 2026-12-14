package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
)

func TestInQuietHours(t *testing.T) {
	at := func(h, m int) time.Time {
		return time.Date(2026, 11, 9, h, m, 0, 0, time.Local)
	}

	// Cross-midnight window: 23:00 -> 07:00
	if !inQuietHours(at(23, 30), "23:00", "07:00") {
		t.Fatal("expected 23:30 to be inside 23:00-07:00")
	}
	if !inQuietHours(at(2, 15), "23:00", "07:00") {
		t.Fatal("expected 02:15 to be inside 23:00-07:00")
	}
	if inQuietHours(at(7, 0), "23:00", "07:00") {
		t.Fatal("expected 07:00 to be outside 23:00-07:00")
	}
	if inQuietHours(at(12, 0), "23:00", "07:00") {
		t.Fatal("expected 12:00 to be outside 23:00-07:00")
	}

	// Same-day window: 09:00 -> 18:00
	if !inQuietHours(at(10, 0), "09:00", "18:00") {
		t.Fatal("expected 10:00 to be inside 09:00-18:00")
	}
	if inQuietHours(at(20, 0), "09:00", "18:00") {
		t.Fatal("expected 20:00 to be outside 09:00-18:00")
	}
}

func TestSendTest_LocalizedValidationErrors(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st)

	errZh := svc.SendTest(context.Background(), &Config{Channel: "webhook", WebhookURL: ""}, i18n.ZhCN)
	if errZh == nil || !strings.Contains(errZh.Error(), "Webhook") {
		t.Fatalf("expected localized zh error, got %v", errZh)
	}
	errEn := svc.SendTest(context.Background(), &Config{Channel: "telegram"}, i18n.EnUS)
	if errEn == nil || !strings.Contains(errEn.Error(), "Telegram Bot Token") {
		t.Fatalf("expected localized en error, got %v", errEn)
	}
}

func TestProgressStylePersistence_DefaultAndPreservation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st)

	// Default is "layered"
	if got := svc.LoadConfig(ctx).ProgressStyle; got != "layered" {
		t.Fatalf("expected default progressStyle=layered, got %q", got)
	}

	// Save "unified" and verify setting table key "progress_style"
	if err := svc.SaveConfig(ctx, Config{Locale: "en-US", ProgressStyle: "unified", CheckIntervalHours: 12}); err != nil {
		t.Fatal(err)
	}
	var dbVal string
	if err := st.DB.QueryRowContext(ctx, `SELECT v FROM setting WHERE k='progress_style'`).Scan(&dbVal); err != nil || dbVal != "unified" {
		t.Fatalf("expected setting.progress_style=unified, got %q (err=%v)", dbVal, err)
	}

	// Saving full config without progressStyle preserves "unified"
	if err := svc.SaveConfig(ctx, Config{Locale: "zh-CN", CheckIntervalHours: 6}); err != nil {
		t.Fatal(err)
	}
	loaded := svc.LoadConfig(ctx)
	if loaded.ProgressStyle != "unified" || loaded.Locale != "zh-CN" {
		t.Fatalf("expected progressStyle=unified preserved, got %+v", loaded)
	}
}

func TestSendMessage_DistinguishesNoChannelQuietHoursAndActualDelivery(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st)

	// 1. Channel unconfigured (even with quiet hours set) -> ErrNoChannel
	_ = svc.SaveConfig(ctx, Config{
		Locale:          "zh-CN",
		Channel:         "",
		QuietHoursStart: "00:00",
		QuietHoursEnd:   "23:59",
	})
	if err := svc.SendMessage(ctx, "标题", "正文", "Title", "Body"); !errors.Is(err, ErrNoChannel) {
		t.Fatalf("expected ErrNoChannel when channel is empty, got %v", err)
	}
	// Container incremental SendUpdates returns ErrNoChannel when channel is empty so findings remain pending
	if err := svc.SendUpdates(ctx, []i18n.NotifyItem{{AppName: "nginx"}}); !errors.Is(err, ErrNoChannel) {
		t.Fatalf("expected SendUpdates to return ErrNoChannel when channel is empty, got %v", err)
	}

	// 2. Channel configured + inside quiet hours -> ErrQuietHours
	hits := 0
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer whSrv.Close()

	_ = svc.SaveConfig(ctx, Config{
		Locale:          "zh-CN",
		Channel:         "webhook",
		WebhookURL:      whSrv.URL,
		QuietHoursStart: "00:00",
		QuietHoursEnd:   "23:59",
	})
	if err := svc.SendMessage(ctx, "标题", "正文", "Title", "Body"); !errors.Is(err, ErrQuietHours) {
		t.Fatalf("expected ErrQuietHours, got %v", err)
	}
	if hits != 0 {
		t.Fatalf("expected 0 hits during quiet hours, got %d", hits)
	}

	// 3. Outside quiet hours -> delivers HTTP POST and returns nil
	_ = svc.SaveConfig(ctx, Config{
		Locale:     "zh-CN",
		Channel:    "webhook",
		WebhookURL: whSrv.URL,
	})
	if err := svc.SendMessage(ctx, "标题", "正文", "Title", "Body"); err != nil {
		t.Fatalf("expected nil on successful delivery, got %v", err)
	}
	if hits != 1 {
		t.Fatalf("expected 1 hit, got %d", hits)
	}
}

func TestMultiInstanceChannels_AllProvidersEncryptionRedactionAndMigration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	box, err := secret.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(st)
	svc.SetCipher(box)

	// 1. Legacy single-channel migration
	barkHits := 0
	var lastBarkBody string
	barkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		barkHits++
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		lastBarkBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"message":"success"}`))
	}))
	defer barkSrv.Close()

	_ = svc.SaveConfig(ctx, Config{
		Locale:     "zh-CN",
		Channel:    "bark",
		WebhookURL: barkSrv.URL + "/MySecretBarkKey",
	})
	svc.EnsureMigrated(ctx)

	view, err := svc.GetChannelSettings(ctx, i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Providers) != 10 {
		t.Fatalf("expected 10 providers, got %d", len(view.Providers))
	}
	if len(view.Channels) != 1 || view.Channels[0].Type != "bark" {
		t.Fatalf("expected migrated bark channel, got %+v", view.Channels)
	}
	if svc.LoadConfig(ctx).Channel != "" {
		t.Fatalf("expected legacy Channel cleared after migration")
	}

	// 2. Add second Bark instance + Feishu signed instance + Custom HTTP template instance
	feishuHits := 0
	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feishuHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer feishuSrv.Close()

	customHits := 0
	var lastCustomHeader string
	customSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customHits++
		lastCustomHeader = r.Header.Get("X-App")
		w.WriteHeader(http.StatusOK)
	}))
	defer customSrv.Close()

	ch2, err := svc.CreateChannel(ctx, ChannelCreateInput{
		Type: "bark",
		Name: "备用 iPhone",
		Config: map[string]any{
			"url":   barkSrv.URL + "/SecondKey",
			"sound": "birdsong",
			"level": "timeSensitive",
			"group": "容器提醒",
		},
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("create second bark: %v", err)
	}

	_, err = svc.CreateChannel(ctx, ChannelCreateInput{
		Type: "feishu",
		Name: "飞书运维群",
		Config: map[string]any{
			"webhookUrl": feishuSrv.URL + "/open-apis/bot/v2/hook/secretHookId",
			"secret":     "feishu-sign-key",
		},
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("create feishu: %v", err)
	}

	_, err = svc.CreateChannel(ctx, ChannelCreateInput{
		Type: "custom-http",
		Name: "HomeAssistant Webhook",
		Config: map[string]any{
			"method":   "POST",
			"url":      customSrv.URL + "/hook",
			"bodyType": "json",
			"headers": []map[string]any{
				{"key": "X-App", "value": "{{appName}}"},
			},
			"bodyTemplate": `{"headline":"{{title}}","detail":"{{body}}","n":"{{count}}"}`,
		},
	}, i18n.ZhCN)
	if err != nil {
		t.Fatalf("create custom-http: %v", err)
	}

	// Disable ch2 -> still testable via TestSavedChannel, skipped in SendMessage
	f := false
	if _, err := svc.UpdateChannel(ctx, ch2.ID, ChannelUpdateInput{Enabled: &f}, i18n.ZhCN); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestSavedChannel(ctx, ch2.ID, i18n.ZhCN); err != nil {
		t.Fatalf("test disabled saved channel: %v", err)
	}
	if !strings.Contains(lastBarkBody, `"sound":"birdsong"`) || !strings.Contains(lastBarkBody, `"level":"timeSensitive"`) {
		t.Fatalf("expected bark sound and level in JSON payload, got %s", lastBarkBody)
	}

	barkHits = 0
	if err := svc.SendMessage(ctx, "发现更新", "内容", "Update Found", "Body"); err != nil {
		t.Fatalf("SendMessage across active channels: %v", err)
	}
	if barkHits != 1 || feishuHits != 1 || customHits != 1 || lastCustomHeader != "DKStore" {
		t.Fatalf("unexpected delivery counts: bark=%d feishu=%d custom=%d hdr=%q", barkHits, feishuHits, customHits, lastCustomHeader)
	}

	// 3. Draft test error redacts sensitive token
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"description":"invalid token 123456:SuperSecretBotTokenXYZ"}`))
	}))
	defer failSrv.Close()

	dErr := svc.TestDraftChannel(ctx, DraftTestInput{
		Type: "telegram",
		Name: "Draft TG",
		Config: map[string]any{
			"botToken":   "123456:SuperSecretBotTokenXYZ",
			"chatId":     "998877",
			"apiBaseUrl": failSrv.URL,
		},
	}, i18n.ZhCN)
	if dErr == nil || strings.Contains(dErr.Error(), "SuperSecretBotTokenXYZ") || !strings.Contains(dErr.Error(), "[已隐藏]") {
		t.Fatalf("expected redacted token error, got: %v", dErr)
	}
}
