// Package captcha 是图形验证码与邮箱/短信验证码（OTP）的通用挑战件。
//
// 两类挑战共用一张表 captcha_challenges：
//   - 图形码：业务接口先把 ID 与图片给前端，提交时后台调 Verify(db, id, code)；
//   - OTP：业务接口调 CreateOTP 生成并交给 Sender 发送，提交时调 VerifyOTP(db, scene, target, code)。
//
// 安全口径：
//   - 明文码不落库、不进日志；库里只存随机盐 + SHA-256；
//   - 一次性使用，过期时间默认 5 分钟，失败次数默认 5 次；
//   - 图形码按 scene + IP 每分钟限次，OTP 按 scene + target 冷却 60 秒并受 IP 限次；
//   - 比较用常量时间，避免按响应时间猜码。
//
// 用法：
//
//	opts := captcha.Options{Sender: captcha.NewSMTPSender(captcha.SMTPConfig{...})}
//	captcha.RegisterRoutes(publicGroup, db, opts)          // POST /api/captcha/image、/api/captcha/otp
//	err := captcha.Verify(db, challengeID, c.PostForm("code")) // 业务提交时校验图形码
//	err = captcha.VerifyOTP(db, "reset", email, code)           // 业务提交时校验邮箱码
package captcha

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/scheduler"

	"gorm.io/gorm"
)

const (
	// KindImage 是图形验证码。
	KindImage = "image"
	// KindOTP 是邮箱/短信验证码。
	KindOTP = "otp"

	defaultTTL         = 5 * time.Minute
	defaultMaxAttempts = 5
	defaultRateLimit   = 10
	defaultOTPCooldown = 60 * time.Second
	defaultImageLength = 5
	defaultImageWidth  = 200
	defaultImageHeight = 64
	defaultOTPLength   = 6
	cleanupRetention   = 24 * time.Hour
	codeAlphabet       = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	otpAlphabet        = "0123456789"
	scenePatternString = `^[a-z][a-z0-9_-]{1,31}$`
)

var scenePattern = regexp.MustCompile(scenePatternString)

// Challenge 是一次验证码挑战。明文不落库，只存 Salt + CodeHash。
type Challenge struct {
	ID          uint       `gorm:"primarykey" json:"id"`
	Kind        string     `gorm:"size:10;not null;index" json:"kind"`
	Scene       string     `gorm:"size:40;not null;index:idx_captcha_target,priority:1" json:"scene"`
	Target      string     `gorm:"size:120;index:idx_captcha_target,priority:2" json:"-"`
	CodeHash    string     `gorm:"size:64;not null" json:"-"`
	Salt        string     `gorm:"size:32;not null" json:"-"`
	IP          string     `gorm:"size:60" json:"-"`
	Attempts    int        `gorm:"not null;default:0" json:"attempts"`
	MaxAttempts int        `gorm:"not null;default:5" json:"-"`
	ExpiresAt   time.Time  `gorm:"index;not null" json:"expires_at"`
	UsedAt      *time.Time `gorm:"index" json:"-"`
	CreatedAt   time.Time  `json:"created_at"`
}

// TableName 固定表名。
func (Challenge) TableName() string { return "captcha_challenges" }

// Sender 负责把 OTP 送到目标（邮件、短信或其它通道）。
// 实现里不要记录明文码；发送失败要把错误返回给调用方。
type Sender interface {
	Send(ctx context.Context, target, code, scene string) error
}

// Options 控制有效期、长度、限次与发送通道；零值用默认值。
type Options struct {
	TTL         time.Duration
	MaxAttempts int
	ImageLength int
	ImageWidth  int
	ImageHeight int
	OTPLength   int
	// RateLimit 是同一 scene + IP 每分钟最多创建多少次挑战，默认 10。
	RateLimit int
	// OTPCooldown 是同一 scene + target 两次发送的最小间隔，默认 60 秒。
	OTPCooldown time.Duration
	Sender      Sender
}

func normalize(opts Options) Options {
	if opts.TTL <= 0 {
		opts.TTL = defaultTTL
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = defaultMaxAttempts
	}
	if opts.ImageLength < 4 || opts.ImageLength > 8 {
		opts.ImageLength = defaultImageLength
	}
	if opts.ImageWidth <= 0 {
		opts.ImageWidth = defaultImageWidth
	}
	if opts.ImageHeight <= 0 {
		opts.ImageHeight = defaultImageHeight
	}
	if opts.OTPLength < 4 || opts.OTPLength > 8 {
		opts.OTPLength = defaultOTPLength
	}
	if opts.RateLimit <= 0 {
		opts.RateLimit = defaultRateLimit
	}
	if opts.OTPCooldown <= 0 {
		opts.OTPCooldown = defaultOTPCooldown
	}
	return opts
}

