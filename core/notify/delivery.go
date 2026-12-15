// delivery.go：渠道投递执行、重试退避与节流键。
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/realtime"
	"github.com/TechFunWay/fungo/core/scheduler"
	"github.com/TechFunWay/fungo/core/sysconfig"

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
		Group:    "内部",
		Sort:     90,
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

// throttleKey 是节流合并的复合键。
func throttleKey(userID uint, eventKey, anchor string) string {
	return fmt.Sprintf("%d|%s|%s", userID, eventKey, anchor)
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

func deliverWebhook(db *gorm.DB, d *Delivery, cfg imConfig, outbox *Outbox) {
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
		d.NextRetryAt = nil
		if err := saveDeliveryState(db, d); err != nil {
			logger.Error("notify: 写投递成功状态失败: %v", err)
		}
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		// 4xx 是配置错误（地址不对、鉴权不过），重试没有意义——快速失败。
		markDeliveryFailed(db, d, fmt.Sprintf("webhook 返回 %d（4xx 不重试）", resp.StatusCode))
	default:
		scheduleRetry(db, d, fmt.Errorf("webhook 返回 %d", resp.StatusCode))
	}
}

// saveDeliveryState 用显式字段 map 落库，保证 next_retry_at / sent_at 这类可空时间
// 按当前状态明确写为 NULL 或新值，不受结构体保存默认行为影响。
func saveDeliveryState(db *gorm.DB, d *Delivery) error {
	var nextRetry, sentAt interface{}
	if d.NextRetryAt != nil {
		nextRetry = *d.NextRetryAt
	}
	if d.SentAt != nil {
		sentAt = *d.SentAt
	}
	return db.Model(&Delivery{}).Where("id = ?", d.ID).Updates(map[string]interface{}{
		"status":        d.Status,
		"attempts":      d.Attempts,
		"next_retry_at": nextRetry,
		"last_error":    d.LastError,
		"sent_at":       sentAt,
	}).Error
}

// scheduleRetry 按 attempts 递增退避（2min、4min…）；到上限转永久失败。
// Attempts 表示本次/下一次尝试的序号（首次为 1）；达到 maxDeliveryAttempts 后
// 再失败即永久失败，因此总尝试次数为 maxDeliveryAttempts（首次 + 2 次重试）。
func scheduleRetry(db *gorm.DB, d *Delivery, cause error) {
	if d.Attempts >= maxDeliveryAttempts {
		d.Status = StatusFailed
		d.NextRetryAt = nil
	} else {
		d.Attempts++
		next := time.Now().Add(time.Duration(1<<uint(d.Attempts-1)) * time.Minute)
		d.Status = StatusPending
		d.NextRetryAt = &next
	}
	d.LastError = cause.Error()
	if err := saveDeliveryState(db, d); err != nil {
		logger.Error("notify: 写重试状态失败: %v", err)
	}
}

func markDeliveryFailed(db *gorm.DB, d *Delivery, msg string) {
	d.Status = StatusFailed
	d.NextRetryAt = nil
	d.LastError = msg
	if err := saveDeliveryState(db, d); err != nil {
		logger.Error("notify: 写投递失败状态失败: %v", err)
	}
}

func markDeliverySkipped(db *gorm.DB, d *Delivery, msg string) {
	d.Status = StatusSkipped
	d.NextRetryAt = nil
	d.LastError = msg
	if err := saveDeliveryState(db, d); err != nil {
		logger.Error("notify: 写投递跳过状态失败: %v", err)
	}
}

// prefEnabled 读取用户对某个事件×渠道的偏好；没有记录（或查询失败）按默认开启处理，
// 与 dispatch 的默认口径保持一致。
func prefEnabled(db *gorm.DB, userID uint, eventKey, channelType string) bool {
	var p Prefs
	err := db.Where("user_id = ? AND event_key = ? AND channel = ?", userID, eventKey, channelType).First(&p).Error
	if err != nil {
		return true
	}
	return p.Enabled
}

// RetryDue 重投所有到点的 pending 渠道投递（重启续跑）。返回处理条数。
// 站内投递是同步完成的，不参与重试。
func RetryDue(db *gorm.DB) int {
	var due []Delivery
	now := time.Now()
	if err := db.Where("channel_type <> ? AND status = ? AND attempts <= ? AND (next_retry_at IS NULL OR next_retry_at <= ?)",
		ChannelInApp, StatusPending, maxDeliveryAttempts, now).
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
		if !ch.Enabled || !prefEnabled(db, outbox.UserID, outbox.EventKey, ch.Type) {
			markDeliverySkipped(db, d, "关联渠道已停用或用户已关闭该事件通知")
			continue
		}
		deliverChannel(db, d, ch, secret, &outbox)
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
