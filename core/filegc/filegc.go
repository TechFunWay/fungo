// Package filegc 是文件清理 outbox：业务删记录时把待删文件登记进来，后台到点再删。
//
// 为什么不直接 os.Remove：
//   - 业务删除通常在事务里，事务回滚后文件已经没了，数据与文件对不上；
//   - 「删掉旧附件再传新附件」有时是同一路径，立即删会误删刚写入的新文件；
//   - 删除失败（占用、权限）需要留下记录重试，不能静默丢。
//
// 业务侧：
//
//	filegc.Enqueue(db, "attachments/2026/12/a.pdf")
//	// 启动时注册定时任务（一处调用即可）：
//	filegc.RegisterJob(db, filegc.Options{Root: cfg.UploadDir})
//
// 与 core/trash 组合：回收站彻底删除时把附件路径登记进来，避免残留孤儿文件：
//
//	trash.Kind{..., AfterPurge: func(db *gorm.DB, id uint) error {
//	    return filegc.Enqueue(db, attachmentPaths...)
//	}}
//
// 纪律：Path 一律是**相对上传根目录**的路径，绝对路径与越界路径直接拒绝；
// 登记后默认等 1 小时才删，给「刚替换的文件」留缓冲。
package filegc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/scheduler"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	defaultGrace       = time.Hour
	defaultInterval    = 10 * time.Minute
	defaultMaxAttempts = 5
	defaultBatch       = 200
)

// Item 是一条待删文件记录。
type Item struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	Path      string    `gorm:"size:500;not null;uniqueIndex" json:"path"`
	Attempts  int       `gorm:"not null;default:0" json:"attempts"`
	LastError string    `gorm:"size:300" json:"last_error,omitempty"`
	NextAt    time.Time `gorm:"index;not null" json:"next_at"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 固定表名：不写会被推导成 file_gc_items 之外的复数形态。
func (Item) TableName() string { return "file_gc_items" }

// Options 控制清理行为。
type Options struct {
	// Root 是文件根目录（通常是上传目录），必填；Path 只允许相对它。
	Root string
	// Grace 是登记后至少等多久才删，默认 1 小时。
	Grace time.Duration
	// Interval 是定时任务间隔，默认 10 分钟。
	Interval time.Duration
	// MaxAttempts 是失败重试上限，超过后丢弃记录并记日志，默认 5。
	MaxAttempts int
	// Batch 是单轮处理条数，默认 200。
	Batch int
}

func normalize(opts Options) Options {
	if opts.Grace <= 0 {
		opts.Grace = defaultGrace
	}
	if opts.Interval <= 0 {
		opts.Interval = defaultInterval
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = defaultMaxAttempts
	}
	if opts.Batch <= 0 {
		opts.Batch = defaultBatch
	}
	opts.Root = strings.TrimSpace(opts.Root)
	return opts
}

// Enqueue 登记待删文件（按 Options 默认宽限期 1 小时后可删）。
func Enqueue(db *gorm.DB, paths ...string) error {
	return EnqueueAfter(db, defaultGrace, paths...)
}

// EnqueueAfter 登记待删文件，delay 后到点。空路径跳过；同路径重复登记只留一条。
func EnqueueAfter(db *gorm.DB, delay time.Duration, paths ...string) error {
	if delay <= 0 {
		delay = defaultGrace
	}
	next := time.Now().Add(delay)
	rows := make([]Item, 0, len(paths))
	for _, raw := range paths {
		path := strings.TrimSpace(raw)
		if path == "" {
			continue
		}
		rows = append(rows, Item{Path: path, NextAt: next})
	}
	if len(rows) == 0 {
		return nil
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 100).Error
}

// Pending 返回尚未处理的条数（诊断用）。
func Pending(db *gorm.DB) (int64, error) {
	var total int64
	err := db.Model(&Item{}).Count(&total).Error
	return total, err
}

// Process 处理一轮到点记录，返回删除成功与失败条数。
//
// 语义：文件不存在视为成功（目标已达成）；越界路径直接丢弃记录并记日志；
// 失败按 1、2、4、8… 分钟退避，超过 MaxAttempts 后丢弃记录并记日志。
func Process(db *gorm.DB, opts Options) (deleted, failed int64) {
	opts = normalize(opts)
	if opts.Root == "" {
		logger.Warn("filegc: 未配置 Root，跳过本轮清理")
		return 0, 0
	}
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		logger.Error("filegc: 解析根目录失败: %v", err)
		return 0, 0
	}
	var items []Item
	if err := db.Where("next_at <= ?", time.Now()).Order("id ASC").Limit(opts.Batch).Find(&items).Error; err != nil {
		logger.Error("filegc: 读取待删记录失败: %v", err)
		return 0, 0
	}
	for _, item := range items {
		full, pathErr := safeJoin(root, item.Path)
		if pathErr != nil {
			logger.Warn("filegc: 丢弃非法路径 %q（%v）", item.Path, pathErr)
			db.Delete(&Item{}, item.ID)
			failed++
			continue
		}
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			failed++
			attempts := item.Attempts + 1
			if attempts >= opts.MaxAttempts {
				logger.Error("filegc: %q 连续 %d 次删除失败，丢弃记录: %v", item.Path, attempts, err)
				db.Delete(&Item{}, item.ID)
				continue
			}
			next := time.Now().Add(backoff(attempts))
			logger.Warn("filegc: 删除 %q 失败（第 %d 次），%s 后重试: %v", item.Path, attempts, backoff(attempts), err)
			db.Model(&Item{}).Where("id = ?", item.ID).Updates(map[string]interface{}{
				"attempts":   attempts,
				"last_error": truncate(err.Error(), 300),
				"next_at":    next,
			})
			continue
		}
		if err := db.Delete(&Item{}, item.ID).Error; err != nil {
			logger.Error("filegc: 删除记录 #%d 失败: %v", item.ID, err)
			continue
		}
		deleted++
	}
	if deleted > 0 {
		logger.Info("filegc: 本轮清理 %d 个文件", deleted)
	}
	return deleted, failed
}

// RegisterJob 注册定时清理任务；应用启动时调用一次。
func RegisterJob(db *gorm.DB, opts Options) {
	opts = normalize(opts)
	if opts.Root == "" {
		logger.Warn("filegc: RegisterJob 没有 Root，任务不会真正删文件")
	}
	scheduler.Register(scheduler.Job{
		Name:     "file_gc",
		Interval: opts.Interval,
		Run:      func() { Process(db, opts) },
	})
}

// backoff 返回第 n 次失败后的等待时长：1、2、4、8… 分钟，封顶 1 小时。
func backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 6 {
		return time.Hour
	}
	return time.Duration(1<<uint(attempts-1)) * time.Minute
}

// safeJoin 把相对路径拼到根目录下，并拦住绝对路径与越界路径。
func safeJoin(root, raw string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" {
		return "", fmt.Errorf("空路径")
	}
	if filepath.IsAbs(path) {
		return "", fmt.Errorf("不允许绝对路径")
	}
	clean := filepath.Clean(path)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("路径越界")
	}
	full := filepath.Join(root, clean)
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return "", fmt.Errorf("路径越界")
	}
	return full, nil
}

// truncate 按字符截断，避免把中文错误信息切成半个字（库里会留下非法 UTF-8）。
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func init() {
	database.RegisterModels(&Item{})
	model.Register(model.Spec{Table: "file_gc_items", Owner: "filegc", Bundle: model.BundleAdvisory, Comment: "待删除文件清理队列"})
}
