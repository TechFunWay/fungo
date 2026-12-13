// Package codes 是底座业务码的唯一真源（纯件：零第三方依赖）。
//
// 为什么要单独一个纯件：业务码常量原本住在 core/response 里，而 core/response
// import 了 gin——于是命令行工具、单元测试、别的库只想比一个码值，也得把整个
// HTTP 框架背进依赖图（实测同一个二进制从 1.6MB 涨到 16MB）。
// 把常量抽到纯件里，core/response 仍然导出同名常量（旧代码一行不用改），
// 但引用关系变成「response → codes」，需要码值的人直接 import codes。
//
// 分段口径（父仓库 .agents/memory/api-error-messages.md）：
//
//	0            成功
//	400/401/403/404/500 与 HTTP 同义的通用码
//	1001–1099    Fungo 底座专用码（本包登记，别处不许再散开定义）
//	2001 起      各应用自定义码
package codes

// 通用码：与 HTTP 状态同义，单独列出来是为了让「业务码」与「HTTP 码」这两个
// 概念在代码里不混（response.Error 同时需要两者）。
const (
	CodeSuccess         = 0
	CodeBadRequest      = 400
	CodeConflict        = 409
	CodeUnauthorized    = 401
	CodeForbidden       = 403
	CodeNotFound        = 404
	CodeTooManyRequests = 429
	CodeInternalError   = 500
	// CodeServiceUnavailable 是维护模式等临时不可用（HTTP 503）。
	CodeServiceUnavailable = 503
)

// 底座业务码：1001–1099 归 Fungo。新增必须在本文件登记并写清 HTTP 状态与语义，
// 不要在各自的 core 包里再开同名常量，也不要写裸数字（internal/corecheck 有门禁）。
const (
	// CodeUserExists 是用户名已存在（HTTP 409）。
	CodeUserExists = 1001
	// CodeInvalidCredentials 是用户名或密码错误（HTTP 401）。
	CodeInvalidCredentials = 1002
	// CodeRegisterDisabled 是管理员已关闭自助注册（HTTP 403）。
	CodeRegisterDisabled = 1003
	// CodeModuleDisabled 是被停用模块的端点响应码（HTTP 404 + 本码，设计 3.1）：
	// 让前端能区分「功能不存在」与「模块被停用，去设置里开启」。
	CodeModuleDisabled = 1004
	// CodeLastSpaceAdmin 是「最后一个空间管理员不可降级或移除」（HTTP 422）。
	CodeLastSpaceAdmin = 1005
	// CodeAlreadyInSpace 是「该成员已在此空间中」（HTTP 409）。
	CodeAlreadyInSpace = 1006
	// CodeSingleFamilySpace 是「已属于一个家庭空间」（当前版本每人限一个，HTTP 409）。
	CodeSingleFamilySpace = 1007
)

// BaseRange 是底座保留的业务码区间。应用自定义码必须从 2001 起，别占这段。
const (
	BaseRangeStart = 1001
	BaseRangeEnd   = 1099
	AppRangeStart  = 2001
)

// IsBase 报告码值是否落在底座保留区间（0 与 HTTP 同义码不算业务码，返回 false）。
func IsBase(code int) bool { return code >= BaseRangeStart && code <= BaseRangeEnd }

// IsApp 报告码值是否是应用自定义区间。
func IsApp(code int) bool { return code >= AppRangeStart }
