package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/fungo/core/config"
	"github.com/TechFunWay/fungo/core/feature"
)

func singleRestoreRecoveryFixture(t *testing.T) (string, string, string) {
	t.Helper()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "db", "app.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	oldDBPath := config.C.DBPath
	config.C.DBPath = dbPath
	t.Cleanup(func() { config.C.DBPath = oldDBPath })
	return dataDir, dbPath, filepath.Dir(dbPath)
}

func writeRecoverySceneFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedUncommittedSingleRestoreScene(t *testing.T, dbPath string, targetInstalled bool) (string, []byte, []byte, []byte) {
	t.Helper()
	parent := filepath.Dir(dbPath)
	txnDir, err := os.MkdirTemp(parent, ".restore-crash-*")
	if err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(txnDir, "old")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(dbPath)
	oldMain := []byte("OLD MAIN DB")
	oldWAL := []byte("OLD WAL")
	oldSHM := []byte("OLD SHM")
	writeRecoverySceneFile(t, filepath.Join(oldDir, base), string(oldMain))
	writeRecoverySceneFile(t, filepath.Join(oldDir, base+"-wal"), string(oldWAL))
	writeRecoverySceneFile(t, filepath.Join(oldDir, base+"-shm"), string(oldSHM))
	writeRecoverySceneFile(t, filepath.Join(txnDir, "new.db"), "NEW MAIN DB")
	if targetInstalled {
		writeRecoverySceneFile(t, dbPath, "NEW MAIN DB")
	}
	journal := &restoreJournal{
		Version: restoreJournalVersion,
		Phase:   restorePhaseInstalling,
		Target:  dbPath,
		NewMain: filepath.Join(txnDir, "new.db"),
		Moves: []restoreFileMove{
			{Active: dbPath + "-wal", Parked: filepath.Join(oldDir, base+"-wal")},
			{Active: dbPath + "-shm", Parked: filepath.Join(oldDir, base+"-shm")},
			{Active: dbPath, Parked: filepath.Join(oldDir, base)},
		},
	}
	if err := writeRestoreJournal(txnDir, journal); err != nil {
		t.Fatal(err)
	}
	return txnDir, oldMain, oldWAL, oldSHM
}

func assertNoSingleRestoreTxn(t *testing.T, dbPath string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(dbPath), ".restore-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("单库恢复事务目录有残留: %v", matches)
	}
}

func TestRecoverInterruptedSingleRestoreRollsBackUncommitted(t *testing.T) {
	for _, targetInstalled := range []bool{false, true} {
		name := "before_install"
		if targetInstalled {
			name = "after_install_before_commit_journal"
		}
		t.Run(name, func(t *testing.T) {
			dataDir, dbPath, _ := singleRestoreRecoveryFixture(t)
			txnDir, oldMain, oldWAL, oldSHM := seedUncommittedSingleRestoreScene(t, dbPath, targetInstalled)

			recovered, err := RecoverInterruptedSingleRestore(dataDir)
			if err != nil || !recovered {
				t.Fatalf("recovered=%v err=%v", recovered, err)
			}
			for path, want := range map[string][]byte{
				dbPath:          oldMain,
				dbPath + "-wal": oldWAL,
				dbPath + "-shm": oldSHM,
			} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != string(want) {
					t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
				}
			}
			if _, err := os.Stat(txnDir); !os.IsNotExist(err) {
				t.Fatalf("事务目录没清理: %v", err)
			}
			assertNoSingleRestoreTxn(t, dbPath)
		})
	}
}

