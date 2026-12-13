package backup

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/model"
	"github.com/TechFunWay/appforge/core/sysconfig"
)

// assertNoBundleTxn 断言数据目录里没有遗留恢复事务目录。
func assertNoBundleTxn(t *testing.T, dataDir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dataDir, ".bundle-restore-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("恢复事务目录残留: %v", matches)
	}
}

// withBundleRename 临时替换换名函数（注入中途失败），返回还原函数。
func withBundleRename(t *testing.T, fn func(oldPath, newPath string) error) func() {
	t.Helper()
	previous := bundleRename
	bundleRename = fn
	return func() { bundleRename = previous }
}

// bundleSwapFixture 是换入流程的低层测试现场：当前库/当前附件目录 + 暂存的新库/新附件。
type bundleSwapFixture struct {
	dataDir  string
	dbPath   string
	uploads  string
	staging  string
	manifest *BundleManifest
	stagedDB string
}

// newBundleSwapFixture 造两套真实可打开的 SQLite：当前库标记 current-marker，
// 暂存库标记 from-bundle-marker，便于断言换的是哪一份。
func newBundleSwapFixture(t *testing.T) *bundleSwapFixture {
	t.Helper()
	dataDir := t.TempDir()
	dbDir := filepath.Join(dataDir, "db")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "app.db")
	seedBundleDatabase(t, dbPath, "current-marker")
	uploads := filepath.Join(dataDir, "uploads")
	writeBundleTestFile(t, filepath.Join(uploads, "old.txt"), "OLD-UPLOAD")

	preserveBundleGlobals(t, dbPath, uploads)

	staging := filepath.Join(dataDir, "stage")
	if err := os.MkdirAll(filepath.Join(staging, bundleDatabaseDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(staging, bundleFilesDir, "uploads"), 0o700); err != nil {
		t.Fatal(err)
	}
	stagedDB := filepath.Join(staging, bundleDatabaseDir, "app.db")
	seedBundleDatabase(t, stagedDB, "from-bundle-marker")
	writeBundleTestFile(t, filepath.Join(staging, bundleFilesDir, "uploads", "new.txt"), "NEW-UPLOAD")

	manifest := &BundleManifest{
		Format:        BundleFormat,
		FormatVersion: BundleFormatVersion,
		Database:      BundleDatabaseInfo{FileName: "app.db", Path: bundleDatabaseDir + "/app.db"},
		Trees:         []BundleTreeInfo{{Name: "uploads", Path: bundleFilesDir + "/uploads"}},
	}
	return &bundleSwapFixture{
		dataDir: dataDir, dbPath: dbPath, uploads: uploads, staging: staging,
		manifest: manifest, stagedDB: stagedDB,
	}
}

// seedBundleDatabase 建一个能通过必备表校验的真实库，并写入 site_title 标记。
func seedBundleDatabase(t *testing.T, dbPath, marker string) {
	t.Helper()
	db, err := database.InitDB(dbPath)
	if err != nil {
		t.Fatalf("init %s: %v", dbPath, err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatal(err)
	}
	if err := sysconfig.UpdateConfig(db, "site_title", marker, 0); err != nil {
		t.Fatal(err)
	}
	if err := database.CloseDB(db); err != nil {
		t.Fatal(err)
	}
}

// readBundleDatabaseMarker 只读打开库取 site_title（用于断言当前活的是哪一份数据）。
func readBundleDatabaseMarker(t *testing.T, dbPath string) string {
	t.Helper()
	db, err := database.InitDB(dbPath)
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer database.CloseDB(db)
	return readBundleMarker(t, db)
}

// errBundleInjected 是测试注入的失败原因。
var errBundleInjected = errors.New("注入的换名失败")

// TestBundleSwapRollsBackAtEveryFailurePoint 逐个注入换名失败，要求每一步失败后
// 库与附件目录都回到恢复前状态，且不留恢复事务目录。
func TestBundleSwapRollsBackAtEveryFailurePoint(t *testing.T) {
	cases := []struct {
		name string
		fail func(f *bundleSwapFixture, oldPath, newPath string) bool
	}{
		{name: "停放主库失败", fail: func(f *bundleSwapFixture, oldPath, _ string) bool { return oldPath == f.dbPath }},
		{name: "停放附件目录失败", fail: func(f *bundleSwapFixture, oldPath, _ string) bool { return oldPath == f.uploads }},
		{name: "安装新主库失败", fail: func(f *bundleSwapFixture, oldPath, newPath string) bool {
			return oldPath == f.stagedDB && newPath == f.dbPath
		}},
		{name: "安装新附件目录失败", fail: func(f *bundleSwapFixture, oldPath, newPath string) bool {
			return filepath.Base(oldPath) == "uploads" && newPath == f.uploads
		}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			fixture := newBundleSwapFixture(t)
			targets, err := bundleSwapTargets(fixture.dataDir, fixture.staging, fixture.manifest)
			if err != nil {
				t.Fatalf("组装换入目标: %v", err)
			}
			restore := withBundleRename(t, func(oldPath, newPath string) error {
				if tc.fail(fixture, oldPath, newPath) {
					return errBundleInjected
				}
				return os.Rename(oldPath, newPath)
			})
			defer restore()

			err = swapBundleTargets(fixture.dataDir, fixture.staging, targets, fixture.manifest)
			if !errors.Is(err, errBundleInjected) {
				t.Fatalf("err = %v, want injected failure", err)
			}
			if strings.Contains(err.Error(), "未完整回滚") {
				t.Fatalf("这一轮回滚本应成功: %v", err)
			}
			if got := readBundleDatabaseMarker(t, fixture.dbPath); got != "current-marker" {
				t.Fatalf("回滚后主库标记 = %q, want current-marker", got)
			}
			raw, err := os.ReadFile(filepath.Join(fixture.uploads, "old.txt"))
			if err != nil || string(raw) != "OLD-UPLOAD" {
				t.Fatalf("回滚后附件不符: %q %v", raw, err)
			}
			if _, err := os.Stat(filepath.Join(fixture.uploads, "new.txt")); !os.IsNotExist(err) {
				t.Fatalf("恢复的新附件没被撤走: %v", err)
			}
			assertNoBundleTxn(t, fixture.dataDir)
		})
	}
}