// ImageChallenge 是图形码创建结果；PNG 由调用方转 base64 或直接写响应。
type ImageChallenge struct {
	ID        uint
	PNG       []byte
	ExpiresAt time.Time
}

// OTPChallenge 是 OTP 创建结果；明文只交给 Sender，不在返回值里。
type OTPChallenge struct {
	ID        uint
	ExpiresAt time.Time
}

// 业务错误。
var (
	ErrInvalid         = errors.New("验证码不正确")
	ErrExpired         = errors.New("验证码已过期，请重新获取")
	ErrTooManyAttempts = errors.New("验证码尝试次数过多，请重新获取")
	ErrTooManyRequests = errors.New("请求过于频繁，请稍后再试")
	ErrSenderMissing   = errors.New("未配置验证码发送通道")
	ErrInvalidScene    = errors.New("验证码场景不合法")
	ErrInvalidTarget   = errors.New("验证码接收目标不合法")
)

// CreateImage 生成图形验证码并返回 PNG。
func CreateImage(db *gorm.DB, opts Options, scene, ip string) (ImageChallenge, error) {
	opts = normalize(opts)
	scene, err := normalizeScene(scene)
	if err != nil {
		return ImageChallenge{}, err
	}
	if err := allow(db, scene, ip, opts.RateLimit); err != nil {
		return ImageChallenge{}, err
	}
	code, err := randomString(opts.ImageLength, codeAlphabet)
	if err != nil {
		return ImageChallenge{}, err
	}
	png, err := RenderPNG(code, opts.ImageWidth, opts.ImageHeight)
	if err != nil {
		return ImageChallenge{}, err
	}
	row, err := create(db, opts, KindImage, scene, "", ip, code)
	if err != nil {
		return ImageChallenge{}, err
	}
	return ImageChallenge{ID: row.ID, PNG: png, ExpiresAt: row.ExpiresAt}, nil
}

// CreateOTP 生成 OTP 并交给 Sender 发送；发送失败会删掉本次挑战。
func CreateOTP(db *gorm.DB, opts Options, scene, target, ip string) (OTPChallenge, error) {
	opts = normalize(opts)
	scene, err := normalizeScene(scene)
	if err != nil {
		return OTPChallenge{}, err
	}
	target = strings.TrimSpace(target)
	if target == "" || len([]rune(target)) > 120 {
		return OTPChallenge{}, ErrInvalidTarget
	}
	if opts.Sender == nil {
		return OTPChallenge{}, ErrSenderMissing
	}
	if err := allow(db, scene, ip, opts.RateLimit); err != nil {
		return OTPChallenge{}, err
	}
	var last Challenge
	err = db.Where("kind = ? AND scene = ? AND target = ?", KindOTP, scene, target).
		Order("id DESC").First(&last).Error
	if err == nil && time.Since(last.CreatedAt) < opts.OTPCooldown {
		return OTPChallenge{}, ErrTooManyRequests
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return OTPChallenge{}, err
	}
	// 同一 scene + target 只保留最新一条有效码：重发后旧码立即失效。
	if err := db.Model(&Challenge{}).
		Where("kind = ? AND scene = ? AND target = ? AND used_at IS NULL", KindOTP, scene, target).
		Update("used_at", time.Now()).Error; err != nil {
		return OTPChallenge{}, err
	}
	code, err := randomString(opts.OTPLength, otpAlphabet)
	if err != nil {
		return OTPChallenge{}, err
	}
	row, err := create(db, opts, KindOTP, scene, target, ip, code)
	if err != nil {
		return OTPChallenge{}, err
	}
	if err := opts.Sender.Send(context.Background(), target, code, scene); err != nil {
		db.Delete(&Challenge{}, row.ID)
		return OTPChallenge{}, fmt.Errorf("验证码发送失败: %w", err)
	}
	return OTPChallenge{ID: row.ID, ExpiresAt: row.ExpiresAt}, nil
}

func create(db *gorm.DB, opts Options, kind, scene, target, ip, code string) (Challenge, error) {
	salt, err := randomString(16, "0123456789abcdef")
	if err != nil {
		return Challenge{}, err
	}
	row := Challenge{
		Kind: kind, Scene: scene, Target: target, IP: ip,
		CodeHash: hashCode(salt, code), Salt: salt,
		MaxAttempts: opts.MaxAttempts,
		ExpiresAt:   time.Now().Add(opts.TTL),
	}
	if err := db.Create(&row).Error; err != nil {
		return Challenge{}, err
	}
	return row, nil
}

