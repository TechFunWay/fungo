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
	"net/mail"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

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
	defaultSendTimeout = 30 * time.Second
)

var (
	scenePattern       = regexp.MustCompile(scenePatternString)
	phoneTargetPattern = regexp.MustCompile(`^\+?[0-9]{5,20}$`)
	otpCreateLocks     [64]sync.Mutex
)

// otpTargetMutex 把并发创建按 scene+target 条带化串行化：同一目标的冷却
// 判断与发送互斥，不同目标不被一次慢 SMTP 发送整体阻塞。
func otpTargetMutex(scene, target string) *sync.Mutex {
	var hash uint32 = 2166136261
	for _, value := range []byte(scene + "\x00" + target) {
		hash ^= uint32(value)
		hash *= 16777619
	}
	return &otpCreateLocks[int(hash)%len(otpCreateLocks)]
}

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
	// AllowedScenes 是允许调用的业务场景白名单（小写字母开头，长度 2-32）。
	// 出于安全默认拒绝所有场景：调用方必须显式列出自己使用的 scene，
	// 否则公开验证码接口可被任意 scene 轮换绕过限频与冷却。
	AllowedScenes []string
	Sender        Sender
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
	if !opts.sceneAllowed(scene) {
		return ImageChallenge{}, ErrInvalidScene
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
// CreateOTP 生成并发送 OTP。保留旧签名兼容既有调用；内部给发送过程一个默认超时。
func CreateOTP(db *gorm.DB, opts Options, scene, target, ip string) (OTPChallenge, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSendTimeout)
	defer cancel()
	return CreateOTPContext(ctx, db, opts, scene, target, ip)
}

// CreateOTPContext 同 CreateOTP，但把调用方上下文传给 Sender，并保证失败时
// 不破坏此前仍有效的 OTP、不留下半成品挑战行。
func CreateOTPContext(ctx context.Context, db *gorm.DB, opts Options, scene, target, ip string) (OTPChallenge, error) {
	opts = normalize(opts)
	scene, err := normalizeScene(scene)
	if err != nil {
		return OTPChallenge{}, err
	}
	if !opts.sceneAllowed(scene) {
		return OTPChallenge{}, ErrInvalidScene
	}
	target = strings.TrimSpace(target)
	if !validOTPTarget(target) {
		return OTPChallenge{}, ErrInvalidTarget
	}
	if opts.Sender == nil {
		return OTPChallenge{}, ErrSenderMissing
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OTPChallenge{}, fmt.Errorf("验证码发送失败: %w", err)
	}
	// 单进程按目标串行化冷却判断与发送，避免并发请求同时通过冷却。
	mu := otpTargetMutex(scene, target)
	mu.Lock()
	defer mu.Unlock()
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
	code, err := randomString(opts.OTPLength, otpAlphabet)
	if err != nil {
		return OTPChallenge{}, err
	}
	// 先发送；发送失败不改动任何既有挑战，旧码继续有效。
	if err := sendOTP(ctx, opts, target, code, scene); err != nil {
		return OTPChallenge{}, fmt.Errorf("验证码发送失败: %w", err)
	}
	var row Challenge
	if err := db.Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		// 同一 scene + target 只保留最新一条有效码；与插入新行同一事务，失败会回滚。
		if err := tx.Model(&Challenge{}).
			Where("kind = ? AND scene = ? AND target = ? AND used_at IS NULL", KindOTP, scene, target).
			Update("used_at", now).Error; err != nil {
			return err
		}
		created, err := create(tx, opts, KindOTP, scene, target, ip, code)
		if err != nil {
			return err
		}
		row = created
		return nil
	}); err != nil {
		return OTPChallenge{}, err
	}
	return OTPChallenge{ID: row.ID, ExpiresAt: row.ExpiresAt}, nil
}

func sendOTP(ctx context.Context, opts Options, target, code, scene string) error {
	if sender, ok := opts.Sender.(TTLSender); ok {
		return sender.SendWithTTL(ctx, target, code, scene, opts.TTL)
	}
	return opts.Sender.Send(ctx, target, code, scene)
}

// TTLSender 是 Sender 的可选扩展：需要把有效期写进文案的通道可额外实现它，
// 未实现时 CreateOTP 仍走原有 Sender.Send 以保持兼容。
type TTLSender interface {
	SendWithTTL(ctx context.Context, target, code, scene string, ttl time.Duration) error
}

func (o Options) sceneAllowed(scene string) bool {
	for _, allowed := range o.AllowedScenes {
		normalized, err := normalizeScene(allowed)
		if err == nil && normalized == scene {
			return true
		}
	}
	return false
}

// validOTPTarget 做基础格式校验：邮箱地址（不允许显示名/空白）或 5-20 位手机号，
// 并拒绝控制字符/空白，避免向任意目标发信或头部注入。
func validOTPTarget(target string) bool {
	if target == "" || utf8.RuneCountInString(target) > 120 {
		return false
	}
	for _, r := range target {
		if r <= 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	if phoneTargetPattern.MatchString(target) {
		return true
	}
	addr, err := mail.ParseAddress(target)
	return err == nil && addr.Address == target && strings.Contains(target, "@")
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
		res := db.Model(&Challenge{}).Where("id = ? AND used_at IS NULL AND attempts < ?", row.ID, row.MaxAttempts).
			UpdateColumn("attempts", gorm.Expr("attempts + 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var current Challenge
			if err := db.First(&current, row.ID).Error; err != nil {
				return ErrInvalid
			}
			if current.UsedAt != nil {
				return ErrInvalid
			}
			if current.Attempts >= current.MaxAttempts {
				return ErrTooManyAttempts
			}
			return ErrInvalid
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
