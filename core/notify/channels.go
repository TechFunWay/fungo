// channels.go：通知渠道的配置校验与投递实现。
//
// 站内（inapp）不需要配置；其余渠道按类型解析各自 JSON 配置：
//
//	webhook  {"url","secret"}
//	dingtalk {"url","secret"}   secret 非空时按钉钉自定义机器人规则加签
//	feishu   {"url","secret"}   secret 非空时按飞书自定义机器人规则签名
//	wecom    {"url"}            企业微信群机器人
//	smtp     {"host","port","username","password","from","to":["..."],"security":"starttls|ssl|none"}
//
// 所有配置 JSON 整体加密落库（cryptfield），密钥见 channelSecret。
package notify

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/cryptfield"
	"github.com/TechFunWay/fungo/core/logger"

	"gorm.io/gorm"
)

// 各渠道的默认超时；SMTP 的收发都比 Webhook 慢，单独放宽。
const (
	imTimeout       = 10 * time.Second
	smtpTimeout     = 20 * time.Second
	defaultSMTPPort = 587
	// maxIMResponseBytes 限制读取机器人响应体的大小，避免异常响应占用内存。
	maxIMResponseBytes = 64 << 10
)

var imClient = &http.Client{Timeout: imTimeout}

// 允许创建的渠道类型；inapp 由系统内建，不接受用户创建。
func channelTypeAllowed(t string) bool {
	switch t {
	case ChannelWebhook, ChannelDingTalk, ChannelFeishu, ChannelWeCom, ChannelSMTP:
		return true
	}
	return false
}

// ---- 配置结构与校验 ----

type imConfig struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

