// bundle_restore.go — 数据包的上传与恢复：解到临时目录 → 逐项校验 → 恢复前整目录快照 →
// 事务式换库 + 换文件目录 → 任一步失败整体回滚。
//
// 与技能 .agents/skills/backup-restore/SKILL.md 的对齐点：
//   - 恢复必须支持「本地上传的包」：上传与恢复两步分离，上传只落备份目录并过全量校验，
//     真正的换库换目录仍走同一条恢复安全流程（确认在前端、恢复前快照在后端）。
//   - 先临时后转正：半截文件与校验失败的文件绝不进列表、绝不可被恢复。
//   - 正式名由服务端生成（bundle_YYYYMMDD_HHMMSS.zip），原文件名只进审计与日志。
//
// 集成点（本包不越界去改别的包，需要时由应用侧补）：
//  1. 维护/暂停写入：换库期间底座没有维护中间件，应用若要「恢复中拒绝业务写入」，
//     参照 rental 在 core/middleware 链上挂一个自己的 gate（恢复前后由 exitHook 重启兜底）。
//  2. 多进程互斥：bundleOpMu 只在进程内有效。同一数据目录被两个进程同时打开时，
//     请由应用侧加一把数据目录下的 flock，或保证单实例部署（飞牛/Docker/桌面默认单实例）。
//  3. 崩溃后续命：进程若在换库途中被 kill -9，必须在**打开数据库之前**调用
//     RecoverInterruptedBundleRestore(cfg.DataDir)（钩子是 feature.BeforeDatabase，
//     不是 BeforeMigrate——先开库会新建空库并拿到指向旧 inode 的连接），
//     它会把没提交完的现场回滚并清理。
//  4. 前端：备份页要新增「含附件备份 / 上传数据包 / 恢复数据包」三颗按钮，
//     上传 accept=".zip"，恢复前走 ConfirmDialog（禁用原生弹窗），文案要说明
//     「会覆盖全部数据与附件目录、已自动留恢复前快照、约半分钟重启」。
package backup

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/dbdriver"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"
)

var (
	// errBundleBusy 表示同一数据目录已有打包/恢复在跑（进程内互斥）。
	errBundleBusy = errors.New("已有数据包正在打包或恢复，请等待上一次结束后重试")

	// errBundleRestoreFailed 标记「主库连接已关闭之后才失败」：文件已回滚到恢复前状态，
	// 但进程里的连接池不可复用，必须重启。HTTP 层据此回 500 并安排退出。
	errBundleRestoreFailed = errors.New("数据包恢复执行失败")

	// errBundleRollbackIncomplete 标记「回滚本身也失败」：现场（旧库/旧目录/暂存）
	// 全部保留，绝不报成功，需要人工按错误信息里的路径处理。
	errBundleRollbackIncomplete = errors.New("数据包恢复失败且未能完整回滚")

	// bundleRename 是换名注入点：生产就是 os.Rename，测试在这里注入中途失败。
	bundleRename = func(oldPath, newPath string) error { return os.Rename(oldPath, newPath) }

	// bundleExitHook 指向单库备份同一套退出动作，测试替换它以拦截 os.Exit。
	// 读的时候先取局部变量再 go，避免与测试替换形成数据竞争。
	bundleExitHook = func() { exitHook() }
)

// ---------- 上传 ----------

// handleUploadBundle 接收本地数据包并保存为一份备份，不改变当前数据。
// 调用时机：POST /api/backups/bundle/upload（仅管理员，multipart 字段名 file）。
// 失败语义：任何校验不通过都以 400 返回并删除临时文件；绝不把半截包或坏包放进备份目录，
// 因此上传成功的包一定可以直接进恢复流程。
func handleUploadBundle(db *gorm.DB, dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !bundleGate(c, db) {
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, bundleMaxUploadBytes)
		defer func() {
			if c.Request.MultipartForm != nil {
				_ = c.Request.MultipartForm.RemoveAll()
			}
		}()

		started := time.Now()
		fileHeader, err := c.FormFile("file")
		if err != nil {
			if isRequestTooLarge(err) {
				response.ErrorBadRequest(c, bundleTooLargeMessage())
			} else {
				response.ErrorBadRequest(c, "请选择要上传的数据包文件（.zip）")
			}
			return
		}
		if strings.ToLower(filepath.Ext(fileHeader.Filename)) != ".zip" {
			response.ErrorBadRequest(c, "只支持 .zip 数据包；单库备份请继续上传 .db")
			return
		}

		dir := Dir(dataDir)
		tmp, err := os.CreateTemp(dir, ".bundle-upload-*.tmp")
		if err != nil {
			response.ErrorInternal(c, "保存上传文件失败")
			return
		}
		tmpName := tmp.Name()
		// 成功后 rename 走的就是这个路径；其余所有返回路径都要删掉临时文件。
		defer func() { _ = os.Remove(tmpName) }()

		src, err := fileHeader.Open()
		if err != nil {
			_ = tmp.Close()
			response.ErrorBadRequest(c, "读取上传文件失败")
			return
		}
		written, copyErr := io.Copy(tmp, io.LimitReader(src, bundleMaxUploadBytes+1))
		_ = src.Close()
		syncErr := tmp.Sync()
		closeErr := tmp.Close()
		if copyErr != nil {
			if isRequestTooLarge(copyErr) {
				response.ErrorBadRequest(c, bundleTooLargeMessage())
			} else {
				response.ErrorInternal(c, "保存上传文件失败")
			}
			return
		}
		if written > bundleMaxUploadBytes {
			response.ErrorBadRequest(c, bundleTooLargeMessage())
			return
		}
		if syncErr != nil {
			response.ErrorInternal(c, "落盘上传文件失败")
			return
		}
		if closeErr != nil {
			response.ErrorInternal(c, "保存上传文件失败")
			return
		}

		manifest, err := verifyBundleArchive(tmpName)
		if err != nil {
			response.ErrorBadRequest(c, "数据包校验失败："+err.Error())
			return
		}

		if !bundleOpMu.TryLock() {
			response.Error(c, 409, 409, errBundleBusy.Error())
			return
		}
		name := uniqueBundleName(dir)
		renameErr := os.Rename(tmpName, filepath.Join(dir, name))
		bundleOpMu.Unlock()
		if renameErr != nil {
			response.ErrorInternal(c, "保存数据包失败")
			return
		}
		bestEffortRemoveStaleUploads(dir)

		fileCount := 0
		for _, tree := range manifest.Trees {
			fileCount += tree.FileCount
		}
		logger.Info("上传数据包 %s（原文件名 %s，%d 字节，%d 个文件目录共 %d 个文件），校验通过，耗时 %s",
			name, fileHeader.Filename, written, len(manifest.Trees), fileCount, time.Since(started).Round(time.Millisecond))
		audit.Log(db, c, "backup_bundle_upload", "backup", 0,
			fmt.Sprintf("%s（原文件 %s，%d 字节）", name, fileHeader.Filename, written))
		response.Success(c, gin.H{
			"name":         name,
			"size":         written,
			"file_count":   fileCount,
			"trees":        manifest.Trees,
			"app_version":  manifest.App.Version,
			"created_at":   manifest.CreatedAt,
			"restore_hint": "上传成功，点击该行的「恢复」完成整目录恢复（会自动留恢复前快照）",
		})
	}
}

