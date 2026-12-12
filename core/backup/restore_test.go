package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReplaceDatabaseFileCommitFailureRollsBackEverything(t *testing.T) {
	f := newDatabaseReplaceFixture(t)
	commitErr := errors.New("injected new main commit failure")
	commitReached := false

	err := replaceDatabaseFile(f.source, f.target, func(oldPath, newPath string) error {
		if newPath == f.target && filepath.Base(oldPath) == "new.db" {
			commitReached = true
			// 提交新主库之前，旧主库与两个 sidecar 都必须已离开活动路径。
			assertPathMissing(t, f.target)
			assertPathMissing(t, f.target+"-wal")
			assertPathMissing(t, f.target+"-shm")
			return commitErr
		}
		if err := os.Rename(oldPath, newPath); err != nil {
			return err
		}
		f.assertNoNewMainWithOldWAL(t)
		return nil
	})
	if !commitReached || !errors.Is(err, commitErr) {
		t.Fatalf("replaceDatabaseFile() commitReached=%v, err=%v; want commit error", commitReached, err)
	}
	if strings.Contains(err.Error(), "回滚失败") {
		t.Fatalf("successful rollback was reported as failed: %v", err)
	}
	f.assertOldActive(t)
	f.assertNoNewMainWithOldWAL(t)
	assertFileBytes(t, f.source, f.newDB)
	f.assertNoTransactionDir(t)
}

func TestReplaceDatabaseFileParkFailureRollsBackMovedFiles(t *testing.T) {
	for _, tt := range []struct {
		name       string
		failSuffix string
	}{
		{name: "move WAL", failSuffix: "-wal"},
		{name: "move SHM after WAL", failSuffix: "-shm"},
		{name: "move old main after sidecars", failSuffix: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDatabaseReplaceFixture(t)
			moveErr := errors.New("injected park failure")
			failActive := f.target + tt.failSuffix

			err := replaceDatabaseFile(f.source, f.target, func(oldPath, newPath string) error {
				if oldPath == failActive {
					return moveErr
				}
				if err := os.Rename(oldPath, newPath); err != nil {
					return err
				}
				f.assertNoNewMainWithOldWAL(t)
				return nil
			})
			if !errors.Is(err, moveErr) {
				t.Fatalf("replaceDatabaseFile() err=%v, want park error", err)
			}
			f.assertOldActive(t)
			f.assertNoNewMainWithOldWAL(t)
			assertFileBytes(t, f.source, f.newDB)
			f.assertNoTransactionDir(t)
		})
	}
}

func TestReplaceDatabaseFileReportsRollbackFailureAndKeepsTransaction(t *testing.T) {
	f := newDatabaseReplaceFixture(t)
	commitErr := errors.New("injected commit failure")
	rollbackErr := errors.New("injected WAL rollback failure")
	var txnDir string
	var parkedWAL string

	err := replaceDatabaseFile(f.source, f.target, func(oldPath, newPath string) error {
		switch {
		case oldPath == f.target+"-wal":
			parkedWAL = newPath
			txnDir = filepath.Dir(filepath.Dir(newPath))
			return os.Rename(oldPath, newPath)
		case newPath == f.target && filepath.Base(oldPath) == "new.db":
			return commitErr
		case parkedWAL != "" && oldPath == parkedWAL && newPath == f.target+"-wal":
			return rollbackErr
		default:
			return os.Rename(oldPath, newPath)
		}
	})
	if !errors.Is(err, commitErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("error must preserve commit and rollback causes: %v", err)
	}
	if !strings.Contains(err.Error(), "回滚失败") || txnDir == "" || !strings.Contains(err.Error(), txnDir) {
		t.Fatalf("rollback error must report retained transaction directory: err=%v txnDir=%q", err, txnDir)
	}
	if info, err := os.Stat(txnDir); err != nil || !info.IsDir() {
		t.Fatalf("transaction directory was not retained for recovery: %v", err)
	}

	// 主库和 SHM 已逆序恢复；注入失败的 WAL 仍在事务目录中，未被删除。
	assertFileBytes(t, f.target, f.oldDB)
	assertFileBytes(t, f.target+"-shm", f.oldSHM)
	assertPathMissing(t, f.target+"-wal")
	assertFileBytes(t, parkedWAL, f.oldWAL)
	f.assertNoNewMainWithOldWAL(t)
}

