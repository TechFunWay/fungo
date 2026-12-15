package notify

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func mustSealRaw(t *testing.T, db *gorm.DB, v interface{}) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := sealChannelConfig(db, raw)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func TestDingTalkDelivery(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		body = string(buf)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
	if err := env.db.Create(&Channel{UserID: 7, Type: ChannelDingTalk, ConfigEnc: enc, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Send(env.db, 1, 7, "chore.overdue", "拖地逾期", "今天轮到你", "", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	var d Delivery
	if err := env.db.Where("channel_type = ?", ChannelDingTalk).First(&d).Error; err != nil {
		t.Fatalf("dingtalk delivery missing: %v", err)
	}
	if d.Status != StatusSent || d.SentAt == nil {
		t.Fatalf("dingtalk delivery = %+v", d)
	}
	var payload struct {
		MsgType string `json:"msgtype"`
		Text    struct {
			Content string `json:"content"`
		} `json:"text"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("payload: %v %s", err, body)
	}
	if payload.MsgType != "text" || !strings.Contains(payload.Text.Content, "拖地逾期") || !strings.Contains(payload.Text.Content, "今天轮到你") {
		t.Fatalf("unexpected dingtalk payload: %s", body)
	}
}

func TestFeishuDeliveryWithSign(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		body = string(buf)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL, Secret: "feishu-secret"})
	if err := env.db.Create(&Channel{UserID: 7, Type: ChannelFeishu, ConfigEnc: enc, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Send(env.db, 1, 7, "chore.overdue", "拖地逾期", "今天轮到你", "", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	var d Delivery
	if err := env.db.Where("channel_type = ?", ChannelFeishu).First(&d).Error; err != nil {
		t.Fatalf("feishu delivery missing: %v", err)
	}
	if d.Status != StatusSent {
		t.Fatalf("feishu delivery = %+v", d)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("payload: %v %s", err, body)
	}
	if payload["msg_type"] != "text" || payload["timestamp"] == nil || payload["sign"] == nil {
		t.Fatalf("feishu payload missing sign fields: %s", body)
	}
}

func TestWeComDelivery(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		body = string(buf)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	env := newNotifyEnv(t)
	enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
	if err := env.db.Create(&Channel{UserID: 7, Type: ChannelWeCom, ConfigEnc: enc, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Send(env.db, 1, 7, "chore.overdue", "拖地逾期", "今天轮到你", "", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	var d Delivery
	if err := env.db.Where("channel_type = ?", ChannelWeCom).First(&d).Error; err != nil {
		t.Fatalf("wecom delivery missing: %v", err)
	}
	if d.Status != StatusSent {
		t.Fatalf("wecom delivery = %+v", d)
	}
	var payload struct {
		MsgType string `json:"msgtype"`
		Text    struct {
			Content string `json:"content"`
		} `json:"text"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil || payload.MsgType != "text" {
		t.Fatalf("unexpected wecom payload: %s", body)
	}
}

func TestIMBusinessErrorClassification(t *testing.T) {
	cases := []struct {
		name        string
		channelType string
		body        string
		wantPending bool
		wantCode    string
	}{
		{"dingtalk sign error", ChannelDingTalk, `{"errcode":310000,"errmsg":"sign not match"}`, false, "310000"},
		{"feishu sign error", ChannelFeishu, `{"code":19021,"msg":"sign match fail"}`, false, "19021"},
		{"wecom rate limit", ChannelWeCom, `{"errcode":45009,"errmsg":"api freq out of limit"}`, true, "45009"},
		{"feishu rate limit", ChannelFeishu, `{"code":99991400,"msg":"too many request"}`, true, "99991400"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			env := newNotifyEnv(t)
			enc := mustSealIM(t, env.db, imConfig{URL: srv.URL})
			if err := env.db.Create(&Channel{UserID: 7, Type: tc.channelType, ConfigEnc: enc, Enabled: true}).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := Send(env.db, 1, 7, "chore.overdue", "t", "b", "", SendOptions{}); err != nil {
				t.Fatal(err)
			}
			var d Delivery
			if err := env.db.Where("channel_type = ?", tc.channelType).First(&d).Error; err != nil {
				t.Fatalf("delivery missing: %v", err)
			}
			if tc.wantPending {
				if d.Status != StatusPending || d.NextRetryAt == nil {
					t.Fatalf("retryable business error should schedule retry: %+v", d)
				}
			} else if d.Status != StatusFailed || d.NextRetryAt != nil {
				t.Fatalf("permanent business error should fail fast: %+v", d)
			}
			if !strings.Contains(d.LastError, tc.wantCode) {
				t.Fatalf("last_error = %q, want code %s", d.LastError, tc.wantCode)
			}
		})
	}
}

func TestChannelCreateValidation(t *testing.T) {
	env := newNotifyEnv(t)

	if code, _ := env.do(t, http.MethodPost, "/api/notifications/channels",
		`{"type":"nope","name":"x","config":{"url":"http://example.com"}}`); code != http.StatusBadRequest {
		t.Fatalf("unknown type should 400, got %d", code)
	}
	if code, _ := env.do(t, http.MethodPost, "/api/notifications/channels",
		`{"type":"smtp","name":"mail","config":{"host":""}}`); code != http.StatusBadRequest {
		t.Fatalf("invalid smtp should 400, got %d", code)
	}
	if code, body := env.do(t, http.MethodPost, "/api/notifications/channels",
		`{"type":"dingtalk","name":"dd","config":{"url":"http://example.com/hook"}}`); code != http.StatusOK {
		t.Fatalf("valid dingtalk should 200, got %d %s", code, body)
	}
	if code, body := env.do(t, http.MethodPost, "/api/notifications/channels",
		`{"type":"webhook","name":"legacy","url":"http://example.com/hook"}`); code != http.StatusOK {
		t.Fatalf("legacy url form should 200, got %d %s", code, body)
	}
}

func TestChannelSecretMaskedAndPreserved(t *testing.T) {
	env := newNotifyEnv(t)
	createBody := `{"type":"smtp","name":"mail","config":{"host":"smtp.example.com","port":587,"username":"u","password":"p@ss","from":"a@example.com","to":["b@example.com"],"security":"starttls"}}`
	code, body := env.do(t, http.MethodPost, "/api/notifications/channels", createBody)
	if code != http.StatusOK {
		t.Fatalf("create smtp: %d %s", code, body)
	}
	var created struct {
		Data struct {
			ID uint `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.Data.ID == 0 {
		t.Fatalf("create response: %v %s", err, body)
	}

	_, list := env.do(t, http.MethodGet, "/api/notifications/channels", "")
	if strings.Contains(list, "p@ss") {
		t.Fatalf("password leaked in channel list: %s", list)
	}
	if !strings.Contains(list, "secret_set") {
		t.Fatalf("masked config should mark secret_set: %s", list)
	}

	updateBody := `{"name":"mail2","config":{"host":"smtp2.example.com","port":587,"username":"u","password":"","from":"a@example.com","to":["b@example.com"],"security":"starttls"}}`
	if code, body := env.do(t, http.MethodPut,
		fmt.Sprintf("/api/notifications/channels/%d", created.Data.ID), updateBody); code != http.StatusOK {
		t.Fatalf("update smtp: %d %s", code, body)
	}

	var ch Channel
	if err := env.db.First(&ch, created.Data.ID).Error; err != nil {
		t.Fatal(err)
	}
	secret, err := channelSecret(env.db)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := openChannelConfig(env.db, ch, secret)
	if err != nil {
		t.Fatal(err)
	}
	var cfg smtpConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Password != "p@ss" {
		t.Fatalf("empty password in update must keep old secret, got %q", cfg.Password)
	}
	if cfg.Host != "smtp2.example.com" {
		t.Fatalf("host not updated: %q", cfg.Host)
	}
}

func TestSMTPDelivery(t *testing.T) {
	addr, messages := startFakeSMTP(t)
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)

	env := newNotifyEnv(t)
	cfg := smtpConfig{
		Host: host, Port: port, From: "a@example.com",
		To: []string{"b@example.com"}, Security: "none",
	}
	enc := mustSealRaw(t, env.db, cfg)
	if err := env.db.Create(&Channel{UserID: 7, Type: ChannelSMTP, ConfigEnc: enc, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := Send(env.db, 1, 7, "chore.overdue", "拖地逾期", "今天轮到你", "", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	var d Delivery
	if err := env.db.Where("channel_type = ?", ChannelSMTP).First(&d).Error; err != nil {
		t.Fatalf("smtp delivery missing: %v", err)
	}
	if d.Status != StatusSent {
		t.Fatalf("smtp delivery = %+v (%s)", d, d.LastError)
	}
	msg := <-messages
	if !strings.Contains(msg, "Subject:") || !strings.Contains(msg, "Content-Type: text/plain; charset=UTF-8") {
		t.Fatalf("mail headers broken: %s", msg)
	}
	if !strings.Contains(msg, "今天轮到你") {
		t.Fatalf("mail body missing: %s", msg)
	}
}

// startFakeSMTP 起一个只处理一轮投递的极简 SMTP 服务，返回地址与邮件正文通道。
func startFakeSMTP(t *testing.T) (string, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	messages := make(chan string, 1)
	go func() {
		defer ln.Close()
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		write := func(s string) { _, _ = fmt.Fprint(conn, s) }
		write("220 fake ESMTP\r\n")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" || line == ".\n" {
					messages <- data.String()
					write("250 OK\r\n")
					inData = false
					continue
				}
				data.WriteString(line)
				continue
			}
			upper := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
				write("250-fake\r\n250 OK\r\n")
			case strings.HasPrefix(upper, "MAIL FROM"), strings.HasPrefix(upper, "RCPT TO"):
				write("250 OK\r\n")
			case upper == "DATA":
				write("354 End data with <CR><LF>.<CR><LF>\r\n")
				inData = true
			case upper == "QUIT":
				write("221 Bye\r\n")
				return
			default:
				write("250 OK\r\n")
			}
		}
	}()
	return ln.Addr().String(), messages
}