// bundleTooLargeMessage 统一体积超限文案，避免多处写死不同数字。
func bundleTooLargeMessage() string {
	return fmt.Sprintf("数据包过大（上限 %d MB）", bundleMaxUploadBytes>>20)
}

// bestEffortRemoveStaleUploads 清理上传中断留下的临时残留（超过 1 小时的 .bundle-upload-*.tmp）。
// 失败只记日志：这些文件不匹配任何列表正则，不会污染用户视图。
func bestEffortRemoveStaleUploads(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), ".bundle-upload-") {
			continue
		}
		info, err := entry.Info()
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			logger.Warn("清理过期上传临时文件失败 %s: %v", entry.Name(), err)
		}
	}
}

// ---------- 恢复 ----------

// RestoreBundle 从备份目录里的某个数据包恢复「数据库 + 包内全部文件目录」。
// 调用时机：POST /api/backups/bundle/:name/restore（仅管理员或空间管理员，由挂载方决定），
// 也可被应用自己的升级/换机入口调用。
// 执行序列：
//  1. 不解包先读清单，确认格式、版本、大小、SHA256 字段齐备；
//  2. 流式解到数据目录内的暂存目录，边写边逐条校验大小与 SHA256；
//  3. 对暂存副本再跑 SQLite 文件头 + integrity_check + 必备表 + 库内文件引用一致性；
//  4. 恢复前自动留一份当前数据的整目录快照（reason=pre_restore），让恢复本身可回退；
//  5. 关闭主库连接池 → 事务式换库 + 换文件目录（先全部停放旧的，再全部安装新的，
//     最后验一次已安装的新库），每步都写恢复日志；
//  6. 任一步失败一律逆序回滚；第 5 步之后的失败还会安排进程退出（连接池已关，
//     旧连接不可复用），成功后同样安排退出等待守护拉起。
//
// 返回值：preBundle 是恢复前快照文件名（第 4 步之前失败时为空串）。
// 失败语义：
//   - 校验阶段的失败不碰任何现有文件，返回普通 error，进程可继续使用；
//   - 换库换目录阶段失败但回滚成功 → errors.Is(err, errBundleRestoreFailed)，
//     数据已回到恢复前状态，但进程必须重启；
//   - 回滚也失败 → errors.Is(err, errBundleRollbackIncomplete)，现场（旧库/旧目录/暂存）
//     全部保留、进程不退出，错误信息里给出保留路径，必须人工处理后再重启。
func RestoreBundle(dataDir, name string) (preBundle string, err error) {
	if !bundleOpMu.TryLock() {
		return "", errBundleBusy
	}
	defer bundleOpMu.Unlock()
	// 与单库备份的 Restore 共用一把关库锁：两条恢复路径都会关连接池、换主库文件，
	// 并行跑必然互相踩。取不到锁＝有人在恢复，直接按「忙」返回。
	if !restoreMu.TryLock() {
		return "", errBundleBusy
	}
	defer restoreMu.Unlock()

	db := dbRef
	if db == nil || strings.TrimSpace(dataDir) == "" {
		return "", errors.New("数据库或数据目录未就绪，无法恢复数据包")
	}
	if !bundleNamePattern.MatchString(name) {
		return "", errors.New("无效的数据包文件名")
	}
	source := filepath.Join(Dir(dataDir), name)
	if _, statErr := os.Stat(source); statErr != nil {
		return "", errors.New("数据包不存在")
	}

	started := time.Now()
	staging, manifest, err := prepareBundleRestore(db, dataDir, source)
	if err != nil {
		return "", fmt.Errorf("数据包校验失败: %w", err)
	}
	preserveStaging := false
	defer func() {
		if !preserveStaging {
			_ = os.RemoveAll(staging)
		}
	}()

	// 恢复前快照失败＝什么都没动，直接报错；这是「可回滚」的前置条件，不能跳过。
	snapshot, err := createBundleLocked(db, dataDir, BundleOptions{Reason: "pre_restore"})
	if err != nil {
		return "", fmt.Errorf("创建恢复前整目录快照失败: %w", err)
	}
	preBundle = snapshot.Name

	targets, err := bundleSwapTargets(dataDir, staging, manifest)
	if err != nil {
		return preBundle, fmt.Errorf("准备换入目标失败: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return preBundle, fmt.Errorf("获取底层连接失败: %w", err)
	}
	if err := dbdriver.Checkpoint(db); err != nil && !errors.Is(err, dbdriver.ErrUnsupported) {
		logger.Warn("关库前 WAL 检查点失败（继续恢复）: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		logger.Error("关闭数据库连接失败（继续恢复）: %v", err)
	}

	if err := swapBundleTargets(dataDir, staging, targets, manifest); err != nil {
		if errors.Is(err, errBundleRollbackIncomplete) {
			// 未完整回滚：保留暂存与停放现场，不退出进程——重启会带着半现场继续写。
			preserveStaging = true
			logger.Error("数据包恢复未完整回滚，现场已保留: %v", err)
			return preBundle, err
		}
		// 已完整回滚到恢复前状态，但连接池已关，必须重启才有可用连接。
		hook := bundleExitHook
		go hook()
		return preBundle, fmt.Errorf("%w: %v（库与文件目录均已回滚到恢复前状态，进程即将退出，恢复前快照 %s）",
			errBundleRestoreFailed, err, preBundle)
	}

	logger.Info("数据包 %s 恢复完成：主库与 %d 个文件目录一起换入，恢复前快照 %s，耗时 %s，进程即将退出等待自动拉起",
		name, len(manifest.Trees), preBundle, time.Since(started).Round(time.Millisecond))
	hook := bundleExitHook
	go hook()
	return preBundle, nil
}

// handleRestoreBundle 是数据包的恢复接口。
func handleRestoreBundle(db *gorm.DB, dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !bundleGate(c, db) {
			return
		}
		name := c.Param("name")
		pre, err := RestoreBundle(dataDir, name)
		if err != nil {
			switch {
			case errors.Is(err, errBundleBusy):
				response.Error(c, http.StatusConflict, http.StatusConflict, err.Error())
			case errors.Is(err, errBundleRollbackIncomplete):
				response.ErrorInternal(c, err.Error())
			case errors.Is(err, errBundleRestoreFailed):
				response.ErrorInternal(c, err.Error())
			default:
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}
		audit.Log(db, c, "backup_bundle_restore", "backup", 0, fmt.Sprintf("%s（恢复前快照 %s）", name, pre))
		response.Success(c, gin.H{"ok": true, "pre_bundle": pre, "restarting": true})
	}
}

// prepareBundleRestore 解包 + 全量校验，返回暂存目录与清单。
// 失败语义：任何一步失败都已清理暂存目录，返回错误时活动路径未被碰过。
func prepareBundleRestore(db *gorm.DB, dataDir, source string) (string, *BundleManifest, error) {
	manifest, err := ReadBundleManifest(source)
	if err != nil {
		return "", nil, err
	}
	if len(manifest.SkippedDirs) > 0 {
		logger.Warn("数据包 %s 生成时跳过了 %d 个目录：%s",
			filepath.Base(source), len(manifest.SkippedDirs), bundleSkipReasons(manifest.SkippedDirs))
	}
	staging, err := os.MkdirTemp(dataDir, ".bundle-stage-*")
	if err != nil {
		return "", nil, fmt.Errorf("创建恢复暂存目录失败: %w", err)
	}
	if err := extractBundleArchive(source, staging, manifest); err != nil {
		_ = os.RemoveAll(staging)
		return "", nil, err
	}
	stagedDB := filepath.Join(staging, bundleDatabaseDir, filepath.FromSlash(manifest.Database.FileName))
	if _, _, err := inspectBundleDatabase(stagedDB, bundleRequiredTablesFor(manifest)); err != nil {
		_ = os.RemoveAll(staging)
		return "", nil, fmt.Errorf("暂存数据库校验失败: %w", err)
	}

	// 「运行时提示表」缺失只告警不阻断：底座每加一张新表，都不该把升级之前打的
	// 历史备份判成废文件（2026-12-11 定口径）。真正必须有的表（users / system_configs
	// 与业务模块自己从第一天就有的表）仍由 inspectBundleDatabase 硬拦。
	if missing := bundleMissingTables(stagedDB, bundleAdvisoryTablesSnapshot()); len(missing) > 0 {
		logger.Warn("数据包里没有这些表（多半是旧版本打的包，恢复后会自动补建）：%s", strings.Join(missing, "、"))
	}
	missing, err := checkBundleReferences(stagedDB, func(tree string) (string, bool) {
		for _, declared := range manifest.Trees {
			if declared.Name == tree {
				return filepath.Join(staging, bundleFilesDir, tree), true
			}
		}
		return "", false
	})
	if err != nil {
		_ = os.RemoveAll(staging)
		return "", nil, err
	}
	if len(missing) > 0 {
		_ = os.RemoveAll(staging)
		return "", nil, bundleMissingReferenceError(missing)
	}
	// 包里没带、但当前磁盘上有的配置目录必须提前拒绝：否则换库后附件还是旧的，
	// 正是父仓库明令禁止的「数据库已换、附件没换」半成品。
	for _, name := range bundleDirNames(db, nil) {
		declared := false
		for _, tree := range manifest.Trees {
			if tree.Name == name {
				declared = true
			}
		}
		if declared {
			continue
		}
		root, rootErr := bundleTreeRoot(dataDir, name)
		if rootErr != nil {
			continue
		}
		if info, statErr := os.Lstat(root); statErr == nil && info.IsDir() {
			_ = os.RemoveAll(staging)
			return "", nil, fmt.Errorf("数据包里没有 %s 目录，而当前数据目录下它存在且非空风险不可控；请用包含 %s 的数据包恢复，或先移除该目录", name, name)
		}
	}
	return staging, manifest, nil
}

// bundleSkipReasons 把跳过目录的原因压成一行日志文本。
func bundleSkipReasons(skipped []BundleSkippedDir) string {
	parts := make([]string, 0, len(skipped))
	for _, s := range skipped {
		parts = append(parts, s.Name+"("+s.Reason+")")
	}
	return strings.Join(parts, "；")
}

// ---------- 解包（边解边校验，绝不整包读进内存） ----------

// extractBundleArchive 把归档流式解到暂存目录，逐条比对大小与 SHA256。
// 拒绝越界路径、加密条目、非普通文件条目、清单未声明或多出来的条目，并施加条目数
// 与展开体积上限（zip bomb 防护）。空目录树也会显式建出来，保证换入的是一个明确状态。
// 失败语义：返回错误时暂存目录处于不完整状态，调用方必须整目录删除——本函数不做半成品提交。
func extractBundleArchive(source, staging string, manifest *BundleManifest) error {
	reader, err := zip.OpenReader(source)
	if err != nil {
		return fmt.Errorf("打开数据包失败: %w", err)
	}
	defer reader.Close()
	if len(reader.File) > maxBundleEntries {
		return fmt.Errorf("数据包条目数 %d 超过上限 %d", len(reader.File), maxBundleEntries)
	}
	wanted := map[string]BundleFileEntry{
		manifest.Database.Path: {
			Path:   manifest.Database.Path,
			Size:   manifest.Database.Size,
			SHA256: manifest.Database.SHA256,
		},
	}
	for _, f := range manifest.Files {
		wanted[f.Path] = f
	}
	seen := map[string]bool{BundleManifestPath: true}
	var expanded int64
	for _, entry := range reader.File {
		if err := validateBundleArchivePath(entry.Name); err != nil {
			return err
		}
		if entry.Name == BundleManifestPath {
			continue
		}
		if entry.Flags&1 != 0 {
			return fmt.Errorf("数据包含加密条目，拒绝: %s", entry.Name)
		}
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("数据包含非普通文件条目（符号链接/目录等），拒绝: %s", entry.Name)
		}
		want, declared := wanted[entry.Name]
		if !declared {
			return fmt.Errorf("数据包含 manifest 未声明的条目: %s", entry.Name)
		}
		if seen[entry.Name] {
			return fmt.Errorf("数据包含重复条目: %s", entry.Name)
		}
		seen[entry.Name] = true
		if entry.UncompressedSize64 != uint64(want.Size) {
			return fmt.Errorf("文件大小与 manifest 不符: %s（声明 %d 字节，实际 %d 字节）", entry.Name, want.Size, entry.UncompressedSize64)
		}
		expanded += int64(entry.UncompressedSize64)
		if expanded > maxBundleExpanded {
			return fmt.Errorf("数据包展开后总大小超过上限 %d 字节", maxBundleExpanded)
		}
		dst, err := secureBundleJoin(staging, entry.Name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return fmt.Errorf("创建暂存子目录失败: %w", err)
		}
		if err := verifyBundleEntry(entry, want, dst); err != nil {
			return err
		}
	}
	for _, want := range wanted {
		if !seen[want.Path] {
			return fmt.Errorf("数据包缺少 manifest 声明的条目: %s", want.Path)
		}
	}
	for _, tree := range manifest.Trees {
		if err := os.MkdirAll(filepath.Join(staging, bundleFilesDir, tree.Name), 0o700); err != nil {
			return fmt.Errorf("创建暂存空目录失败 %s: %w", tree.Name, err)
		}
	}
	return nil
}

// secureBundleJoin 把归档内相对路径安全拼到 root 下，拒绝 .. 越界与绝对路径。
func secureBundleJoin(root, rel string) (string, error) {
	full := filepath.Join(root, filepath.FromSlash(rel))
	check, err := filepath.Rel(root, full)
	if err != nil {
		return "", fmt.Errorf("解析归档路径失败 %s: %w", rel, err)
	}
	if check == "." || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) || filepath.IsAbs(check) {
		return "", fmt.Errorf("归档路径越界: %s", rel)
	}
	return full, nil
}