type smtpConfig struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Username string   `json:"username"`
	Password string   `json:"password"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	// Security: starttls（默认，587 常用）/ ssl（465 隐式加密）/ none（内网明文）
	Security string `json:"security"`
}

// validateChannelConfig 按渠道类型校验并返回规范化后的 JSON。
// 未知类型与缺关键字段一律拒绝，避免把配置错误留到投递时才暴露。
func validateChannelConfig(channelType string, raw []byte) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("渠道配置不能为空")
	}
	switch channelType {
	case ChannelWebhook, ChannelDingTalk, ChannelFeishu:
		var cfg imConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("渠道配置不是合法 JSON: %w", err)
		}
		if err := validateHTTPURL(cfg.URL); err != nil {
			return nil, err
		}
		return json.Marshal(cfg)

	case ChannelWeCom:
		var cfg imConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("渠道配置不是合法 JSON: %w", err)
		}
		if err := validateHTTPURL(cfg.URL); err != nil {
			return nil, err
		}
		cfg.Secret = ""
		return json.Marshal(cfg)

	case ChannelSMTP:
		var cfg smtpConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("渠道配置不是合法 JSON: %w", err)
		}
		if err := validateSMTPConfig(&cfg); err != nil {
			return nil, err
		}
		return json.Marshal(cfg)
	}
	return nil, fmt.Errorf("不支持的渠道类型：%s", channelType)
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("渠道地址必须是 http(s) URL")
	}
	return nil
}

func validateSMTPConfig(cfg *smtpConfig) error {
	cfg.Host = strings.TrimSpace(cfg.Host)
	if cfg.Host == "" {
		return errors.New("SMTP 服务器地址必填")
	}
	if cfg.Port == 0 {
		cfg.Port = defaultSMTPPort
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return errors.New("SMTP 端口不合法")
	}
	cfg.Security = strings.ToLower(strings.TrimSpace(cfg.Security))
	switch cfg.Security {
	case "":
		cfg.Security = "starttls"
	case "starttls", "ssl", "none":
	default:
		return errors.New("SMTP 加密方式只能是 starttls、ssl 或 none")
	}
	cfg.From = strings.TrimSpace(cfg.From)
	if cfg.From == "" {
		cfg.From = strings.TrimSpace(cfg.Username)
	}
	if cfg.From == "" {
		return errors.New("SMTP 发件人必填")
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return errors.New("SMTP 发件人地址不合法")
	}
	if len(cfg.To) == 0 {
		return errors.New("SMTP 收件人至少一个")
	}
	cleaned := make([]string, 0, len(cfg.To))
	for _, to := range cfg.To {
		to = strings.TrimSpace(to)
		if to == "" {
			continue
		}
		if _, err := mail.ParseAddress(to); err != nil {
			return fmt.Errorf("SMTP 收件人地址不合法：%s", to)
		}
		cleaned = append(cleaned, to)
	}
	if len(cleaned) == 0 {
		return errors.New("SMTP 收件人至少一个")
	}
	cfg.To = cleaned
	return nil
}

// ---- 配置加解密 ----

func sealChannelConfig(db *gorm.DB, raw []byte) (string, error) {
	secret, err := channelSecret(db)
	if err != nil {
		return "", err
	}
	return cryptfield.Seal(string(raw), secret)
}

func openChannelConfig(db *gorm.DB, ch Channel, secret string) ([]byte, error) {
	if secret == "" {
		return nil, errors.New("渠道加密密钥不可用")
	}
	plain, err := cryptfield.Open(ch.ConfigEnc, secret)
	if err != nil {
		return nil, err
	}
	return []byte(plain), nil
}

// maskChannelConfig 是对外展示用的配置：密码与签名密钥不回显。
// 前端编辑时留空即表示「保持原值」，由 mergeChannelSecrets 合并。
func maskChannelConfig(raw []byte) []byte {
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	masked := false
	for _, key := range []string{"password", "secret"} {
		if v, ok := m[key].(string); ok && v != "" {
			m[key] = ""
			masked = true
		}
	}
	if masked {
		m["secret_set"] = true
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// mergeChannelSecrets 把「编辑时留空」的密码/密钥恢复成旧值，
// 避免前端因为看不到密文而把已配置的凭据覆盖成空。
func mergeChannelSecrets(oldRaw, newRaw []byte) []byte {
	var oldM, newM map[string]interface{}
	if json.Unmarshal(oldRaw, &oldM) != nil || json.Unmarshal(newRaw, &newM) != nil {
		return newRaw // 交给 validateChannelConfig 报错
	}
	for _, key := range []string{"password", "secret"} {
		if v, _ := newM[key].(string); v != "" {
			continue
		}
		if old, ok := oldM[key].(string); ok && old != "" {
			newM[key] = old
		}
	}
	delete(newM, "secret_set")
	out, err := json.Marshal(newM)
	if err != nil {
		return newRaw
	}
	return out
}

// ---- 投递分发 ----

// deliverChannel 按渠道类型投递一条已落库的 Delivery。
// 返回的错误由调用方决定重试还是永久失败（4xx 类配置错误不重试）。
func deliverChannel(db *gorm.DB, d *Delivery, ch Channel, secret string, outbox *Outbox) {
	raw, err := openChannelConfig(db, ch, secret)
	if err != nil {
		markDeliveryFailed(db, d, "渠道配置解密失败")
		return
	}
	content := renderText(outbox)
	switch ch.Type {
	case ChannelWebhook:
		var cfg imConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			markDeliveryFailed(db, d, "渠道配置 JSON 非法")
			return
		}
		deliverWebhook(db, d, cfg, outbox)
	case ChannelDingTalk:
		var cfg imConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			markDeliveryFailed(db, d, "渠道配置 JSON 非法")
			return
		}
		deliverIM(db, d, cfg, content, dingTalkPayload, true)
	case ChannelFeishu:
		var cfg imConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			markDeliveryFailed(db, d, "渠道配置 JSON 非法")
			return
		}
		deliverIM(db, d, cfg, content, feishuPayload, true)
	case ChannelWeCom:
		var cfg imConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			markDeliveryFailed(db, d, "渠道配置 JSON 非法")
			return
		}
		deliverIM(db, d, cfg, content, wecomPayload, false)
	case ChannelSMTP:
		var cfg smtpConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			markDeliveryFailed(db, d, "渠道配置 JSON 非法")
			return
		}
		subject := outbox.Title
		if err := sendSMTP(cfg, subject, content); err != nil {
			scheduleRetry(db, d, err)
			return
		}
		markDeliverySent(db, d)
	default:
		markDeliveryFailed(db, d, "未知渠道类型："+ch.Type)
	}
}

func renderText(outbox *Outbox) string {
	if outbox.Body == "" {
		return outbox.Title
	}
	return outbox.Title + "\n\n" + outbox.Body
}

// deliverIM 统一处理 HTTP 机器人：2xx 成功、4xx 永久失败、其余重试。
// payloadBuilder 负责按渠道拼 JSON；sign 决定是否附加签名。
func deliverIM(db *gorm.DB, d *Delivery, cfg imConfig, content string, build func(imConfig, string) (string, []byte), sign bool) {
	endpoint := cfg.URL
	var body []byte
	if sign && cfg.Secret != "" {
		endpoint, body = build(cfg, content)
	} else {
		_, body = build(imConfig{URL: cfg.URL}, content)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		markDeliveryFailed(db, d, "构造请求失败")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := imClient.Do(req)
	if err != nil {
		scheduleRetry(db, d, err)
		return
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxIMResponseBytes+1))
	if readErr != nil {
		scheduleRetry(db, d, fmt.Errorf("读取 %s 响应失败: %w", d.ChannelType, readErr))
		return
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if bizErr, retryable := imBusinessFailure(d.ChannelType, body); bizErr != nil {
			if retryable {
				scheduleRetry(db, d, bizErr)
			} else {
				markDeliveryFailed(db, d, bizErr.Error())
			}
			return
		}
		markDeliverySent(db, d)
	case resp.StatusCode == http.StatusTooManyRequests:
		scheduleRetry(db, d, fmt.Errorf("%s 返回 %d（限流可重试）", d.ChannelType, resp.StatusCode))
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		markDeliveryFailed(db, d, fmt.Sprintf("%s 返回 %d（4xx 不重试）", d.ChannelType, resp.StatusCode))
	default:
		scheduleRetry(db, d, fmt.Errorf("%s 返回 %d", d.ChannelType, resp.StatusCode))
	}
}

// imBusinessFailure 解析钉钉、飞书、企业微信机器人返回的业务码。
// 三个平台在鉴权失败、签名错误、关键词不符、限流等情况下都会返回 HTTP 200 +
// 非 0 业务码，因此必须读响应体判断，不能只看 HTTP 状态码。
func imBusinessFailure(channelType string, body []byte) (error, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, false
	}
	var payload struct {
		ErrCode *int   `json:"errcode"`
		Code    *int   `json:"code"`
		ErrMsg  string `json:"errmsg"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return fmt.Errorf("%s 返回无法解析的响应: %v", channelType, err), false
	}
	var codePtr *int
	var msg string
	switch channelType {
	case ChannelFeishu:
		if payload.Code != nil {
			codePtr, msg = payload.Code, payload.Msg
		} else if payload.ErrCode != nil {
			codePtr, msg = payload.ErrCode, payload.ErrMsg
		}
	default:
		if payload.ErrCode != nil {
			codePtr, msg = payload.ErrCode, payload.ErrMsg
		} else if payload.Code != nil {
			codePtr, msg = payload.Code, payload.Msg
		}
	}
	if codePtr == nil || *codePtr == 0 {
		return nil, false
	}
	code := *codePtr
	if msg == "" {
		msg = "unknown"
	}
	err := fmt.Errorf("%s 业务错误 code=%d: %s", channelType, code, msg)
	return err, imRetryableError(channelType, code, msg)
}

