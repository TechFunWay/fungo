// http.go：暴露给 gin 的两个接口。
//
//	GET /api/business-configs  （已登录）返回 schema + 当前值 + 默认值，供前端页面自动渲染；
//	PUT /api/business-configs  （管理员）批量只改值，逐项校验，非法值整体失败并报清晰中文错误。
//
// 语义与首个应用参考实现「系统管理 → 业务配置」的现有行为一致：
//   - 键 / 类型 / 标签 / 说明 / 分组 / 排序 / 系统预设 / 是否启用 一律由代码注册决定，
//     管理员只能改「值」，PUT 里出现任何其他字段（含 name / key / type / enabled / options）
//     都会被拒绝；
//   - 一次 PUT 里任何一项校验失败，整个请求不写入；
//   - 写操作按逐项挂 audit.Log（before / after / result）——底座 adminGroup 已挂 MutationLogger，
//     但 MutationLogger 只在没有专属审计时补一条泛化记录，专属审计覆盖它。
package businessconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ActionUpdate 是本件写入审计日志用的动作名。前端筛选、后期告警都以此为准，改名要同步。
const ActionUpdate = "business_config.update"

// TargetType 是本件在审计表里给行的 target_type；跨应用一致，方便审计查询。
const TargetType = "business_config"

// RegisterRoutes 把两个业务配置接口挂到底座已有的两个 RouterGroup 上：
//   - auth：RequireAuth（已登录），任何登录用户可读取配置用于业务页面渲染；
//   - admin：RequireAuth + RequireAdmin + MutationLogger，只有管理员能改配置。
//
// 权限判定不新造，全部沿用底座现有守卫（AGENTS.md「权限：读给登录用户，改仅管理员」）。
//
// 使用方式（应用侧）：
//
//	func (a App) SetupAuth(api gin.IRouter, db *gorm.DB) {
//	    // 直接把 authGroup 与 adminGroup 传进来——apps.Setup 只有 api 参数时，
//	    // 从 apps.Register 的 SetupAdmin 拿 admin 组。
//	}
//	apps.Register(apps.App{
//	    SetupAuth: func(g *gin.RouterGroup, db *gorm.DB) {
//	        businessconfig.RegisterRoutes(g, adminG, db)
//	    },
//	})
//
// 如果 apps.App 的签名里没有 admin 参数（当前底座是这样），
// 集成点：请在 core/server 把 adminGroup 一起传进 SetupAdmin / SetupAuth 回调，
// 或在本件里另开一个 RegisterAuthOnly / RegisterAdminOnly 分头挂。
// 本包提供两种入口，任选：
//   - RegisterRoutes(auth, admin, db)  —— 一次性挂两个；
//   - RegisterAuthRoutes(auth, db)     —— 只挂 GET；
//   - RegisterAdminRoutes(admin, db)   —— 只挂 PUT。
func RegisterRoutes(auth *gin.RouterGroup, admin *gin.RouterGroup, db *gorm.DB) {
	RegisterAuthRoutes(auth, db)
	RegisterAdminRoutes(admin, db)
}

// RegisterAuthRoutes 只挂读接口（登录用户可访问，用于业务页面渲染）。
// 单独提供是为了让 apps.App 只有 SetupAuth 时也能挂上 GET。
func RegisterAuthRoutes(auth *gin.RouterGroup, db *gorm.DB) {
	if auth == nil {
		return
	}
	auth.GET("/business-configs", handleList(db))
}

// RegisterAdminRoutes 只挂写接口（管理员，批量改值）。
// 单独提供是为了让 apps.App 只有 SetupAdmin 时也能挂上 PUT。
func RegisterAdminRoutes(admin *gin.RouterGroup, db *gorm.DB) {
	if admin == nil {
		return
	}
	admin.PUT("/business-configs", handleBatchUpdate(db))
}