// ---------- 换库 + 换目录 ----------

// bundleSwapTarget 描述一次换入：活动路径 Target、暂存来源 Staged、旧数据停放路径 Old。
// Kind 为 database（主库）、sidecar（-wal/-shm，只停放不安装）或 tree（文件目录）。
type bundleSwapTarget struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Target    string `json:"target"`
	Staged    string `json:"staged,omitempty"`
	Old       string `json:"old,omitempty"`
	Existed   bool   `json:"existed"`
	OldMoved  bool   `json:"old_moved"`
	Installed bool   `json:"installed"`
}

const (
	bundleKindDatabase = "database"
	bundleKindSidecar  = "sidecar"
	bundleKindTree     = "tree"

	bundlePhaseSwapping       = "swapping"
	bundlePhaseInstalled      = "installed"
	bundlePhaseCommitted      = "committed"
	bundlePhaseRolledBack     = "rolled_back"
	bundlePhaseRollbackFailed = "rollback_failed"

	bundleJournalVersion = 1
)

// bundleRestoreJournal 是换库换目录过程的事务日志，落在数据目录下的唯一事务目录里。
// 进程若在两步 rename 之间被强杀，下一次启动靠它把现场回滚干净。
type bundleRestoreJournal struct {
	Version     int                `json:"version"`
	Phase       string             `json:"phase"`
	DataDir     string             `json:"data_dir"`
	StagingRoot string             `json:"staging_root"`
	ParkRoot    string             `json:"park_root"`
	Targets     []bundleSwapTarget `json:"targets"`
	Problems    []string           `json:"problems,omitempty"`
	LastError   string             `json:"last_error,omitempty"`
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
}

