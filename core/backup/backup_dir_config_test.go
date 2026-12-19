package backup

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/sysconfig"
)

// 系统配置 backup_dir 是可配置备份目录的唯一来源：Dir() 必须跟随它，
// 创建 / 列表 / 下载都落新目录；空串与相对路径脏值安全回落默认。
func TestBackupDirConfigDrivesCreateAndList(t *testing.T) {
	r, db, dir := setup(t)
	custom := filepath.Join(t.TempDir(), "chosen-backups")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, backupDirKey, custom, 0); err != nil {
		t.Fatal(err)
	}
	if got := Dir(dir); got != custom {
		t.Fatalf("Dir() = %q，期望系统配置的 %q", got, custom)
	}

	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/backups", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("create status = %d, body = %s", resp.Code, resp.Body.String())
	}
	if entries, err := os.ReadDir(custom); err != nil || len(entries) == 0 {
		t.Fatalf("新备份没有落进自定义目录 %s: %v", custom, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, dirName)); len(entries) != 0 {
		t.Fatalf("默认目录不应再收到新备份: %v", entries)
	}
	items, err := List(dir)
	if err != nil || len(items) != 1 {
		t.Fatalf("List() 应读到自定义目录里的 1 份备份: %v %v", items, err)
	}
	resp = httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/backups", nil))
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), custom) {
		t.Fatalf("GET /backups 的 dir 没跟随 backup_dir: %d %s", resp.Code, resp.Body.String())
	}

	// 相对路径脏值：不能让 Dir 变成进程当前目录下的相对路径，回落默认。
	if err := sysconfig.UpdateConfig(db, backupDirKey, "relative/evil", 0); err != nil {
		t.Fatal(err)
	}
	if got := Dir(dir); got != filepath.Join(dir, dirName) {
		t.Fatalf("相对路径脏值应回落默认目录，得到 %q", got)
	}
	// 清空恢复默认。
	if err := sysconfig.UpdateConfig(db, backupDirKey, "", 0); err != nil {
		t.Fatal(err)
	}
	if got := Dir(dir); got != filepath.Join(dir, dirName) {
		t.Fatalf("清空 backup_dir 后应回默认目录，得到 %q", got)
	}
}

// 迁移前自动快照也必须落到用户选的备份目录：BeforeMigrate 在挂路由前运行，
// 必须先接上 dbRef，否则会静默落回默认目录。
func TestBeforeMigrateSnapshotHonorsBackupDir(t *testing.T) {
	db, dataDir := guardEnv(t)
	custom := filepath.Join(t.TempDir(), "migrate-backup-dir")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, backupDirKey, custom, 0); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, configSchemaFingerprint, strings.Repeat("x", 64), 0); err != nil {
		t.Fatal(err)
	}
	if err := feature.RunBeforeMigrate(&feature.Context{DB: db, DataDir: dataDir}); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(custom, "backup_*.db")); len(files) == 0 {
		t.Fatalf("迁移前快照没有落进自定义目录 %s", custom)
	}
	if files, _ := filepath.Glob(filepath.Join(dataDir, dirName, "backup_*.db")); len(files) != 0 {
		t.Fatalf("迁移前快照不应落进默认目录: %v", files)
	}
}
