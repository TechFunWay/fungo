// Package review 是通用审核状态机：提交 → 待审核 → 通过/驳回/撤回。
//
// 它只负责状态流转与落库，不提供 HTTP 路由：谁能审核由业务决定
// （台账管理员、班组长、空间管理员……），业务在权限校验通过后调 Decide。
//
//	if _, err := review.Submit(db, uid, spaceID, "rental", "contract", id, "请审核"); err != nil { ... }
//	if _, err := review.Decide(db, reviewerID, itemID, true, ""); err != nil { ... }
package review

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/model"

	"gorm.io/gorm"
)

// 审核状态。
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
	StatusCanceled = "canceled"
)

// Item 是一条审核记录。
type Item struct {
	ID           uint       `gorm:"primarykey" json:"id"`
	SpaceID      uint       `gorm:"index" json:"space_id"`
	Module       string     `gorm:"size:40;not null;index" json:"module"`
	ResourceType string     `gorm:"size:60;not null;index" json:"resource_type"`
	ResourceID   uint       `gorm:"not null;index" json:"resource_id"`
	Status       string     `gorm:"size:20;not null;index" json:"status"`
	SubmittedBy  uint       `gorm:"index;not null" json:"submitted_by"`
	ReviewedBy   uint       `gorm:"index" json:"reviewed_by"`
	Note         string     `gorm:"type:text" json:"note"`
	Reason       string     `gorm:"type:text" json:"reason"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// TableName 固定表名；Item 直接落库会被 GORM 推导成 items。
func (Item) TableName() string { return "review_items" }

// ErrInvalidTransition 表示当前状态不允许这次流转。
var ErrInvalidTransition = errors.New("当前审核状态不允许该操作")

// Filter 是列表查询条件。
type Filter struct {
	SpaceID      uint
	Module       string
	ResourceType string
	ResourceID   uint
	Status       string
	SubmittedBy  uint
	Limit        int
}

// Submit 提交一条待审核记录；同一资源已有待审核记录时拒绝重复提交。
func Submit(db *gorm.DB, submitterID, spaceID uint, module, resourceType string, resourceID uint, note string) (*Item, error) {
	if submitterID == 0 {
		return nil, fmt.Errorf("提交人不能为空")
	}
	module = strings.TrimSpace(module)
	resourceType = strings.TrimSpace(resourceType)
	if module == "" || len(module) > 40 {
		return nil, fmt.Errorf("模块不能为空且不超过 40 字")
	}
	if resourceType == "" || len(resourceType) > 60 {
		return nil, fmt.Errorf("资源类型不能为空且不超过 60 字")
	}
	if resourceID == 0 {
		return nil, fmt.Errorf("资源 ID 不能为空")
	}
	var pending int64
	if err := db.Model(&Item{}).
		Where(map[string]interface{}{
			"module": module, "resource_type": resourceType,
			"resource_id": resourceID, "status": StatusPending,
		}).Count(&pending).Error; err != nil {
		return nil, err
	}
	if pending > 0 {
		return nil, fmt.Errorf("该资源已有待审核记录")
	}
	row := &Item{
		SpaceID: spaceID, Module: module, ResourceType: resourceType, ResourceID: resourceID,
		Status: StatusPending, SubmittedBy: submitterID, Note: strings.TrimSpace(note),
	}
	if err := db.Create(row).Error; err != nil {
		return nil, fmt.Errorf("提交审核失败: %w", err)
	}
	return row, nil
}

// Decide 审核通过或驳回；驳回必须写原因。只有 pending 能流转。
func Decide(db *gorm.DB, reviewerID, itemID uint, approve bool, reason string) (*Item, error) {
	if reviewerID == 0 {
		return nil, fmt.Errorf("审核人不能为空")
	}
	reason = strings.TrimSpace(reason)
	if !approve && reason == "" {
		return nil, fmt.Errorf("驳回必须填写原因")
	}
	status := StatusApproved
	if !approve {
		status = StatusRejected
	}
	now := time.Now()
	res := db.Model(&Item{}).
		Where("id = ? AND status = ?", itemID, StatusPending).
		Updates(map[string]interface{}{
			"status": status, "reviewed_by": reviewerID,
			"reason": reason, "decided_at": now,
		})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		var item Item
		if err := db.First(&item, itemID).Error; err != nil {
			return nil, err
		}
		return nil, ErrInvalidTransition
	}
	return Get(db, itemID)
}

// Cancel 提交人撤回自己待审核的记录。
func Cancel(db *gorm.DB, submitterID, itemID uint) (*Item, error) {
	now := time.Now()
	res := db.Model(&Item{}).
		Where("id = ? AND submitted_by = ? AND status = ?", itemID, submitterID, StatusPending).
		Updates(map[string]interface{}{"status": StatusCanceled, "decided_at": now})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		var item Item
		if err := db.First(&item, itemID).Error; err != nil {
			return nil, err
		}
		return nil, ErrInvalidTransition
	}
	return Get(db, itemID)
}

// Get 按 ID 取审核记录。
func Get(db *gorm.DB, id uint) (*Item, error) {
	var item Item
	if err := db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// List 按条件列出审核记录。
func List(db *gorm.DB, filter Filter) ([]Item, error) {
	q := db.Model(&Item{})
	if filter.SpaceID != 0 {
		q = q.Where("space_id = ?", filter.SpaceID)
	}
	if filter.Module != "" {
		q = q.Where("module = ?", filter.Module)
	}
	if filter.ResourceType != "" {
		q = q.Where("resource_type = ?", filter.ResourceType)
	}
	if filter.ResourceID != 0 {
		q = q.Where("resource_id = ?", filter.ResourceID)
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if filter.SubmittedBy != 0 {
		q = q.Where("submitted_by = ?", filter.SubmittedBy)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var rows []Item
	err := q.Order("id DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

func init() {
	database.RegisterModels(&Item{})
	model.Register(model.Spec{Table: "review_items", Owner: "review", Bundle: model.BundleAdvisory, Comment: "通用审核记录"})
}