// bundleSwapTargets 组装本次要换的全部目标：主库 + 两个 sidecar + 包内每一棵目录树，
// 并为已存在的老数据分配唯一的停放路径。失败语义：路径重叠、目标被符号链接占用、
// 暂存内容类型不符都直接返回错误，此时活动路径尚未被碰过。
func bundleSwapTargets(dataDir, staging string, manifest *BundleManifest) ([]bundleSwapTarget, error) {
	targets := make([]bundleSwapTarget, 0, 3+len(manifest.Trees))
	dbTarget := databaseFilePath(dataDir)
	stagedDB := filepath.Join(staging, bundleDatabaseDir, filepath.FromSlash(manifest.Database.FileName))
	targets = append(targets, bundleSwapTarget{Kind: bundleKindDatabase, Name: "database", Target: dbTarget, Staged: stagedDB})
	for _, suffix := range []string{"-wal", "-shm"} {
		targets = append(targets, bundleSwapTarget{Kind: bundleKindSidecar, Name: "sidecar" + suffix, Target: dbTarget + suffix})
	}
	for _, tree := range manifest.Trees {
		root, err := bundleTreeRoot(dataDir, tree.Name)
		if err != nil {
			return nil, err
		}
		targets = append(targets, bundleSwapTarget{
			Kind:   bundleKindTree,
			Name:   tree.Name,
			Target: root,
			Staged: filepath.Join(staging, bundleFilesDir, tree.Name),
		})
	}
	if err := validateBundleSwapTargets(targets, staging); err != nil {
		return nil, err
	}
	suffix := time.Now().Format("20060102_150405.000000000")
	for i := range targets {
		if _, err := os.Lstat(targets[i].Target); err == nil {
			old := targets[i].Target + ".bundle-old-" + suffix
			if _, err := os.Lstat(old); err == nil {
				return nil, fmt.Errorf("旧数据停放路径已存在: %s", old)
			}
			targets[i].Existed = true
			targets[i].Old = old
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("检查当前数据失败 %s: %w", targets[i].Target, err)
		}
	}
	return targets, nil
}

