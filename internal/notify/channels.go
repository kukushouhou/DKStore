package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
)

const legacyMigratedKey = "notify_channels_migrated_v1"

// ErrChannelNotFound 表示指定的通知渠道实例不存在。
var ErrChannelNotFound = errors.New("notification channel not found")

// ChannelView 描述返回给前端的单个通知渠道实例视图。
type ChannelView struct {
	ID          int64          `json:"id"`
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Enabled     bool           `json:"enabled"`
	Configured  bool           `json:"configured"`
	Config      map[string]any `json:"config"`
	ConfigError string         `json:"configError,omitempty"`
}

// ChannelSettingsView 描述通知渠道设置完整响应（提供方定义列表 + 已创建的实例列表）。
type ChannelSettingsView struct {
	Providers []ProviderDefinition `json:"providers"`
	Channels  []ChannelView        `json:"channels"`
}

// ChannelCreateInput 描述新建通知渠道实例请求。
type ChannelCreateInput struct {
	Type    string         `json:"type"`
	Name    string         `json:"name"`
	Enabled *bool          `json:"enabled,omitempty"`
	Config  map[string]any `json:"config"`
}

// ChannelUpdateInput 描述更新通知渠道实例请求（支持仅启停、仅改名或修改配置）。
type ChannelUpdateInput struct {
	Name    *string        `json:"name,omitempty"`
	Enabled *bool          `json:"enabled,omitempty"`
	Config  map[string]any `json:"config,omitempty"`
}

// DraftTestInput 描述未保存草稿直接发送测试通知的请求。
type DraftTestInput struct {
	Type   string         `json:"type"`
	Name   string         `json:"name"`
	Config map[string]any `json:"config"`
}

type channelRow struct {
	id          int64
	deliveryKey string
	chType      string
	name        string
	enabled     bool
	secretRef   sql.NullString
	configJSON  sql.NullString
}

func randomDeliveryKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "instance:" + hex.EncodeToString(b)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Service) sealChannelConfigTx(ctx context.Context, ex execer, secretID string, cfg map[string]any) (secretRef, fallbackJSON sql.NullString, err error) {
	plain, err := json.Marshal(cfg)
	if err != nil {
		return sql.NullString{}, sql.NullString{}, err
	}
	if s.box == nil {
		return sql.NullString{}, sql.NullString{String: string(plain), Valid: true}, nil
	}
	nonce, cipherBytes, err := s.box.Seal(plain)
	if err != nil {
		return sql.NullString{}, sql.NullString{}, err
	}
	if _, err := ex.ExecContext(ctx, `
		INSERT INTO secret(id, nonce, cipher) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET nonce=excluded.nonce, cipher=excluded.cipher`,
		secretID, nonce, cipherBytes); err != nil {
		return sql.NullString{}, sql.NullString{}, err
	}
	return sql.NullString{String: secretID, Valid: true}, sql.NullString{}, nil
}

func (s *Service) resolveChannelRow(ctx context.Context, row channelRow, lang i18n.Lang) ChannelView {
	out := ChannelView{
		ID:         row.id,
		Type:       row.chType,
		Name:       row.name,
		Enabled:    row.enabled,
		Configured: true,
		Config:     map[string]any{},
	}
	corruptMsg := pickText(
		lang,
		"渠道配置无法读取，请重新填写并保存",
		"Unable to read channel configuration; please re-enter and save",
	)

	if row.secretRef.Valid && row.secretRef.String != "" {
		if s.box == nil {
			out.ConfigError = corruptMsg
			return out
		}
		var nonce, cipherBytes []byte
		if err := s.st.DB.QueryRowContext(ctx, `SELECT nonce, cipher FROM secret WHERE id=?`, row.secretRef.String).Scan(&nonce, &cipherBytes); err != nil {
			out.ConfigError = corruptMsg
			return out
		}
		plain, err := s.box.Open(nonce, cipherBytes)
		if err != nil {
			out.ConfigError = corruptMsg
			return out
		}
		var parsed map[string]any
		if json.Unmarshal(plain, &parsed) != nil || parsed == nil {
			out.ConfigError = corruptMsg
			return out
		}
		out.Config = parsed
		return out
	}

	if row.configJSON.Valid && strings.TrimSpace(row.configJSON.String) != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(row.configJSON.String), &parsed) != nil || parsed == nil {
			out.ConfigError = corruptMsg
			return out
		}
		out.Config = parsed
		return out
	}

	out.ConfigError = corruptMsg
	return out
}

