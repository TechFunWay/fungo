// Package share 是公开分享令牌内核件：给「免登录只读页面 / 公开表单 / 租客门户」
// 这类场景发一次性或限次令牌，库里只存哈希，明文只在创建时返回一次。
//
// 业务侧：
//
//	plain, token, err := share.Create(db, userID, "collect", collectionID, "view",
//	    share.CreateOptions{ExpiresIn: 30*24*time.Hour, MaxUses: 0})
//	// 把 plain 拼进分享链接；公开页处理时：
//	grant, err := share.Resolve(db, plain)
//	if err == nil && grant.ResourceType == "collect" && grant.ResourceID == collectionID { ... }
//
// Resolve 会原子递增使用次数；过期、撤销、超次一律返回错误。
package share

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/scheduler"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Token 是一条分享令牌记录。库中只有 TokenHash，明文不落盘。
type Token struct {
	ID           uint       `gorm:"primarykey" json:"id"`
	UserID       uint       `gorm:"index;not null" json:"user_id"`
	SpaceID      uint       `gorm:"index" json:"space_id"`
	ResourceType string     `gorm:"size:60;not null;index" json:"resource_type"`
	ResourceID   uint       `gorm:"index;not null" json:"resource_id"`
	Scope        string     `gorm:"size:60;not null" json:"scope"`
	TokenHash    string     `gorm:"size:64;not null;uniqueIndex" json:"-"`
	ExpiresAt    *time.Time `gorm:"index" json:"expires_at,omitempty"`
	RevokedAt    *time.Time `gorm:"index" json:"revoked_at,omitempty"`
	MaxUses      int        `json:"max_uses"`
	UsedCount    int        `json:"used_count"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// TableName 固定表名；Token 直接落库会被 GORM 推导成 tokens。
func (Token) TableName() string { return "share_tokens" }

// Grant 是校验通过后的授权信息。
type Grant struct {
	TokenID      uint
	UserID       uint
	SpaceID      uint
	ResourceType string
	ResourceID   uint
	Scope        string
}

// CreateOptions 控制令牌有效期与次数。
type CreateOptions struct {
	SpaceID   uint
	ExpiresIn time.Duration // 0 表示永不过期
	MaxUses   int           // 0 表示不限次数
}

// ErrInvalidToken 统一表示令牌不可用（不存在/过期/撤销/超次），
// 不向调用方区分原因，避免公开页面泄露令牌状态。
var ErrInvalidToken = errors.New("分享链接无效或已过期")

// 资源归属校验错误。
var (
	// ErrResourceAuthorizerMissing 表示该资源类型没有登记归属校验，HTTP 创建接口一律拒绝。
	ErrResourceAuthorizerMissing = errors.New("该资源类型未注册分享归属校验")
	// ErrResourceForbidden 表示当前用户无权为该资源创建分享令牌。
	ErrResourceForbidden = errors.New("无权为该资源创建分享令牌")
)

// ResourceAuthorizer 校验 resourceID 是否属于 ownerID；返回 nil 表示允许创建分享。
// 业务模块在 init() 里按自己的资源类型登记。
type ResourceAuthorizer func(db *gorm.DB, ownerID, resourceID uint) error

var (
	authorizerMu        sync.RWMutex
	resourceAuthorizers = map[string]ResourceAuthorizer{}
)

// RegisterResourceAuthorizer 登记某类资源的归属校验函数。
// HTTP 创建接口在处理请求前强制调用已登记的校验；未登记的类型失败关闭。
func RegisterResourceAuthorizer(resourceType string, fn ResourceAuthorizer) {
	resourceType = strings.TrimSpace(resourceType)
	if resourceType == "" {
		panic("share.RegisterResourceAuthorizer: resourceType 不能为空")
	}
	if fn == nil {
		panic("share.RegisterResourceAuthorizer: authorizer 不能为空")
	}
	authorizerMu.Lock()
	defer authorizerMu.Unlock()
	if _, exists := resourceAuthorizers[resourceType]; exists {
		panic("share.RegisterResourceAuthorizer: 资源类型重复登记 " + resourceType)
	}
	resourceAuthorizers[resourceType] = fn
}

func authorizeResource(db *gorm.DB, ownerID uint, resourceType string, resourceID uint) error {
	authorizerMu.RLock()
	fn, ok := resourceAuthorizers[resourceType]
	authorizerMu.RUnlock()
	if !ok {
		return fmt.Errorf("%w：%s", ErrResourceAuthorizerMissing, resourceType)
	}
	if err := fn(db, ownerID, resourceID); err != nil {
		return fmt.Errorf("%w：%v", ErrResourceForbidden, err)
	}
	return nil
}

// Create 生成令牌并落库，返回明文与记录；明文只在这里出现一次。
func Create(db *gorm.DB, ownerID uint, resourceType string, resourceID uint, scope string, opts CreateOptions) (string, *Token, error) {
	resourceType = strings.TrimSpace(resourceType)
	scope = strings.TrimSpace(scope)
	if ownerID == 0 {
		return "", nil, fmt.Errorf("令牌所属用户不能为空")
	}
	if resourceType == "" || len(resourceType) > 60 {
		return "", nil, fmt.Errorf("资源类型不能为空且不超过 60 字")
	}
	if resourceID == 0 {
		return "", nil, fmt.Errorf("资源 ID 不能为空")
	}
	if scope == "" || len(scope) > 60 {
		return "", nil, fmt.Errorf("权限范围不能为空且不超过 60 字")
	}
	if opts.MaxUses < 0 {
		return "", nil, fmt.Errorf("使用次数不能为负")
	}
	if opts.ExpiresIn < 0 {
		return "", nil, fmt.Errorf("有效期不能为负")
	}
	plain, hash, err := newToken()
	if err != nil {
		return "", nil, err
	}
	row := &Token{
		UserID: ownerID, SpaceID: opts.SpaceID,
		ResourceType: resourceType, ResourceID: resourceID, Scope: scope,
		TokenHash: hash, MaxUses: opts.MaxUses,
	}
	if opts.ExpiresIn > 0 {
		expires := time.Now().Add(opts.ExpiresIn)
		row.ExpiresAt = &expires
	}
	if err := db.Create(row).Error; err != nil {
		return "", nil, fmt.Errorf("保存分享令牌失败: %w", err)
	}
	return plain, row, nil
}

// Resolve 校验明文令牌并原子占用一次使用次数。
func Resolve(db *gorm.DB, plain string) (*Grant, error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return nil, ErrInvalidToken
	}
	hash := hashToken(plain)
	var row Token
	if err := db.Where("token_hash = ?", hash).First(&row).Error; err != nil {
		return nil, ErrInvalidToken
	}
	now := time.Now()
	if row.RevokedAt != nil {
		return nil, ErrInvalidToken
	}
	if row.ExpiresAt != nil && !row.ExpiresAt.After(now) {
		return nil, ErrInvalidToken
	}
	if row.MaxUses > 0 && row.UsedCount >= row.MaxUses {
		return nil, ErrInvalidToken
	}
	// 原子递增：并发下按当前 used_count/max_uses 判断，不依赖先读到的旧值。
	query := db.Model(&Token{}).
		Where("id = ? AND revoked_at IS NULL", row.ID).
		Where("expires_at IS NULL OR expires_at > ?", now)
	if row.MaxUses > 0 {
		query = query.Where("used_count < ?", row.MaxUses)
	}
	res := query.Update("used_count", gorm.Expr("used_count + 1"))
	if res.Error != nil {
		return nil, ErrInvalidToken
	}
	if res.RowsAffected == 0 {
		return nil, ErrInvalidToken
	}
	return &Grant{
		TokenID: row.ID, UserID: row.UserID, SpaceID: row.SpaceID,
		ResourceType: row.ResourceType, ResourceID: row.ResourceID, Scope: row.Scope,
	}, nil
}

// Revoke 撤销当前用户自己的令牌。
func Revoke(db *gorm.DB, ownerID, tokenID uint) error {
	now := time.Now()
	res := db.Model(&Token{}).
		Where("id = ? AND user_id = ? AND revoked_at IS NULL", tokenID, ownerID).
		Update("revoked_at", now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// List 列出当前用户创建的令牌。
func List(db *gorm.DB, ownerID uint) ([]Token, error) {
	var rows []Token
	err := db.Where("user_id = ?", ownerID).Order("id DESC").Limit(200).Find(&rows).Error
	return rows, err
}

func newToken() (plain, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("生成分享令牌失败: %w", err)
	}
	plain = base64.RawURLEncoding.EncodeToString(raw)
	return plain, hashToken(plain), nil
}

func hashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// Cleanup 删除过期或撤销超过 30 天的令牌记录。
func Cleanup(db *gorm.DB) int {
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	var rows []Token
	if err := db.Where("(expires_at IS NOT NULL AND expires_at < ?) OR (revoked_at IS NOT NULL AND revoked_at < ?)", cutoff, cutoff).
		Limit(500).Find(&rows).Error; err != nil {
		logger.Error("share: 查询过期令牌失败: %v", err)
		return 0
	}
	if len(rows) == 0 {
		return 0
	}
	ids := make([]uint, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if err := db.Delete(&Token{}, ids).Error; err != nil {
		logger.Error("share: 删除过期令牌失败: %v", err)
		return 0
	}
	return len(ids)
}

func init() {
	database.RegisterModels(&Token{})
	model.Register(model.Spec{Table: "share_tokens", Owner: "share", Bundle: model.BundleAdvisory, Comment: "公开分享令牌"})
	feature.Register(feature.Feature{
		ID:   "share",
		Name: "公开分享",
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Auth, ctx.DB)
			scheduler.Register(scheduler.Job{
				Name:  "share_cleanup",
				Daily: "04:30",
				Run:   func() { Cleanup(ctx.DB) },
			})
		},
	})
}

// RegisterRoutes 提供令牌管理面：创建、列出、撤销；校验在业务公开接口里调 Resolve。
// 创建前会按资源类型调用 RegisterResourceAuthorizer 登记的归属校验，未登记的类型拒绝创建。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	auth.POST("/shares", handleCreate(db))
	auth.GET("/shares", handleList(db))
	auth.DELETE("/shares/:id", handleRevoke(db))
}

type createRequest struct {
	ResourceType string `json:"resource_type"`
	ResourceID   uint   `json:"resource_id"`
	Scope        string `json:"scope"`
	SpaceID      uint   `json:"space_id"`
	ExpiresHours int    `json:"expires_hours"`
	MaxUses      int    `json:"max_uses"`
}

func handleCreate(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req createRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		resourceType := strings.TrimSpace(req.ResourceType)
		if resourceType == "" || req.ResourceID == 0 || strings.TrimSpace(req.Scope) == "" {
			response.ErrorBadRequest(c, "resource_type、resource_id、scope 必填")
			return
		}
		var expires time.Duration
		if req.ExpiresHours < 0 {
			response.ErrorBadRequest(c, "有效期不能为负")
			return
		}
		const maxExpiresHours = int64(1<<63-1) / int64(time.Hour)
		if int64(req.ExpiresHours) > maxExpiresHours {
			response.ErrorBadRequest(c, "有效期过大")
			return
		}
		if req.ExpiresHours > 0 {
			expires = time.Duration(req.ExpiresHours) * time.Hour
		}
		uid := c.GetUint("userID")
		if err := authorizeResource(db, uid, resourceType, req.ResourceID); err != nil {
			if errors.Is(err, ErrResourceAuthorizerMissing) {
				response.ErrorForbidden(c, "该资源类型未配置分享校验，禁止创建")
			} else {
				response.ErrorForbidden(c, "无权为该资源创建分享令牌")
			}
			return
		}
		plain, row, err := Create(db, uid, resourceType, req.ResourceID, req.Scope,
			CreateOptions{SpaceID: req.SpaceID, ExpiresIn: expires, MaxUses: req.MaxUses})
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		response.Success(c, gin.H{"token": plain, "share": row})
	}
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := List(db, c.GetUint("userID"))
		if err != nil {
			response.ErrorInternal(c, "读取分享令牌失败")
			return
		}
		response.Success(c, rows)
	}
}

func handleRevoke(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的令牌 ID")
			return
		}
		if err := Revoke(db, c.GetUint("userID"), id); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.ErrorNotFound(c, "分享令牌不存在")
				return
			}
			response.ErrorInternal(c, "撤销分享令牌失败")
			return
		}
		response.Success(c, nil)
	}
}

func parseID(raw string) (uint, error) {
	id, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("invalid id")
	}
	return uint(id), nil
}
