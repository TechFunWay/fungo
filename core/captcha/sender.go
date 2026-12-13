package captcha

import (
	"context"
	"fmt"
	"mime"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

// SMTPConfig 是内置邮件发送通道。Addr 形如 smtp.example.com:587（STARTTLS）。
type SMTPConfig struct {
	Addr     string
	From     string
	Username string
	Password string
}

// SMTPSender 用 net/smtp 发 OTP 邮件；不依赖 core/notify 的站内通知模型。
type SMTPSender struct {
	addr     string
	from     string
	headerTo string
	username string
	password string
	host     string
}

// NewSMTPSender 校验配置并创建发送器。From 支持 `名称 <邮箱>` 形式。
func NewSMTPSender(cfg SMTPConfig) (*SMTPSender, error) {
	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" || !strings.Contains(addr, ":") {
		return nil, fmt.Errorf("SMTP Addr 必须形如 host:port")
	}
	from := strings.TrimSpace(cfg.From)
	parsed, err := mail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("SMTP From 不合法: %w", err)
	}
	host := addr[:strings.LastIndex(addr, ":")]
	return &SMTPSender{
		addr: addr, from: parsed.Address, headerTo: from,
		username: strings.TrimSpace(cfg.Username), password: cfg.Password, host: host,
	}, nil
}

// Send 发送验证码邮件。实现不记录明文码；SMTP 不支持中途取消，只检查进入前的 ctx。
func (s *SMTPSender) Send(ctx context.Context, target, code, scene string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	recipient, err := mail.ParseAddress(strings.TrimSpace(target))
	if err != nil {
		return fmt.Errorf("收件地址不合法: %w", err)
	}
	subject := mime.BEncoding.Encode("UTF-8", "验证码")
	body := fmt.Sprintf("你的验证码是 %s，5 分钟内有效。\r\n如非本人操作，请忽略本邮件。\r\n", code)
	message := strings.Join([]string{
		"From: " + s.headerTo,
		"To: " + recipient.Address,
		"Subject: " + subject,
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Date: " + time.Now().Format(time.RFC1123Z),
		"",
		body,
	}, "\r\n")

	var auth smtp.Auth
	if s.username != "" {
		auth = smtp.PlainAuth("", s.username, s.password, s.host)
	}
	if err := smtp.SendMail(s.addr, auth, s.from, []string{recipient.Address}, []byte(message)); err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	return nil
}
