// Package notify 实现多渠道更新提醒推送（Webhook / Bark / 企业微信 / Telegram / ntfy），支持中英双语（实施文档 §8.2 / §10.4）。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/store"
)

// ErrQuietHours 表示当前处于免打扰时段，暂缓发送推送（保留待通知状态，免打扰结束后再补推）。
var ErrQuietHours = errors.New("notification skipped during quiet hours")

// ErrNoChannel 表示当前尚未启用任何通知推送渠道，调用方不应将本次调用视为已实际送达。
var ErrNoChannel = errors.New("notification channel not configured")

// Config 是通知推送与全局偏好的设置结构（保存在 setting 表）。
type Config struct {
	Locale             string `json:"locale"`             // "zh-CN" | "en-US"
	ProgressStyle      string `json:"progressStyle"`      // "layered" | "unified"，默认 "layered"
	CheckIntervalHours int    `json:"checkIntervalHours"` // 0=关闭, 1/3/6/12/24，默认 6
	Channel            string `json:"channel"`            // "" | "webhook" | "bark" | "wecom" | "telegram" | "ntfy"
	WebhookURL         string `json:"webhookUrl"`         // Webhook / Bark / 企业微信 / ntfy 地址
	TelegramBotToken   string `json:"telegramBotToken"`   // Telegram Bot Token
	TelegramChatID     string `json:"telegramChatId"`     // Telegram Chat ID
	QuietHoursStart    string `json:"quietHoursStart"`    // 如 "23:00"，可选
	QuietHoursEnd      string `json:"quietHoursEnd"`      // 如 "08:00"，可选
}

// Service 管理设置读写与通知发送。
type Service struct {
	st         *store.Store
	box        *secret.Box
	httpClient *http.Client
	log        *slog.Logger
}