// validateBundleSwapTargets 做换入前的静态检查：类型正确、不是符号链接、
// 目标不与暂存目录重叠、目标之间不互相嵌套（否则一次换入会吃掉另一份数据）。
func validateBundleSwapTargets(targets []bundleSwapTarget, staging string) error {
	stagingAbs, err := filepath.Abs(staging)
	if err != nil {
		return fmt.Errorf("解析暂存目录失败: %w", err)
	}
	abs := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.Staged != "" {
			info, err := os.Lstat(target.Staged)
			if err != nil {
				return fmt.Errorf("恢复暂存内容不存在: %s", target.Staged)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("恢复暂存内容不能是符号链接: %s", target.Staged)
			}
			if target.Kind == bundleKindDatabase && !info.Mode().IsRegular() {
				return fmt.Errorf("恢复暂存的主库不是普通文件: %s", target.Staged)
			}
			if target.Kind == bundleKindTree && !info.IsDir() {
				return fmt.Errorf("恢复暂存的目录不是目录: %s", target.Staged)
			}
		}
		targetAbs, err := filepath.Abs(target.Target)
		if err != nil {
			return fmt.Errorf("解析目标路径失败 %s: %w", target.Target, err)
		}
		if bundlePathWithin(stagingAbs, targetAbs) || bundlePathWithin(targetAbs, stagingAbs) || targetAbs == stagingAbs {
			return fmt.Errorf("恢复目标不能与暂存目录重叠: %s", target.Target)
		}
		for _, previous := range abs {
			if previous == targetAbs || bundlePathWithin(previous, targetAbs) || bundlePathWithin(targetAbs, previous) {
				return fmt.Errorf("恢复目标路径互相重叠: %s 与 %s", target.Target, previous)
			}
		}
		abs = append(abs, targetAbs)
		if info, err := os.Lstat(target.Target); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("恢复目标不能是符号链接: %s", target.Target)
			}
			if target.Kind == bundleKindTree && !info.IsDir() {
				return fmt.Errorf("恢复目标 %s 已存在但不是目录，拒绝覆盖", target.Target)
			}
		}
	}
	return nil
}

