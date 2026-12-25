package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
)

const maxNotificationResponseBytes = 64 * 1024

// ProviderFieldOption 描述选择框或铃声列表的单个选项。
type ProviderFieldOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ProviderField 描述通知渠道表单的单个字段元数据。
type ProviderField struct {
	Key         string                `json:"key"`
	Label       string                `json:"label"`
	Type        string                `json:"type"` // "url" | "text" | "password" | "select" | "bark-sound"
	Placeholder string                `json:"placeholder,omitempty"`
	Description string                `json:"description,omitempty"`
	Required    bool                  `json:"required"`
	Advanced    bool                  `json:"advanced,omitempty"`
	Options     []ProviderFieldOption `json:"options,omitempty"`
}

// ProviderDefinition 描述单个通知提供方的展示元数据与表单契约。
type ProviderDefinition struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Fields      []ProviderField `json:"fields"`
	ConfigMode  string          `json:"configMode,omitempty"` // "fields" | "custom-http"
}

// KeyValuePair 用于自定义 HTTP 推送的基础参数、查询参数与请求头。
type KeyValuePair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type barkSoundEntry struct {
	val string
	zh  string
	en  string
}

// Bark 官方 Sounds 目录的 32 种内置铃声（离线部署也能直接搜索选择，无需请求外网）。
var barkSounds = []barkSoundEntry{
	{"alarm", "闹钟", "Alarm"},
	{"anticipate", "期待", "Anticipate"},
	{"bell", "铃铛", "Bell"},
	{"birdsong", "鸟鸣", "Birdsong"},
	{"bloom", "绽放", "Bloom"},
	{"calypso", "卡利普索", "Calypso"},
	{"chime", "钟声", "Chime"},
	{"choo", "汽笛", "Choo"},
	{"descent", "下降", "Descent"},
	{"electronic", "电子音", "Electronic"},
	{"fanfare", "号角齐鸣", "Fanfare"},
	{"glass", "玻璃", "Glass"},
	{"gotosleep", "入睡", "Go to Sleep"},
	{"healthnotification", "健康提醒", "Health Notification"},
	{"horn", "喇叭", "Horn"},
	{"ladder", "阶梯", "Ladder"},
	{"mailsent", "邮件发出", "Mail Sent"},
	{"minuet", "小步舞曲", "Minuet"},
	{"multiwayinvitation", "多人邀请", "Multiway Invitation"},
	{"newmail", "新邮件", "New Mail"},
	{"newsflash", "快讯", "News Flash"},
	{"noir", "黑色电影", "Noir"},
	{"paymentsuccess", "支付成功", "Payment Success"},
	{"shake", "摇动", "Shake"},
	{"sherwoodforest", "舍伍德森林", "Sherwood Forest"},
	{"silence", "无声", "Silence"},
	{"spell", "咒语", "Spell"},
	{"suspense", "悬念", "Suspense"},
	{"telegraph", "电报", "Telegraph"},
	{"tiptoes", "轻步", "Tiptoes"},
	{"typewriters", "打字机", "Typewriters"},
	{"update", "更新", "Update"},
}

func barkSoundOptions(lang i18n.Lang) []ProviderFieldOption {
	out := make([]ProviderFieldOption, 0, len(barkSounds))
	for _, s := range barkSounds {
		name := s.zh
		if lang == i18n.EnUS {
			name = s.en
		}
		out = append(out, ProviderFieldOption{
			Value: s.val,
			Label: name + " · " + s.val,
		})
	}
	return out
}

func pickText(lang i18n.Lang, zh, en string) string {
	if lang == i18n.EnUS {
		return en
	}
	return zh
}