func (s *Service) listChannelRows(ctx context.Context, onlyEnabled bool) ([]channelRow, error) {
	if s == nil || s.st == nil || s.st.DB == nil {
		return nil, nil
	}
	q := `SELECT id, delivery_key, type, name, enabled, secret_ref, config_json FROM notification_channel`
	if onlyEnabled {
		q += ` WHERE enabled = 1`
	}
	q += ` ORDER BY id ASC`

	rows, err := s.st.DB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []channelRow
	for rows.Next() {
		var r channelRow
		var en int
		if err := rows.Scan(&r.id, &r.deliveryKey, &r.chType, &r.name, &en, &r.secretRef, &r.configJSON); err != nil {
			return nil, err
		}
		r.enabled = en != 0
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *Service) getChannelRow(ctx context.Context, id int64) (channelRow, error) {
	var r channelRow
	var en int
	err := s.st.DB.QueryRowContext(
		ctx,
		`SELECT id, delivery_key, type, name, enabled, secret_ref, config_json FROM notification_channel WHERE id=?`,
		id,
	).Scan(&r.id, &r.deliveryKey, &r.chType, &r.name, &en, &r.secretRef, &r.configJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return channelRow{}, ErrChannelNotFound
	}
	if err != nil {
		return channelRow{}, err
	}
	r.enabled = en != 0
	return r, nil
}

func (s *Service) countAllChannels(ctx context.Context) (int, error) {
	if s == nil || s.st == nil || s.st.DB == nil {
		return 0, nil
	}
	var cnt int
	if err := s.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_channel`).Scan(&cnt); err != nil {
		return 0, err
	}
	return cnt, nil
}

func (s *Service) hasEnabledChannelsWithErr(ctx context.Context, cfg Config) (bool, error) {
	if s == nil || s.st == nil || s.st.DB == nil {
		return false, nil
	}
	var enabledCnt int
	if err := s.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_channel WHERE enabled = 1`).Scan(&enabledCnt); err != nil {
		return false, err
	}
	if enabledCnt > 0 {
		return true, nil
	}
	totalCnt, err := s.countAllChannels(ctx)
	if err != nil {
		return false, err
	}
	if totalCnt > 0 {
		return false, nil
	}
	return strings.TrimSpace(cfg.Channel) != "", nil
}

// HasEnabledChannels 判断当前是否存在至少一个已启用的通知渠道（仅当新表行数为 0 时回退旧版兼容字段）。
func (s *Service) HasEnabledChannels(ctx context.Context) bool {
	if s == nil || s.st == nil || s.st.DB == nil {
		return false
	}
	has, err := s.hasEnabledChannelsWithErr(ctx, s.LoadConfig(ctx))
	return err == nil && has
}

// GetChannelSettings 返回所有内置渠道定义及已创建的通知渠道实例列表。
func (s *Service) GetChannelSettings(ctx context.Context, lang i18n.Lang) (ChannelSettingsView, error) {
	rows, err := s.listChannelRows(ctx, false)
	if err != nil {
		return ChannelSettingsView{}, err
	}
	views := make([]ChannelView, 0, len(rows))
	for _, r := range rows {
		views = append(views, s.resolveChannelRow(ctx, r, lang))
	}
	return ChannelSettingsView{
		Providers: ListProviderDefinitions(lang),
		Channels:  views,
	}, nil
}

// CreateChannel 校验配置并加密创建新的通知渠道实例。
func (s *Service) CreateChannel(ctx context.Context, in ChannelCreateInput, lang i18n.Lang) (ChannelView, error) {
	chType := strings.TrimSpace(in.Type)
	def, ok := findProviderDefinition(chType, lang)
	if !ok {
		return ChannelView{}, notifyValidationErr(lang, "不支持该通知渠道", "Unsupported notification channel type")
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = def.Name
	}
	if len([]rune(name)) > 100 {
		return ChannelView{}, notifyValidationErr(lang, "渠道名称不能超过 100 个字符", "Channel name cannot exceed 100 characters")
	}

	parsed, err := ParseChannelConfig(chType, in.Config, lang)
	if err != nil {
		return ChannelView{}, err
	}

	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	deliveryKey := randomDeliveryKey()
	secretID := "ntf:" + deliveryKey

	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return ChannelView{}, err
	}
	defer tx.Rollback()

	secRef, cfgJSON, err := s.sealChannelConfigTx(ctx, tx, secretID, parsed)
	if err != nil {
		return ChannelView{}, err
	}

	enInt := 0
	if enabled {
		enInt = 1
	}
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO notification_channel(delivery_key, type, name, enabled, secret_ref, config_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		deliveryKey, chType, name, enInt, secRef, cfgJSON, now, now)
	if err != nil {
		return ChannelView{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ChannelView{}, err
	}
	if err := tx.Commit(); err != nil {
		return ChannelView{}, err
	}
	row, err := s.getChannelRow(ctx, id)
	if err != nil {
		return ChannelView{}, err
	}
	return s.resolveChannelRow(ctx, row, lang), nil
}