// TestBundleSwapRollsBackWhenInstalledDatabaseInvalid 覆盖更隐蔽的一类失败：
// 每次 rename 都成功，但换进来的主库根本打不开。此时必须整体回滚，
// 不允许出现「新库 + 旧附件」或「打不开的库」。
func TestBundleSwapRollsBackWhenInstalledDatabaseInvalid(t *testing.T) {
	fixture := newBundleSwapFixture(t)
	if err := os.WriteFile(fixture.stagedDB, []byte("这不是 SQLite 文件"), 0o600); err != nil {
		t.Fatal(err)
	}
	targets, err := bundleSwapTargets(fixture.dataDir, fixture.staging, fixture.manifest)
	if err != nil {
		t.Fatalf("组装换入目标: %v", err)
	}
	err = swapBundleTargets(fixture.dataDir, fixture.staging, targets, fixture.manifest)
	if err == nil || !strings.Contains(err.Error(), "验证恢复数据失败") {
		t.Fatalf("打不开的新库必须导致整体失败: %v", err)
	}
	if strings.Contains(err.Error(), "未完整回滚") {
		t.Fatalf("回滚本应成功: %v", err)
	}
	if got := readBundleDatabaseMarker(t, fixture.dbPath); got != "current-marker" {
		t.Fatalf("回滚后主库标记 = %q", got)
	}
	if _, err := os.Stat(filepath.Join(fixture.uploads, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("新附件没被撤走: %v", err)
	}
	assertNoBundleTxn(t, fixture.dataDir)
}

// TestBundleRestoreRollsBackWholeBundle 从顶层入口验证：附件目录换入失败时，
// 已经换好的主库也必须退回恢复前状态，并安排进程重启（连接池已关）。
func TestBundleRestoreRollsBackWholeBundle(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.txt"), "packed-bytes")
	seedBundleMarker(t, env.db, "packed-marker")
	name := createBundleViaAPI(t, env, "")

	seedBundleMarker(t, env.db, "broken-marker")
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.txt"), "broken-bytes")

	restore := withBundleRename(t, func(oldPath, newPath string) error {
		// 只让「把包里的主库装到活动路径」这一步失败；回滚时把旧库放回活动路径
		// 的 oldPath 带 .bundle-old- 前缀，不在注入门内，必须能正常回滚。
		if strings.Contains(oldPath, bundleDatabaseDir) && newPath == env.dbPath {
			return errBundleInjected
		}
		return os.Rename(oldPath, newPath)
	})
	defer restore()

	pre, err := RestoreBundle(env.dataDir, name)
	if !errors.Is(err, errBundleRestoreFailed) {
		t.Fatalf("换入失败必须报 errBundleRestoreFailed: %v", err)
	}
	if strings.Contains(err.Error(), "未完整回滚") {
		t.Fatalf("回滚本应成功: %v", err)
	}
	if !bundleNamePattern.MatchString(pre) {
		t.Fatalf("恢复前快照名不合规: %q", pre)
	}
	select {
	case <-env.exits:
	case <-time.After(5 * time.Second):
		t.Fatal("关库后的失败必须安排进程退出")
	}
	// 库与附件都停在「恢复前」那一刻：不是包里的数据，也不是半成品。
	if got := readBundleDatabaseMarker(t, env.dbPath); got != "broken-marker" {
		t.Fatalf("回滚后主库标记 = %q, want broken-marker", got)
	}
	raw, err := os.ReadFile(filepath.Join(env.uploads, "a.txt"))
	if err != nil || string(raw) != "broken-bytes" {
		t.Fatalf("回滚后附件不符: %q %v", raw, err)
	}
	if bundles, err := ListBundles(env.dataDir); err != nil || len(bundles) != 2 {
		t.Fatalf("应当只剩原包与恢复前快照: %+v %v", bundles, err)
	}
	assertNoBundleScratch(t, env.dataDir)
}

// TestBundleRollbackFailureKeepsSceneAndReports500 覆盖最坏情况：连回滚都做不完
// （磁盘/权限异常）。要求绝不报成功、现场全部保留、日志里写明阶段与路径。
func TestBundleRollbackFailureKeepsSceneAndReports500(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.txt"), "packed-bytes")
	seedBundleMarker(t, env.db, "packed-marker")
	name := createBundleViaAPI(t, env, "")
	seedBundleMarker(t, env.db, "broken-marker")

	var parkedUploads string
	restore := withBundleRename(t, func(oldPath, newPath string) error {
		if newPath != env.uploads {
			return os.Rename(oldPath, newPath)
		}
		if strings.Contains(oldPath, ".bundle-stage-") {
			// 装新附件目录这一步失败，触发整体回滚
			return errBundleInjected
		}
		if strings.Contains(filepath.Base(oldPath), ".bundle-old-") {
			// 回滚时把旧附件放回去也失败 → 必须报「未完整回滚」并保留现场
			parkedUploads = oldPath
			return errBundleInjected
		}
		return os.Rename(oldPath, newPath)
	})
	defer restore()

	resp := doBundleRequest(t, env.router, http.MethodPost, "/api/backups/bundle/"+name+"/restore", "")
	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("回滚不完整必须 500: %d %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), `"ok":true`) {
		t.Fatalf("回滚不完整不得返回成功: %s", resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "未能完整回滚") {
		t.Fatalf("报错要写清未完整回滚: %s", resp.Body.String())
	}
	if parkedUploads == "" {
		t.Fatal("注入点没有被命中")
	}
	// 现场保留：停放的旧附件目录、暂存目录、事务目录与日志都在
	if _, err := os.Lstat(parkedUploads); err != nil {
		t.Fatalf("旧附件现场被删掉了: %v", err)
	}
	// 能回滚的部分必须已回滚：主库回到恢复前那一刻
	if got := readBundleDatabaseMarker(t, env.dbPath); got != "broken-marker" {
		t.Fatalf("未完整回滚时主库也应退回恢复前: %q", got)
	}
	stages, err := filepath.Glob(filepath.Join(env.dataDir, ".bundle-stage-*"))
	if err != nil || len(stages) != 1 {
		t.Fatalf("暂存目录应当保留待人工处理: %v %v", stages, err)
	}
	txns, err := filepath.Glob(filepath.Join(env.dataDir, ".bundle-restore-*", "journal.json"))
	if err != nil || len(txns) != 1 {
		t.Fatalf("恢复事务日志应当保留: %v %v", txns, err)
	}
	journal, err := readBundleRestoreJournal(txns[0])
	if err != nil {
		t.Fatal(err)
	}
	if journal.Phase != bundlePhaseRollbackFailed || journal.LastError == "" {
		t.Fatalf("日志阶段不符: %+v", journal)
	}
}

// TestBundleConcurrentRestoreOnlyOneWins 同一数据目录并发两个恢复：只成一个，
// 另一个必须立刻拿到「正在进行中」而不是排队后把现场踩烂。
func TestBundleConcurrentRestoreOnlyOneWins(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.txt"), "packed-bytes")
	seedBundleMarker(t, env.db, "packed-marker")
	name := createBundleViaAPI(t, env, "")
	seedBundleMarker(t, env.db, "broken-marker")

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	restore := withBundleRename(t, func(oldPath, newPath string) error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return os.Rename(oldPath, newPath)
	})
	defer restore()

	winner := make(chan error, 1)
	go func() {
		_, err := RestoreBundle(env.dataDir, name)
		winner <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("第一个恢复没有进入换入阶段")
	}

	if _, err := RestoreBundle(env.dataDir, name); !errors.Is(err, errBundleBusy) {
		close(release)
		t.Fatalf("并发恢复应该被互斥挡掉: %v", err)
	}
	close(release)

	select {
	case err := <-winner:
		if err != nil {
			t.Fatalf("抢到锁的恢复应当成功: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("第一个恢复没有结束")
	}
	select {
	case <-env.exits:
	case <-time.After(5 * time.Second):
		t.Fatal("恢复成功后没有安排退出")
	}
	if got := readBundleDatabaseMarker(t, env.dbPath); got != "packed-marker" {
		t.Fatalf("主库标记 = %q, want packed-marker", got)
	}
	assertNoBundleScratch(t, env.dataDir)
}

// TestBundleConcurrentCreateBlockedByRestore 打包与恢复共用同一把互斥锁。
func TestBundleConcurrentCreateBlockedByRestore(t *testing.T) {
	env := bundleSetup(t)
	if _, err := CreateBundle(env.db, env.dataDir, BundleOptions{}); err != nil {
		t.Fatal(err)
	}
	bundleOpMu.Lock()
	_, err := CreateBundle(env.db, env.dataDir, BundleOptions{})
	bundleOpMu.Unlock()
	if !errors.Is(err, errBundleBusy) {
		t.Fatalf("已有操作在跑时打包应该直接被挡: %v", err)
	}
}

// TestBundleCoexistsWithLegacySingleDbRestore 回归：老用户只有 .db 单库备份，
// 它必须仍能被现有 Restore 恢复；两类列表、保留清理都不许互相掺和。
func TestBundleCoexistsWithLegacySingleDbRestore(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "keep.txt"), "KEEP")
	seedBundleMarker(t, env.db, "legacy-old")
	legacyName, err := Create(env.db, env.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	bundleName := createBundleViaAPI(t, env, "")

	if legacy, err := List(env.dataDir); err != nil || len(legacy) != 1 || legacy[0].Name != legacyName {
		t.Fatalf("单库列表被数据包污染: %+v %v", legacy, err)
	}
	if bundles, err := ListBundles(env.dataDir); err != nil || len(bundles) != 1 || bundles[0].Name != bundleName {
		t.Fatalf("数据包列表不符: %+v %v", bundles, err)
	}
	if n, err := Prune(env.dataDir, 1); err != nil || n != 0 {
		t.Fatalf("Prune 不该动数据包: %v %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(Dir(env.dataDir), bundleName)); err != nil {
		t.Fatalf("Prune 误删数据包: %v", err)
	}

	seedBundleMarker(t, env.db, "legacy-new")
	previousExit := exitHook
	exited := make(chan struct{}, 1)
	exitHook = func() {
		select {
		case exited <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { exitHook = previousExit })

	pre, err := Restore(env.dataDir, legacyName)
	if err != nil || pre == "" {
		t.Fatalf("旧格式单库备份恢复失败: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("旧格式恢复没有安排退出")
	}
	if got := readBundleDatabaseMarker(t, env.dbPath); got != "legacy-old" {
		t.Fatalf("旧格式恢复后标记 = %q", got)
	}
	raw, err := os.ReadFile(filepath.Join(env.uploads, "keep.txt"))
	if err != nil || string(raw) != "KEEP" {
		t.Fatalf("单库恢复改变了附件目录（不该）: %q %v", raw, err)
	}
	if bundles, err := ListBundles(env.dataDir); err != nil || len(bundles) != 1 {
		t.Fatalf("旧格式恢复不该产出数据包: %+v %v", bundles, err)
	}
}

// TestRecoverInterruptedBundleRestoreRollsBack 覆盖「换库换到一半被 kill -9」：
// 下次启动必须按事务日志退回恢复前状态，绝不允许新库配旧附件。
func TestRecoverInterruptedBundleRestoreRollsBack(t *testing.T) {
	fixture := newBundleSwapFixture(t)
	parked := fixture.dbPath + ".bundle-old-crash"
	if err := os.Rename(fixture.dbPath, parked); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fixture.stagedDB, fixture.dbPath); err != nil {
		t.Fatal(err)
	}
	parkRoot := filepath.Join(fixture.dataDir, ".bundle-restore-crash")
	if err := os.MkdirAll(parkRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := &bundleRestoreJournal{
		Version:     bundleJournalVersion,
		Phase:       bundlePhaseSwapping,
		DataDir:     fixture.dataDir,
		StagingRoot: fixture.staging,
		ParkRoot:    parkRoot,
		Targets: []bundleSwapTarget{
			{Kind: bundleKindDatabase, Name: "database", Target: fixture.dbPath, Staged: fixture.stagedDB, Old: parked, Existed: true, OldMoved: true, Installed: true},
			{Kind: bundleKindSidecar, Name: "sidecar-wal", Target: fixture.dbPath + "-wal"},
			{Kind: bundleKindTree, Name: "uploads", Target: fixture.uploads, Staged: filepath.Join(fixture.staging, bundleFilesDir, "uploads")},
		},
	}
	if err := writeBundleRestoreJournal(journal); err != nil {
		t.Fatal(err)
	}
	if got := readBundleDatabaseMarker(t, fixture.dbPath); got != "from-bundle-marker" {
		t.Fatalf("现场准备有误: %q", got)
	}

	recovered, err := RecoverInterruptedBundleRestore(fixture.dataDir)
	if err != nil || !recovered {
		t.Fatalf("recovered=%v err=%v", recovered, err)
	}
	if got := readBundleDatabaseMarker(t, fixture.dbPath); got != "current-marker" {
		t.Fatalf("续命回滚没有退回旧库: %q", got)
	}
	if _, err := os.Stat(filepath.Join(fixture.uploads, "old.txt")); err != nil {
		t.Fatalf("附件目录被动了: %v", err)
	}
	if _, err := os.Stat(parked); !os.IsNotExist(err) {
		t.Fatalf("停放的旧库残留: %v", err)
	}
	assertNoBundleTxn(t, fixture.dataDir)
	if _, err := os.Stat(fixture.staging); !os.IsNotExist(err) {
		t.Fatalf("暂存目录残留: %v", err)
	}
}

// TestRecoverInterruptedBundleRestoreToleratesIntentWithoutRename 覆盖「日志已写停放意图、
// rename 还没落地就崩」：原路径仍在时必须按「没搬过」处理，不能让服务卡在起不来。
func TestRecoverInterruptedBundleRestoreToleratesIntentWithoutRename(t *testing.T) {
	fixture := newBundleSwapFixture(t)
	parkRoot := filepath.Join(fixture.dataDir, ".bundle-restore-intent")
	if err := os.MkdirAll(parkRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := &bundleRestoreJournal{
		Version:     bundleJournalVersion,
		Phase:       bundlePhaseSwapping,
		DataDir:     fixture.dataDir,
		StagingRoot: fixture.staging,
		ParkRoot:    parkRoot,
		Targets: []bundleSwapTarget{
			// OldMoved=true 但 Old 不存在：故意模拟「意图已落盘、rename 未执行」。
			{Kind: bundleKindDatabase, Name: "database", Target: fixture.dbPath, Staged: fixture.stagedDB,
				Old: fixture.dbPath + ".bundle-old-intent", Existed: true, OldMoved: true},
			{Kind: bundleKindSidecar, Name: "sidecar-wal", Target: fixture.dbPath + "-wal"},
			{Kind: bundleKindTree, Name: "uploads", Target: fixture.uploads, Staged: filepath.Join(fixture.staging, bundleFilesDir, "uploads")},
		},
	}
	if err := writeBundleRestoreJournal(journal); err != nil {
		t.Fatal(err)
	}

	recovered, err := RecoverInterruptedBundleRestore(fixture.dataDir)
	if err != nil || !recovered {
		t.Fatalf("意图未落地时不该判回滚失败: recovered=%v err=%v", recovered, err)
	}
	if got := readBundleDatabaseMarker(t, fixture.dbPath); got != "current-marker" {
		t.Fatalf("原库被动了: %q", got)
	}
	if _, err := os.Stat(filepath.Join(fixture.uploads, "old.txt")); err != nil {
		t.Fatalf("附件目录被动了: %v", err)
	}
	assertNoBundleTxn(t, fixture.dataDir)
}

// TestRecoverInterruptedBundleRestoreKeepsCommitted 已提交阶段的遗留只清现场，
// 不能把成功的新数据又滚回去（那等于偷偷否掉一次已经生效的恢复）。
func TestRecoverInterruptedBundleRestoreKeepsCommitted(t *testing.T) {
	fixture := newBundleSwapFixture(t)
	parked := fixture.dbPath + ".bundle-old-committed"
	if err := os.WriteFile(parked, []byte("OLD DB BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fixture.stagedDB, fixture.dbPath); err != nil {
		t.Fatal(err)
	}
	parkRoot := filepath.Join(fixture.dataDir, ".bundle-restore-done")
	if err := os.MkdirAll(parkRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	targets := []bundleSwapTarget{{
		Kind: bundleKindDatabase, Name: "database", Target: fixture.dbPath,
		Old: parked, Existed: true, OldMoved: true, Installed: true,
	}, {
		Kind: bundleKindSidecar, Name: "sidecar-wal", Target: fixture.dbPath + "-wal",
	}, {
		Kind: bundleKindTree, Name: "uploads", Target: fixture.uploads,
		Staged: filepath.Join(fixture.staging, bundleFilesDir, "uploads"),
	}}
	journal := &bundleRestoreJournal{
		Version: bundleJournalVersion, Phase: bundlePhaseCommitted,
		DataDir: fixture.dataDir, StagingRoot: fixture.staging, ParkRoot: parkRoot,
		Targets: targets,
	}
	if err := writeBundleRestoreJournal(journal); err != nil {
		t.Fatal(err)
	}

	recovered, err := RecoverInterruptedBundleRestore(fixture.dataDir)
	if err != nil || !recovered {
		t.Fatalf("recovered=%v err=%v", recovered, err)
	}
	if got := readBundleDatabaseMarker(t, fixture.dbPath); got != "from-bundle-marker" {
		t.Fatalf("已提交的恢复被回滚了: %q", got)
	}
	if _, err := os.Stat(parked); !os.IsNotExist(err) {
		t.Fatalf("旧现场没清干净: %v", err)
	}
	assertNoBundleTxn(t, fixture.dataDir)
}

// TestRecoverInterruptedBundleRestoreRefusesUnsafeJournal 日志读不懂时宁可报错，
// 不能猜着删现场。
func TestRecoverInterruptedBundleRestoreRefusesUnsafeJournal(t *testing.T) {
	dataDir := t.TempDir()
	parkRoot := filepath.Join(dataDir, ".bundle-restore-broken")
	if err := os.MkdirAll(parkRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundleRestoreJournalPath(parkRoot), []byte("{ 坏 JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := RecoverInterruptedBundleRestore(dataDir)
	if err == nil || !strings.Contains(err.Error(), "无法安全处理") {
		t.Fatalf("坏日志必须报错: %v", err)
	}
	if _, err := os.Stat(parkRoot); err != nil {
		t.Fatalf("报错后现场必须保留: %v", err)
	}
}

// TestBundleSizeLimitIsEnforced 体积上限必须拦住，且不留半个包。
func TestBundleSizeLimitIsEnforced(t *testing.T) {
	env := bundleSetup(t)
	if err := sysconfig.UpdateConfig(env.db, bundleMaxSizeKey, "1", 0); err != nil {
		t.Fatal(err)
	}
	writeBundleTestFile(t, filepath.Join(env.uploads, "big.bin"), strings.Repeat("y", 2<<20))
	resp := doBundleRequest(t, env.router, http.MethodPost, "/api/backups/bundle", "")
	if resp.Code == http.StatusOK {
		t.Fatalf("超过体积上限不该成功: %s", resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "超过") {
		t.Fatalf("报错要说明超限: %d %s", resp.Code, resp.Body.String())
	}
	if bundles, err := ListBundles(env.dataDir); err != nil || len(bundles) != 0 {
		t.Fatalf("失败的打包留下了包: %+v %v", bundles, err)
	}
	assertNoBundleScratch(t, env.dataDir)
}

// TestBundleRequiredTableBlocksPacking 业务追加的必备表缺失时，宁可打不出包。
func TestBundleRequiredTableBlocksPacking(t *testing.T) {
	env := bundleSetup(t)
	// 必备表登记进的是全局注册表（core/model）：不清理会污染后续所有用例的打包，
	// 必须快照-还原（旧实现靠包内切片同样有这个问题，只是文件顺序恰好掩盖了）。
	snap := model.Snapshot()
	t.Cleanup(func() { model.Restore(snap) })
	RegisterBundleRequiredTable("t_absent_table")
	_, err := CreateBundle(env.db, env.dataDir, BundleOptions{})
	if err == nil || !strings.Contains(err.Error(), "t_absent_table") {
		t.Fatalf("缺必备表必须拒绝打包: %v", err)
	}
}
