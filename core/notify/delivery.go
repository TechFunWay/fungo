// delivery.go：渠道投递执行、重试退避与节流键。
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/TechFunWay/appforge/core/cryptfield"
	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/realtime"
	"github.com/TechFunWay/appforge/core/scheduler"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"gorm.io/gorm"
)

const channelSecretKey = "notify_channel_secret"

// webhookTimeout 单次 Webhook 投递的超时。
const webhookTimeout = 10 * time.Second

var webhookClient = &http.Client{Timeout: webhookTimeout}

func sysconfigRegisterSecret() {
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:      channelSecretKey,
		Scope:    sysconfig.ScopeSystem,
		Type:     sysconfig.TypeString,
		Internal: true,
		Group:    "internal",
		Label:    "通知渠道配置加密密钥",
		DefaultFunc: func() string {
			b := make([]byte, 24)
			if _, err := rand.Read(b); err != nil {
				return ""
			}
			return hex.EncodeToString(b)
		},
	})
}

func sysconfigGet(db *gorm.DB, key string) (string, error) {
	return sysconfig.GetConfig(db, key, 0)
}

func sysconfigUpdate(db *gorm.DB, key, value string) error {
	return sysconfig.UpdateConfig(db, key, value, 0)
}

func throttleKey(userID uint, eventKey, anchor string) string {
	return fmt.Sprintf("%d|%s|%s", userID, eventKey, anchor)
}

// webhookConfig 是 Webhook 渠道的明文配置（加密前/解密后的形态）。
type webhookConfig struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

func channelPayload(db *gorm.DB, ch Channel, secret string) (webhookConfig, error) {
	var cfg webhookConfig
	if secret == "" {
		return cfg, errors.New("渠道加密密钥不可用")
	}
	plain, err := cryptfield.Open(ch.ConfigEnc, secret)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
		return cfg, fmt.Errorf("渠道配置 JSON 非法: %w", err)
	}
	if cfg.URL == "" {
		return cfg, errors.New("渠道 URL 为空")
	}
	return cfg, nil
}

func sealChannelConfig(db *gorm.DB, cfg webhookConfig) (string, error) {
	secret, err := channelSecret(db)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return cryptfield.Seal(string(raw), secret)
}

func deliverInApp(db *gorm.DB, outbox *Outbox) {
	d := Delivery{OutboxID: outbox.ID, UserID: outbox.UserID, ChannelType: ChannelInApp,
		Status: StatusPending, Attempts: 1}
	if err := db.Create(&d).Error; err != nil {
		return
	}
	// 站内 = outbox + SSE 推送。没有在线订阅者时 Publish 是 no-op，
	// 用户下次打开看 outbox 列表。
	realtime.Publish(outbox.UserID, "notification", map[string]interface{}{
		"id": outbox.ID, "title": outbox.Title, "event_key": outbox.EventKey, "seq": outbox.Seq,
	})
	now := time.Now()
	d.Status = StatusSent
	d.SentAt = &now
	db.Save(&d)
}

func deliverWebhook(db *gorm.DB, d *Delivery, cfg webhookConfig, outbox *Outbox) {
	payload := map[string]interface{}{
		"event_key": outbox.EventKey, "title": outbox.Title, "body": outbox.Body,
		"space_id": outbox.SpaceID, "ref_uri": outbox.RefURI, "seq": outbox.Seq,
		"occurred_at": time.Now().Format(time.RFC3339),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		markDeliveryFailed(db, d, "构造载荷失败")
		return
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, cfg.URL, bytes.NewReader(raw))
	if err != nil {
		markDeliveryFailed(db, d, "构造请求失败")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Secret != "" {
		req.Header.Set("X-Notify-Secret", cfg.Secret)
	}
	resp, err := webhookClient.Do(req)
	if err != nil {
		scheduleRetry(db, d, err)
		return
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		now := time.Now()
		d.Status = StatusSent
		d.SentAt = &now
		d.LastError = ""
		db.Save(d)
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		// 4xx 是配置错误（地址不对、鉴权不过），重试没有意义——快速失败。
		markDeliveryFailed(db, d, fmt.Sprintf("webhook 返回 %d（4xx 不重试）", resp.StatusCode))
	default:
		scheduleRetry(db, d, fmt.Errorf("webhook 返回 %d", resp.StatusCode))
	}
}

// scheduleRetry 按 attempts 递增退避（2min、4min…）；到上限转永久失败。
func scheduleRetry(db *gorm.DB, d *Delivery, cause error) {
	d.Attempts++
	next := time.Now().Add(time.Duration(d.Attempts) * time.Minute)
	if d.Attempts >= maxDeliveryAttempts {
		d.Status = StatusFailed
		d.NextRetryAt = nil
	} else {
		d.Status = StatusPending
		d.NextRetryAt = &next
	}
	d.LastError = cause.Error()
	if err := db.Save(d).Error; err != nil {
		logger.Error("notify: 写重试状态失败: %v", err)
	}
}

func markDeliveryFailed(db *gorm.DB, d *Delivery, msg string) {
	d.Status = StatusFailed
	d.NextRetryAt = nil
	d.LastError = msg
	db.Save(d)
}

// RetryDue 重投所有到点的 pending Webhook（重启续跑）。返回处理条数。
// 调度任务与测试都直接调它。
func RetryDue(db *gorm.DB) int {
	var due []Delivery
	now := time.Now()
	if err := db.Where("channel_type = ? AND status = ? AND attempts < ? AND next_retry_at <= ?",
		ChannelWebhook, StatusPending, maxDeliveryAttempts, now).
		Limit(50).Find(&due).Error; err != nil {
		return 0
	}
	secret, err := channelSecret(db)
	if err != nil {
		secret = ""
	}
	processed := 0
	for i := range due {
		d := &due[i]
		var outbox Outbox
		if err := db.First(&outbox, d.OutboxID).Error; err != nil {
			markDeliveryFailed(db, d, "关联通知已不存在")
			continue
		}
		var ch Channel
		if err := db.First(&ch, d.ChannelID).Error; err != nil {
			markDeliveryFailed(db, d, "关联渠道已删除")
			continue
		}
		cfg, err := channelPayload(db, ch, secret)
		if err != nil {
			markDeliveryFailed(db, d, "渠道配置解密失败")
			continue
		}
		deliverWebhook(db, d, cfg, &outbox)
		processed++
	}
	return processed
}

// RegisterRetryJob 把重试任务挂进底座调度器（5 分钟一轮）。
func RegisterRetryJob(db *gorm.DB) {
	scheduler.Register(scheduler.Job{
		Name:     "notify_retry",
		Interval: 5 * time.Minute,
		Run:      func() { RetryDue(db) },
	})
}