// ListProviderDefinitions 按指定语言返回全部 10 种内置通知提供方定义（顺序完全对齐「到期提醒助手」）。
func ListProviderDefinitions(lang i18n.Lang) []ProviderDefinition {
	t := func(zh, en string) string { return pickText(lang, zh, en) }
	return []ProviderDefinition{
		{
			Type:        "bark",
			Name:        "Bark",
			Description: t("向 iPhone 或 iPad 上的 Bark 应用发送系统通知。", "Send system notifications to Bark on iPhone or iPad."),
			Fields: []ProviderField{
				{Key: "url", Label: t("推送地址", "Push URL"), Type: "url", Placeholder: "https://api.day.app/YourKey", Required: true},
				{Key: "group", Label: t("推送分组", "Group"), Type: "text", Placeholder: t("DKStore 更新提醒", "DKStore Updates"), Required: false, Advanced: true},
				{Key: "sound", Label: t("通知铃声", "Sound"), Type: "bark-sound", Placeholder: t("默认铃声", "Default sound"), Options: barkSoundOptions(lang), Required: false, Advanced: true},
				{
					Key: "level", Label: t("通知级别", "Interruption Level"), Type: "select", Placeholder: t("普通通知", "Active"), Required: false, Advanced: true,
					Options: []ProviderFieldOption{
						{Value: "active", Label: t("普通通知", "Active")},
						{Value: "timeSensitive", Label: t("时效性通知", "Time Sensitive")},
						{Value: "passive", Label: t("仅通知列表", "Passive")},
						{Value: "critical", Label: t("重要警报", "Critical")},
					},
				},
				{Key: "icon", Label: t("通知图标", "Icon URL"), Type: "url", Placeholder: "https://example.com/icon.png", Description: t("填写可公开访问的图片地址，留空使用默认图标。", "Publicly accessible image URL; leave blank to use default icon."), Required: false, Advanced: true},
			},
		},
		{
			Type:        "ntfy",
			Name:        "ntfy",
			Description: t("向 ntfy 官方服务或自建服务发送跨端通知。", "Send cross-platform notifications via official or self-hosted ntfy."),
			Fields: []ProviderField{
				{Key: "serverUrl", Label: t("服务地址", "Server URL"), Type: "url", Placeholder: "https://ntfy.sh", Required: true},
				{Key: "topic", Label: t("主题", "Topic"), Type: "text", Placeholder: t("请输入不易猜测的主题名", "Enter a hard-to-guess topic name"), Required: true},
				{Key: "token", Label: t("访问令牌", "Access Token"), Type: "password", Placeholder: t("公开主题可留空", "Leave blank for public topics"), Required: false},
			},
		},
		{
			Type:        "gotify",
			Name:        "Gotify",
			Description: t("向自建 Gotify 服务发送 Android 与 Web 通知。", "Send Android and Web notifications via self-hosted Gotify."),
			Fields: []ProviderField{
				{Key: "serverUrl", Label: t("服务地址", "Server URL"), Type: "url", Placeholder: "https://push.example.com", Required: true},
				{Key: "token", Label: t("应用令牌", "App Token"), Type: "password", Placeholder: t("Gotify 应用 Token", "Gotify application token"), Required: true},
				{Key: "priority", Label: t("优先级", "Priority"), Type: "text", Placeholder: "5", Required: false},
			},
		},
		{
			Type:        "telegram",
			Name:        "Telegram Bot",
			Description: t("通过 Telegram 机器人向私聊、群组或频道发送通知。", "Send notifications to chats, groups, or channels via a Telegram bot."),
			Fields: []ProviderField{
				{Key: "botToken", Label: "Bot Token", Type: "password", Placeholder: "123456:ABC-DEF...", Required: true},
				{Key: "chatId", Label: "Chat ID", Type: "text", Placeholder: t("用户、群组或频道 ID", "User, group, or channel ID"), Required: true},
				{Key: "apiBaseUrl", Label: t("API 地址", "API Base URL"), Type: "url", Placeholder: t("留空使用 https://api.telegram.org", "Leave blank for https://api.telegram.org"), Required: false},
			},
		},
		{
			Type:        "serverchan",
			Name:        t("Server酱", "ServerChan"),
			Description: t("通过 Server酱 Turbo 或 Server酱³ 向微信、App 等目标发送通知。", "Send notifications via ServerChan Turbo or ServerChan 3."),
			Fields: []ProviderField{
				{Key: "sendKey", Label: "SendKey", Type: "password", Placeholder: t("SCT... 或 sctp...", "SCT... or sctp..."), Required: true},
			},
		},
		{
			Type:        "pushplus",
			Name:        "PushPlus",
			Description: t("通过 PushPlus 向账户默认渠道或指定渠道发送通知。", "Send notifications via PushPlus to your default or specified channel."),
			Fields: []ProviderField{
				{Key: "token", Label: "Token", Type: "password", Placeholder: t("用户 Token 或消息 Token", "User token or message token"), Required: true},
				{Key: "channel", Label: t("发送渠道", "Channel"), Type: "text", Placeholder: t("留空使用账户默认渠道", "Leave blank for default channel"), Required: false},
				{Key: "topic", Label: t("群组编码", "Topic Code"), Type: "text", Placeholder: t("一对一推送可留空", "Leave blank for 1-to-1 push"), Required: false},
			},
		},
		{
			Type:        "wecom",
			Name:        t("企业微信机器人", "WeCom Bot"),
			Description: t("向企业微信群机器人所在群聊发送通知。", "Send notifications to a WeCom group chat via group webhook bot."),
			Fields: []ProviderField{
				{Key: "webhookUrl", Label: t("Webhook 地址", "Webhook URL"), Type: "url", Placeholder: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...", Required: true},
			},
		},
		{
			Type:        "dingtalk",
			Name:        t("钉钉机器人", "DingTalk Bot"),
			Description: t("向钉钉自定义机器人所在群聊发送通知，支持加签安全设置。", "Send notifications to a DingTalk group via custom bot with optional HMAC signing."),
			Fields: []ProviderField{
				{Key: "webhookUrl", Label: t("Webhook 地址", "Webhook URL"), Type: "url", Placeholder: "https://oapi.dingtalk.com/robot/send?access_token=...", Required: true},
				{Key: "secret", Label: t("加签密钥", "Signing Secret"), Type: "password", Placeholder: t("未开启加签可留空", "Leave blank if signing is disabled"), Required: false},
			},
		},
		{
			Type:        "feishu",
			Name:        t("飞书机器人", "Feishu Bot"),
			Description: t("向飞书自定义机器人所在群聊发送通知，支持签名校验。", "Send notifications to a Feishu group via custom bot with optional signature check."),
			Fields: []ProviderField{
				{Key: "webhookUrl", Label: t("Webhook 地址", "Webhook URL"), Type: "url", Placeholder: "https://open.feishu.cn/open-apis/bot/v2/hook/...", Required: true},
				{Key: "secret", Label: t("签名密钥", "Signing Secret"), Type: "password", Placeholder: t("未开启签名校验可留空", "Leave blank if signature check is disabled"), Required: false},
			},
		},
		{
			Type:        "custom-http",
			Name:        t("自定义 HTTP 推送", "Custom HTTP"),
			Description: t("向自定义 URL 发送结构化 HTTP 请求，默认填写方法、URL 和参数，高级设置可配置查询、请求头与正文模板。", "Send structured HTTP requests with custom method, URL, parameters, headers, and body templates."),
			Fields:      []ProviderField{},
			ConfigMode:  "custom-http",
		},
	}
}

func findProviderDefinition(channelType string, lang i18n.Lang) (ProviderDefinition, bool) {
	for _, d := range ListProviderDefinitions(lang) {
		if d.Type == channelType {
			return d, true
		}
	}
	return ProviderDefinition{}, false
}

var (
	tgBotTokenRe   = regexp.MustCompile(`^\d+:[A-Za-z0-9_-]+$`)
	sc3KeyRe       = regexp.MustCompile(`^sctp(\d+)t`)
	placeholderRe  = regexp.MustCompile(`\{\{\s*([A-Za-z][A-Za-z0-9]*)\s*\}\}`)
	allowedTplVars = map[string]bool{
		"title":   true,
		"body":    true,
		"group":   true,
		"count":   true,
		"appName": true,
	}
)

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func validateHTTPURL(raw string, maxLen int) error {
	if raw == "" || len([]rune(raw)) > maxLen {
		return errors.New("invalid url")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("invalid url")
	}
	return nil
}

func validateTemplateString(raw string, maxLen int, lang i18n.Lang) error {
	if len([]rune(raw)) > maxLen {
		return notifyValidationErr(lang, "内容超出最大长度限制", "Content exceeds maximum length")
	}
	matches := placeholderRe.FindAllStringSubmatch(raw, -1)
	for _, m := range matches {
		if len(m) >= 2 && !allowedTplVars[m[1]] {
			return notifyValidationErr(lang, "仅支持 title、body、group、count、appName 占位符", "Only title, body, group, count, and appName placeholders are allowed")
		}
	}
	return nil
}

func parseKeyValuePairs(raw any, lang i18n.Lang) ([]KeyValuePair, error) {
	if raw == nil {
		return []KeyValuePair{}, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, notifyValidationErr(lang, "参数列表格式不正确", "Invalid parameter list")
	}
	var in []KeyValuePair
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, notifyValidationErr(lang, "参数列表格式不正确", "Invalid parameter list")
	}
	if len(in) > 50 {
		return nil, notifyValidationErr(lang, "同一区域最多配置 50 个参数", "At most 50 parameters per section")
	}
	out := make([]KeyValuePair, 0, len(in))
	for _, item := range in {
		k := strings.TrimSpace(item.Key)
		if k == "" || len([]rune(k)) > 200 {
			return nil, notifyValidationErr(lang, "参数名不能为空且不能超过 200 个字符", "Parameter name is required (max 200 chars)")
		}
		if err := validateTemplateString(item.Value, 10000, lang); err != nil {
			return nil, err
		}
		out = append(out, KeyValuePair{Key: k, Value: item.Value})
	}
	return out, nil
}