// UpdateChannel 局部更新指定通知渠道实例（启停或改名不重存配置密文，对齐「到期提醒助手」）。
func (s *Service) UpdateChannel(ctx context.Context, id int64, in ChannelUpdateInput, lang i18n.Lang) (ChannelView, error) {
	existing, err := s.getChannelRow(ctx, id)
	if err != nil {
		return ChannelView{}, err
	}

	nextName := existing.name
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			return ChannelView{}, notifyValidationErr(lang, "请输入渠道名称", "Please enter a channel name")
		}
		if len([]rune(trimmed)) > 100 {
			return ChannelView{}, notifyValidationErr(lang, "渠道名称不能超过 100 个字符", "Channel name cannot exceed 100 characters")
		}
		nextName = trimmed
	}

	nextEnabled := existing.enabled
	if in.Enabled != nil {
		nextEnabled = *in.Enabled
	}
	enInt := 0
	if nextEnabled {
		enInt = 1
	}

	var parsedCfg map[string]any
	if in.Config != nil {
		parsed, pErr := ParseChannelConfig(existing.chType, in.Config, lang)
		if pErr != nil {
			return ChannelView{}, pErr
		}
		parsedCfg = parsed
	}

	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return ChannelView{}, err
	}
	defer tx.Rollback()

	secRef := existing.secretRef
	cfgJSON := existing.configJSON
	if parsedCfg != nil {
		secretID := existing.secretRef.String
		if secretID == "" {
			secretID = "ntf:" + existing.deliveryKey
		}
		secRef, cfgJSON, err = s.sealChannelConfigTx(ctx, tx, secretID, parsedCfg)
		if err != nil {
			return ChannelView{}, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE notification_channel
		SET name = ?, enabled = ?, secret_ref = ?, config_json = ?, updated_at = ?
		WHERE id = ?`,
		nextName, enInt, secRef, cfgJSON, time.Now().Unix(), id); err != nil {
		return ChannelView{}, err
	}
	if err := tx.Commit(); err != nil {
		return ChannelView{}, err
	}

	updated, err := s.getChannelRow(ctx, id)
	if err != nil {
		return ChannelView{}, err
	}
	return s.resolveChannelRow(ctx, updated, lang), nil
}

// DeleteChannel 删除指定通知渠道实例及其加密密钥记录（单事务原子清理）。
func (s *Service) DeleteChannel(ctx context.Context, id int64) error {
	existing, err := s.getChannelRow(ctx, id)
	if err != nil {
		return err
	}
	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification_channel WHERE id = ?`, id); err != nil {
		return err
	}
	if existing.secretRef.Valid && existing.secretRef.String != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM secret WHERE id = ?`, existing.secretRef.String); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func formatChannelTestCopy(lang i18n.Lang, channelName string) (title, body string) {
	baseTitle, baseBody := i18n.FormatTestNotification(lang)
	trimmed := strings.TrimSpace(channelName)
	if trimmed == "" {
		return baseTitle, baseBody
	}
	if lang == i18n.EnUS {
		return "Test Notification · " + trimmed, baseBody
	}
	return "测试通知 · " + trimmed, baseBody
}

// TestDraftChannel 无需落库保存直接测试渠道草稿配置。
func (s *Service) TestDraftChannel(ctx context.Context, in DraftTestInput, lang i18n.Lang) error {
	chType := strings.TrimSpace(in.Type)
	def, ok := findProviderDefinition(chType, lang)
	if !ok {
		return notifyValidationErr(lang, "不支持该通知渠道", "Unsupported notification channel type")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = def.Name
	}
	title, body := formatChannelTestCopy(lang, name)
	return s.sendProviderMessage(ctx, chType, in.Config, lang, title, body, 1)
}

// TestSavedChannel 向已保存的渠道实例发送测试通知（即使该实例当前处于停用状态也可单独测试）。
func (s *Service) TestSavedChannel(ctx context.Context, id int64, lang i18n.Lang) error {
	row, err := s.getChannelRow(ctx, id)
	if err != nil {
		return err
	}
	resolved := s.resolveChannelRow(ctx, row, lang)
	if resolved.ConfigError != "" {
		return errors.New(resolved.ConfigError)
	}
	title, body := formatChannelTestCopy(lang, resolved.Name)
	return s.sendProviderMessage(ctx, resolved.Type, resolved.Config, lang, title, body, 1)
}

// EnsureMigrated 启动时一次性将旧版 app_config 中的单渠道配置无损迁入 notification_channel 加密表。
func (s *Service) EnsureMigrated(ctx context.Context) {
	if s == nil || s.st == nil || s.st.DB == nil {
		return
	}
	var done string
	if err := s.st.DB.QueryRowContext(ctx, `SELECT v FROM setting WHERE k=?`, legacyMigratedKey).Scan(&done); err == nil && done == "1" {
		return
	}
	var count int
	if err := s.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_channel`).Scan(&count); err != nil {
		return
	}
	markDone := func() {
		_, _ = s.st.DB.ExecContext(ctx, `
			INSERT INTO setting(k, v) VALUES (?, '1')
			ON CONFLICT(k) DO UPDATE SET v='1'`, legacyMigratedKey)
	}
	if count > 0 {
		markDone()
		return
	}

	cfg := s.LoadConfig(ctx)
	ch := strings.TrimSpace(cfg.Channel)
	if ch == "" {
		markDone()
		return
	}

	lang := i18n.Normalize(cfg.Locale)
	var createIn *ChannelCreateInput
	switch ch {
	case "bark":
		if strings.TrimSpace(cfg.WebhookURL) != "" {
			createIn = &ChannelCreateInput{
				Type:   "bark",
				Name:   "Bark",
				Config: map[string]any{"url": strings.TrimSpace(cfg.WebhookURL)},
			}
		}
	case "wecom":
		if strings.TrimSpace(cfg.WebhookURL) != "" {
			createIn = &ChannelCreateInput{
				Type:   "wecom",
				Name:   pickText(lang, "企业微信机器人", "WeCom Bot"),
				Config: map[string]any{"webhookUrl": strings.TrimSpace(cfg.WebhookURL)},
			}
		}
	case "telegram":
		if strings.TrimSpace(cfg.TelegramBotToken) != "" && strings.TrimSpace(cfg.TelegramChatID) != "" {
			createIn = &ChannelCreateInput{
				Type: "telegram",
				Name: "Telegram Bot",
				Config: map[string]any{
					"botToken": strings.TrimSpace(cfg.TelegramBotToken),
					"chatId":   strings.TrimSpace(cfg.TelegramChatID),
				},
			}
		}
	case "ntfy":
		if raw := strings.TrimSpace(cfg.WebhookURL); raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Host != "" {
				trimmedPath := strings.Trim(u.Path, "/")
				if trimmedPath != "" {
					idx := strings.LastIndex(trimmedPath, "/")
					topic := trimmedPath
					basePath := ""
					if idx >= 0 {
						basePath = "/" + trimmedPath[:idx]
						topic = trimmedPath[idx+1:]
					}
					userInfo := ""
					if u.User != nil {
						userInfo = u.User.String() + "@"
					}
					srvURL := u.Scheme + "://" + userInfo + u.Host + basePath
					createIn = &ChannelCreateInput{
						Type: "ntfy",
						Name: "ntfy",
						Config: map[string]any{
							"serverUrl": srvURL,
							"topic":     topic,
						},
					}
				}
			}
		}
	case "webhook":
		if strings.TrimSpace(cfg.WebhookURL) != "" {
			createIn = &ChannelCreateInput{
				Type: "custom-http",
				Name: "Webhook",
				Config: map[string]any{
					"method":   "POST",
					"url":      strings.TrimSpace(cfg.WebhookURL),
					"bodyType": "json",
					"parameters": []KeyValuePair{
						{Key: "title", Value: "{{title}}"},
						{Key: "message", Value: "{{body}}"},
						{Key: "source", Value: "dkstore"},
					},
				},
			}
		}
	}

	if createIn != nil {
		if _, err := s.CreateChannel(ctx, *createIn, lang); err != nil {
			s.logger().Warn("迁移旧版通知渠道失败，将在下次启动重试", "channel", ch, "err", err)
			return
		}
		cfg.Channel = ""
		cfg.WebhookURL = ""
		cfg.TelegramBotToken = ""
		cfg.TelegramChatID = ""
		if err := s.SaveConfig(ctx, cfg); err != nil {
			s.logger().Warn("清理旧版明文通知配置失败", "err", err)
			return
		}
	}
	markDone()
}
