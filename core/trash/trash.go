// Package trash 是通用回收站内核件：把「软删除记录」的列取、恢复、彻底删除与
// 到期清理收敛成一套登记制逻辑，业务表只要有 gorm.DeletedAt 就能接入。
//
// 业务侧在 init() 里登记一个类型：
//
//	trash.Register(trash.Kind{
//	    Name:       "contract",
//	    Label:      "合同",
//	    Model:      func() interface{} { return &Contract{} },
//	    Title:      func(v interface{}) string { return v.(*Contract).Title },
//	    OwnerField: "UserID",
//	})
//
// 删除照常用 db.Delete；回收站里能看到、能恢复：
//
//	rows, total, err := trash.List(db, "contract", trash.Filter{Owner: userID, Page: 1, PageSize: 20})
//	err = trash.Restore(db, "contract", id)
//
// 到期清理读 sysconfig 的 trash_retention_days（默认 30 天，0 表示不自动清理），
// 由本件自带的每日任务执行；HTTP 管理面挂在管理员组 /api/trash。
package trash

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/scheduler"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/TechFunWay/fungo/core/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	// RetentionKey 是回收站保留天数（0 表示永不自动清理）。
	RetentionKey = "trash_retention_days"
	// defaultRetentionDays 与 log_retention_days 同档，够用户发现误删并恢复。
	defaultRetentionDays = 30
	// cleanupBatch 是单类单轮最多清理的条数，避免一次清扫长时间占住数据库。
	cleanupBatch = 500
)

// Kind 描述一个可进回收站的实体类型。同一类型只登记一次（init 里登记）。
type Kind struct {
	// Name 是稳定标识（小写字母开头，仅字母数字下划线），HTTP 路径与前端标签都用它。
	Name string
	// Label 是中文名，回收站列表直接展示。
	Label string
	// Model 返回带 gorm.DeletedAt 与自增主键 ID 的模型指针。回收站靠它反射表名与字段。
	Model func() interface{}
	// Title 从模型指针取展示标题；留空时显示 #ID。
	Title func(model interface{}) string
	// OwnerField 是可选的归属字段名（Go 字段名，如 "UserID"）。设置后按归属过滤，
	// 列名按 GORM 默认命名规则推导；归属列的值会以字符串形式进列表。
	OwnerField string
	// BeforeRestore 可选：恢复前跑，返回错误则不恢复（如父记录已彻底删除）。
	BeforeRestore func(db *gorm.DB, id uint) error
	// AfterPurge 可选：彻底删除后跑（如清理附件文件）。记录已删除，钩子失败只记日志，
	// 不再回滚；因此钩子必须自己保证幂等。
	AfterPurge func(db *gorm.DB, id uint) error
}

// Entry 是回收站列表的一行。
type Entry struct {
	Kind      string    `json:"kind"`
	KindLabel string    `json:"kind_label"`
	ID        uint      `json:"id"`
	Title     string    `json:"title"`
	Owner     string    `json:"owner,omitempty"`
	DeletedAt time.Time `json:"deleted_at"`
}

// Filter 是列表过滤条件。Owner 为 nil 表示不按归属过滤（管理员视角）。
type Filter struct {
	Owner    interface{}
	Page     int
	PageSize int
}

// ErrUnknownKind 表示类型没有登记。
var ErrUnknownKind = errors.New("未登记的回收站类型")

// ErrNotFound 表示该记录不在回收站里（不存在、没删或已恢复）。
var ErrNotFound = errors.New("回收站里没有这条记录")

var kindNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

var deletedAtType = reflect.TypeOf(gorm.DeletedAt{})

var (
	mu     sync.RWMutex
	kinds  = map[string]Kind{}
	models = map[string]reflect.Type{}
)