// view 是对外返回的一条配置项（含渲染所需的全部元数据 + 解析后的当前值 / 默认值）。
// 前端页面按 Type / Options 自动渲染控件，按 Value / ValueRaw 填初始值，
// 按 Default / DefaultRaw 做「恢复默认」按钮，按 Enabled 决定是否展示给业务用户。
type view struct {
	ID          uint        `json:"id"`
	Name        string      `json:"name"`
	Key         string      `json:"key"`
	Type        string      `json:"type"`
	Group       string      `json:"group"`
	Description string      `json:"description"`
	Sort        int         `json:"sort"`
	System      bool        `json:"system"`
	Enabled     bool        `json:"enabled"`
	Value       interface{} `json:"value"`       // 按类型解析后的当前值（json 值里数字为 json.Number）
	ValueRaw    string      `json:"value_raw"`   // 落库的原始字符串（前端显示 / diff 用）
	Options     interface{} `json:"options"`     // 按 Options 结构解析后的元数据（候选项 / mode / fields / unit / 范围）
	OptionsRaw  string      `json:"options_raw"` // 落库的原始 options 字符串
	Default     interface{} `json:"default"`     // 按类型解析后的默认值（从注册表读，不来自数据库）
	DefaultRaw  string      `json:"default_raw"` // 默认值字符串原文
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

// groupView 是一个分组的展示信息：分组名 + 组内条目数。
// 前端按返回顺序渲染分区标题，不再自己硬编码分组清单。
type groupView struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// listResponse 是 GET 的返回体；items 按 Sort、Key 排好，groups 与 items 顺序一致。
type listResponse struct {
	Items  []view      `json:"items"`
	Groups []groupView `json:"groups"`
}

// buildGroups 按 items 的出现顺序汇总分组（items 必须已经排好序）。
func buildGroups(items []view) []groupView {
	groups := make([]groupView, 0, 4)
	index := make(map[string]int, 4)
	for _, item := range items {
		if at, ok := index[item.Group]; ok {
			groups[at].Count++
			continue
		}
		index[item.Group] = len(groups)
		groups = append(groups, groupView{Name: item.Group, Count: 1})
	}
	return groups
}

// handleList 返回全部已注册的业务配置（DB 里存什么就返回什么，包含 enabled=false 的行）。
// 之所以不过滤 enabled，是为了让管理页能显示「停用中」项与「恢复启用」；
// 业务代码用 helpers.Bool/Int/... 时会自动只读启用行 + 缺省回落，不受本处影响。
//
// 未落库但已注册的 key 也会以默认值出现在返回里（Enabled 按 Def.Enabled，其余字段来自 Def），
// 这样新升级的场景管理页也能立即看到并调整。
func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		resp, err := buildListResponse(db)
		if err != nil {
			response.ErrorInternal(c, err.Error())
			return
		}
		response.Success(c, resp)
	}
}

// buildListResponse 组装管理端列表：已注册项优先（未落库用 Def 回落），
// 库里已下线的孤儿项保留返回但强制 Enabled=false，并对脏数据做降级解析。
// GET 与 PUT 成功响应必须复用同一套组装逻辑，避免两个接口返回的结构不一致。
func buildListResponse(db *gorm.DB) (listResponse, error) {
	rows, err := listEntities(db)
	if err != nil {
		return listResponse{}, errors.New("读取业务配置失败")
	}
	byKey := make(map[string]*Entity, len(rows))
	for i := range rows {
		byKey[rows[i].Key] = &rows[i]
	}
	defs := DefSnapshot()
	items := make([]view, 0, len(defs)+len(rows))
	for _, d := range defs {
		row := byKey[d.Key]
		if row == nil {
			// 已注册但库里没有（Migrate 尚未跑到 / 老库升级中）——回落到 Def 视图。
			v, verr := viewFromDef(d)
			if verr != nil {
				return listResponse{}, errors.New("业务配置默认值无效：" + d.Key)
			}
			items = append(items, v)
			continue
		}
		delete(byKey, d.Key)
		v, verr := viewFromEntity(row, d)
		if verr != nil {
			return listResponse{}, errors.New("业务配置数据无效：" + row.Key)
		}
		items = append(items, v)
	}
	// 库里存在但已注册表里没有的历史 key（老配置被代码移除但值还在）——
	// 保留返回、Enabled=false，避免用户看不见又改不掉；管理页会显示「已下线」。
	for _, orphan := range rows {
		if _, ok := byKey[orphan.Key]; !ok {
			continue
		}
		// 未注册 = 已下线：Enabled 强制 false，业务代码走 helpers 拿不到它。
		// 历史脏数据不能整页 500；Value / Options 解析失败时退化成 raw 显示。
		v := view{
			ID: orphan.ID, Name: orphan.Name, Key: orphan.Key, Type: orphan.Type,
			Group: orphan.Group, Description: orphan.Description, Sort: orphan.Sort,
			System: orphan.System, Enabled: false,
			ValueRaw: orphan.Value, OptionsRaw: orphan.Options,
			CreatedAt: orphan.CreatedAt, UpdatedAt: orphan.UpdatedAt,
		}
		if parsed, perr := ParseStoredValue(orphan.Type, orphan.Value); perr == nil {
			v.Value = parsed
		}
		if trimSpace(orphan.Options) != "" {
			var optsView interface{}
			if err := decodeJSON([]byte(orphan.Options), &optsView); err == nil {
				v.Options = optsView
			}
		}
		items = append(items, v)
	}
	return listResponse{Items: items, Groups: buildGroups(items)}, nil
}

