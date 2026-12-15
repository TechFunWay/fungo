package backup

// restore_recovery.go：单库恢复（.restore-*）的事务日志与启动前续命。
//
// replaceDatabaseFile 会在旧库/旧 sidecar 停放与安装新库的过程中写 journal.json；
// 进程若在两步 rename 之间被强杀，下一次启动打开数据库之前必须把现场归位：
//   - 未提交（swapping / installing）：把停放出去的旧主库与 sidecar 放回原路径，
//     移除可能已装上的新库，删除事务目录；
//   - 已提交（committed）：新库已生效，只需清理停放旧文件与事务目录。
// 没有 journal 的现场是更早版本留下的：按保守回滚处理（把 old/ 里的文件放回，
// 宁可退回旧库，也不让空库/半替换状态被继续写入）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	restoreJournalVersion  = 1
	restorePhaseSwapping   = "swapping"
	restorePhaseInstalling = "installing"
	restorePhaseCommitted  = "committed"
)

type restoreJournal struct {
	Version int               `json:"version"`
	Phase   string            `json:"phase"`
	Target  string            `json:"target"`
	NewMain string            `json:"new_main,omitempty"`
	Moves   []restoreFileMove `json:"moves,omitempty"`
}

func restoreJournalPath(txnDir string) string {
	return filepath.Join(txnDir, "journal.json")
}

// writeRestoreJournal 原子写事务日志：同目录临时文件 → Sync → rename → Sync 目录。
// 日志是崩溃后续命的唯一依据，写不进去必须让调用方停止换库。
func writeRestoreJournal(txnDir string, journal *restoreJournal) error {
	if strings.TrimSpace(txnDir) == "" {
		return errors.New("恢复事务目录未就绪，无法写日志")
	}
	raw, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化恢复日志失败: %w", err)
	}
	tmp, err := os.CreateTemp(txnDir, ".restore-journal-*.tmp")
	if err != nil {
		return fmt.Errorf("创建恢复日志临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写恢复日志失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("落盘恢复日志失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭恢复日志失败: %w", err)
	}
	if err := os.Rename(tmpName, restoreJournalPath(txnDir)); err != nil {
		return fmt.Errorf("提交恢复日志失败: %w", err)
	}
	bundleSyncDir(txnDir)
	return nil
}

func readRestoreJournal(txnDir string) (*restoreJournal, error) {
	raw, err := os.ReadFile(restoreJournalPath(txnDir))
	if err != nil {
		return nil, err
	}
	journal := &restoreJournal{}
	if err := json.Unmarshal(raw, journal); err != nil {
		return nil, fmt.Errorf("解析恢复日志失败: %w", err)
	}
	if err := validateRestoreJournal(journal, txnDir); err != nil {
		return nil, err
	}
	return journal, nil
}

func validateRestoreJournal(journal *restoreJournal, txnDir string) error {
	if journal.Version != restoreJournalVersion {
		return fmt.Errorf("恢复日志版本 %d 不受支持", journal.Version)
	}
	switch journal.Phase {
	case restorePhaseSwapping, restorePhaseInstalling, restorePhaseCommitted:
	default:
		return fmt.Errorf("恢复日志阶段 %q 不受支持", journal.Phase)
	}
	if strings.TrimSpace(journal.Target) == "" {
		return errors.New("恢复日志缺少目标路径，拒绝据此处理数据")
	}
	oldDir := filepath.Clean(filepath.Join(txnDir, "old"))
	targetDir := filepath.Clean(filepath.Dir(journal.Target))
	for _, move := range journal.Moves {
		if strings.TrimSpace(move.Active) == "" || strings.TrimSpace(move.Parked) == "" {
			return errors.New("恢复日志里的换库条目路径为空")
		}
		if filepath.Clean(filepath.Dir(move.Parked)) != oldDir {
			return fmt.Errorf("恢复日志里的停放路径不在事务目录内: %s", move.Parked)
		}
		if filepath.Clean(filepath.Dir(move.Active)) != targetDir {
			return fmt.Errorf("恢复日志里的活动路径不在目标库目录内: %s", move.Active)
		}
		if filepath.Base(move.Parked) != filepath.Base(move.Active) {
			return fmt.Errorf("恢复日志里的停放文件与活动文件不匹配: %s -> %s", move.Parked, move.Active)
		}
	}
	return nil
}