// Register 登记一个可回收类型。配置错误当场 panic：这类问题要在启动时就炸，
// 不能等到用户点「回收站」才发现表没有 DeletedAt、恢复不了。
func Register(k Kind) {
	typ, err := validate(k)
	if err != nil {
		panic("trash.Register: " + err.Error())
	}
	mu.Lock()
	defer mu.Unlock()
	if _, exists := kinds[k.Name]; exists {
		panic(fmt.Sprintf("trash.Register: 类型 %q 重复登记", k.Name))
	}
	kinds[k.Name] = k
	models[k.Name] = typ
}

func validate(k Kind) (reflect.Type, error) {
	if !kindNamePattern.MatchString(k.Name) {
		return nil, fmt.Errorf("类型名 %q 不合法（小写字母开头，仅字母数字下划线，2–32 位）", k.Name)
	}
	if strings.TrimSpace(k.Label) == "" {
		return nil, fmt.Errorf("类型 %q 缺少中文名", k.Name)
	}
	if k.Model == nil {
		return nil, fmt.Errorf("类型 %q 缺少 Model", k.Name)
	}
	typ := reflect.TypeOf(k.Model())
	if typ == nil || typ.Kind() != reflect.Pointer || typ.Elem().Kind() != reflect.Struct {
		return nil, fmt.Errorf("类型 %q 的 Model 必须返回结构体指针", k.Name)
	}
	elem := typ.Elem()
	idField, ok := elem.FieldByName("ID")
	if !ok || !isUintKind(idField.Type.Kind()) {
		return nil, fmt.Errorf("类型 %q 的模型缺少自增主键 ID（uint 系列）", k.Name)
	}
	deletedField, ok := elem.FieldByName("DeletedAt")
	if !ok || deletedField.Type != deletedAtType {
		return nil, fmt.Errorf("类型 %q 的模型缺少 gorm.DeletedAt 字段（没有它就没有回收站）", k.Name)
	}
	if k.OwnerField != "" {
		field, ok := elem.FieldByName(k.OwnerField)
		if !ok {
			return nil, fmt.Errorf("类型 %q 的归属字段 %q 不存在", k.Name, k.OwnerField)
		}
		if field.PkgPath != "" {
			return nil, fmt.Errorf("类型 %q 的归属字段 %q 未导出", k.Name, k.OwnerField)
		}
	}
	return typ, nil
}

func isUintKind(k reflect.Kind) bool {
	return k == reflect.Uint || k == reflect.Uint8 || k == reflect.Uint16 || k == reflect.Uint32 || k == reflect.Uint64
}