// updateRequest 是 PUT 的请求体：只允许一批 {key, value}，其他字段一律拒绝。
// value 用 json.RawMessage 保留原样，交给 NormalizeInput 按类型解析。
type updateRequest struct {
	Items []updateItem `json:"items"`
}

type updateItem struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

// handleBatchUpdate 批量改值：
//  1. 结构检查：items 非空、每项有 key + value、不含任何其他字段；
//  2. 逐项校验：key 必须已注册；value 必须过 NormalizeInput；
//  3. 一次性事务：任何一项失败整体回滚，返回具体是哪一项的什么错；
//  4. 每项成功后按 key 挂 audit.Log（before / after / result=success）。
//
// 拒绝字段：管理员不能通过本接口改 name / key / type / enabled / options / group / sort / system / description。
// 通过严格解码（KnownFields）实现：一旦请求 JSON 里出现未声明字段直接 400。
//
// 错误响应 message 一律中文并带 key，方便前端定位到具体行。
func handleBatchUpdate(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req updateRequest
		if err := decodeStrictJSON(c, &req); err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		if len(req.Items) == 0 {
			response.ErrorBadRequest(c, "items 不能为空")
			return
		}

		// 预校验：把每一项都算成规范值；有错立即 400，不开事务、不写任何一行。
		normalized := make(map[string]string, len(req.Items))
		seenKeys := make(map[string]bool, len(req.Items))
		for i, item := range req.Items {
			d, ok := GetDef(item.Key)
			if !ok {
				response.ErrorBadRequest(c, fmt.Sprintf("items[%d]：配置 %q 未注册，不能改", i, item.Key))
				return
			}
			if seenKeys[item.Key] {
				response.ErrorBadRequest(c, fmt.Sprintf("items[%d]：key %q 重复", i, item.Key))
				return
			}
			seenKeys[item.Key] = true
			if len(item.Value) == 0 {
				response.ErrorBadRequest(c, fmt.Sprintf("items[%d]：value 不能为空", i))
				return
			}
			optsRaw := d.ResolvedOptions()
			optsStr, err := marshalOptions(optsRaw)
			if err != nil {
				response.ErrorInternal(c, "业务配置渲染元数据无效："+d.Key)
				return
			}
			canonical, _, err := NormalizeInput(d.Key, string(d.Type), []byte(optsStr), item.Value)
			if err != nil {
				response.ErrorBadRequest(c, fmt.Sprintf("items[%d]（%s）：%s", i, item.Key, err.Error()))
				return
			}
			normalized[item.Key] = canonical
		}

		// 一次事务：要么全改要么全不改（AGENTS.md「批量更新原子性」）。
		err := db.Transaction(func(tx *gorm.DB) error {
			for _, item := range req.Items {
				var before Entity
				if err := tx.Where(map[string]interface{}{"key": item.Key}).First(&before).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						// 未落库的注册项：用默认值补种一次，再改；
						// 走 Migrate 路径补一次，避免应用忘了挂 Migrate。
						d, _ := GetDef(item.Key)
						if seedErr := seedOne(tx, d); seedErr != nil {
							return seedErr
						}
						if err := tx.Where(map[string]interface{}{"key": item.Key}).First(&before).Error; err != nil {
							return fmt.Errorf("读回补种项 %q 失败: %w", item.Key, err)
						}
					} else {
						return fmt.Errorf("读取 %q 失败: %w", item.Key, err)
					}
				}
				if err := tx.Model(&Entity{}).Where("id = ?", before.ID).
					Update("value", normalized[item.Key]).Error; err != nil {
					return fmt.Errorf("更新 %q 失败: %w", item.Key, err)
				}
				var after Entity
				if err := tx.First(&after, before.ID).Error; err != nil {
					return fmt.Errorf("读回 %q 失败: %w", item.Key, err)
				}
				writeUpdateAudit(tx, c, &before, &after)
			}
			return nil
		})
		if err != nil {
			// 事务失败已整体回滚；具体原因走日志，接口只回中文提示。
			logger.Error("businessconfig: 更新业务配置失败: %v", err)
			response.ErrorInternal(c, "更新业务配置失败")
			return
		}
		// 更新成功后返回最新列表，前端省一次 GET。
		resp, err := buildListResponse(db)
		if err != nil {
			response.ErrorInternal(c, err.Error())
			return
		}
		response.Success(c, resp)
	}
}

