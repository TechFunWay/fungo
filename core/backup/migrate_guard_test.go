package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"
	"github.com/TechFunWay/appforge/core/version"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// guardEnv 起一个真 SQLite 库 + 数据目录，并把版本号设成合法 SemVer：
// version.Version 默认是 dev，会让迁移计划校验失败，测不出真实分支。
func guardEnv(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	dataDir := t.TempDir()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dataDir, "guard.db")), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&database.UpgradeRecord{}, &database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE guard_items (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	prev := version.Version
	version.Version = "9.9.9"
	saved := database.Upgrades
	database.Upgrades = nil
	t.Cleanup(func() { version.Version = prev; database.Upgrades = saved })
	return db, dataDir
}

func countBackups(t *testing.T, dataDir string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dataDir, "backups", "backup_*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// guardDecision 是纯判断，边界一次列全。
func TestGuardDecision(t *testing.T) {
	cases := []struct {
		name        string
		enabled     bool
		pending     bool
		saved       string
		current     string
		haveCurrent bool
		fresh       bool
		want        bool
	}{
		{name: "开关关闭一律不拍", enabled: false, pending: true, current: "a", haveCurrent: true},
		{name: "有待执行迁移必拍", enabled: true, pending: true, saved: "a", current: "a", haveCurrent: true, want: true},
		{name: "首次纳入建立基线", enabled: true, current: "a", haveCurrent: true, want: true},
		{name: "结构变了要拍", enabled: true, saved: "a", current: "b", haveCurrent: true, want: true},
		{name: "没变不拍", enabled: true, saved: "a", current: "a", haveCurrent: true},
		{name: "指纹读不到且无迁移不拍", enabled: true, saved: "a", haveCurrent: false},
		{name: "空白指纹等同首次", enabled: true, saved: "   ", current: "a", haveCurrent: true, want: true},
		{name: "全新库不拍", enabled: true, current: "a", haveCurrent: true, fresh: true},
		{name: "全新库连待执行迁移也不拍", enabled: true, pending: true, current: "a", haveCurrent: true, fresh: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			need, reason := guardDecision(tc.enabled, tc.pending, true, tc.saved, tc.current, tc.haveCurrent, tc.fresh)
			if need != tc.want {
				t.Fatalf("need = %v, want %v", need, tc.want)
			}
			if tc.want && strings.TrimSpace(reason) == "" {
				t.Error("拍了就得给出原因，日志才有据可查")
			}
		})
	}
}

// 端到端：首次建基线 → 无变化不重复拍 → 改结构再拍 → 关开关后不拍。
func TestSnapshotBeforeMigrateFlow(t *testing.T) {
	db, dataDir := guardEnv(t)

	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 1 {
		t.Fatalf("首次应建立基线快照，实际 %d 个", got)
	}
	if err := recordSchemaFingerprint(db); err != nil {
		t.Fatal(err)
	}

	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 1 {
		t.Fatalf("结构没变不该再拍，否则每次启动堆一个文件：实际 %d 个", got)
	}

	if err := db.Exec("ALTER TABLE guard_items ADD COLUMN more TEXT").Error; err != nil {
		t.Fatal(err)
	}
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 2 {
		t.Fatalf("改结构后必须先拍快照，实际 %d 个", got)
	}
	if err := recordSchemaFingerprint(db); err != nil {
		t.Fatal(err)
	}

	if err := sysconfig.UpdateConfig(db, ConfigMigrateBackup, "false", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("ALTER TABLE guard_items ADD COLUMN offcol TEXT").Error; err != nil {
		t.Fatal(err)
	}
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 2 {
		t.Fatalf("开关关闭后不该再拍，实际 %d 个", got)
	}
}

// 只登记待执行迁移、不动结构，也必须拍（版本化迁移可能改数据，一样要回滚点）。
func TestSnapshotTriggersOnPendingUpgrade(t *testing.T) {
	db, dataDir := guardEnv(t)
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if err := recordSchemaFingerprint(db); err != nil {
		t.Fatal(err)
	}
	database.Upgrades = append(database.Upgrades, database.Upgrade{
		Module: "guardtest", Version: "1.0.0", Name: "只做数据修补",
		Upgrade: func(tx *gorm.DB) error { return nil },
	})
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 2 {
		t.Fatalf("有待执行迁移就该先拍，实际 %d 个", got)
	}
}

// 版本号非法（dev 构建）时不得每次启动都拍：只记日志，交给结构指纹那条腿。
func TestSnapshotDoesNotSpamOnDevBuild(t *testing.T) {
	db, dataDir := guardEnv(t)
	version.Version = "dev"
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if err := recordSchemaFingerprint(db); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := snapshotBeforeMigrate(db, dataDir); err != nil {
			t.Fatal(err)
		}
	}
	if got := countBackups(t, dataDir); got != 1 {
		t.Fatalf("dev 构建反复启动不该堆快照，实际 %d 个", got)
	}
}

// 快照失败必须拦住启动：无回滚地改表比服务起不来危险得多。
func TestSnapshotFailureBlocksMigration(t *testing.T) {
	db, dataDir := guardEnv(t)
	// 把备份目录做成一个普通文件，Create 必然失败（模拟磁盘/权限异常）。
	broken := filepath.Join(dataDir, "backups")
	if err := recordSchemaFingerprint(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("ALTER TABLE guard_items ADD COLUMN boom TEXT").Error; err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, configSchemaFingerprint, "故意对不上", 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("我不是目录"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := snapshotBeforeMigrate(db, dataDir); err == nil {
		t.Fatal("快照失败必须返回错误拒绝继续迁移")
	}
}

// 首次安装：库里还没表，就不该留一个空备份文件在数据目录里。
func TestSnapshotSkipsFreshInstall(t *testing.T) {
	dataDir := t.TempDir()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dataDir, "fresh.db")), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	prev := version.Version
	version.Version = "9.9.9"
	t.Cleanup(func() { version.Version = prev })

	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 0 {
		t.Fatalf("全新库不该拍快照，实际 %d 个", got)
	}
	// 建完表并记录指纹后，第二次启动仍然不拍。
	if err := db.AutoMigrate(&database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := recordSchemaFingerprint(db); err != nil {
		t.Fatal(err)
	}
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if got := countBackups(t, dataDir); got != 0 {
		t.Fatalf("结构没变仍不该拍，实际 %d 个", got)
	}
}

// 服务型库（没有物理快照能力）：守卫必须放行并交给上层警告，绝不拦启动。
// 否则"换到 MySQL 不改代码"就变成"换过去以后永远不能升级"。
func TestGuardSkipsWithoutSnapshotCapability(t *testing.T) {
	snapshotCases := []struct {
		name           string
		pending        bool
		saved, current string
	}{
		{"有待执行迁移", true, "a", "b"},
		{"结构变了", false, "a", "b"},
	}
	for _, tc := range snapshotCases {
		t.Run(tc.name, func(t *testing.T) {
			need, _ := guardDecision(true, tc.pending, false, tc.saved, tc.current, true, false)
			if need {
				t.Fatal("无快照能力的库不该拍，更不该报错")
			}
		})
	}
}