// Registered 返回已登记类型的稳定快照（按 Name 排序）。
func Registered() []Kind {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Kind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func lookup(name string) (Kind, reflect.Type, error) {
	mu.RLock()
	defer mu.RUnlock()
	k, ok := kinds[name]
	if !ok {
		return Kind{}, nil, ErrUnknownKind
	}
	return k, models[name], nil
}

// Delete 软删除一条记录；设置了 OwnerField 时必须传归属值并在 SQL 里核对，
// 防止越权删别人的记录。没进回收站（表无 DeletedAt）的情况在 Register 时已拦掉。
func Delete(db *gorm.DB, kind string, id uint, owner interface{}) error {
	k, _, err := lookup(kind)
	if err != nil {
		return err
	}
	if id == 0 {
		return fmt.Errorf("记录 ID 不能为空")
	}
	var count int64
	q := db.Model(k.Model()).Where("id = ?", id)
	if k.OwnerField != "" && owner != nil {
		q = q.Where(columnOf(db, k.OwnerField)+" = ?", owner)
	}
	if err := q.Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return db.Delete(k.Model(), id).Error
}

// List 分页列出某类型的回收站记录。
func List(db *gorm.DB, kind string, f Filter) ([]Entry, int64, error) {
	k, typ, err := lookup(kind)
	if err != nil {
		return nil, 0, err
	}
	q := db.Unscoped().Model(k.Model()).Where("deleted_at IS NOT NULL")
	if k.OwnerField != "" && f.Owner != nil {
		q = q.Where(columnOf(db, k.OwnerField)+" = ?", f.Owner)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	page, size := utils.NormalizePage(f.Page, f.PageSize)
	rowsPtr := reflect.New(reflect.SliceOf(typ.Elem()))
	if err := q.Order("deleted_at DESC").Offset(utils.Offset(page, size)).Limit(size).Find(rowsPtr.Interface()).Error; err != nil {
		return nil, 0, err
	}
	rows := rowsPtr.Elem()
	out := make([]Entry, 0, rows.Len())
	for i := 0; i < rows.Len(); i++ {
		out = append(out, entryOf(k, rows.Index(i)))
	}
	return out, total, nil
}

// Count 统计某类型回收站条数（前端标签页角标）。
func Count(db *gorm.DB, kind string, owner interface{}) (int64, error) {
	k, _, err := lookup(kind)
	if err != nil {
		return 0, err
	}
	q := db.Unscoped().Model(k.Model()).Where("deleted_at IS NOT NULL")
	if k.OwnerField != "" && owner != nil {
		q = q.Where(columnOf(db, k.OwnerField)+" = ?", owner)
	}
	var total int64
	err = q.Count(&total).Error
	return total, err
}

// Restore 把记录从回收站恢复（deleted_at 置空）。
func Restore(db *gorm.DB, kind string, id uint) error {
	k, _, err := lookup(kind)
	if err != nil {
		return err
	}
	if id == 0 {
		return fmt.Errorf("记录 ID 不能为空")
	}
	var count int64
	if err := db.Unscoped().Model(k.Model()).Where("id = ? AND deleted_at IS NOT NULL", id).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrNotFound
	}
	if k.BeforeRestore != nil {
		if err := k.BeforeRestore(db, id); err != nil {
			return err
		}
	}
	return db.Unscoped().Model(k.Model()).Where("id = ?", id).Update("deleted_at", nil).Error
}

// Purge 彻底删除一条回收站记录（物理删除）。AfterPurge 钩子失败只记日志：
// 记录已经不在了，再返回错误会让调用方重试出 404。
func Purge(db *gorm.DB, kind string, id uint) error {
	k, _, err := lookup(kind)
	if err != nil {
		return err
	}
	if id == 0 {
		return fmt.Errorf("记录 ID 不能为空")
	}
	res := db.Unscoped().Where("id = ? AND deleted_at IS NOT NULL", id).Delete(k.Model())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	runAfterPurge(db, k, id)
	return nil
}

// Empty 清空某类型的回收站；owner 非 nil 时只清该归属的记录。
func Empty(db *gorm.DB, kind string, owner interface{}) (int64, error) {
	k, _, err := lookup(kind)
	if err != nil {
		return 0, err
	}
	var total int64
	for {
		q := db.Unscoped().Model(k.Model()).Where("deleted_at IS NOT NULL")
		if k.OwnerField != "" && owner != nil {
			q = q.Where(columnOf(db, k.OwnerField)+" = ?", owner)
		}
		var ids []uint
		if err := q.Order("deleted_at ASC").Limit(cleanupBatch).Pluck("id", &ids).Error; err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		res := db.Unscoped().Where("id IN ? AND deleted_at IS NOT NULL", ids).Delete(k.Model())
		if res.Error != nil {
			return total, res.Error
		}
		if res.RowsAffected == 0 {
			// 记录可能在查询与删除之间全部被恢复；直接结束，避免死循环。
			return total, nil
		}
		total += res.RowsAffected
		if res.RowsAffected == int64(len(ids)) {
			for _, id := range ids {
				runAfterPurge(db, k, id)
			}
			continue
		}
		// 部分记录被并发恢复：只对确实已经不在库里的 id 执行 AfterPurge。
		var remaining []uint
		if err := db.Unscoped().Model(k.Model()).Where("id IN ?", ids).Pluck("id", &remaining).Error; err != nil {
			logger.Warn("trash: 核对清空结果失败 %s: %v", k.Name, err)
			continue
		}
		remainSet := make(map[uint]struct{}, len(remaining))
		for _, id := range remaining {
			remainSet[id] = struct{}{}
		}
		for _, id := range ids {
			if _, stillThere := remainSet[id]; !stillThere {
				runAfterPurge(db, k, id)
			}
		}
	}
}

// RetentionDays 读保留天数；读不到或非法时回落到默认 30 天。
func RetentionDays(db *gorm.DB) int {
	raw, err := sysconfig.GetConfig(db, RetentionKey, 0)
	if err != nil {
		return defaultRetentionDays
	}
	days, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || days < 0 {
		return defaultRetentionDays
	}
	return days
}

// CleanupExpired 按保留期彻底删除过期记录，返回清理条数；0 天表示不自动清理。
func CleanupExpired(db *gorm.DB) int64 {
	days := RetentionDays(db)
	if days == 0 {
		return 0
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	var total int64
	for _, k := range Registered() {
		var ids []uint
		err := db.Unscoped().Model(k.Model()).
			Where("deleted_at IS NOT NULL AND deleted_at < ?", cutoff).
			Order("deleted_at ASC").Limit(cleanupBatch).Pluck("id", &ids).Error
		if err != nil {
			logger.Error("trash: 查询 %s 过期记录失败: %v", k.Name, err)
			continue
		}
		for _, id := range ids {
			res := db.Unscoped().Where("id = ? AND deleted_at IS NOT NULL", id).Delete(k.Model())
			if res.Error != nil {
				logger.Error("trash: 清理 %s#%d 失败: %v", k.Name, id, res.Error)
				continue
			}
			if res.RowsAffected == 0 {
				continue
			}
			runAfterPurge(db, k, id)
			total += res.RowsAffected
		}
	}
	return total
}

func runAfterPurge(db *gorm.DB, k Kind, id uint) {
	if k.AfterPurge == nil {
		return
	}
	if err := k.AfterPurge(db, id); err != nil {
		logger.Warn("trash: 类型 %s 的清理钩子对 #%d 失败（记录已删除，钩子需自行幂等）: %v", k.Name, id, err)
	}
}

func columnOf(db *gorm.DB, field string) string {
	if db.Config != nil && db.Config.NamingStrategy != nil {
		return db.Config.NamingStrategy.ColumnName("", field)
	}
	return strings.ToLower(field)
}

func entryOf(k Kind, item reflect.Value) Entry {
	e := Entry{Kind: k.Name, KindLabel: k.Label}
	if v := item.FieldByName("ID"); v.IsValid() {
		e.ID = uint(v.Uint())
	}
	if v := item.FieldByName("DeletedAt"); v.IsValid() {
		if deleted, ok := v.Interface().(gorm.DeletedAt); ok && deleted.Valid {
			e.DeletedAt = deleted.Time
		}
	}
	if k.OwnerField != "" {
		if v := item.FieldByName(k.OwnerField); v.IsValid() {
			e.Owner = fmt.Sprint(v.Interface())
		}
	}
	if k.Title != nil {
		if ptr := modelPointer(item); ptr != nil {
			e.Title = k.Title(ptr)
		}
	}
	if strings.TrimSpace(e.Title) == "" {
		e.Title = fmt.Sprintf("#%d", e.ID)
	}
	return e
}

// modelPointer 把不可寻址的反射值复制成新指针，交给业务的 Title 函数使用。
func modelPointer(item reflect.Value) interface{} {
	if item.CanAddr() {
		return item.Addr().Interface()
	}
	copyPtr := reflect.New(item.Type())
	copyPtr.Elem().Set(item)
	return copyPtr.Interface()
}

// KindCount 是 /api/trash/kinds 的返回项。
type KindCount struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Count int64  `json:"count"`
}

func init() {
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key: RetentionKey, Scope: sysconfig.ScopeSystem, Type: sysconfig.TypeInt,
		Default: strconv.Itoa(defaultRetentionDays),
		Group:   "回收站", Sort: 700, Label: "保留天数",
		Description: "软删除记录保留多少天后彻底清理；0 表示永不自动清理",
	})
	feature.Register(feature.Feature{
		ID:   "trash",
		Name: "回收站",
		Mount: func(ctx *feature.Context) {
			RegisterAdminRoutes(ctx.Admin, ctx.DB)
			scheduler.Register(scheduler.Job{
				Name:  "trash_cleanup",
				Daily: "04:40",
				Run:   func() { CleanupExpired(ctx.DB) },
			})
		},
	})
}

