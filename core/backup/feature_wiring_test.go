package backup

import (
	"path/filepath"
	"testing"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/feature"
	"github.com/TechFunWay/appforge/core/sysconfig"
)

// 这一条测的是**接线**，不是函数本身：曾经发生过「recordSchemaFingerprint 写好了，
// 但备份件的 AfterMigrate 里那行因为文本替换没匹配上而根本没插进去」——
// 单元测自己调函数照样绿，真机却是每次启动多一个备份文件。所以必须从注册表
// 走一遍件钩子，确认指纹真的落进库。
func TestBackupFeatureWiringRecordsFingerprint(t *testing.T) {
	db, dataDir := guardEnv(t)
	if err := db.AutoMigrate(&database.SystemConfig{}); err != nil {
		t.Fatal(err)
	}

	// 注册表里必须有 backup（本包 init 登记）
	var found bool
	for _, v := range feature.Statuses() {
		if v.ID == "backup" && v.Enabled {
			found = true
		}
	}
	if !found {
		t.Fatal("备件事件没登记进注册表，钩子永远不会被调用")
	}

	if err := feature.RunAfterMigrate(&feature.Context{DB: db, DataDir: dataDir}); err != nil {
		t.Fatal(err)
	}
	saved, err := sysconfig.GetConfig(db, configSchemaFingerprint, 0)
	if err != nil {
		t.Fatalf("读指纹失败（内部键没注册好？）：%v", err)
	}
	if len(saved) != 64 {
		t.Fatalf("AfterMigrate 之后必须写入结构指纹，实际 %q", saved)
	}

	// 指纹写进去之后，同一结构再走一次迁移前钩子：不该再拍快照
	before := len(mustGlob(t, dataDir))
	if err := snapshotBeforeMigrate(db, dataDir); err != nil {
		t.Fatal(err)
	}
	if after := len(mustGlob(t, dataDir)); after != before {
		t.Fatalf("结构没变却多拍了快照：%d → %d", before, after)
	}
}

func mustGlob(t *testing.T, dataDir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dataDir, "backups", "backup_*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}