// swapBundleTargets 执行真正的换入：先按「sidecar → 主库 → 各目录树」的顺序把当前数据
// 逐个停放出去，再把暂存内容逐个安装到活动路径，最后复验已安装的新库。
// 每一步都写事务日志；任何一步失败都逆序回滚，回滚成功后清掉事务目录，
// 回滚失败则保留全部现场并返回 errBundleRollbackIncomplete。
func swapBundleTargets(dataDir, staging string, targets []bundleSwapTarget, manifest *BundleManifest) error {
	parkRoot, err := os.MkdirTemp(dataDir, ".bundle-restore-*")
	if err != nil {
		return fmt.Errorf("创建恢复事务目录失败: %w", err)
	}
	// targets 是在关闭数据库连接池之前清点的；SQLite 在最后一条连接正常关闭时会
	// checkpoint 并删除 -wal/-shm（WAL 模式下）。若 sidecar 在关库后消失了，就不能
	// 再把它记成“已存在待停放”，否则停放 rename 会 ENOENT，回滚也会误报目标缺失。
	for i := range targets {
		if targets[i].Kind != bundleKindSidecar || !targets[i].Existed {
			continue
		}
		if _, statErr := os.Lstat(targets[i].Target); statErr != nil {
			if os.IsNotExist(statErr) {
				targets[i].Existed = false
				targets[i].Old = ""
				continue
			}
			_ = os.RemoveAll(parkRoot)
			return fmt.Errorf("检查当前数据失败 %s: %w", targets[i].Target, statErr)
		}
	}
	now := time.Now()
	journal := &bundleRestoreJournal{
		Version:     bundleJournalVersion,
		Phase:       bundlePhaseSwapping,
		DataDir:     dataDir,
		StagingRoot: staging,
		ParkRoot:    parkRoot,
		Targets:     targets,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := writeBundleRestoreJournal(journal); err != nil {
		_ = os.RemoveAll(parkRoot)
		return fmt.Errorf("写入恢复事务日志失败: %w", err)
	}

	for i := range journal.Targets {
		target := &journal.Targets[i]
		if !target.Existed {
			continue
		}
		// 先写「即将停放」意图，再执行 rename：两步之间被强杀时，日志必须
		// 已经说明旧数据可能离开了原路径，回滚才能据此决定要不要归还。
		// 反过来（先 rename 后写日志）会让已停放的数据在日志里仍是未搬状态，
		// 回滚时 rename 到非空目标路径直接失败，服务再也起不来。
		target.OldMoved = true
		if err := writeBundleRestoreJournal(journal); err != nil {
			target.OldMoved = false
			return bundleSwapFailure("更新恢复事务日志失败", err, journal)
		}
		if err := bundleRename(target.Target, target.Old); err != nil {
			target.OldMoved = false
			return bundleSwapFailure(fmt.Sprintf("停放当前数据失败 %s", target.Target), err, journal)
		}
		bundleSyncDir(filepath.Dir(target.Target))
	}

	for i := range journal.Targets {
		target := &journal.Targets[i]
		if target.Staged == "" {
			continue
		}
		// 同样先落意图：日志记 Installed 而实际尚未 rename 时，回滚删一个
		// 不存在的目标是无害的（removeBundleTarget 容忍 os.IsNotExist），
		// 但反过来漏记会让已换入的新数据越过回滚留在活动路径上。
		target.Installed = true
		if err := writeBundleRestoreJournal(journal); err != nil {
			target.Installed = false
			return bundleSwapFailure("更新恢复事务日志失败", err, journal)
		}
		if err := bundleRename(target.Staged, target.Target); err != nil {
			target.Installed = false
			return bundleSwapFailure(fmt.Sprintf("安装恢复数据失败 %s", target.Target), err, journal)
		}
		bundleSyncDir(filepath.Dir(target.Target))
	}

	if err := validateInstalledBundleTargets(journal.Targets, manifest); err != nil {
		return bundleSwapFailure("验证恢复数据失败", err, journal)
	}
	journal.Phase = bundlePhaseInstalled
	if err := writeBundleRestoreJournal(journal); err != nil {
		return bundleSwapFailure("提交恢复阶段失败", err, journal)
	}

	// 新数据已全部就位并复验通过：清理旧现场只是回收磁盘，绝不再碰活动路径。
	journal.Phase = bundlePhaseCommitted
	if err := writeBundleRestoreJournal(journal); err != nil {
		logger.Warn("数据包恢复已提交，但更新事务日志失败 %s: %v", bundleRestoreJournalPath(parkRoot), err)
	}
	var cleanupErrs []string
	for _, target := range journal.Targets {
		if !target.Existed || target.Old == "" {
			continue
		}
		if err := os.RemoveAll(target.Old); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Sprintf("清理旧数据 %s: %v", target.Old, err))
		}
	}
	if len(cleanupErrs) > 0 {
		// 提交已完成，不回滚；保留事务目录，下次启动由 RecoverInterruptedBundleRestore 收尾。
		logger.Warn("数据包恢复已提交，但清理旧数据现场失败，事务目录 %s 保留待下次清理：%s",
			parkRoot, strings.Join(cleanupErrs, "；"))
		return nil
	}
	if err := os.RemoveAll(parkRoot); err != nil {
		logger.Warn("数据包恢复完成，但清理事务目录 %s 失败: %v", parkRoot, err)
	}
	return nil
}

// validateInstalledBundleTargets 复验安装结果：每个原本存在的路径都必须回来，
// 主库必须仍是普通文件且通过 SQLite 结构与必备表检查，目录树必须仍是目录。
func validateInstalledBundleTargets(targets []bundleSwapTarget, manifest *BundleManifest) error {
	for _, target := range targets {
		info, err := os.Lstat(target.Target)
		if err != nil {
			if target.Existed || target.Installed {
				return fmt.Errorf("恢复后的数据路径不可用 %s: %w", target.Target, err)
			}
			continue
		}
		if target.Kind == bundleKindDatabase {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("恢复后的主库不是普通文件: %s", target.Target)
			}
			if _, _, err := inspectBundleDatabase(target.Target, bundleRequiredTablesFor(manifest)); err != nil {
				return fmt.Errorf("恢复后的主库校验失败: %w", err)
			}
		}
		if target.Kind == bundleKindTree && !info.IsDir() {
			return fmt.Errorf("恢复后的目录不是目录: %s", target.Target)
		}
	}
	return nil
}

// bundleRollbackProblem 汇总「回滚自己也没做完」的所有问题。
type bundleRollbackProblem struct {
	Err      error
	Problems []string
}

func (e *bundleRollbackProblem) Error() string {
	return "未完整回滚：" + strings.Join(e.Problems, "；")
}

func (e *bundleRollbackProblem) Unwrap() error { return e.Err }