// ParseChannelConfig 按渠道类型校验并归一化配置结构。
func ParseChannelConfig(channelType string, input map[string]any, lang i18n.Lang) (map[string]any, error) {
	if input == nil {
		input = map[string]any{}
	}
	switch channelType {
	case "bark":
		u := strField(input, "url")
		if validateHTTPURL(u, 500) != nil {
			return nil, notifyValidationErr(lang, "推送地址格式错误，应形如 https://api.day.app/YourKey", "Invalid Bark URL (expected https://api.day.app/YourKey)")
		}
		out := map[string]any{"url": u}
		if g := strField(input, "group"); g != "" {
			if len([]rune(g)) > 100 {
				return nil, notifyValidationErr(lang, "推送分组不能超过 100 个字符", "Group cannot exceed 100 characters")
			}
			out["group"] = g
		}
		if snd := strField(input, "sound"); snd != "" {
			if len([]rune(snd)) > 100 {
				return nil, notifyValidationErr(lang, "通知铃声名称不能超过 100 个字符", "Sound name cannot exceed 100 characters")
			}
			out["sound"] = snd
		}
		if lvl := strField(input, "level"); lvl != "" {
			switch lvl {
			case "active", "timeSensitive", "passive", "critical":
				out["level"] = lvl
			default:
				return nil, notifyValidationErr(lang, "通知级别无效", "Invalid interruption level")
			}
		}
		if icon := strField(input, "icon"); icon != "" {
			if validateHTTPURL(icon, 1000) != nil {
				return nil, notifyValidationErr(lang, "通知图标地址格式错误", "Invalid icon URL")
			}
			out["icon"] = icon
		}
		return out, nil

	case "ntfy":
		srv := strField(input, "serverUrl")
		if srv == "" {
			srv = "https://ntfy.sh"
		}
		if validateHTTPURL(srv, 1000) != nil {
			return nil, notifyValidationErr(lang, "ntfy 服务地址格式错误", "Invalid ntfy server URL")
		}
		topic := strField(input, "topic")
		if topic == "" || len([]rune(topic)) > 200 {
			return nil, notifyValidationErr(lang, "请输入 ntfy 主题（不超过 200 个字符）", "Please enter an ntfy topic (max 200 chars)")
		}
		out := map[string]any{"serverUrl": srv, "topic": topic}
		if tok := strField(input, "token"); tok != "" {
			if len([]rune(tok)) > 500 {
				return nil, notifyValidationErr(lang, "访问令牌过长", "Access token is too long")
			}
			out["token"] = tok
		}
		return out, nil

	case "gotify":
		srv := strField(input, "serverUrl")
		if validateHTTPURL(srv, 1000) != nil {
			return nil, notifyValidationErr(lang, "Gotify 服务地址格式错误", "Invalid Gotify server URL")
		}
		tok := strField(input, "token")
		if tok == "" || len([]rune(tok)) > 500 {
			return nil, notifyValidationErr(lang, "请输入 Gotify 应用令牌", "Please enter a Gotify app token")
		}
		prio := 5
		if pStr := strField(input, "priority"); pStr != "" {
			n, err := strconv.Atoi(pStr)
			if err != nil || n < 0 || n > 10 {
				return nil, notifyValidationErr(lang, "优先级需为 0 到 10 之间的整数", "Priority must be an integer between 0 and 10")
			}
			prio = n
		}
		return map[string]any{
			"serverUrl": srv,
			"token":     tok,
			"priority":  strconv.Itoa(prio),
		}, nil

	case "telegram":
		botToken := strField(input, "botToken")
		if !tgBotTokenRe.MatchString(botToken) || len(botToken) > 500 {
			return nil, notifyValidationErr(lang, "Telegram Bot Token 格式错误", "Invalid Telegram Bot Token")
		}
		chatID := strField(input, "chatId")
		if chatID == "" || len([]rune(chatID)) > 200 {
			return nil, notifyValidationErr(lang, "请输入 Telegram Chat ID", "Please enter a Telegram Chat ID")
		}
		out := map[string]any{"botToken": botToken, "chatId": chatID}
		if apiBase := strField(input, "apiBaseUrl"); apiBase != "" {
			if validateHTTPURL(apiBase, 1000) != nil {
				return nil, notifyValidationErr(lang, "Telegram API 地址格式错误", "Invalid Telegram API base URL")
			}
			out["apiBaseUrl"] = apiBase
		}
		return out, nil

	case "serverchan":
		sk := strField(input, "sendKey")
		if sk == "" || len(sk) > 500 || (!strings.HasPrefix(sk, "SCT") && !sc3KeyRe.MatchString(sk)) {
			return nil, notifyValidationErr(lang, "SendKey 应以 SCT 或 sctp 开头", "SendKey must start with SCT or sctp")
		}
		return map[string]any{"sendKey": sk}, nil

	case "pushplus":
		tok := strField(input, "token")
		if tok == "" || len(tok) > 500 {
			return nil, notifyValidationErr(lang, "请输入 PushPlus Token", "Please enter a PushPlus token")
		}
		out := map[string]any{"token": tok}
		if ch := strField(input, "channel"); ch != "" {
			if len([]rune(ch)) > 100 {
				return nil, notifyValidationErr(lang, "发送渠道不能超过 100 个字符", "Channel cannot exceed 100 characters")
			}
			out["channel"] = ch
		}
		if tp := strField(input, "topic"); tp != "" {
			if len([]rune(tp)) > 200 {
				return nil, notifyValidationErr(lang, "群组编码不能超过 200 个字符", "Topic cannot exceed 200 characters")
			}
			out["topic"] = tp
		}
		return out, nil

	case "wecom":
		u := strField(input, "webhookUrl")
		if validateHTTPURL(u, 1000) != nil {
			return nil, notifyValidationErr(lang, "企业微信机器人 Webhook 地址格式错误", "Invalid WeCom webhook URL")
		}
		return map[string]any{"webhookUrl": u}, nil

	case "dingtalk":
		u := strField(input, "webhookUrl")
		if validateHTTPURL(u, 1000) != nil {
			return nil, notifyValidationErr(lang, "钉钉机器人 Webhook 地址格式错误", "Invalid DingTalk webhook URL")
		}
		out := map[string]any{"webhookUrl": u}
		if sec := strField(input, "secret"); sec != "" {
			if len(sec) > 500 {
				return nil, notifyValidationErr(lang, "加签密钥过长", "Signing secret is too long")
			}
			out["secret"] = sec
		}
		return out, nil

	case "feishu":
		u := strField(input, "webhookUrl")
		if validateHTTPURL(u, 1000) != nil {
			return nil, notifyValidationErr(lang, "飞书机器人 Webhook 地址格式错误", "Invalid Feishu webhook URL")
		}
		out := map[string]any{"webhookUrl": u}
		if sec := strField(input, "secret"); sec != "" {
			if len(sec) > 500 {
				return nil, notifyValidationErr(lang, "签名密钥过长", "Signing secret is too long")
			}
			out["secret"] = sec
		}
		return out, nil

	case "custom-http":
		method := strings.ToUpper(strField(input, "method"))
		if method == "" {
			method = "POST"
		}
		switch method {
		case "GET", "POST", "PUT", "PATCH":
		default:
			return nil, notifyValidationErr(lang, "请求方法无效", "Invalid HTTP method")
		}
		rawURL := strField(input, "url")
		if err := validateTemplateString(rawURL, 2000, lang); err != nil {
			return nil, err
		}
		renderedURL := placeholderRe.ReplaceAllString(rawURL, "preview")
		if validateHTTPURL(renderedURL, 2000) != nil {
			return nil, notifyValidationErr(lang, "自定义推送 URL 格式错误", "Invalid custom HTTP URL")
		}
		params, err := parseKeyValuePairs(input["parameters"], lang)
		if err != nil {
			return nil, err
		}
		queryParams, err := parseKeyValuePairs(input["queryParams"], lang)
		if err != nil {
			return nil, err
		}
		headers, err := parseKeyValuePairs(input["headers"], lang)
		if err != nil {
			return nil, err
		}
		bodyType := strField(input, "bodyType")
		if bodyType == "" {
			bodyType = "json"
		}
		switch bodyType {
		case "json", "form", "text", "none":
		default:
			return nil, notifyValidationErr(lang, "正文类型无效", "Invalid body type")
		}
		bodyTemplate, _ := input["bodyTemplate"].(string)
		if err := validateTemplateString(bodyTemplate, 50000, lang); err != nil {
			return nil, err
		}
		if bodyType == "json" && strings.TrimSpace(bodyTemplate) != "" {
			var tmp any
			if err := json.Unmarshal([]byte(bodyTemplate), &tmp); err != nil {
				return nil, notifyValidationErr(lang, "JSON 正文模板格式错误", "Invalid JSON body template")
			}
		}
		return map[string]any{
			"method":       method,
			"url":          rawURL,
			"parameters":   params,
			"queryParams":  queryParams,
			"headers":      headers,
			"bodyType":     bodyType,
			"bodyTemplate": bodyTemplate,
		}, nil

	default:
		return nil, notifyValidationErr(lang, "不支持该通知渠道", "Unsupported notification channel type")
	}
}

