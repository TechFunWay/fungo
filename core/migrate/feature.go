package migrate

// feature.go：把「跨库迁移」登记成可插拔件（空白导入即装配）。
//
// 界面版语义（用户要的就是这个）：应用正在用源库跑着，管理员在界面填目标库
// 连接串 → 点「检查」看逐表计划 → 点「开始迁移」执行。迁移完成后按提示
// 修改启动配置（-db-driver / -db-dsn）重启，应用即在新库上运行。
//
// 安全边界：
//  - 只挂 admin 组（RequireAdmin + MutationLogger，审计自动留痕；注意 admin 组前缀是
//    /api 本身，端点实际路径 /api/migrate/{drivers,plan,run}，与备份同层）；
//  - run 需要 confirm 字段精确等于 MIGRATE，防误触；
//  - DSN 只存在于单次请求内存中：不回显、不落库、不进日志（响应里一律脱敏摘要）；
//  - 引擎本身拒绝对非空目标表写入，误操作最多失败，不会毁目标库。

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/TechFunWay/fungo/core/dbdriver"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// FeatureID 是本件在注册表与 /api/features 里的身份。
const FeatureID = "migrate"

func init() {
	feature.Register(feature.Feature{
		ID:   FeatureID,
		Name: "跨库数据迁移",
		Mount: func(ctx *feature.Context) {
			RegisterRoutes(ctx.Admin, ctx)
		},
	})
}

// RegisterRoutes 挂管理端点。
//
// 调用时机：由 core/server 在装配阶段统一调用，应用不需要自己挂。
func RegisterRoutes(admin *gin.RouterGroup, appCtx *feature.Context) {
	if admin == nil || appCtx == nil || appCtx.DB == nil {
		return
	}
	admin.GET("/migrate/drivers", handleDrivers(appCtx))
	admin.POST("/migrate/plan", handlePlan(appCtx))
	admin.POST("/migrate/run", handleRun(appCtx))
}

type targetRequest struct {
	Driver string   `json:"driver"`
	DSN    string   `json:"dsn"`
	Tables []string `json:"tables"`
	Skip   []string `json:"skip"`
	// Prepare=true 时若目标缺表，先在目标库重放本进程模型集建表再搬。
	Prepare bool `json:"prepare"`
	// Confirm 仅 run 用：必须精确等于 MIGRATE。
	Confirm string `json:"confirm"`
}

// handleDrivers 返回本构建链接了哪些驱动 + 当前源库驱动，界面下拉框直接用。
func handleDrivers(appCtx *feature.Context) gin.HandlerFunc {
	return func(c *gin.Context) {
		response.Success(c, gin.H{
			"sourceDriver": driverName(appCtx.DB),
			"drivers":      dbdriver.Names(),
		})
	}
}

func handlePlan(appCtx *feature.Context) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req targetRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "参数格式不对")
			return
		}
		dst, err := openTarget(req)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		defer closeTarget(dst)
		plan, err := BuildPlan(appCtx.DB, dst, Options{Tables: req.Tables, Skip: req.Skip, Prepare: req.Prepare, DryRun: true})
		if err != nil {
			response.ErrorInternal(c, "生成迁移计划失败: "+err.Error())
			return
		}
		response.Success(c, plan)
	}
}

func handleRun(appCtx *feature.Context) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req targetRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "参数格式不对")
			return
		}
		if req.Confirm != "MIGRATE" {
			response.ErrorBadRequest(c, `请把确认词填为 MIGRATE：迁移会整表覆盖目标库的空表结构数据，确认你已备份目标`)
			return
		}
		dst, err := openTarget(req)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		defer closeTarget(dst)
		plan, err := Run(appCtx.DB, dst, Options{Tables: req.Tables, Skip: req.Skip, Prepare: req.Prepare})
		if plan != nil {
			// 部分完成也要把逐表结果回给界面（重跑指引）
			c.JSON(http.StatusOK, gin.H{"code": bool2code(err == nil), "message": migrateMessage(err), "data": plan})
			return
		}
		if err != nil {
			response.ErrorInternal(c, "迁移失败: "+err.Error())
			return
		}
		response.Success(c, nil)
	}
}

func openTarget(req targetRequest) (*gorm.DB, error) {
	if strings.TrimSpace(req.DSN) == "" {
		return nil, fmt.Errorf("请填写目标库连接串（-db-dsn 同款格式）")
	}
	// 驱动名先归一化再判断：空串、大小写、首尾空格都不能绕过「目标不能是 sqlite」，
	// 否则 dbdriver 会回落默认驱动，把整库写进任意可写的 SQLite 文件路径。
	driver := strings.ToLower(strings.TrimSpace(req.Driver))
	if driver == "" {
		return nil, fmt.Errorf("请选择目标库类型（mysql / postgres）")
	}
	if driver == "sqlite" {
		return nil, fmt.Errorf("目标不能选 sqlite：换文件库请用文件备份恢复，跨库迁移的目标应是服务型库")
	}
	dst, err := dbdriver.Open(driver, dbdriver.Options{DSN: req.DSN})
	if err != nil {
		// 错误里可能带 DSN 片段，统一脱敏后再回前端
		return nil, fmt.Errorf("连不上目标库: %s", redact(err.Error(), req.DSN))
	}
	return dst, nil
}

func closeTarget(dst *gorm.DB) {
	if dst == nil {
		return
	}
	if sqlDB, err := dst.DB(); err == nil {
		_ = sqlDB.Close()
	}
}

// redact 把文本里出现的 DSN 替换成脱敏摘要，连接口令绝不回显、绝不进日志。
func redact(text, dsn string) string {
	if dsn != "" && strings.Contains(text, dsn) {
		text = strings.ReplaceAll(text, dsn, maskDSN(dsn))
	}
	return text
}

// maskDSN 保留 host/db 等定位信息，抹掉口令：user:pass@tcp(...) 与 xxx=yyy password=secret 两种风格都处理。
func maskDSN(dsn string) string {
	out := dsn
	if i := strings.Index(out, "password="); i >= 0 {
		rest := out[i+len("password="):]
		end := strings.IndexAny(rest, " ;&")
		if end < 0 {
			end = len(rest)
		}
		out = out[:i] + "password=****" + rest[end:]
	}
	// user:pass@tcp(host:port)/db 风格：冒号在 @ 之前视为口令段
	if at := strings.Index(out, "@"); at > 0 {
		if colon := strings.Index(out[:at], ":"); colon >= 0 {
			out = out[:colon+1] + "****" + out[at:]
		}
	}
	return out
}

func bool2code(ok bool) int {
	if ok {
		return 0
	}
	return 500
}

func migrateMessage(err error) string {
	if err == nil {
		return "迁移完成：请修改启动配置（-db-driver / -db-dsn）指向新库后重启应用"
	}
	logger.Error("跨库迁移失败: %v", err)
	return "迁移未完成: " + err.Error()
}