// New 创建通知与设置服务。
func New(st *store.Store) *Service {
	return &Service{
		st:         st,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// SetCipher 注入主密钥加解密盒（用于渠道配置 AES-256-GCM 密文落库）。
func (s *Service) SetCipher(box *secret.Box) {
	if s != nil {
		s.box = box
	}
}

const (
	settingKey       = "app_config"
	progressStyleKey = "progress_style"
)

func normalizeProgressStyle(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "unified":
		return "unified"
	case "layered":
		return "layered"
	default:
		return ""
	}
}

// LoadConfig 读取当前设置（未设置时返回默认值）。
func (s *Service) LoadConfig(ctx context.Context) Config {
	cfg := Config{
		Locale:             string(i18n.ZhCN),
		ProgressStyle:      "layered",
		CheckIntervalHours: 6,
	}
	var raw string
	if err := s.st.DB.QueryRowContext(ctx, `SELECT v FROM setting WHERE k=?`, settingKey).Scan(&raw); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	var rawStyle string
	if err := s.st.DB.QueryRowContext(ctx, `SELECT v FROM setting WHERE k=?`, progressStyleKey).Scan(&rawStyle); err == nil {
		if st := normalizeProgressStyle(rawStyle); st != "" {
			cfg.ProgressStyle = st
		}
	}
	if st := normalizeProgressStyle(cfg.ProgressStyle); st != "" {
		cfg.ProgressStyle = st
	} else {
		cfg.ProgressStyle = "layered"
	}
	cfg.Locale = string(i18n.Normalize(cfg.Locale))
	if cfg.CheckIntervalHours < 0 {
		cfg.CheckIntervalHours = 6
	}
	return cfg
}

// SaveConfig 保存设置（并将 progressStyle 独立持久化到 setting.progress_style 键中，附录 E.2）。
func (s *Service) SaveConfig(ctx context.Context, cfg Config) error {
	cfg.Locale = string(i18n.Normalize(cfg.Locale))
	if st := normalizeProgressStyle(cfg.ProgressStyle); st != "" {
		cfg.ProgressStyle = st
	} else {
		cfg.ProgressStyle = s.LoadConfig(ctx).ProgressStyle
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err := s.st.DB.ExecContext(ctx, `
		INSERT INTO setting(k, v) VALUES (?, ?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		settingKey, string(b)); err != nil {
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `
		INSERT INTO setting(k, v) VALUES (?, ?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		progressStyleKey, cfg.ProgressStyle)
	return err
}

func (s *Service) logger() *slog.Logger {
	if s != nil && s.log != nil {
		return s.log
	}
	return slog.Default()
}

func (s *Service) sendToActiveChannels(ctx context.Context, cfg Config, lang i18n.Lang, title, body string, itemCount int) (delivered bool, hasTarget bool, err error) {
	rows, qErr := s.listChannelRows(ctx, true)
	if qErr != nil {
		// DB 查询失败必须原样返回，严禁伪装为 ErrNoChannel 误删待发自更新通知
		return false, true, qErr
	}
	if len(rows) > 0 {
		type channelFailure struct {
			id     int64
			name   string
			chType string
			err    error
		}
		var (
			firstErr     error
			failures     []channelFailure
			successCount int
			quietCount   int
		)
		for _, r := range rows {
			resolved := s.resolveChannelRow(ctx, r, lang)
			if resolved.ConfigError != "" {
				cErr := errors.New(resolved.ConfigError)
				if firstErr == nil {
					firstErr = cErr
				}
				failures = append(failures, channelFailure{
					id:     resolved.ID,
					name:   resolved.Name,
					chType: resolved.Type,
					err:    cErr,
				})
				continue
			}
			if sErr := s.sendProviderMessage(ctx, resolved.Type, resolved.Config, lang, title, body, itemCount); sErr != nil {
				if errors.Is(sErr, ErrQuietHours) {
					quietCount++
					continue
				}
				if firstErr == nil {
					firstErr = sErr
				}
				failures = append(failures, channelFailure{
					id:     resolved.ID,
					name:   resolved.Name,
					chType: resolved.Type,
					err:    sErr,
				})
			} else {
				successCount++
			}
		}
		if successCount > 0 {
			for _, f := range failures {
				s.logger().Warn("部分通知渠道发送失败", "channel", f.name, "type", f.chType, "id", f.id, "err", f.err)
			}
			return true, true, nil
		}
		if len(failures) == 0 && quietCount > 0 {
			return false, true, ErrQuietHours
		}
		if len(failures) > 1 {
			for _, f := range failures {
				s.logger().Warn("通知渠道发送失败", "channel", f.name, "type", f.chType, "id", f.id, "err", f.err)
			}
		}
		return false, true, firstErr
	}

	// 仅当新表 notification_channel 完全为空（总行数=0）时才兼容旧版单渠道配置，防止停用新渠道后旧配置诈尸
	totalCnt, cErr := s.countAllChannels(ctx)
	if cErr != nil {
		return false, true, cErr
	}
	if totalCnt == 0 && strings.TrimSpace(cfg.Channel) != "" {
		dErr := s.dispatch(ctx, cfg, lang, title, body)
		return dErr == nil, true, dErr
	}
	return false, false, nil
}

// SendUpdates 按系统语言向所有已启用渠道发送新发现的更新汇总；未启用任何渠道时返回 ErrNoChannel，处于免打扰时段则返回 ErrQuietHours。
func (s *Service) SendUpdates(ctx context.Context, items []i18n.NotifyItem) error {
	if len(items) == 0 {
		return nil
	}
	if s == nil || s.st == nil {
		return ErrNoChannel
	}
	cfg := s.LoadConfig(ctx)
	has, err := s.hasEnabledChannelsWithErr(ctx, cfg)
	if err != nil {
		return err
	}
	if !has {
		return ErrNoChannel
	}
	if inQuietHours(time.Now(), cfg.QuietHoursStart, cfg.QuietHoursEnd) {
		return ErrQuietHours
	}
	lang := i18n.Normalize(cfg.Locale)
	title, body := i18n.FormatNotification(lang, items)
	_, hasTarget, err := s.sendToActiveChannels(ctx, cfg, lang, title, body, len(items))
	if !hasTarget {
		return ErrNoChannel
	}
	return err
}

// SendMessage 按系统当前语言配置向已启用的通知渠道发送自定义消息；未启用推送渠道时返回 ErrNoChannel，处于免打扰时段返回 ErrQuietHours。
func (s *Service) SendMessage(ctx context.Context, titleZh, bodyZh, titleEn, bodyEn string) error {
	if s == nil || s.st == nil {
		return ErrNoChannel
	}
	cfg := s.LoadConfig(ctx)
	has, err := s.hasEnabledChannelsWithErr(ctx, cfg)
	if err != nil {
		return err
	}
	if !has {
		return ErrNoChannel
	}
	if inQuietHours(time.Now(), cfg.QuietHoursStart, cfg.QuietHoursEnd) {
		return ErrQuietHours
	}
	lang := i18n.Normalize(cfg.Locale)
	title, body := titleZh, bodyZh
	if lang == i18n.EnUS {
		title, body = titleEn, bodyEn
	}
	_, hasTarget, err := s.sendToActiveChannels(ctx, cfg, lang, title, body, 1)
	if !hasTarget {
		return ErrNoChannel
	}
	return err
}

// inQuietHours 判断当前本地时间是否处于 [start, end) 免打扰区间（支持跨零点，如 "23:00" 至 "08:00"）。
func inQuietHours(now time.Time, startStr, endStr string) bool {
	startMin, ok1 := parseHHMM(startStr)
	endMin, ok2 := parseHHMM(endStr)
	if !ok1 || !ok2 || startMin == endMin {
		return false
	}
	curMin := now.Hour()*60 + now.Minute()
	if startMin < endMin {
		return curMin >= startMin && curMin < endMin
	}
	return curMin >= startMin || curMin < endMin
}

func parseHHMM(s string) (int, bool) {
	hStr, mStr, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return 0, false
	}
	h, err1 := strconv.Atoi(hStr)
	m, err2 := strconv.Atoi(mStr)
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// SendTest 发送一条测试通知（优先使用传入的 override；未传入时优先使用新通知渠道表，最后回退旧版设置）。
func (s *Service) SendTest(ctx context.Context, override *Config, lang i18n.Lang) error {
	cfg := s.LoadConfig(ctx)
	useOverride := override != nil && strings.TrimSpace(override.Channel) != ""
	if useOverride {
		cfg = *override
	}
	if lang == "" {
		lang = i18n.Normalize(cfg.Locale)
	}
	title, body := i18n.FormatTestNotification(lang)
	if !useOverride && s != nil && s.st != nil && s.st.DB != nil {
		_, hasTarget, err := s.sendToActiveChannels(ctx, cfg, lang, title, body, 1)
		if err != nil {
			return err
		}
		if hasTarget {
			return nil
		}
		return notifyValidationErr(lang, "尚未选择通知推送渠道", "Notification channel is not configured")
	}
	return s.dispatch(ctx, cfg, lang, title, body)
}

func (s *Service) dispatch(ctx context.Context, cfg Config, lang i18n.Lang, title, body string) error {
	redactLegacy := func(err error) error {
		if err == nil {
			return nil
		}
		secrets := map[string]any{
			"webhookUrl":       cfg.WebhookURL,
			"telegramBotToken": cfg.TelegramBotToken,
			"telegramChatId":   cfg.TelegramChatID,
		}
		return errors.New(RedactNotificationError(err.Error(), secrets, lang))
	}
	switch cfg.Channel {
	case "webhook":
		return redactLegacy(s.postJSON(ctx, cfg.WebhookURL, lang, map[string]any{
			"title":   title,
			"message": body,
			"source":  "dkstore",
			"time":    time.Now().Unix(),
		}))
	case "wecom":
		return redactLegacy(s.postJSON(ctx, cfg.WebhookURL, lang, map[string]any{
			"msgtype": "text",
			"text": map[string]string{
				"content": truncateUTF8Bytes(title+"\n\n"+body, wecomMaxBytes),
			},
		}))
	case "bark":
		if strings.TrimSpace(cfg.WebhookURL) == "" {
			return notifyValidationErr(lang, "请填写 Bark 推送地址", "Bark URL cannot be empty")
		}
		u := strings.TrimRight(cfg.WebhookURL, "/") + "/" + url.PathEscape(title) + "/" + url.PathEscape(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return redactLegacy(err)
		}
		resp, err := s.httpClient.Do(req)
		if err != nil {
			return redactLegacy(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("Bark HTTP %d", resp.StatusCode)
		}
		return nil
	case "telegram":
		if cfg.TelegramBotToken == "" || cfg.TelegramChatID == "" {
			return notifyValidationErr(lang, "请填写 Telegram Bot Token 与 Chat ID", "Telegram Bot Token / Chat ID cannot be empty")
		}
		u := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", cfg.TelegramBotToken)
		return redactLegacy(s.postJSON(ctx, u, lang, map[string]any{
			"chat_id": cfg.TelegramChatID,
			"text":    title + "\n\n" + body,
		}))
	case "ntfy":
		if strings.TrimSpace(cfg.WebhookURL) == "" {
			return notifyValidationErr(lang, "请填写 ntfy 推送地址", "ntfy URL cannot be empty")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebhookURL, strings.NewReader(body))
		if err != nil {
			return redactLegacy(err)
		}
		req.Header.Set("Title", sanitizeHeaderValue(title))
		resp, err := s.httpClient.Do(req)
		if err != nil {
			return redactLegacy(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("ntfy HTTP %d", resp.StatusCode)
		}
		return nil
	default:
		return notifyValidationErr(lang, "尚未选择通知推送渠道", "Notification channel is not configured")
	}
}

func (s *Service) postJSON(ctx context.Context, targetURL string, lang i18n.Lang, payload any) error {
	if strings.TrimSpace(targetURL) == "" {
		return notifyValidationErr(lang, "请填写 Webhook 推送地址", "Webhook URL cannot be empty")
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func notifyValidationErr(lang i18n.Lang, zh, en string) error {
	if lang == i18n.EnUS {
		return errors.New(en)
	}
	return errors.New(zh)
}