func joinTitleAndBody(title, body string) string {
	if strings.TrimSpace(body) == "" {
		return title
	}
	return title + "\n\n" + body
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

func readLimitedJSONObject(resp *http.Response) map[string]any {
	if resp == nil || resp.Body == nil {
		return nil
	}
	if resp.ContentLength > maxNotificationResponseBytes {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxNotificationResponseBytes+1))
	if err != nil || len(b) > maxNotificationResponseBytes {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

func isZeroCode(v any) bool {
	switch x := v.(type) {
	case float64:
		return int(x) == 0
	case int:
		return x == 0
	case string:
		return strings.TrimSpace(x) == "0"
	default:
		return false
	}
}

func isCode200(v any) bool {
	switch x := v.(type) {
	case float64:
		return int(x) == 200
	case int:
		return x == 200
	case string:
		return strings.TrimSpace(x) == "200"
	default:
		return false
	}
}

func httpStatusErr(code int, lang i18n.Lang) error {
	return notifyValidationErr(
		lang,
		fmt.Sprintf("通知服务返回 HTTP %d", code),
		fmt.Sprintf("Notification service returned HTTP %d", code),
	)
}

func connectionErr(err error, lang i18n.Lang) error {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return notifyValidationErr(lang, "连接通知服务超时，请稍后重试", "Connection to notification service timed out")
	}
	return notifyValidationErr(lang, "无法连接通知服务，请检查配置或稍后重试", "Unable to reach notification service; please check configuration")
}

func serviceRejectErr(msg any, lang i18n.Lang, fallbackZh, fallbackEn string) error {
	if s, ok := msg.(string); ok && strings.TrimSpace(s) != "" {
		return errors.New(strings.TrimSpace(s))
	}
	return notifyValidationErr(lang, fallbackZh, fallbackEn)
}

func sanitizeHeaderValue(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

func renderTemplateVarsWith(tpl string, vars map[string]string, transform func(string) string) string {
	return placeholderRe.ReplaceAllStringFunc(tpl, func(match string) string {
		sub := placeholderRe.FindStringSubmatch(match)
		if len(sub) >= 2 {
			val := vars[sub[1]]
			if transform != nil {
				return transform(val)
			}
			return val
		}
		return ""
	})
}

func renderTemplateVars(tpl string, vars map[string]string) string {
	return renderTemplateVarsWith(tpl, vars, nil)
}

func renderJSONTemplateValue(v any, vars map[string]string) any {
	switch x := v.(type) {
	case string:
		return renderTemplateVars(x, vars)
	case []any:
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = renderJSONTemplateValue(it, vars)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, it := range x {
			out[k] = renderJSONTemplateValue(it, vars)
		}
		return out
	default:
		return v
	}
}

func decodePairs(raw any) []KeyValuePair {
	if pairs, ok := raw.([]KeyValuePair); ok {
		return pairs
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []KeyValuePair
	_ = json.Unmarshal(b, &out)
	return out
}

func (s *Service) sendProviderMessage(
	ctx context.Context,
	channelType string,
	rawCfg map[string]any,
	lang i18n.Lang,
	title, body string,
	itemCount int,
) error {
	parsed, err := ParseChannelConfig(channelType, rawCfg, lang)
	if err != nil {
		return err
	}
	if itemCount <= 0 {
		itemCount = 1
	}
	defaultGroup := pickText(lang, "DKStore 更新提醒", "DKStore Updates")

	doJSONPost := func(targetURL string, headers map[string]string, payload any) (*http.Response, error) {
		b, _ := json.Marshal(payload)
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(b))
		if rErr != nil {
			return nil, connectionErr(rErr, lang)
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, dErr := s.httpClient.Do(req)
		if dErr != nil {
			return nil, connectionErr(dErr, lang)
		}
		return resp, nil
	}

	var sendErr error
	switch channelType {
	case "bark":
		payload := map[string]any{
			"title": title,
			"body":  body,
			"group": defaultGroup,
		}
		if g := strField(parsed, "group"); g != "" {
			payload["group"] = g
		}
		if snd := strField(parsed, "sound"); snd != "" {
			payload["sound"] = snd
		}
		if lvl := strField(parsed, "level"); lvl != "" {
			payload["level"] = lvl
		}
		if ic := strField(parsed, "icon"); ic != "" {
			payload["icon"] = ic
		}
		resp, dErr := doJSONPost(strings.TrimRight(strField(parsed, "url"), "/"), nil, payload)
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if !isCode200(res["code"]) {
			sendErr = notifyValidationErr(lang, "Bark 未接受通知，请检查推送地址", "Bark rejected the notification; check push URL")
		}

	case "ntfy":
		hdrs := map[string]string{}
		if tok := strField(parsed, "token"); tok != "" {
			hdrs["Authorization"] = "Bearer " + tok
		}
		resp, dErr := doJSONPost(strings.TrimRight(strField(parsed, "serverUrl"), "/"), hdrs, map[string]any{
			"topic":   strField(parsed, "topic"),
			"title":   title,
			"message": body,
		})
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if idStr, _ := res["id"].(string); strings.TrimSpace(idStr) == "" {
			sendErr = serviceRejectErr(res["error"], lang, "通知服务未确认发送成功", "ntfy did not confirm message delivery")
		}

	case "gotify":
		prio, _ := strconv.Atoi(strField(parsed, "priority"))
		hdrs := map[string]string{"X-Gotify-Key": strField(parsed, "token")}
		resp, dErr := doJSONPost(strings.TrimRight(strField(parsed, "serverUrl"), "/")+"/message", hdrs, map[string]any{
			"title":    title,
			"message":  body,
			"priority": prio,
		})
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		idNum, _ := res["id"].(float64)
		if int64(idNum) <= 0 {
			sendErr = serviceRejectErr(res["error"], lang, "通知服务未确认发送成功", "Gotify did not confirm message delivery")
		}

	case "telegram":
		apiBase := strField(parsed, "apiBaseUrl")
		if apiBase == "" {
			apiBase = "https://api.telegram.org"
		}
		endpoint := fmt.Sprintf("%s/bot%s/sendMessage", strings.TrimRight(apiBase, "/"), strField(parsed, "botToken"))
		resp, dErr := doJSONPost(endpoint, nil, map[string]any{
			"chat_id":                  strField(parsed, "chatId"),
			"text":                     truncateRunes(joinTitleAndBody(title, body), 4096),
			"disable_web_page_preview": true,
		})
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if okVal, _ := res["ok"].(bool); !okVal {
			sendErr = serviceRejectErr(res["description"], lang, "通知服务未确认发送成功", "Telegram rejected the message")
		}

	case "serverchan":
		sk := strField(parsed, "sendKey")
		endpoint := fmt.Sprintf("https://sctapi.ftqq.com/%s.send", url.PathEscape(sk))
		if m := sc3KeyRe.FindStringSubmatch(sk); len(m) >= 2 {
			endpoint = fmt.Sprintf("https://%s.push.ft07.com/send/%s.send", m[1], url.PathEscape(sk))
		}
		cleanTitle := strings.ReplaceAll(strings.ReplaceAll(title, "\r\n", " "), "\n", " ")
		resp, dErr := doJSONPost(endpoint, nil, map[string]any{
			"title": truncateRunes(cleanTitle, 32),
			"desp":  body,
		})
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if res == nil {
			sendErr = notifyValidationErr(lang, "通知服务响应无效，请稍后重试", "Invalid response from ServerChan")
			break
		}
		if !isZeroCode(res["code"]) {
			msg := res["message"]
			if msg == nil {
				msg = res["msg"]
			}
			sendErr = serviceRejectErr(msg, lang, "通知服务拒绝了请求", "ServerChan rejected the request")
		}

	case "pushplus":
		payload := map[string]any{
			"token":    strField(parsed, "token"),
			"title":    title,
			"content":  body,
			"template": "markdown",
		}
		if ch := strField(parsed, "channel"); ch != "" {
			payload["channel"] = ch
		}
		if tp := strField(parsed, "topic"); tp != "" {
			payload["topic"] = tp
		}
		resp, dErr := doJSONPost("https://www.pushplus.plus/send", nil, payload)
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if res == nil {
			sendErr = notifyValidationErr(lang, "通知服务响应无效，请稍后重试", "Invalid response from PushPlus")
			break
		}
		if !isCode200(res["code"]) {
			sendErr = serviceRejectErr(res["msg"], lang, "通知服务拒绝了请求", "PushPlus rejected the request")
		}

	case "wecom":
		resp, dErr := doJSONPost(strField(parsed, "webhookUrl"), nil, map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": truncateUTF8Bytes(joinTitleAndBody(title, body), wecomMaxBytes)},
		})
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if res == nil {
			sendErr = notifyValidationErr(lang, "通知服务响应无效，请稍后重试", "Invalid response from WeCom")
			break
		}
		if !isZeroCode(res["errcode"]) {
			sendErr = serviceRejectErr(res["errmsg"], lang, "通知服务拒绝了请求", "WeCom rejected the request")
		}

	case "dingtalk":
		targetURL := strField(parsed, "webhookUrl")
		if sec := strField(parsed, "secret"); sec != "" {
			if u, uErr := url.Parse(targetURL); uErr == nil {
				ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
				mac := hmac.New(sha256.New, []byte(sec))
				_, _ = mac.Write([]byte(ts + "\n" + sec))
				sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
				q := u.Query()
				q.Set("timestamp", ts)
				q.Set("sign", sign)
				u.RawQuery = q.Encode()
				targetURL = u.String()
			}
		}
		resp, dErr := doJSONPost(targetURL, nil, map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": joinTitleAndBody(title, body)},
		})
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if res == nil {
			sendErr = notifyValidationErr(lang, "通知服务响应无效，请稍后重试", "Invalid response from DingTalk")
			break
		}
		if !isZeroCode(res["errcode"]) {
			sendErr = serviceRejectErr(res["errmsg"], lang, "通知服务拒绝了请求", "DingTalk rejected the request")
		}

	case "feishu":
		payload := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": joinTitleAndBody(title, body)},
		}
		if sec := strField(parsed, "secret"); sec != "" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(ts+"\n"+sec))
			sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
			payload["timestamp"] = ts
			payload["sign"] = sign
		}
		resp, dErr := doJSONPost(strField(parsed, "webhookUrl"), nil, payload)
		if dErr != nil {
			sendErr = dErr
			break
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			_, _ = io.Copy(io.Discard, resp.Body)
			sendErr = httpStatusErr(resp.StatusCode, lang)
			break
		}
		res := readLimitedJSONObject(resp)
		if res == nil {
			sendErr = notifyValidationErr(lang, "通知服务响应无效，请稍后重试", "Invalid response from Feishu")
			break
		}
		codeVal := res["code"]
		if codeVal == nil {
			codeVal = res["StatusCode"]
		}
		if !isZeroCode(codeVal) {
			msg := res["msg"]
			if msg == nil {
				msg = res["StatusMessage"]
			}
			sendErr = serviceRejectErr(msg, lang, "通知服务拒绝了请求", "Feishu rejected the request")
		}

	case "custom-http":
		vars := map[string]string{
			"title":   title,
			"body":    body,
			"group":   defaultGroup,
			"count":   strconv.Itoa(itemCount),
			"appName": "DKStore",
		}
		method := strField(parsed, "method")
		u, uErr := url.Parse(renderCustomHTTPURL(strField(parsed, "url"), vars))
		if uErr != nil {
			sendErr = notifyValidationErr(lang, "自定义推送 URL 格式错误", "Invalid custom HTTP URL")
			break
		}
		extraQuery := decodePairs(parsed["queryParams"])
		params := decodePairs(parsed["parameters"])
		if len(extraQuery) > 0 || (method == "GET" && len(params) > 0) {
			q := u.Query()
			for _, p := range extraQuery {
				q.Add(p.Key, renderTemplateVars(p.Value, vars))
			}
			if method == "GET" {
				for _, p := range params {
					q.Add(p.Key, renderTemplateVars(p.Value, vars))
				}
			}
			u.RawQuery = q.Encode()
		}

		hdrMap := map[string]string{}
		hasCT := false
		for _, h := range decodePairs(parsed["headers"]) {
			hdrKey := sanitizeHeaderValue(h.Key)
			hdrMap[hdrKey] = sanitizeHeaderValue(renderTemplateVarsWith(h.Value, vars, sanitizeHeaderValue))
			if strings.EqualFold(hdrKey, "Content-Type") {
				hasCT = true
			}
		}

		bodyType := strField(parsed, "bodyType")
		bodyTpl, _ := parsed["bodyTemplate"].(string)
		var reqBody io.Reader
		if method != "GET" && bodyType != "none" {
			if strings.TrimSpace(bodyTpl) != "" {
				if bodyType == "json" {
					var obj any
					dec := json.NewDecoder(strings.NewReader(bodyTpl))
					dec.UseNumber()
					_ = dec.Decode(&obj)
					b, _ := json.Marshal(renderJSONTemplateValue(obj, vars))
					if !hasCT {
						hdrMap["Content-Type"] = "application/json; charset=utf-8"
					}
					reqBody = bytes.NewReader(b)
				} else {
					if !hasCT {
						if bodyType == "form" {
							hdrMap["Content-Type"] = "application/x-www-form-urlencoded; charset=utf-8"
						} else {
							hdrMap["Content-Type"] = "text/plain; charset=utf-8"
						}
					}
					if bodyType == "form" {
						reqBody = strings.NewReader(renderTemplateVarsWith(bodyTpl, vars, url.QueryEscape))
					} else {
						reqBody = strings.NewReader(renderTemplateVars(bodyTpl, vars))
					}
				}
			} else {
				switch bodyType {
				case "form":
					fv := url.Values{}
					for _, p := range params {
						fv.Add(p.Key, renderTemplateVars(p.Value, vars))
					}
					if !hasCT {
						hdrMap["Content-Type"] = "application/x-www-form-urlencoded; charset=utf-8"
					}
					reqBody = strings.NewReader(fv.Encode())
				case "text":
					lines := make([]string, 0, len(params))
					for _, p := range params {
						lines = append(lines, renderTemplateVars(p.Value, vars))
					}
					if !hasCT {
						hdrMap["Content-Type"] = "text/plain; charset=utf-8"
					}
					reqBody = strings.NewReader(strings.Join(lines, "\n"))
				default:
					obj := make(map[string]string, len(params))
					for _, p := range params {
						obj[p.Key] = renderTemplateVars(p.Value, vars)
					}
					b, _ := json.Marshal(obj)
					if !hasCT {
						hdrMap["Content-Type"] = "application/json; charset=utf-8"
					}
					reqBody = bytes.NewReader(b)
				}
			}
		}

		req, rErr := http.NewRequestWithContext(ctx, method, u.String(), reqBody)
		if rErr != nil {
			sendErr = connectionErr(rErr, lang)
			break
		}
		for k, v := range hdrMap {
			req.Header.Set(k, v)
		}
		resp, dErr := s.httpClient.Do(req)
		if dErr != nil {
			sendErr = connectionErr(dErr, lang)
			break
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode >= 300 {
			sendErr = httpStatusErr(resp.StatusCode, lang)
		}
	}

	if sendErr != nil {
		return errors.New(RedactNotificationError(sendErr.Error(), parsed, lang))
	}
	return nil
}