// RegisterAdminRoutes 挂回收站管理面（管理员）。
func RegisterAdminRoutes(admin *gin.RouterGroup, db *gorm.DB) {
	admin.GET("/trash/kinds", handleKinds(db))
	admin.GET("/trash", handleList(db))
	admin.POST("/trash/:kind/:id/restore", handleRestore(db))
	admin.DELETE("/trash/:kind/:id", handlePurge(db))
	admin.DELETE("/trash/:kind", handleEmpty(db))
}

func handleKinds(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		owner := ownerFromQuery(c)
		all := Registered()
		out := make([]KindCount, 0, len(all))
		for _, k := range all {
			count, err := Count(db, k.Name, owner)
			if err != nil {
				response.ErrorInternal(c, "读取回收站统计失败")
				return
			}
			out = append(out, KindCount{Name: k.Name, Label: k.Label, Count: count})
		}
		response.Success(c, out)
	}
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		kind := strings.TrimSpace(c.Query("kind"))
		if kind == "" {
			response.ErrorBadRequest(c, "缺少 kind 参数")
			return
		}
		rows, total, err := List(db, kind, Filter{
			Owner:    ownerFromQuery(c),
			Page:     utils.Atoi(c.Query("page"), 1),
			PageSize: utils.Atoi(c.Query("page_size"), 20),
		})
		if err != nil {
			if errors.Is(err, ErrUnknownKind) {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			response.ErrorInternal(c, "读取回收站失败")
			return
		}
		response.Success(c, gin.H{"items": rows, "total": total})
	}
}

