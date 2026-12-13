// Package tag 是通用标签/分类件：标签按用户隔离，可挂到任意业务对象
// （账单、笔记、书签、收藏…），提供「给对象设置标签」「按标签反查对象」
// 「标签使用次数」三类最常被各应用重复实现的查询。
//
// 设计口径：
//   - 标签名大小写不敏感去重（Key 小写唯一，Name 保留第一次的写法）；
//   - 对象用 owner_type + owner_id 表示，与 core/refuri 的「模块:实体:ID」同源；
//   - 一个对象设置标签是**替换**语义，与前端标签选择器一致；
//   - 标签与关联都按 user_id 隔离，别人的标签既看不到也挂不上。
//
// 用法：
//
//	tags, err := tag.SetForOwner(db, userID, "bill", billID, []string{"餐饮", "报销"})
//	list, err := tag.TagsForOwner(db, userID, "bill", billID)
//	ids, err := tag.OwnersByTag(db, userID, tagID, "bill")
package tag

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	// MaxNameRunes 是单个标签显示名的最大长度。
	MaxNameRunes = 40
	// MaxPerOwner 是单个对象最多挂多少个标签。
	MaxPerOwner = 20
)

// Tag 是一个标签。Key 是小写归一化后的唯一键，Name 是展示名。
type Tag struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"not null;uniqueIndex:idx_tag_user_key" json:"user_id"`
	Key       string    `gorm:"size:60;not null;uniqueIndex:idx_tag_user_key" json:"-"`
	Name      string    `gorm:"size:40;not null" json:"name"`
	Color     string    `gorm:"size:16" json:"color,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 固定表名，避免与业务自己的 tags 表撞名。
func (Tag) TableName() string { return "tag_items" }

// Link 是标签与业务对象的关联。
type Link struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"not null;index:idx_tag_link_owner" json:"user_id"`
	TagID     uint      `gorm:"not null;uniqueIndex:idx_tag_link_unique" json:"tag_id"`
	OwnerType string    `gorm:"size:40;not null;uniqueIndex:idx_tag_link_unique;index:idx_tag_link_owner,priority:2" json:"owner_type"`
	OwnerID   uint      `gorm:"not null;uniqueIndex:idx_tag_link_unique;index:idx_tag_link_owner,priority:3" json:"owner_id"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 固定表名。
func (Link) TableName() string { return "tag_links" }

// TagCount 是标签 + 使用次数（标签管理页）。
type TagCount struct {
	Tag
	Count int64 `json:"count"`
}

// 业务错误。
var (
	ErrInvalidName  = errors.New("标签名不合法")
	ErrTooManyTags  = errors.New("标签数量超过上限")
	ErrTagNotFound  = errors.New("标签不存在")
	ErrInvalidOwner = errors.New("标签归属不合法")
)