// RedactNotificationError 脱敏通知渠道错误消息中可能回显的密钥、令牌或 URL 凭据（完全对齐「到期提醒助手」redact-error.ts）。
func RedactNotificationError(errMsg string, cfg any, lang i18n.Lang) string {
	hiddenSet := map[string]struct{}{}
	addHidden := func(s string) {
		if len(s) >= 3 {
			hiddenSet[s] = struct{}{}
			if dec, err := url.QueryUnescape(s); err == nil && len(dec) >= 3 {
				hiddenSet[dec] = struct{}{}
			}
		}
	}

	var visit func(v any, depth int)
	visit = func(v any, depth int) {
		if depth > 8 || v == nil {
			return
		}
		switch x := v.(type) {
		case string:
			addHidden(x)
			if strings.HasPrefix(strings.ToLower(x), "bearer ") && len(x) > 7 {
				addHidden(strings.TrimSpace(x[7:]))
			}
			if u, err := url.Parse(x); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				if u.User != nil {
					addHidden(u.User.Username())
					if pw, ok := u.User.Password(); ok {
						addHidden(pw)
					}
				}
				for _, vals := range u.Query() {
					for _, qv := range vals {
						addHidden(qv)
					}
				}
				segs := strings.Split(strings.TrimRight(u.Path, "/"), "/")
				for idx, seg := range segs {
					if seg == "" {
						continue
					}
					// 脱敏末段路径及包含令牌特征的中间路径段（如 /bot123:abc/sendMessage 或 /api/v1/<token>/push）
					if idx == len(segs)-1 || len(seg) >= 8 || strings.Contains(seg, ":") {
						addHidden(seg)
					}
				}
			}
		case map[string]any:
			for _, mv := range x {
				visit(mv, depth+1)
			}
		case []KeyValuePair:
			for _, p := range x {
				visit(p.Value, depth+1)
			}
		case []any:
			for _, iv := range x {
				visit(iv, depth+1)
			}
		}
	}
	visit(cfg, 0)

	keys := make([]string, 0, len(hiddenSet))
	for k := range hiddenSet {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })

	mask := pickText(lang, "[已隐藏]", "[redacted]")
	out := errMsg
	for _, k := range keys {
		// 避免短词二次命中并污染已写入的 mask（如 "red" / "act" 匹配 "[redacted]"）
		if strings.Contains(mask, k) {
			continue
		}
		out = strings.ReplaceAll(out, k, mask)
		if esc := url.QueryEscape(k); esc != k && !strings.Contains(mask, esc) {
			out = strings.ReplaceAll(out, esc, mask)
		}
	}
	out = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, out)
	return truncateRunes(strings.TrimSpace(out), 500)
}

const wecomMaxBytes = 2048

// truncateUTF8Bytes 按 UTF-8 字节上限安全截断字符串（严禁截断多字节字符），超出时末尾附 "..."。
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const ellipsis = "..."
	if maxBytes <= len(ellipsis) {
		cut := 0
		for i := range s {
			if i > maxBytes {
				break
			}
			cut = i
		}
		return s[:cut]
	}
	limit := maxBytes - len(ellipsis)
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	return s[:cut] + ellipsis
}

// renderCustomHTTPURL 对路径段占位符使用 url.PathEscape（空格转 %20），对查询串占位符使用 url.QueryEscape。
func renderCustomHTTPURL(rawURL string, vars map[string]string) string {
	if base, query, hasQ := strings.Cut(rawURL, "?"); hasQ {
		return renderTemplateVarsWith(base, vars, url.PathEscape) + "?" + renderTemplateVarsWith(query, vars, url.QueryEscape)
	}
	return renderTemplateVarsWith(rawURL, vars, url.PathEscape)
}
