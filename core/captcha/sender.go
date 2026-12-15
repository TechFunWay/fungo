package captcha

import (
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

const smtpSendTimeout = 30 * time.Second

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
	if addr == "" {
		return nil, fmt.Errorf("SMTP Addr 必须形如 host:port")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(port) == "" {
		return nil, fmt.Errorf("SMTP Addr 必须形如 host:port")
	}
	from := strings.TrimSpace(cfg.From)
	parsed, err := mail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("SMTP From 不合法: %w", err)
	}
	return &SMTPSender{
		addr: addr, from: parsed.Address, headerTo: from,
		username: strings.TrimSpace(cfg.Username), password: cfg.Password, host: host,
	}, nil
}

// Send 发送验证码邮件，默认按 5 分钟有效期生成正文。
func (s *SMTPSender) Send(ctx context.Context, target, code, scene string) error {
	return s.SendWithTTL(ctx, target, code, scene, defaultTTL)
}

// SendWithTTL 发送验证码邮件，正文中的有效期使用调用方配置的 TTL。
// 连接、读写都受 ctx 的 deadline 与默认超时约束，ctx 取消/超时会中止发送。
func (s *SMTPSender) SendWithTTL(ctx context.Context, target, code, scene string, ttl time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	recipient, err := mail.ParseAddress(strings.TrimSpace(target))
	if err != nil {
		return fmt.Errorf("收件地址不合法: %w", err)
	}
	if ttl <= 0 {
		ttl = defaultTTL
	}
	subject := mime.BEncoding.Encode("UTF-8", "验证码")
	body := fmt.Sprintf("你的验证码是 %s，%s内有效。\r\n如非本人操作，请忽略本邮件。\r\n", code, formatTTL(ttl))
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

	timeout := smtpSendTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if until := time.Until(deadline); until < timeout {
			timeout = until
		}
	}
	if timeout <= 0 {
		return context.DeadlineExceeded
	}
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("SMTP 发送失败: %w", err)
		}
	}
	if s.username != "" {
		if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
			return fmt.Errorf("SMTP 发送失败: %w", err)
		}
	}
	if err := client.Mail(s.from); err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	if err := client.Rcpt(recipient.Address); err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	if _, err := writer.Write([]byte(message)); err != nil {
		_ = writer.Close()
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	return nil
}

func formatTTL(ttl time.Duration) string {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	if ttl%time.Minute == 0 {
		return fmt.Sprintf("%d 分钟", int(ttl/time.Minute))
	}
	if ttl < time.Minute {
		return fmt.Sprintf("%d 秒", int(ttl/time.Second))
	}
	return fmt.Sprintf("%d 分 %d 秒", int(ttl/time.Minute), int(ttl%time.Minute/time.Second))
}