// Ensure 确保一组标签存在（大小写不敏感去重），返回最终标签行。
func Ensure(db *gorm.DB, userID uint, names []string) ([]Tag, error) {
	if userID == 0 {
		return nil, fmt.Errorf("%w：用户不能为空", ErrInvalidName)
	}
	normalized, err := normalizeNames(names)
	if err != nil {
		return nil, err
	}
	out := make([]Tag, 0, len(normalized))
	for _, item := range normalized {
		var row Tag
		err := db.Where(map[string]interface{}{"user_id": userID, "key": item.key}).
			Attrs(Tag{Name: item.name}).FirstOrCreate(&row).Error
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// SetForOwner 用给定标签替换对象上的标签（空集合=清空），自动创建缺失标签。
func SetForOwner(db *gorm.DB, userID uint, ownerType string, ownerID uint, names []string) ([]Tag, error) {
	ownerType = strings.TrimSpace(ownerType)
	if ownerType == "" || ownerID == 0 {
		return nil, ErrInvalidOwner
	}
	return ensureAndLink(db, userID, ownerType, ownerID, names)
}

func ensureAndLink(db *gorm.DB, userID uint, ownerType string, ownerID uint, names []string) ([]Tag, error) {
	var tags []Tag
	err := db.Transaction(func(tx *gorm.DB) error {
		created, err := Ensure(tx, userID, names)
		if err != nil {
			return err
		}
		if err := tx.Where("user_id = ? AND owner_type = ? AND owner_id = ?", userID, ownerType, ownerID).
			Delete(&Link{}).Error; err != nil {
			return err
		}
		if len(created) == 0 {
			tags = created
			return nil
		}
		links := make([]Link, 0, len(created))
		for _, item := range created {
			links = append(links, Link{UserID: userID, TagID: item.ID, OwnerType: ownerType, OwnerID: ownerID})
		}
		if err := tx.Create(&links).Error; err != nil {
			return err
		}
		tags = created
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tags, nil
}

// TagsForOwner 返回对象上的标签（按标签 ID 升序）。
func TagsForOwner(db *gorm.DB, userID uint, ownerType string, ownerID uint) ([]Tag, error) {
	ownerType = strings.TrimSpace(ownerType)
	if ownerType == "" || ownerID == 0 {
		return nil, ErrInvalidOwner
	}
	var rows []Tag
	err := db.Table("tag_items").
		Joins("JOIN tag_links ON tag_links.tag_id = tag_items.id").
		Where("tag_links.user_id = ? AND tag_links.owner_type = ? AND tag_links.owner_id = ?", userID, ownerType, ownerID).
		Order("tag_items.id ASC").Find(&rows).Error
	return rows, err
}

// OwnersByTag 反查某标签下的对象 ID（指定 owner_type）。
func OwnersByTag(db *gorm.DB, userID, tagID uint, ownerType string) ([]uint, error) {
	ownerType = strings.TrimSpace(ownerType)
	if ownerType == "" || tagID == 0 {
		return nil, ErrInvalidOwner
	}
	if err := ensureOwned(db, userID, tagID); err != nil {
		return nil, err
	}
	var ids []uint
	err := db.Model(&Link{}).
		Where("user_id = ? AND tag_id = ? AND owner_type = ?", userID, tagID, ownerType).
		Order("owner_id ASC").Pluck("owner_id", &ids).Error
	return ids, err
}

// List 列出用户全部标签与使用次数。
func List(db *gorm.DB, userID uint) ([]TagCount, error) {
	var tags []Tag
	if err := db.Where(map[string]interface{}{"user_id": userID}).Order("id ASC").Find(&tags).Error; err != nil {
		return nil, err
	}
	var counts []struct {
		TagID uint
		Total int64
	}
	if err := db.Model(&Link{}).Select("tag_id, COUNT(*) AS total").
		Where("user_id = ?", userID).Group("tag_id").Scan(&counts).Error; err != nil {
		return nil, err
	}
	byTag := make(map[uint]int64, len(counts))
	for _, item := range counts {
		byTag[item.TagID] = item.Total
	}
	out := make([]TagCount, 0, len(tags))
	for _, item := range tags {
		out = append(out, TagCount{Tag: item, Count: byTag[item.ID]})
	}
	return out, nil
}

// Delete 删除一个标签及其全部关联。
func Delete(db *gorm.DB, userID, tagID uint) error {
	if err := ensureOwned(db, userID, tagID); err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ? AND tag_id = ?", userID, tagID).Delete(&Link{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ? AND user_id = ?", tagID, userID).Delete(&Tag{}).Error
	})
}

// SetColor 设置标签颜色（空串=清除）。
func SetColor(db *gorm.DB, userID, tagID uint, color string) (Tag, error) {
	if err := ensureOwned(db, userID, tagID); err != nil {
		return Tag{}, err
	}
	color = strings.TrimSpace(color)
	if len([]rune(color)) > 16 {
		return Tag{}, fmt.Errorf("%w：颜色值不超过 16 字", ErrInvalidName)
	}
	if err := db.Model(&Tag{}).Where("id = ? AND user_id = ?", tagID, userID).Update("color", color).Error; err != nil {
		return Tag{}, err
	}
	var row Tag
	if err := db.First(&row, tagID).Error; err != nil {
		return Tag{}, err
	}
	return row, nil
}

func ensureOwned(db *gorm.DB, userID, tagID uint) error {
	var count int64
	if err := db.Model(&Tag{}).Where("id = ? AND user_id = ?", tagID, userID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrTagNotFound
	}
	return nil
}

type normalizedName struct {
	key  string
	name string
}

// normalizeNames 去空白、去重（大小写不敏感）、限长限量。
func normalizeNames(names []string) ([]normalizedName, error) {
	seen := map[string]bool{}
	out := make([]normalizedName, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if len([]rune(name)) > MaxNameRunes {
			return nil, fmt.Errorf("%w：单个标签不超过 %d 字", ErrInvalidName, MaxNameRunes)
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, normalizedName{key: key, name: name})
	}
	if len(out) > MaxPerOwner {
		return nil, ErrTooManyTags
	}
	return out, nil
}

// RegisterRoutes 挂标签路由（认证组，按当前用户隔离）：
//
//	GET    /tags                  全部标签与使用次数
//	GET    /tags/owner            某对象的标签（owner_type & owner_id）
//	PUT    /tags/owner            替换某对象的标签（owner_type & owner_id & tags）
//	GET    /tags/owners           按标签反查对象 ID（tag_id & owner_type）
//	PUT    /tags/:id/color        设置标签颜色
//	DELETE /tags/:id              删除标签与关联
func RegisterRoutes(group *gin.RouterGroup, db *gorm.DB) {
	group.GET("/tags", handleList(db))
	group.GET("/tags/owner", handleGetOwner(db))
	group.PUT("/tags/owner", handleSetOwner(db))
	group.GET("/tags/owners", handleOwners(db))
	group.PUT("/tags/:id/color", handleSetColor(db))
	group.DELETE("/tags/:id", handleDelete(db))
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		rows, err := List(db, c.GetUint("userID"))
		if err != nil {
			response.ErrorInternal(c, "读取标签失败")
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

func handleGetOwner(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		ownerType, ownerID, ok := parseOwner(c)
		if !ok {
			return
		}
		rows, err := TagsForOwner(db, c.GetUint("userID"), ownerType, ownerID)
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

func handleSetOwner(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			OwnerType string   `json:"owner_type"`
			OwnerID   uint     `json:"owner_id"`
			Tags      []string `json:"tags"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		rows, err := SetForOwner(db, c.GetUint("userID"), req.OwnerType, req.OwnerID, req.Tags)
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

func handleOwners(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		tagID, err := parseID(c.Query("tag_id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的标签 ID")
			return
		}
		ids, err := OwnersByTag(db, c.GetUint("userID"), tagID, c.Query("owner_type"))
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, gin.H{"ids": ids})
	}
}

func handleSetColor(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		tagID, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的标签 ID")
			return
		}
		var req struct {
			Color string `json:"color"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		row, err := SetColor(db, c.GetUint("userID"), tagID, req.Color)
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, row)
	}
}

func handleDelete(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		tagID, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的标签 ID")
			return
		}
		if err := Delete(db, c.GetUint("userID"), tagID); err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, nil)
	}
}

func parseOwner(c *gin.Context) (string, uint, bool) {
	ownerType := strings.TrimSpace(c.Query("owner_type"))
	ownerID, err := parseID(c.Query("owner_id"))
	if err != nil || ownerType == "" {
		response.ErrorBadRequest(c, "owner_type 与 owner_id 必填")
		return "", 0, false
	}
	return ownerType, ownerID, true
}

func parseID(raw string) (uint, error) {
	id, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 32)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("invalid id")
	}
	return uint(id), nil
}

func writeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrTagNotFound):
		response.ErrorNotFound(c, err.Error())
	case errors.Is(err, ErrInvalidName), errors.Is(err, ErrTooManyTags), errors.Is(err, ErrInvalidOwner):
		response.ErrorBadRequest(c, err.Error())
	default:
		response.ErrorInternal(c, "操作标签失败")
	}
}

func init() {
	database.RegisterModels(&Tag{}, &Link{})
	model.Register(model.Spec{Table: "tag_items", Owner: "tag", Bundle: model.BundleAdvisory, Comment: "通用标签"})
	model.Register(model.Spec{Table: "tag_links", Owner: "tag", Bundle: model.BundleAdvisory, Comment: "标签与业务对象关联"})
}
