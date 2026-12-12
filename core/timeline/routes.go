// routes.go 是时间线的 HTTP 只读面：GET /api/timeline。
//
// 空间守卫复用 core/space 的 SpaceScope（非成员统一 404「空间不存在」，
// 不暴露资源存在性；两层守卫顺序约定见 core/space/scope.go 注释），本包只加
// 一层「把 ?space_id= 查询参数搬进路由参数」的适配，不改 core/space 一行。
package timeline

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TechFunWay/appforge/core/response"
	"github.com/TechFunWay/appforge/core/space"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// 分页参数口径。
const (
	// DefaultLimit 是一次翻页的默认条数。
	DefaultLimit = 20
	// MaxLimit 是一次翻页的最大条数（挡住 ?limit=100000 把内存钉死）。
	MaxLimit = 100
)

// spaceRouteParam 与 core/space 的 SpaceScope 读取的路由参数名保持一致
// （那个常量没导出，这里以注释锚定耦合点：core/space 改名会破本适配层）。
const spaceRouteParam = "spaceId"

// RegisterRoutes 把时间线读口挂到调用方给定的（已登录）路由组。
//
// 调用时机：装配处建好 authGroup 之后（与 space.RegisterRoutes / notify.RegisterRoutes
// 并排），参照 core/server 里既有内核件的挂法。
//
// 路由形状（两条都可用，行为一致）：
//   - GET /api/timeline?space_id=1&kind=&module=&cursor=&limit=  （设计文档口径）
//   - GET /api/spaces/:spaceId/timeline?...                      （空间资源风格）
//
// 失败语义：非成员 / 空间不存在 / 没给 space_id → 404（不区分，不暴露存在性）；
// 开关关闭 → 404 + 业务码 1004；limit 非法、游标坏、过滤段不合法 → 400；读库故障 → 500。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	scoped := SpaceScopeFromQuery(db)
	auth.GET("/timeline", scoped, handleList(db))
	auth.GET("/spaces/:"+spaceRouteParam+"/timeline", scoped, handleList(db))
}

// SpaceScopeFromQuery 返回空间守卫：直接复用 core/space 的 SpaceScope。
// 路由上没有 :spaceId（/api/timeline?space_id= 形态）时，先把查询参数搬进
// c.Params 再交给 SpaceScope 判定——成员逻辑、404 口径完全归 core/space，
// 本适配只负责参数搬运，space_id 缺失时按「空间不存在」404（不透露任何信息）。
func SpaceScopeFromQuery(db *gorm.DB) gin.HandlerFunc {
	inner := space.SpaceScope(db)
	return func(c *gin.Context) {
		if c.Param(spaceRouteParam) == "" {
			raw := strings.TrimSpace(c.Query("space_id"))
			if raw == "" {
				response.ErrorNotFound(c, "空间不存在")
				c.Abort()
				return
			}
			c.Params = append(c.Params, gin.Param{Key: spaceRouteParam, Value: raw})
		}
		inner(c)
	}
}

// timelineItem 是一行时间线的对外视图：模型 json tag 已是接口契约
// （dedup_key 用 json:"-" 挡住，绝不外流），这里只补两个格式化字段。
type timelineItem struct {
	TimelineEvent
	// OccurredAtText 是 UTC 的 RFC3339 文本，前端免解析时区用；与 occurred_at 同值不同形。
	OccurredAtText string `json:"occurred_at_text"`
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 开关关闭：与「模块被停用」同一语义（设计 3.1），404 + 1004。
		if !Enabled(db) {
			response.Error(c, http.StatusNotFound, response.CodeModuleDisabled, "家庭时间线未启用，需要的话请到系统设置里开启")
			return
		}
		spaceID := space.SpaceID(c)
		if spaceID == 0 {
			// 守卫后仍拿不到空间 ID 属于装配问题，失败关闭。
			response.ErrorNotFound(c, "空间不存在")
			return
		}

		limit := DefaultLimit
		if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				response.ErrorBadRequest(c, "limit 必须是正整数")
				return
			}
			if n > MaxLimit {
				n = MaxLimit
			}
			limit = n
		}

		q := db.Where("space_id = ?", spaceID)
		if v := strings.TrimSpace(c.Query("kind")); v != "" {
			if !namePattern.MatchString(v) {
				response.ErrorBadRequest(c, "kind 过滤只允许小写字母/数字/下划线")
				return
			}
			q = q.Where("kind = ?", v)
		}
		if v := strings.TrimSpace(c.Query("module")); v != "" {
			if !namePattern.MatchString(v) {
				response.ErrorBadRequest(c, "module 过滤只允许小写字母/数字/下划线")
				return
			}
			q = q.Where("module = ?", v)
		}

		if raw := strings.TrimSpace(c.Query("cursor")); raw != "" {
			at, id, err := decodeCursor(raw)
			if err != nil {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			// 倒序翻页：取「比游标更旧」的条目。occurred_at 两侧都是 UTC RFC3339
			// 文本（写入侧已收敛），字典序即时间序；同刻条目用自增 id 断平。
			q = q.Where("occurred_at < ? OR (occurred_at = ? AND id < ?)", at, at, id)
		}

		var rows []TimelineEvent
		// 多取一条判断还有没有下一页，避免 COUNT(*) 全扫。
		if err := q.Order("occurred_at DESC, id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
			response.ErrorInternal(c, "读取时间线失败")
			return
		}
		hasMore := len(rows) > limit
		if hasMore {
			rows = rows[:limit]
		}
		items := make([]timelineItem, 0, len(rows))
		for _, r := range rows {
			items = append(items, timelineItem{
				TimelineEvent:  r,
				OccurredAtText: r.OccurredAt.UTC().Format(time.RFC3339),
			})
		}
		next := ""
		if hasMore && len(rows) > 0 {
			last := rows[len(rows)-1]
			next = encodeCursor(last.OccurredAt.UTC(), last.ID)
		}
		response.Success(c, gin.H{
			"items":       items,
			"next_cursor": next,
			"has_more":    hasMore,
			"limit":       limit,
		})
	}
}

// encodeCursor 把 (occurred_at, id) 编成 URL 安全游标：纳秒时间戳 + 冒号 + 主键，
// base64url（无填充）。不透明、不含业务语义，前端只管原样回传。
func encodeCursor(at time.Time, id uint) string {
	raw := fmt.Sprintf("%d:%d", at.UnixNano(), id)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeCursor 解析游标。失败返回错误文案（直接透出给 400，只含格式提示不含数据）。
// 返回的时间统一 UTC——与写入侧口径一致，字典序比较才可靠。
func decodeCursor(raw string) (time.Time, uint, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return time.Time{}, 0, errors.New("游标格式不正确")
	}
	parts := strings.SplitN(string(b), ":", 2)
	if len(parts) != 2 {
		return time.Time{}, 0, errors.New("游标格式不正确")
	}
	nanos, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, 0, errors.New("游标格式不正确")
	}
	id, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || id == 0 {
		return time.Time{}, 0, errors.New("游标格式不正确")
	}
	return time.Unix(0, nanos).UTC(), uint(id), nil
}
