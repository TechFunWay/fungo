// Package notify 是通知中心内核件（medcare 通知渠道模式下沉）：
// 站内（outbox + SSE）、Webhook、SMTP、钉钉、飞书、企业微信六类渠道开箱即用；
// 渠道可编辑、按事件开关、节流合并、投递结果落库并在重启后续跑重试。
//
// 模块只调 notify.Send / notify.SendThrottled，声明 event_key 与文案，
// 不关心渠道细节（设计 3.5）。
package notify

import (
	"errors"

	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/TechFunWay/appforge/core/database"

	"gorm.io/gorm"
)

// 渠道类型。
const (
	ChannelInApp    = "inapp"
	ChannelWebhook  = "webhook"
	ChannelSMTP     = "smtp"
	ChannelDingTalk = "dingtalk"
	ChannelFeishu   = "feishu"
	ChannelWeCom    = "wecom"
)

// 投递状态：pending 待投/待重试（有 next_retry_at），sent 成功，
// failed 永久失败（如 4xx、超过重试上限），skipped 因偏好设置跳过。
const (
	StatusPending = "pending"
	StatusSent    = "sent"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

// maxDeliveryAttempts 是单条投递的最大尝试次数（首次 + 2 次重试）。
const maxDeliveryAttempts = 3

// Channel 是成员配置的通知渠道。ConfigJSON 整体加密落库（cryptfield），
// 密钥在 sysconfig 内部键 notify_channel_secret（首次种子时随机生成）。
type Channel struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"index;not null" json:"user_id"`
	Type      string    `gorm:"size:20;not null" json:"type"`
	Name      string    `gorm:"size:50" json:"name"`
	ConfigEnc string    `gorm:"type:text" json:"-"` // 加密后的配置 JSON，绝不出接口
	Enabled   bool      `gorm:"default:true" json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Outbox 是站内通知。ThrottleKey 非空表示该通知参与节流合并
// （同 user+event_key+锚点 的后续事件并入本行，Seq 递增）。
type Outbox struct {
	ID          uint       `gorm:"primarykey" json:"id"`
	SpaceID     uint       `gorm:"index" json:"space_id"`
	UserID      uint       `gorm:"index;not null" json:"user_id"`
	EventKey    string     `gorm:"size:100;not null;index" json:"event_key"`
	ThrottleKey string     `gorm:"size:200;index" json:"throttle_key"`
	Seq         int        `gorm:"default:1" json:"seq"`
	Title       string     `gorm:"size:200;not null" json:"title"`
	Body        string     `gorm:"type:text" json:"body"`
	RefURI      string     `gorm:"size:100" json:"ref_uri"`
	ReadAt      *time.Time `json:"read_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// Delivery 是一次渠道投递的记录：重启后由调度任务按 pending/failed 且
// next_retry_at 到点续跑（进程崩溃不丢重试，medcare notification_jobs 同思路）。
type Delivery struct {
	ID          uint       `gorm:"primarykey" json:"id"`
	OutboxID    uint       `gorm:"index;not null" json:"outbox_id"`
	UserID      uint       `gorm:"index;not null" json:"user_id"`
	ChannelID   uint       `json:"channel_id"`
	ChannelType string     `gorm:"size:20;not null" json:"channel_type"`
	Status      string     `gorm:"size:20;not null;default:pending;index" json:"status"`
	Attempts    int        `json:"attempts"`
	NextRetryAt *time.Time `json:"next_retry_at,omitempty"`
	LastError   string     `gorm:"type:text" json:"last_error,omitempty"`
	SentAt      *time.Time `json:"sent_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// Prefs 是「事件 × 渠道」的投递开关。没有记录的 (event_key, inapp) 默认开。
type Prefs struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"not null;uniqueIndex:idx_pref" json:"user_id"`
	EventKey  string    `gorm:"size:100;not null;uniqueIndex:idx_pref" json:"event_key"`
	Channel   string    `gorm:"size:20;not null;uniqueIndex:idx_pref;default:inapp" json:"channel"`
	Enabled   bool      `json:"enabled"`
	UpdatedAt time.Time `json:"updated_at"`
}

func init() {
	database.RegisterModels(&Channel{}, &Outbox{}, &Delivery{}, &Prefs{})
	sysconfigRegisterSecret()
}

// channelSecret 返回渠道配置加密密钥：sysconfig 内部键，首次读取时由
// InitDefaultConfigs 种子生成（DefaultFunc 在种子时求值并持久化）。
// 读不到（极老库手动升级）当场生成并落库一次。
func channelSecret(db *gorm.DB) (string, error) {
	v, err := sysconfigGet(db, channelSecretKey)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return "", err
		}
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		v = hex.EncodeToString(b)
		if uerr := sysconfigUpdate(db, channelSecretKey, v); uerr != nil {
			return "", uerr
		}
	}
	if v == "" {
		return "", fmt.Errorf("notify: 渠道加密密钥为空")
	}
	return v, nil
}

// ThrottleAnchor 是节流锚点的领域语义（由调用方给定，如 due_date）。
type Anchor = string

// SendOptions 是 Send 的可选参数。
type SendOptions struct {
	// ThrottleAnchor 非空时启用节流合并：同一 (user, event_key, anchor)
	// 的未读通知只保留一条，Seq 递增（medcare 口径）。
	ThrottleAnchor Anchor
}

// Send 发一条通知：写 outbox，解析偏好与渠道，逐渠道建立投递并立即执行。
// 返回 outbox 行。失败不返回 error（通知失败不影响业务主流程），
// 投递问题记录在 deliveries 里由重试任务兜底。
func Send(db *gorm.DB, spaceID uint, userID uint, eventKey string, title string, body string, refURI string, opts SendOptions) (*Outbox, error) {
	outbox := &Outbox{
		SpaceID: spaceID, UserID: userID, EventKey: eventKey,
		Seq: 1, Title: title, Body: body, RefURI: refURI,
	}
	if opts.ThrottleAnchor != "" {
		outbox.ThrottleKey = throttleKey(userID, eventKey, opts.ThrottleAnchor)
		// 节流合并：找同 key 的未读通知，Seq+1 并刷新文案，不新增行。
		var existing Outbox
		err := db.Where("throttle_key = ? AND read_at IS NULL", outbox.ThrottleKey).
			Order("id DESC").First(&existing).Error
		if err == nil {
			existing.Seq++
			existing.Title = title
			existing.Body = fmt.Sprintf("%s\n\n（已合并 %d 次提醒）", body, existing.Seq)
			if err := db.Save(&existing).Error; err != nil {
				return nil, err
			}
			return &existing, nil
		}
		if err != gorm.ErrRecordNotFound {
			return nil, err
		}
	}
	if err := db.Create(outbox).Error; err != nil {
		return nil, err
	}
	dispatch(db, outbox)
	return outbox, nil
}

// dispatch 解析「事件 × 渠道」开关，为每个应投的渠道建立 delivery 并执行。
// inapp 无渠道配置也可用（默认开）；站外渠道需要用户配置过且处于启用状态。
func dispatch(db *gorm.DB, outbox *Outbox) {
	secret, err := channelSecret(db)
	if err != nil {
		secret = "" // 渠道配置解不开就只投站内
	}

	// 一次性取本事件的偏好设置，避免每个渠道类型一次查询。
	var prefRows []Prefs
	if err := db.Where("user_id = ? AND event_key = ?", outbox.UserID, outbox.EventKey).
		Find(&prefRows).Error; err != nil {
		prefRows = nil
	}
	prefs := make(map[string]bool, len(prefRows))
	for _, p := range prefRows {
		prefs[p.Channel] = p.Enabled
	}
	enabled := func(channelType string) bool {
		if v, ok := prefs[channelType]; ok {
			return v
		}
		// 无偏好记录默认投递：inapp 开箱即用；站外渠道配置了就算开启意图，
		// 关闭需显式写 enabled=false 的偏好。
		return true
	}

	if enabled(ChannelInApp) {
		deliverInApp(db, outbox)
	}
	if secret == "" {
		return
	}

	var channels []Channel
	if err := db.Where("user_id = ? AND enabled = ? AND type <> ?",
		outbox.UserID, true, ChannelInApp).Find(&channels).Error; err != nil {
		return
	}
	for _, ch := range channels {
		if !enabled(ch.Type) {
			continue
		}
		d := Delivery{OutboxID: outbox.ID, UserID: outbox.UserID, ChannelID: ch.ID,
			ChannelType: ch.Type, Status: StatusPending, Attempts: 1}
		if err := db.Create(&d).Error; err != nil {
			continue
		}
		deliverChannel(db, &d, ch, secret, outbox)
	}
}