// bundleSwapFailure 是换入阶段唯一的失败出口：先落日志，再逆序回滚。
// 返回的错误分两类——完整回滚（普通错误，数据已回到恢复前）与未完整回滚
// （带 errBundleRollbackIncomplete，现场全部保留，绝不报成功）。
func bundleSwapFailure(action string, cause error, journal *bundleRestoreJournal) error {
	journal.LastError = action + ": " + cause.Error()
	if err := writeBundleRestoreJournal(journal); err != nil {
		logger.Error("更新恢复事务日志失败 %s: %v", bundleRestoreJournalPath(journal.ParkRoot), err)
	}
	rollbackErr := rollbackBundleTargets(journal.Targets)
	if rollbackErr == nil {
		_ = os.RemoveAll(journal.ParkRoot)
		return fmt.Errorf("%s: %w", action, cause)
	}
	journal.Phase = bundlePhaseRollbackFailed
	var problem *bundleRollbackProblem
	if errors.As(rollbackErr, &problem) {
		journal.Problems = problem.Problems
	} else {
		journal.Problems = []string{rollbackErr.Error()}
	}
	if err := writeBundleRestoreJournal(journal); err != nil {
		logger.Error("持久化回滚失败日志 %s: %v", bundleRestoreJournalPath(journal.ParkRoot), err)
	}
	return fmt.Errorf("%w：%s；原因：%v；未完整回滚：%s；现场保留：事务目录 %s、暂存目录 %s（不要重启后继续写数据，需人工按上述路径处理）",
		errBundleRollbackIncomplete, action, cause, strings.Join(journal.Problems, "；"), journal.ParkRoot, journal.StagingRoot)
}

// rollbackBundleTargets 逆序把数据放回恢复前的状态：先撤掉已安装的恢复数据，
// 再把停放出去的旧数据改回原路径。回滚完成后逐个复验旧路径确实回来了。
// 失败语义：任何一步没做成都收集进 bundleRollbackProblem，绝不部分成功当成功。
func rollbackBundleTargets(targets []bundleSwapTarget) error {
	var problems []string
	var errs []error
	record := func(problem string, err error) {
		problems = append(problems, problem)
		errs = append(errs, fmt.Errorf("%s: %w", problem, err))
		logger.Error("回滚失败：%s: %v", problem, err)
	}
	for i := len(targets) - 1; i >= 0; i-- {
		target := &targets[i]
		if target.Installed {
			if err := removeBundleTarget(*target); err != nil && !os.IsNotExist(err) {
				record(fmt.Sprintf("移除已恢复的数据失败 %s", target.Target), err)
				continue
			}
			target.Installed = false
		}
		if target.Existed && target.OldMoved {
			if _, err := os.Lstat(target.Old); err != nil {
				// 日志先写意图、rename 还没落地时被杀：原路径仍在，按「没搬过」处理。
				// 这不是回滚失败，不能把服务卡在起不来的状态。
				if _, targetErr := os.Lstat(target.Target); targetErr == nil {
					target.OldMoved = false
					continue
				}
				record(fmt.Sprintf("旧数据停放缺失，无法确认回滚 %s（原路径 %s）",
					target.Old, target.Target), err)
				continue
			}
			if err := bundleRename(target.Old, target.Target); err != nil {
				record(fmt.Sprintf("放回旧数据失败，现场保留在 %s",
					target.Old), err)
				continue
			}
			bundleSyncDir(filepath.Dir(target.Target))
			target.OldMoved = false
		}
	}
	for _, target := range targets {
		if !target.Existed {
			continue
		}
		if _, err := os.Lstat(target.Target); err != nil {
			record(fmt.Sprintf("回滚后当前数据仍不可用 %s",
				target.Target), err)
		}
	}
	if len(errs) > 0 {
		return &bundleRollbackProblem{Err: errors.Join(errs...), Problems: problems}
	}
	return nil
}

// removeBundleTarget 撤掉一个已安装的恢复目标（目录树整棵删，文件单个删）。
func removeBundleTarget(target bundleSwapTarget) error {
	if target.Kind == bundleKindTree {
		return os.RemoveAll(target.Target)
	}
	return os.Remove(target.Target)
}

// ---------- 恢复事务日志与崩溃续命 ----------

// bundleRestoreJournalPath 返回事务目录里的日志路径。
func bundleRestoreJournalPath(parkRoot string) string {
	return filepath.Join(parkRoot, "journal.json")
}

// writeBundleRestoreJournal 原子写事务日志：同目录临时文件 → Sync → rename → Sync 目录。
// 日志是回滚的唯一依据，写不进去就必须让上层停止换入，不能「先换再说」。
func writeBundleRestoreJournal(journal *bundleRestoreJournal) error {
	if strings.TrimSpace(journal.ParkRoot) == "" {
		return errors.New("恢复事务目录未就绪，无法写日志")
	}
	journal.UpdatedAt = time.Now()
	raw, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化恢复日志失败: %w", err)
	}
	tmp, err := os.CreateTemp(journal.ParkRoot, ".journal-*.tmp")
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
	target := bundleRestoreJournalPath(journal.ParkRoot)
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("提交恢复日志失败: %w", err)
	}
	bundleSyncDir(journal.ParkRoot)
	return nil
}

// readBundleRestoreJournal 读并校验一份事务日志；字段不全或版本不认识的直接判错，
// 因为拿不准的日志绝不能用来动用户数据。
func readBundleRestoreJournal(path string) (*bundleRestoreJournal, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取恢复日志失败: %w", err)
	}
	journal := &bundleRestoreJournal{}
	if err := json.Unmarshal(raw, journal); err != nil {
		return nil, fmt.Errorf("解析恢复日志失败: %w", err)
	}
	if err := validateBundleRestoreJournal(journal); err != nil {
		return nil, err
	}
	return journal, nil
}

