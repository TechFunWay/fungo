package backup

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestBundleAdvisoryTableDoesNotBlockRestore 锁死底座新增表的兼容口径（2026-12-11）：
// 「运行时提示表」缺失只记 WARN，绝不拦恢复。
//
// 反面就是曾经踩到的坑：底座把自己每轮新增的表登记成硬必备表，用户升级应用之后
// 再拿升级前打的备份包来恢复，会因为包里根本没有那张新表而被整体拒绝——
// 底座一升级就把用户的历史备份判成了废文件。硬必备只该留给
// 「缺了就说明这不是本应用的库」的表（users / system_configs 与业务模块的首日表）。
func TestBundleAdvisoryTableDoesNotBlockRestore(t *testing.T) {
	env := bundleSetup(t)
	// 两档清单都是包级变量：先存快照，用例结束原样还回去，别污染同包其它用例。
	hard := append([]string(nil), bundleRegisteredTables...)
	advisory := append([]string(nil), bundleAdvisoryTables...)
	t.Cleanup(func() {
		bundleMetaMu.Lock()
		bundleRegisteredTables = hard
		bundleAdvisoryTables = advisory
		bundleMetaMu.Unlock()
	})

	seedBundleMarker(t, env.db, "advisory-marker")
	writeBundleTestFile(t, filepath.Join(env.uploads, "keep.txt"), "keep-bytes")

	created, err := CreateBundle(env.db, env.dataDir, BundleOptions{})
	if err != nil {
		t.Fatalf("打包: %v", err)
	}
	name := created.Name

	// 打包之后才登记提示表，等价于「这个包是旧版本打的，那张表当时还不存在」。
	RegisterBundleAdvisoryTable("t_added_after_the_backup")
	if !strings.Contains(strings.Join(bundleAdvisoryTablesSnapshot(), ","), "t_added_after_the_backup") {
		t.Fatalf("提示表没进清单: %v", bundleAdvisoryTablesSnapshot())
	}
	// 重复登记必须去重（底座装配路径可能被跑两次）。
	before := len(bundleAdvisoryTablesSnapshot())
	RegisterBundleAdvisoryTable("t_added_after_the_backup")
	if after := len(bundleAdvisoryTablesSnapshot()); after != before {
		t.Fatalf("重复登记应去重：%d → %d", before, after)
	}

	if _, err := RestoreBundle(env.dataDir, name); err != nil {
		t.Fatalf("缺提示表不得阻断恢复: %v", err)
	}
	assertNoBundleTxn(t, env.dataDir)
}

// TestBundleRequiredTableStillBlocks 另一头也要守住：硬必备表缺失必须继续拦，
// 否则「拿别的应用的库恢复」这种真事故就没人管了。
func TestBundleRequiredTableStillBlocks(t *testing.T) {
	env := bundleSetup(t)
	created, err := CreateBundle(env.db, env.dataDir, BundleOptions{})
	if err != nil {
		t.Fatalf("打包: %v", err)
	}
	name := created.Name
	hard := append([]string(nil), bundleRegisteredTables...)
	t.Cleanup(func() {
		bundleMetaMu.Lock()
		bundleRegisteredTables = hard
		bundleMetaMu.Unlock()
	})

	RegisterBundleRequiredTable("t_must_exist")
	if _, err := RestoreBundle(env.dataDir, name); err == nil || !strings.Contains(err.Error(), "t_must_exist") {
		t.Fatalf("硬必备表缺失必须拒绝恢复: %v", err)
	}
	assertNoBundleTxn(t, env.dataDir)
}

// TestBundleMissingTablesProbe 探测函数自身的行为：只报缺失、从不报错，
// 非法表名与空清单直接短路——提示性检查不该给恢复流程新增失败面。
func TestBundleMissingTablesProbe(t *testing.T) {
	env := bundleSetup(t)
	if got := bundleMissingTables(env.dbPath, nil); got != nil {
		t.Fatalf("空清单不该有结果: %v", got)
	}
	if got := bundleMissingTables(env.dbPath, []string{"users"}); len(got) != 0 {
		t.Fatalf("users 表应当存在: %v", got)
	}
	got := bundleMissingTables(env.dbPath, []string{"t_ghost_a", "users", "bad name", "t_ghost_b"})
	if strings.Join(got, ",") != "t_ghost_a,t_ghost_b" {
		t.Fatalf("只应报出真正缺失的合法表名: %v", got)
	}
	if got := bundleMissingTables(filepath.Join(env.dataDir, "not-here.db"), []string{"users"}); got != nil {
		t.Fatalf("库文件打不开时必须静默: %v", got)
	}
}

// TestRegisterBundleTableRejectsIllegalNames 两档清单共用同一套表名白名单，
// 表名最终会被当标识符查 sqlite_master，脏名字必须在登记入口就挡掉。
func TestRegisterBundleTableRejectsIllegalNames(t *testing.T) {
	hard := append([]string(nil), bundleRegisteredTables...)
	advisory := append([]string(nil), bundleAdvisoryTables...)
	t.Cleanup(func() {
		bundleMetaMu.Lock()
		bundleRegisteredTables = hard
		bundleAdvisoryTables = advisory
		bundleMetaMu.Unlock()
	})

	for _, bad := range []string{"", "   ", "bad name", "a;b", "drop table x", "非混", strings.Repeat("x", 200)} {
		RegisterBundleAdvisoryTable(bad)
		RegisterBundleRequiredTable(bad)
	}
	for _, list := range [][]string{bundleAdvisoryTablesSnapshot(), bundleRegisteredTables} {
		joined := strings.Join(list, ",")
		for _, bad := range []string{"bad name", "a;b", "drop table x", "非混", strings.Repeat("x", 200)} {
			if strings.Contains(joined, bad) {
				t.Fatalf("非法表名 %q 被登记进清单: %v", bad, list)
			}
		}
	}
}