func handleRestore(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		kind := strings.TrimSpace(c.Param("kind"))
		id, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的记录 ID")
			return
		}
		if err := Restore(db, kind, id); err != nil {
			switch {
			case errors.Is(err, ErrUnknownKind):
				response.ErrorBadRequest(c, err.Error())
			case errors.Is(err, ErrNotFound):
				response.ErrorNotFound(c, err.Error())
			default:
				response.ErrorInternal(c, "恢复失败："+err.Error())
			}
			return
		}
		response.Success(c, nil)
	}
}

func handlePurge(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		kind := strings.TrimSpace(c.Param("kind"))
		id, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的记录 ID")
			return
		}
		if err := Purge(db, kind, id); err != nil {
			switch {
			case errors.Is(err, ErrUnknownKind):
				response.ErrorBadRequest(c, err.Error())
			case errors.Is(err, ErrNotFound):
				response.ErrorNotFound(c, err.Error())
			default:
				response.ErrorInternal(c, "彻底删除失败")
			}
			return
		}
		response.Success(c, nil)
	}
}

func handleEmpty(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		kind := strings.TrimSpace(c.Param("kind"))
		count, err := Empty(db, kind, ownerFromQuery(c))
		if err != nil {
			if errors.Is(err, ErrUnknownKind) {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			response.ErrorInternal(c, "清空回收站失败")
			return
		}
		response.Success(c, gin.H{"count": count})
	}
}

func parseID(raw string) (uint, error) {
	id, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 32)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("invalid id")
	}
	return uint(id), nil
}

// ownerFromQuery 取 owner 查询参数；纯数字转成 uint，其余原样传字符串。
// 这样 user_id（整型列）与 code（字符列）都能用，且在 PostgreSQL 上不会类型不匹配。
func ownerFromQuery(c *gin.Context) interface{} {
	raw := strings.TrimSpace(c.Query("owner"))
	if raw == "" {
		return nil
	}
	if id, err := strconv.ParseUint(raw, 10, 64); err == nil {
		return uint(id)
	}
	return raw
}