// Verify 校验图形验证码（按挑战 ID）。
func Verify(db *gorm.DB, id uint, input string) error {
	if id == 0 {
		return ErrInvalid
	}
	var row Challenge
	if err := db.First(&row, id).Error; err != nil {
		return ErrInvalid
	}
	// 挑战 ID 是客户端可传的，必须核对类型：OTP 挑战不能被当作图形码通过，
	// 否则攻击者给自己发一条 OTP 就能拿它的 ID 过任意图形码校验。
	if row.Kind != KindImage {
		return ErrInvalid
	}
	return verifyRow(db, &row, input)
}

// VerifyOTP 校验某 scene + target 最近一次未使用的 OTP。
func VerifyOTP(db *gorm.DB, scene, target, input string) error {
	scene, err := normalizeScene(scene)
	if err != nil {
		return err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return ErrInvalidTarget
	}
	var row Challenge
	err = db.Where("kind = ? AND scene = ? AND target = ? AND used_at IS NULL",
		KindOTP, scene, target).
		Order("id DESC").First(&row).Error
	if err != nil {
		return ErrInvalid
	}
	return verifyRow(db, &row, input)
}

func verifyRow(db *gorm.DB, row *Challenge, input string) error {
	if row.UsedAt != nil {
		return ErrInvalid
	}
	now := time.Now()
	if !row.ExpiresAt.After(now) {
		return ErrExpired
	}
	if row.Attempts >= row.MaxAttempts {
		return ErrTooManyAttempts
	}
	code := strings.ToUpper(strings.TrimSpace(input))
	if code == "" {
		return ErrInvalid
	}
	if subtle.ConstantTimeCompare([]byte(hashCode(row.Salt, code)), []byte(row.CodeHash)) != 1 {
		res := db.Model(&Challenge{}).Where("id = ? AND used_at IS NULL", row.ID).
			UpdateColumn("attempts", gorm.Expr("attempts + 1"))
		if res.Error != nil {
			return res.Error
		}
		if row.Attempts+1 >= row.MaxAttempts {
			return ErrTooManyAttempts
		}
		return ErrInvalid
	}
	res := db.Model(&Challenge{}).Where("id = ? AND used_at IS NULL", row.ID).Update("used_at", now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrInvalid
	}
	return nil
}

// Cleanup 删除过期或已使用超过 24 小时的挑战，返回删除条数。
func Cleanup(db *gorm.DB) int64 {
	cutoff := time.Now().Add(-cleanupRetention)
	res := db.Where("expires_at < ? OR (used_at IS NOT NULL AND used_at < ?)", cutoff, cutoff).
		Delete(&Challenge{})
	return res.RowsAffected
}

// RegisterCleanupJob 注册每日清理任务；应用启动时调用一次。
func RegisterCleanupJob(db *gorm.DB) {
	scheduler.Register(scheduler.Job{
		Name:  "captcha_cleanup",
		Daily: "04:20",
		Run:   func() { Cleanup(db) },
	})
}

func allow(db *gorm.DB, scene, ip string, limit int) error {
	var count int64
	if err := db.Model(&Challenge{}).
		Where("scene = ? AND ip = ? AND created_at > ?", scene, ip, time.Now().Add(-time.Minute)).
		Count(&count).Error; err != nil {
		return err
	}
	if count >= int64(limit) {
		return ErrTooManyRequests
	}
	return nil
}

func normalizeScene(scene string) (string, error) {
	scene = strings.ToLower(strings.TrimSpace(scene))
	if !scenePattern.MatchString(scene) {
		return "", ErrInvalidScene
	}
	return scene, nil
}

func randomString(length int, alphabet string) (string, error) {
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成验证码失败: %w", err)
	}
	out := make([]byte, length)
	for i, value := range buf {
		out[i] = alphabet[int(value)%len(alphabet)]
	}
	return string(out), nil
}

func hashCode(salt, code string) string {
	sum := sha256.Sum256([]byte(salt + ":" + code))
	return hex.EncodeToString(sum[:])
}

func init() {
	database.RegisterModels(&Challenge{})
	model.Register(model.Spec{Table: "captcha_challenges", Owner: "captcha", Bundle: model.BundleAdvisory,
		Comment: "图形验证码与 OTP 挑战"})
}