// imRetryableError 判断机器人业务错误是否属于可重试的临时故障（限流/系统繁忙）。
func imRetryableError(channelType string, code int, msg string) bool {
	switch channelType {
	case ChannelWeCom:
		if code == -1 || code == 45009 {
			return true
		}
	case ChannelFeishu:
		if code == 99991400 {
			return true
		}
	}
	lower := strings.ToLower(msg)
	for _, kw := range []string{"freq", "rate limit", "too many", "busy", "timeout", "too fast", "qps", "频率", "限流", "繁忙", "超时", "频繁"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// dingTalkPayload 生成钉钉自定义机器人请求：secret 非空时按官方规则加签。
func dingTalkPayload(cfg imConfig, content string) (string, []byte) {
	endpoint := cfg.URL
	if cfg.Secret != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		stringToSign := ts + "\n" + cfg.Secret
		mac := hmac.New(sha256.New, []byte(cfg.Secret))
		_, _ = mac.Write([]byte(stringToSign))
		sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint += sep + "timestamp=" + ts + "&sign=" + sign
	}
	body, _ := json.Marshal(map[string]interface{}{
		"msgtype": "text",
		"text":    map[string]string{"content": content},
	})
	return endpoint, body
}

// feishuPayload 生成飞书自定义机器人请求；签名放在 JSON 体里。
// 官方算法：sign = base64(hmac_sha256(key=timestamp+"\n"+secret, data=""))。
func feishuPayload(cfg imConfig, content string) (string, []byte) {
	payload := map[string]interface{}{
		"msg_type": "text",
		"content":  map[string]string{"text": content},
	}
	if cfg.Secret != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+cfg.Secret))
		_, _ = mac.Write([]byte{})
		payload["timestamp"] = ts
		payload["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	body, _ := json.Marshal(payload)
	return cfg.URL, body
}

