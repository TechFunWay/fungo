// template_http.go：权限模板的 HTTP 面（供前端渲染 / 管理员维护模板本身）。
//
// 路由形状（挂在应用认证组下，应用给什么前缀就是什么，如 /api/authz/templates）：
//
//   - GET    /authz/templates        全部模板（内置在前），每条带当前矩阵展开后的
//     permissions 文本，前端拿到即可直接 PATCH 成员
//   - POST   /authz/templates        保存/覆盖自定义模板（仅 RegisterRoutesWithStore）
//   - DELETE /authz/templates/:key   删除自定义模板（仅 RegisterRoutesWithStore）
//
// 权限边界：模板是「配置数据」——谁能改成员权限谁就该能改模板。
// 本包不认识空间与角色，守卫由应用挂（建议与 PATCH 成员同一管理员组）。
// 把模板应用到具体成员不在这里做：用 GET 返回的 permissions 文本走
// core/space 既有的 PATCH /spaces/:spaceId/members/:memberId（只传 permissions，
// 不动 role），底座不复制第二套成员写入口。
package authz

import (
	"errors"
	"strings"

	"github.com/TechFunWay/fungo/core/response"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// TemplateView 是模板对前端的一行输出：登记信息 + 当前矩阵下的展开结果。
// Permissions 语义与成员 permissions 列完全一致（""=跟随角色、"[]"=显式零权限、
// JSON 数组=勾选）；Valid=false 表示模板含当前矩阵不认识的能力键
// （模块下架后的残留），前端应置灰提示重新编辑，Reason 给中文原因。
type TemplateView struct {
	Key         string   `json:"key"`
	DisplayName string   `json:"display_name"`
	Builtin     bool     `json:"builtin"`
	Caps        []string `json:"caps"`
	Permissions string   `json:"permissions"`
	Valid       bool     `json:"valid"`
	Reason      string   `json:"reason,omitempty"`
}

// TemplateViews 把注册表快照编译成当前矩阵下的前端视图（纯函数，无 IO）。
// 应用想在别的路由里内嵌模板列表时直接复用，顺序与 Templates() 一致。
func (m *Matrix) TemplateViews() []TemplateView {
	list := Templates()
	out := make([]TemplateView, 0, len(list))
	for _, t := range list {
		v := TemplateView{Key: t.Key, DisplayName: t.DisplayName, Builtin: t.Builtin, Caps: t.Caps, Valid: true}
		perms, err := m.TemplatePermissions(t.Key)
		if err != nil {
			v.Valid = false
			v.Reason = err.Error()
		} else {
			v.Permissions = perms
		}
		out = append(out, v)
	}
	return out
}

// RegisterRoutes 只挂读路由（GET /authz/templates）。不需要界面维护模板的
// 应用接到认证组即可，零数据库依赖。
func RegisterRoutes(auth *gin.RouterGroup, m *Matrix) {
	auth.GET("/authz/templates", handleListTemplates(m))
}

// RegisterRoutesWithStore 挂读 + 模板维护路由（POST/DELETE，落 authz_templates 表）。
// db 仅用于模板表；成员权限的写入仍走 core/space 既有端点（见文件头注释）。
func RegisterRoutesWithStore(auth *gin.RouterGroup, m *Matrix, db *gorm.DB) {
	auth.GET("/authz/templates", handleListTemplates(m))
	auth.POST("/authz/templates", handleSaveTemplate(m, db))
	auth.DELETE("/authz/templates/:key", handleDeleteTemplate(db))
}

func handleListTemplates(m *Matrix) gin.HandlerFunc {
	return func(c *gin.Context) {
		response.Success(c, gin.H{"templates": m.TemplateViews()})
	}
}

// saveTemplateRequest 的 caps 与 permissions 二选一：caps 直接给勾选清单；
// permissions 传某成员的 permissions 列原文（跨空间克隆场景，服务端用
// TemplateFromPermissions 整理，与守卫判定同源）。两者都给时以 permissions
// 为准（克隆优先，所见即所存）。
type saveTemplateRequest struct {
	Key         string   `json:"key"`
	DisplayName string   `json:"display_name"`
	Caps        []string `json:"caps"`
	Permissions string   `json:"permissions"`
}

func handleSaveTemplate(m *Matrix, db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req saveTemplateRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		caps := req.Caps
		if strings.TrimSpace(req.Permissions) != "" {
			parsed, err := m.TemplateFromPermissions(req.Permissions)
			if err != nil {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			caps = parsed
		}
		// caps 必须属于当前矩阵：HTTP 保存的模板立即绑定当前矩阵展示与展开，
		// 不像内存注册那样要服务多套矩阵；非法能力键落库只会得到一份永远
		// Valid=false 的不可用模板，这里直接 400 退回让用户改。
		normalized, err := m.Normalize(caps)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		caps = normalized
		if err := SaveTemplate(db, req.Key, req.DisplayName, caps); err != nil {
			mapTemplateError(c, err, "保存权限模板失败")
			return
		}
		for _, v := range m.TemplateViews() {
			if v.Key == req.Key {
				response.Success(c, v)
				return
			}
		}
		response.Success(c, nil)
	}
}

func handleDeleteTemplate(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := DeleteTemplate(db, c.Param("key")); err != nil {
			mapTemplateError(c, err, "删除权限模板失败")
			return
		}
		response.Success(c, nil)
	}
}

// mapTemplateError 模板域错误 → HTTP：哨兵对应 400/404（文案直接给管理员看）；
// 非哨兵视为数据库故障，500 + 中性文案，不泄露内部错误文本。
func mapTemplateError(c *gin.Context, err error, fallback string) {
	switch {
	case errors.Is(err, ErrTemplateNotFound):
		response.ErrorNotFound(c, err.Error())
	case errors.Is(err, ErrTemplateBuiltin), errors.Is(err, ErrTemplateInvalid):
		response.ErrorBadRequest(c, err.Error())
	default:
		response.ErrorInternal(c, fallback)
	}
}