// validateBundleRestoreJournal 做日志的最小结构检查。
func validateBundleRestoreJournal(journal *bundleRestoreJournal) error {
	if journal.Version != bundleJournalVersion {
		return fmt.Errorf("恢复日志版本 %d 不受支持", journal.Version)
	}
	if strings.TrimSpace(journal.ParkRoot) == "" || strings.TrimSpace(journal.StagingRoot) == "" {
		return errors.New("恢复日志缺少目录字段，拒绝据此处理数据")
	}
	if len(journal.Targets) < 1 {
		return errors.New("恢复日志没有任何换入目标，拒绝据此处理数据")
	}
	for _, target := range journal.Targets {
		switch target.Kind {
		case bundleKindDatabase, bundleKindSidecar, bundleKindTree:
		default:
			return fmt.Errorf("恢复日志里出现未知目标类型 %q", target.Kind)
		}
		if strings.TrimSpace(target.Target) == "" {
			return errors.New("恢复日志里的目标路径为空")
		}
	}
	return nil
}

// RecoverInterruptedBundleRestore 处理上一次进程在换库换目录途中被强杀留下的现场。
// 调用时机：应用启动流程里 AutoMigrate 之前（集成点见本文件顶部注释 3）。
// 已提交（committed）的遗留只做磁盘清理；其它阶段一律按日志逆序回滚，
// 绝不允许「新库 + 旧附件」这种半成品活到下一次启动。
// 返回值：recovered 表示确实处理过一份遗留现场。
// 失败语义：无法完整回滚时返回带 errBundleRollbackIncomplete 的错误并保留现场；
// 日志读不出来的也直接报错，让人工确认，绝不猜着删。调用方此时应拒绝开放写入。
func RecoverInterruptedBundleRestore(dataDir string) (bool, error) {
	if strings.TrimSpace(dataDir) == "" {
		return false, errors.New("数据目录未配置，无法检查恢复现场")
	}
	matches, globErr := filepath.Glob(filepath.Join(dataDir, ".bundle-restore-*", "journal.json"))
	if globErr != nil {
		return false, fmt.Errorf("扫描恢复事务目录失败: %w", globErr)
	}
	if len(matches) == 0 {
		bestEffortCleanBundleScratch(dataDir)
		return false, nil
	}
	if !bundleOpMu.TryLock() {
		return false, errBundleBusy
	}
	defer bundleOpMu.Unlock()
	if !restoreMu.TryLock() {
		return false, errBundleBusy
	}
	defer restoreMu.Unlock()
	recovered := false
	for _, match := range matches {
		journal, readErr := readBundleRestoreJournal(match)
		if readErr != nil {
			return recovered, fmt.Errorf("恢复现场无法安全处理 %s: %w（请人工核对后删除该日志）", match, readErr)
		}
		if journal.Phase == bundlePhaseCommitted {
			if cleanErr := cleanupCommittedBundleRestore(journal); cleanErr != nil {
				logger.Warn("数据包恢复遗留清理未完成 %s: %v", journal.ParkRoot, cleanErr)
			}
			recovered = true
			continue
		}
		if rbErr := rollbackBundleTargets(journal.Targets); rbErr != nil {
			return recovered, fmt.Errorf("%w：启动续命回滚失败: %v；现场保留：事务目录 %s", errBundleRollbackIncomplete, rbErr, journal.ParkRoot)
		}
		_ = os.RemoveAll(journal.StagingRoot)
		if rmErr := os.RemoveAll(journal.ParkRoot); rmErr != nil {
			logger.Warn("移除已回滚的事务目录失败 %s: %v", journal.ParkRoot, rmErr)
		}
		logger.Info("数据包恢复被中断的现场已回滚（阶段 %s，事务目录 %s）", journal.Phase, journal.ParkRoot)
		recovered = true
	}
	bestEffortCleanBundleScratch(dataDir)
	return recovered, nil
}

// cleanupCommittedBundleRestore 清理「已提交但收尾被打断」的遗留：停放的旧数据与事务目录。
func cleanupCommittedBundleRestore(journal *bundleRestoreJournal) error {
	var problems []string
	for _, target := range journal.Targets {
		if target.Old == "" {
			continue
		}
		if err := os.RemoveAll(target.Old); err != nil && !os.IsNotExist(err) {
			problems = append(problems, fmt.Sprintf("清理旧数据 %s: %v", target.Old, err))
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "；"))
	}
	return os.RemoveAll(journal.ParkRoot)
}

// bestEffortCleanBundleScratch 回收超过 1 小时的临时目录（进程被打断留下的空壳）。
// 带事务日志的 .bundle-restore-* 不在这里删——那是 Recover 的职责，删了就丢回滚依据。
func bestEffortCleanBundleScratch(dataDir string) {
	for _, pattern := range []string{".bundle-stage-*", ".bundle-restore-*"} {
		matches, err := filepath.Glob(filepath.Join(dataDir, pattern))
		if err != nil {
			continue
		}
		for _, match := range matches {
			if _, err := os.Lstat(bundleRestoreJournalPath(match)); err == nil {
				continue
			}
			info, err := os.Lstat(match)
			if err != nil || time.Since(info.ModTime()) < time.Hour {
				continue
			}
			if err := os.RemoveAll(match); err != nil {
				logger.Warn("清理数据包临时目录失败 %s: %v", match, err)
				continue
			}
			logger.Info("清理数据包临时目录 %s", match)
		}
	}
	workMatches, err := filepath.Glob(filepath.Join(Dir(dataDir), ".bundle-work-*"))
	if err != nil {
		return
	}
	for _, match := range workMatches {
		info, err := os.Lstat(match)
		if err != nil || time.Since(info.ModTime()) < time.Hour {
			continue
		}
		if err := os.RemoveAll(match); err != nil {
			logger.Warn("清理打包工作目录失败 %s: %v", match, err)
		}
	}
}
