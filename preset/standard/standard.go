package standard

import (
	// 可插拔件：空白导入即装配。顺序无所谓，真正的装配序由各件 Needs 的拓扑排序决定。
	_ "github.com/TechFunWay/fungo/core/authz"
	_ "github.com/TechFunWay/fungo/core/backup"
	_ "github.com/TechFunWay/fungo/core/businessconfig"
	_ "github.com/TechFunWay/fungo/core/notify"
	_ "github.com/TechFunWay/fungo/core/search"
	_ "github.com/TechFunWay/fungo/core/space"
	_ "github.com/TechFunWay/fungo/core/stats"
	_ "github.com/TechFunWay/fungo/core/task"
	_ "github.com/TechFunWay/fungo/core/timeline"
	_ "github.com/TechFunWay/fungo/core/update"

	"github.com/TechFunWay/fungo/core/search"
	"github.com/TechFunWay/fungo/core/space"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// init 做一处跨件接线：全局搜索要按「当前空间」过滤，但 core/search 按纪律不
// import core/space（同层不互相依赖，它自己的 layering 测试会拦），所以由装配层
// 把中间件工厂递进去。
//
// 用 CurrentSpaceOptional（尽力解析）而不是 CurrentSpaceScope（解不出即 404）：
// 后者会把不用空间语义的单租户应用（备忘录、用药管理这类）的搜索入口一起打死。
// 没注入或解不出时 SpaceID 为 0，带空间语义的源自然搜不到东西——失败关闭，
// 不是「全库都能搜到」。
func init() {
	search.SetSpaceMiddleware(func(db *gorm.DB) gin.HandlerFunc {
		return space.CurrentSpaceOptional(db)
	})
}
