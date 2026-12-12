package backup

// dbfile_guard.go：整目录数据包与「换库文件」这类动作只对文件型库成立。
//
// 为什么要有这一层：备份恢复的核心动作是「把一个库文件原子换进位置」，
// MySQL / PostgreSQL 没有这个对象——库是服务里的一个 schema，不是一个文件。
// 没有这道闸，代码会在 PG 上照样打包出一个缺主库的数据包，用户直到恢复那天才发现
// 自己"备份"了半年空包——这是最坏的一类静默失败。
//
// 服务型库的对应能力是逻辑导出/导入，落在 cmd/dbmigrate（下一批）。

import (
	"fmt"

	"github.com/TechFunWay/appforge/core/dbdriver"
	"github.com/TechFunWay/appforge/core/dbdriver/drvsqlite"

	"gorm.io/gorm"
)

// requireDatabaseFile 检查当前连接是否可整体替换库文件；不是就返回带指引的错误。
//
// 调用时机：CreateBundle / Restore / RestoreBundle 的入口，先问再动。
func requireDatabaseFile(db *gorm.DB, action string) error {
	if db == nil {
		return fmt.Errorf("%s：库句柄为空", action)
	}
	if dbdriver.Cap(db, func(c dbdriver.Caps) bool { return c.DatabaseFile }) {
		return nil
	}
	caps, _ := dbdriver.Capabilities(db)
	return fmt.Errorf("%s：当前数据库不支持整库替换（驱动 %s，字符串比较 %s）；服务型库请改用逻辑导出 cmd/dbmigrate，整目录里的 uploads 等文件目录仍可正常归档", action, dbDriverName(db), caps.StringEquality)
}

// fileIntrospector 取文件库的元数据实现。
//
// 备份链路里很多地方拿到的是"刚从磁盘打开的另一个库"（上传的文件、包内快照），
// 不是当前服务的连接，所以只能按驱动名取实现——SQLite 是唯一有"库文件"概念的驱动。
func fileIntrospector() (dbdriver.Introspector, error) {
	return dbdriver.Introspect(drvsqlite.DriverName)
}

// dbDriverName 给错误信息取驱动名；取不到时写"未知"，不要为了报错再抛一个错。
func dbDriverName(db *gorm.DB) string {
	if db == nil || db.Dialector == nil {
		return "未知"
	}
	return db.Dialector.Name()
}