func TestReplaceDatabaseFileSuccessParksOldFilesBeforeCommit(t *testing.T) {
	f := newDatabaseReplaceFixture(t)
	var steps []string

	err := replaceDatabaseFile(f.source, f.target, func(oldPath, newPath string) error {
		switch {
		case oldPath == f.target+"-wal":
			steps = append(steps, "park-wal")
		case oldPath == f.target+"-shm":
			steps = append(steps, "park-shm")
		case oldPath == f.target:
			steps = append(steps, "park-main")
		case newPath == f.target && filepath.Base(oldPath) == "new.db":
			steps = append(steps, "commit-new")
			assertPathMissing(t, f.target)
			assertPathMissing(t, f.target+"-wal")
			assertPathMissing(t, f.target+"-shm")
		default:
			t.Fatalf("unexpected rename(%q, %q)", oldPath, newPath)
		}
		if err := os.Rename(oldPath, newPath); err != nil {
			return err
		}
		f.assertNoNewMainWithOldWAL(t)
		return nil
	})
	if err != nil {
		t.Fatalf("replaceDatabaseFile: %v", err)
	}
	wantSteps := []string{"park-wal", "park-shm", "park-main", "commit-new"}
	if !reflect.DeepEqual(steps, wantSteps) {
		t.Fatalf("rename order = %v, want %v", steps, wantSteps)
	}
	assertFileBytes(t, f.target, f.newDB)
	assertPathMissing(t, f.target+"-wal")
	assertPathMissing(t, f.target+"-shm")
	assertFileBytes(t, f.source, f.newDB)
	f.assertNoNewMainWithOldWAL(t)
	f.assertNoTransactionDir(t)
}

type databaseReplaceFixture struct {
	dir                   string
	target                string
	source                string
	oldDB, oldWAL, oldSHM []byte
	newDB                 []byte
}

func newDatabaseReplaceFixture(t *testing.T) *databaseReplaceFixture {
	t.Helper()
	dir := t.TempDir()
	f := &databaseReplaceFixture{
		dir:    dir,
		target: filepath.Join(dir, "app.db"),
		source: filepath.Join(dir, "backup.db"),
		oldDB:  []byte("old main database"),
		oldWAL: []byte("old WAL contents"),
		oldSHM: []byte("old SHM contents"),
		newDB:  []byte("new database from backup"),
	}
	for path, content := range map[string][]byte{
		f.target:          f.oldDB,
		f.target + "-wal": f.oldWAL,
		f.target + "-shm": f.oldSHM,
		f.source:          f.newDB,
	} {
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}
	return f
}

func (f *databaseReplaceFixture) assertOldActive(t *testing.T) {
	t.Helper()
	assertFileBytes(t, f.target, f.oldDB)
	assertFileBytes(t, f.target+"-wal", f.oldWAL)
	assertFileBytes(t, f.target+"-shm", f.oldSHM)
}

func (f *databaseReplaceFixture) assertNoNewMainWithOldWAL(t *testing.T) {
	t.Helper()
	main, mainErr := os.ReadFile(f.target)
	wal, walErr := os.ReadFile(f.target + "-wal")
	if mainErr == nil && walErr == nil && bytes.Equal(main, f.newDB) && bytes.Equal(wal, f.oldWAL) {
		t.Fatal("unsafe state: new main database is active with the old WAL")
	}
}

func (f *databaseReplaceFixture) assertNoTransactionDir(t *testing.T) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.dir, ".restore-*"))
	if err != nil {
		t.Fatalf("glob restore transactions: %v", err)
	}
	if len(matches) != 0 {
		t.Fatalf("restore transaction residue remains: %v", matches)
	}
}

func assertPathMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist: %v", path, err)
	}
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("content of %s = %q, want %q", path, got, want)
	}
}