// seedOne 在事务内幂等补种一条注册项；给 PUT 用。
func seedOne(tx *gorm.DB, d Def) error {
	var count int64
	if err := tx.Model(&Entity{}).Where(map[string]interface{}{"key": d.Key}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	optsRaw, err := marshalOptions(d.ResolvedOptions())
	if err != nil {
		return err
	}
	canonical, err := NormalizeDefault(d.Key, string(d.Type), []byte(optsRaw), d.DefaultValue())
	if err != nil {
		return err
	}
	return tx.Create(&Entity{
		Name: d.Name, Key: d.Key, Type: string(d.Type),
		Value: canonical, Options: optsRaw, Description: d.Description,
		Group: d.Group, System: d.System, Enabled: d.Enabled, Sort: d.Sort,
	}).Error
}

// writeUpdateAudit 把一次改值挂进审计表；detail 带 before / after / result。
// 沿用 audit.Log 而不是 LogStrict（底座没有 LogStrict），失败只记日志不影响主流程。
// 注意：这里显式写专属审计，audit.Log 内部会 Set("audit_logged", true)，
// 底座 MutationLogger 见到就不重复写一条泛化记录。
func writeUpdateAudit(db *gorm.DB, c *gin.Context, before, after *Entity) {
	detail, err := json.Marshal(gin.H{
		"key":    after.Key,
		"before": before.Value,
		"after":  after.Value,
		"result": "success",
	})
	if err != nil {
		// 编码失败退化成字符串摘要，绝不吞掉这条审计。
		detail = []byte(`{"result":"marshal_error"}`)
	}
	audit.Log(db, c, ActionUpdate, TargetType, after.ID, string(detail))
}

// listEntities 按 sort ASC、created_at ASC、id ASC 返回全表。
// 语义与首个应用参考实现 listBusinessConfigs 一致（不过滤 enabled——GET 面向管理页）。
func listEntities(db *gorm.DB) ([]Entity, error) {
	if db == nil {
		return nil, errors.New("db 为空")
	}
	var rows []Entity
	if err := db.Order("sort ASC, created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// viewFromEntity 把 DB 行 + 注册表定义拼成对外视图。
// d 是零值时（orphan 行）不填 Default / DefaultRaw。
func viewFromEntity(row *Entity, d Def) (view, error) {
	value, err := ParseStoredValue(row.Type, row.Value)
	if err != nil {
		return view{}, err
	}
	var options interface{}
	if trimmed := trimSpace(row.Options); trimmed != "" {
		if err := decodeJSON([]byte(trimmed), &options); err != nil {
			return view{}, fmt.Errorf("options 不是有效 JSON: %w", err)
		}
	}
	out := view{
		ID: row.ID, Name: row.Name, Key: row.Key, Type: row.Type,
		Group: row.Group, Description: row.Description, Sort: row.Sort,
		System: row.System, Enabled: row.Enabled,
		Value: value, ValueRaw: row.Value,
		Options: options, OptionsRaw: row.Options,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if d.Key != "" {
		out.DefaultRaw = d.DefaultValue()
		if def, derr := ParseStoredValue(string(d.Type), d.DefaultValue()); derr == nil {
			out.Default = def
		}
	}
	return out, nil
}

// viewFromDef 在库里没有该 key 时用（例如 Migrate 还没跑），只按注册定义组视图。
func viewFromDef(d Def) (view, error) {
	def, err := ParseStoredValue(string(d.Type), d.DefaultValue())
	if err != nil {
		return view{}, err
	}
	opts := d.ResolvedOptions()
	optsStr, err := marshalOptions(opts)
	if err != nil {
		return view{}, err
	}
	var optionsView interface{}
	if optsStr != "" {
		if err := decodeJSON([]byte(optsStr), &optionsView); err != nil {
			return view{}, err
		}
	}
	return view{
		Name: d.Name, Key: d.Key, Type: string(d.Type),
		Group: d.Group, Description: d.Description, Sort: d.Sort,
		System: d.System, Enabled: d.Enabled,
		Value: def, ValueRaw: d.DefaultValue(),
		Options: optionsView, OptionsRaw: optsStr,
		Default: def, DefaultRaw: d.DefaultValue(),
	}, nil
}

// decodeStrictJSON 读请求体并把未知字段当错误：管理员不能靠多带字段绕过约束。
// gin 自带的 ShouldBindJSON 不开 KnownFields，所以这里手动来一遍。
func decodeStrictJSON(c *gin.Context, target interface{}) error {
	if c.Request == nil || c.Request.Body == nil {
		return errors.New("请求体为空")
	}
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("请求参数无效：%s", err.Error())
	}
	var extra interface{}
	if err := dec.Decode(&extra); err == nil {
		return errors.New("请求参数无效：只能包含一个 JSON 对象")
	}
	return nil
}

// trimSpace 是小工具，避免在 helpers.go 里为单个调用引入 strings 包。
func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\n' || s[end-1] == '\r') {
		end--
	}
	return s[start:end]
}