func wecomPayload(_ imConfig, content string) (string, []byte) {
	body, _ := json.Marshal(map[string]interface{}{
		"msgtype": "text",
		"text":    map[string]string{"content": content},
	})
	return "", body
}

func markDeliverySent(db *gorm.DB, d *Delivery) {
	now := time.Now()
	d.Status = StatusSent
	d.SentAt = &now
	d.LastError = ""
	d.NextRetryAt = nil
	if err := saveDeliveryState(db, d); err != nil {
		logger.Error("notify: 写投递成功状态失败: %v", err)
	}
}

// ---- SMTP ----

func sendSMTP(cfg smtpConfig, subject, body string) error {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: smtpTimeout}
	tlsConfig := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}

	var conn net.Conn
	var err error
	if cfg.Security == "ssl" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsConfig)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("连接 SMTP 失败: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(smtpTimeout))

	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return fmt.Errorf("SMTP 握手失败: %w", err)
	}
	defer client.Close()

	if cfg.Security == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP 服务器不支持 STARTTLS，请改用 none 或 ssl")
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("SMTP STARTTLS 失败: %w", err)
		}
	}
	if cfg.Username != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}
	from := cfg.From
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM 失败: %w", err)
	}
	for _, to := range cfg.To {
		if err := client.Rcpt(to); err != nil {
			return fmt.Errorf("SMTP RCPT TO 失败: %w", err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA 失败: %w", err)
	}
	if _, err := w.Write(buildMailMessage(from, cfg.To, subject, body)); err != nil {
		return fmt.Errorf("SMTP 写入正文失败: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP 提交正文失败: %w", err)
	}
	return client.Quit()
}

// buildMailMessage 生成纯文本邮件；中文标题用 RFC 2047 编码，
// 标题/地址里的换行先剥掉，避免头注入。
func buildMailMessage(from string, to []string, subject, body string) []byte {
	var b strings.Builder
	b.WriteString("From: " + sanitizeHeader(from) + "\r\n")
	b.WriteString("To: " + sanitizeHeader(strings.Join(to, ", ")) + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", sanitizeHeader(subject)) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\n", "\r\n")
	b.WriteString(normalized)
	return []byte(b.String())
}

func sanitizeHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	return strings.ReplaceAll(s, "\n", "")
}
