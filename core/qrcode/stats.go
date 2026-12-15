package qrcode

import (
	"strconv"

	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// setupAdminRoutes 挂管理端统计与导出出口。鉴权由 core/server 的 adminGroup 负责
// （RequireAuth + RequireAdmin），包内不再自己判角色。
//
// 这是范本要教的第二件事：**要外流的统计一律走显式视图结构体**，不 response.Success(rows)。
// QRCodeStat.Content 上的 json:"-" 只是兜底，真正的边界是这个视图里
// 根本没有一列装得下原文——哪怕管理员打开了原文留存。
func setupAdminRoutes(admin *gin.RouterGroup, db *gorm.DB) {
	admin.GET("/qrcode/admin/stats", HandleStats(db))
	admin.GET("/qrcode/admin/stats/export", HandleStatsExport(db))
}

// StatView 是一条统计的安全外流形状。
type StatView struct {
	ID           uint   `json:"id"`
	Fingerprint  string `json:"fingerprint"`
	ContentBytes int    `json:"content_bytes"`
	Size         int    `json:"size"`
	// HasContent 只报告「这一行有没有留原文」，让管理员能核对留存开关的实际效果，
	// 但不交出原文本身。
	HasContent bool   `json:"has_content"`
	CreatedAt  string `json:"created_at"`
}

func toStatViews(rows []QRCodeStat) []StatView {
	views := make([]StatView, 0, len(rows))
	for _, r := range rows {
		views = append(views, StatView{
			ID:           r.ID,
			Fingerprint:  r.Fingerprint,
			ContentBytes: r.ContentBytes,
			Size:         r.Size,
			HasContent:   r.Content != "",
			CreatedAt:    r.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
	return views
}

// statsAggregate 是几条聚合数字。全部走 SQL 聚合，不把行捞进内存。
type statsAggregate struct {
	Total            int64 `gorm:"column:total"`
	DistinctContents int64 `gorm:"column:distinct_contents"`
	RowsWithContent  int64 `gorm:"column:rows_with_content"`
	AvgContentBytes  int64 `gorm:"column:avg_content_bytes"`
	MaxContentBytes  int   `gorm:"column:max_content_bytes"`
}

func loadStatsAggregate(db *gorm.DB) (statsAggregate, error) {
	var agg statsAggregate
	driver := ""
	if db.Dialector != nil {
		driver = db.Dialector.Name()
	}
	err := db.Model(&QRCodeStat{}).Select(
		"count(*) AS total",
		"count(distinct nullif(fingerprint, '')) AS distinct_contents",
		"sum(case when content <> '' then 1 else 0 end) AS rows_with_content",
		avgContentBytesExpr(driver),
		"coalesce(max(content_bytes), 0) AS max_content_bytes",
	).Scan(&agg).Error
	return agg, err
}

// avgContentBytesExpr 给平均值取整：MySQL 8 的 CAST 不接受 INTEGER 目标类型
// （必须 SIGNED/DECIMAL），SQLite/PostgreSQL 用 INTEGER。
func avgContentBytesExpr(driver string) string {
	if driver == "mysql" {
		return "cast(round(coalesce(avg(content_bytes), 0)) as signed) AS avg_content_bytes"
	}
	return "cast(round(coalesce(avg(content_bytes), 0)) as integer) AS avg_content_bytes"
}

// HandleStats 分页返回统计明细 + 口径摘要。pageSize 由 utils.NormalizePage 压到
// utils.MaxPageSize 以内，非法值回默认，绝不因为一个坏参数把整张表拖出来。
func HandleStats(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if db == nil {
			response.ErrorInternal(c, "统计存储不可用")
			return
		}
		page, pageSize := statsPaging(c)

		agg, err := loadStatsAggregate(db)
		if err != nil {
			// 只读聚合，报错不含用户数据；记下来方便排查，响应仍回固定文案。
			logger.Error("qrcode: 聚合二维码统计失败: %v", err)
			response.ErrorInternal(c, "获取二维码统计失败")
			return
		}
		var rows []QRCodeStat
		if err := db.Order("id DESC").Offset(utils.Offset(page, pageSize)).Limit(pageSize).
			Find(&rows).Error; err != nil {
			logger.Error("qrcode: 读取二维码统计失败: %v", err)
			response.ErrorInternal(c, "获取二维码统计失败")
			return
		}

		policy := Policy(db)
		response.Success(c, gin.H{
			"items":                  toStatViews(rows),
			"total":                  agg.Total,
			"page":                   page,
			"page_size":              pageSize,
			"distinct_contents":      agg.DistinctContents,
			"rows_with_content":      agg.RowsWithContent,
			"avg_content_bytes":      agg.AvgContentBytes,
			"max_content_bytes":      agg.MaxContentBytes,
			"retain_content":         policy.RetainPlaintext,
			"stat_retention_days":    policy.StatRetentionDays,
			"content_retention_days": policy.ContentRetentionDays,
		})
	}
}

// HandleStatsExport 导出最近若干条统计。列里没有原文，只有指纹与数字；
// 单元格走 utils.WriteCSVCells，公式注入与 CSV 注入由它统一挡。
func HandleStatsExport(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if db == nil {
			response.ErrorInternal(c, "统计存储不可用")
			return
		}
		var rows []QRCodeStat
		if err := db.Order("id DESC").Limit(exportLimit).Find(&rows).Error; err != nil {
			logger.Error("qrcode: 读取二维码统计失败: %v", err)
			response.ErrorInternal(c, "导出二维码统计失败")
			return
		}

		out := make([][]utils.CSVCell, 0, len(rows)+1)
		out = append(out, []utils.CSVCell{
			{Value: "id"},
			{Value: "fingerprint"},
			{Value: "content_bytes"},
			{Value: "size"},
			{Value: "has_content"},
			{Value: "created_at"},
		})
		for _, v := range toStatViews(rows) {
			out = append(out, []utils.CSVCell{
				{Value: strconv.FormatUint(uint64(v.ID), 10), Numeric: true},
				{Value: v.Fingerprint},
				{Value: strconv.Itoa(v.ContentBytes), Numeric: true},
				{Value: strconv.Itoa(v.Size), Numeric: true},
				{Value: strconv.FormatBool(v.HasContent)},
				{Value: v.CreatedAt},
			})
		}
		utils.WriteCSVCells(c, utils.ExportFilename("qrcode-stats", "csv"), out)
	}
}

// statsPaging 与底座所有列表端点同一套分页口径。
func statsPaging(c *gin.Context) (int, int) {
	return utils.NormalizePage(
		utils.Atoi(c.Query("page"), 1),
		utils.Atoi(c.Query("pageSize"), utils.DefaultPageSize),
	)
}

// exportLimit 与 audit 导出口径一致：最多一万行，防把整库拖成一次超大响应。
const exportLimit = 10000
