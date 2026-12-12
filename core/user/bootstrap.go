package user

import (
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/response"
	"github.com/TechFunWay/appforge/core/sysconfig"
)

// HandleBootstrap 把 SPA 首屏必需的公开配置、初始化状态和当前会话合成一次请求。
// fnOS 模式下附带真实服务端口；不返回隐式网关身份或 session_source，保持
// AppForge「飞牛身份只在用户显式确认后使用」的边界。
func HandleBootstrap(db *gorm.DB, fnOSApp bool, servicePort string) gin.HandlerFunc {
	return func(c *gin.Context) {
		configs, err := sysconfig.GetPublicConfigs(db)
		if err != nil {
			response.ErrorInternal(c, "读取公开配置失败")
			return
		}
		var accountCount int64
		if err := db.Model(&database.User{}).Count(&accountCount).Error; err != nil {
			response.ErrorInternal(c, "检查初始化状态失败")
			return
		}

		requireLogin := configs["require_login"]
		if requireLogin == "" {
			requireLogin = "true"
		}
		data := gin.H{
			"setup_required": accountCount == 0,
			"configs":        configs,
			"auth":           CheckAuth(db, c.GetUint("userID"), requireLogin),
			"fnos_app":       fnOSApp,
		}
		if fnOSApp {
			data["service_port"] = servicePort
		}
		response.Success(c, data)
	}
}