func TestRecoverInterruptedSingleRestoreKeepsCommitted(t *testing.T) {
	dataDir, dbPath, _ := singleRestoreRecoveryFixture(t)
	parent := filepath.Dir(dbPath)
	txnDir, err := os.MkdirTemp(parent, ".restore-done-*")
	if err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(txnDir, "old")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(dbPath)
	writeRecoverySceneFile(t, filepath.Join(oldDir, base), "OLD MAIN DB")
	writeRecoverySceneFile(t, filepath.Join(oldDir, base+"-wal"), "OLD WAL")
	writeRecoverySceneFile(t, dbPath, "NEW MAIN DB")
	journal := &restoreJournal{
		Version: restoreJournalVersion,
		Phase:   restorePhaseCommitted,
		Target:  dbPath,
		Moves: []restoreFileMove{
			{Active: dbPath + "-wal", Parked: filepath.Join(oldDir, base+"-wal")},
			{Active: dbPath, Parked: filepath.Join(oldDir, base)},
		},
	}
	if err := writeRestoreJournal(txnDir, journal); err != nil {
		t.Fatal(err)
	}

	recovered, err := RecoverInterruptedSingleRestore(dataDir)
	if err != nil || !recovered {
		t.Fatalf("recovered=%v err=%v", recovered, err)
	}
	got, err := os.ReadFile(dbPath)
	if err != nil || string(got) != "NEW MAIN DB" {
		t.Fatalf("已提交的新库被回滚了: %q %v", got, err)
	}
	if _, err := os.Stat(txnDir); !os.IsNotExist(err) {
		t.Fatalf("已提交事务目录没清理: %v", err)
	}
	assertNoSingleRestoreTxn(t, dbPath)
}

func TestRecoverInterruptedSingleRestoreLegacyWithoutJournal(t *testing.T) {
	dataDir, dbPath, _ := singleRestoreRecoveryFixture(t)
	parent := filepath.Dir(dbPath)
	txnDir, err := os.MkdirTemp(parent, ".restore-legacy-*")
	if err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(txnDir, "old")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(dbPath)
	writeRecoverySceneFile(t, filepath.Join(oldDir, base), "OLD MAIN DB")
	writeRecoverySceneFile(t, filepath.Join(oldDir, base+"-wal"), "OLD WAL")
	writeRecoverySceneFile(t, dbPath, "NEW MAIN DB")

	recovered, err := RecoverInterruptedSingleRestore(dataDir)
	if err != nil || !recovered {
		t.Fatalf("recovered=%v err=%v", recovered, err)
	}
	got, err := os.ReadFile(dbPath)
	if err != nil || string(got) != "OLD MAIN DB" {
		t.Fatalf("无日志残留应保守回滚旧库: %q %v", got, err)
	}
	if wal, err := os.ReadFile(dbPath + "-wal"); err != nil || string(wal) != "OLD WAL" {
		t.Fatalf("旧 WAL 未恢复: %q %v", wal, err)
	}
	if _, err := os.Stat(txnDir); !os.IsNotExist(err) {
		t.Fatalf("旧版事务目录没清理: %v", err)
	}
}

func TestRecoverInterruptedSingleRestoreRefusesBadJournal(t *testing.T) {
	dataDir, dbPath, _ := singleRestoreRecoveryFixture(t)
	parent := filepath.Dir(dbPath)
	txnDir, err := os.MkdirTemp(parent, ".restore-broken-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restoreJournalPath(txnDir), []byte("{ bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = RecoverInterruptedSingleRestore(dataDir)
	if err == nil || !strings.Contains(err.Error(), "无法安全处理") {
		t.Fatalf("坏日志必须报错: %v", err)
	}
	if _, err := os.Stat(txnDir); err != nil {
		t.Fatalf("报错后现场必须保留: %v", err)
	}
}

func TestBackupFeatureBeforeDatabaseRecoversSingleRestore(t *testing.T) {
	dataDir, dbPath, _ := singleRestoreRecoveryFixture(t)
	txnDir, oldMain, oldWAL, oldSHM := seedUncommittedSingleRestoreScene(t, dbPath, false)
	if err := feature.RunBeforeDatabase(&feature.Context{DataDir: dataDir}); err != nil {
		t.Fatalf("BeforeDatabase 钩子失败: %v", err)
	}
	for path, want := range map[string][]byte{
		dbPath:          oldMain,
		dbPath + "-wal": oldWAL,
		dbPath + "-shm": oldSHM,
	} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(want) {
			t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := os.Stat(txnDir); !os.IsNotExist(err) {
		t.Fatalf("事务目录没清理: %v", err)
	}
}