// RecoverInterruptedSingleRestore 在打开数据库之前归位上一次被强杀的单库恢复现场。
// 返回 recovered 表示确实发现并处理了 .restore-* 事务目录。
func RecoverInterruptedSingleRestore(dataDir string) (bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, errors.New("数据目录未配置，无法检查恢复现场")
	}
	parent := filepath.Dir(databaseFilePath(dataDir))
	entries, err := os.ReadDir(parent)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("扫描单库恢复事务目录失败: %w", err)
	}
	recovered := false
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".restore-") {
			continue
		}
		txnDir := filepath.Join(parent, entry.Name())
		if err := recoverSingleRestoreTxn(txnDir); err != nil {
			return recovered, err
		}
		recovered = true
	}
	return recovered, nil
}

func recoverSingleRestoreTxn(txnDir string) error {
	journal, err := readRestoreJournal(txnDir)
	if err != nil {
		if os.IsNotExist(err) {
			return recoverLegacySingleRestoreTxn(txnDir)
		}
		return fmt.Errorf("恢复现场无法安全处理 %s: %w（请人工核对后处理）", restoreJournalPath(txnDir), err)
	}
	if journal.Phase == restorePhaseCommitted {
		if err := os.RemoveAll(txnDir); err != nil {
			return fmt.Errorf("清理已提交单库恢复现场失败 %s: %w", txnDir, err)
		}
		return nil
	}
	// 未提交：逆序把停放出去的旧文件放回原路径；活动路径上可能是刚安装的新库，
	// 先移除再恢复旧文件（Windows 上 rename 到已存在目标会失败）。
	for i := len(journal.Moves) - 1; i >= 0; i-- {
		move := journal.Moves[i]
		if _, err := os.Lstat(move.Parked); err != nil {
			if os.IsNotExist(err) {
				continue // 只写了停放意图、rename 未落地：原路径没动
			}
			return fmt.Errorf("检查停放旧文件失败 %s: %w", move.Parked, err)
		}
		if err := os.MkdirAll(filepath.Dir(move.Active), 0o755); err != nil {
			return fmt.Errorf("创建恢复目标目录失败 %s: %w", filepath.Dir(move.Active), err)
		}
		if _, err := os.Lstat(move.Active); err == nil {
			if err := os.Remove(move.Active); err != nil {
				return fmt.Errorf("移除未提交的新数据失败 %s: %w", move.Active, err)
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("检查恢复目标失败 %s: %w", move.Active, err)
		}
		if err := os.Rename(move.Parked, move.Active); err != nil {
			return fmt.Errorf("恢复旧文件失败 %s -> %s: %w", move.Parked, move.Active, err)
		}
		bundleSyncDir(filepath.Dir(move.Active))
	}
	if err := os.RemoveAll(txnDir); err != nil {
		return fmt.Errorf("清理已回滚单库恢复现场失败 %s: %w", txnDir, err)
	}
	return nil
}

// recoverLegacySingleRestoreTxn 处理没有 journal.json 的旧版本残留：把 old/ 里的
// 文件全部放回父目录，宁可回滚到旧库，也不让空库/半替换现场继续运行。
func recoverLegacySingleRestoreTxn(txnDir string) error {
	oldDir := filepath.Join(txnDir, "old")
	entries, err := os.ReadDir(oldDir)
	if err != nil {
		if os.IsNotExist(err) {
			return os.RemoveAll(txnDir)
		}
		return fmt.Errorf("读取单库恢复旧文件目录失败 %s: %w", oldDir, err)
	}
	parent := filepath.Dir(txnDir)
	for _, entry := range entries {
		parked := filepath.Join(oldDir, entry.Name())
		active := filepath.Join(parent, entry.Name())
		if err := os.Remove(active); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("移除未提交的新数据失败 %s: %w", active, err)
		}
		if err := os.Rename(parked, active); err != nil {
			return fmt.Errorf("恢复旧文件失败 %s -> %s: %w", parked, active, err)
		}
		bundleSyncDir(parent)
	}
	if err := os.RemoveAll(txnDir); err != nil {
		return fmt.Errorf("清理旧版单库恢复现场失败 %s: %w", txnDir, err)
	}
	return nil
}
