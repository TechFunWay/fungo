// Package backup 提供数据库备份管理：手动/自动创建 SQLite 快照、列表、
// 下载与删除，并按保留数量自动清理。
//
// 备份文件放在 <data-dir>/backups 下，命名为 backup_YYYYMMDD_HHMMSS.db，
// 快照动作走 core/dbdriver：SQLite 的实现是 VACUUM INTO（WAL 模式下也安全）。
package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/config"
	"github.com/TechFunWay/fungo/core/dbdriver"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/scheduler"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/TechFunWay/fungo/core/version"
)

const dirName = "backups"

// backupDirKey 是 system_configs 里的自定义备份目录（绝对路径，user_id=0）。
// 缺省/空串一律回落 <data-dir>/backups；只接受绝对路径，脏值也安全回落。
const backupDirKey = "backup_dir"

// backup_YYYYMMDD_HHMMSS.db；同秒多次备份时追加 -N 序号（见 Create）。
// 时间戳与序号用捕获组，排序时按“时间戳 + 数值序号”比较，不能直接按文件名字符串比
// （'.' > '-'，纯字符串会把 -1 的新备份排到无序号旧备份前面，Prune 会删错）。
var namePattern = regexp.MustCompile(`^backup_(\d{8}_\d{6})(?:-(\d+))?\.db$`)

// parseArchiveNameOrder 返回合法归档名里的时间戳与数值序号（无 -N 视为 0）。
// 调用方保证 name 已通过 pattern 匹配；不匹配时返回零值兜底。
func parseArchiveNameOrder(pattern *regexp.Regexp, name string) (stamp string, seq int) {
	matches := pattern.FindStringSubmatch(name)
	if len(matches) < 3 {
		return "", 0
	}
	if matches[2] != "" {
		if n, err := strconv.Atoi(matches[2]); err == nil {
			seq = n
		}
	}
	return matches[1], seq
}

// newerArchiveName 比较两个同规则命名的归档：时间戳更大者更新；同秒时数值序号更大者更新。
func newerArchiveName(pattern *regexp.Regexp, a, b string) bool {
	ta, sa := parseArchiveNameOrder(pattern, a)
	tb, sb := parseArchiveNameOrder(pattern, b)
	if ta != tb {
		return ta > tb
	}
	if sa != sb {
		return sa > sb
	}
	return a > b
}

func newerBackupName(a, b string) bool { return newerArchiveName(namePattern, a, b) }

func newerBundleName(a, b string) bool { return newerArchiveName(bundleNamePattern, a, b) }

var (
	dbRef   *gorm.DB
	dataRef string
	// backupNameMu 串行化手动/自动创建与上传转正，共用同秒命名空间。
	backupNameMu sync.Mutex
)

// resolveDir 解析当前生效的备份目录：系统配置 backup_dir（绝对路径）优先，
// 否则用默认的 <data-dir>/backups。只认绝对路径，防止系统配置里的脏值把
// 备份写到进程当前目录下的相对路径。
func resolveDir(dataDir string) string {
	if dbRef != nil {
		if raw, err := sysconfig.GetConfig(dbRef, backupDirKey, 0); err == nil {
			if p := strings.TrimSpace(raw); p != "" && filepath.IsAbs(p) {
				return filepath.Clean(p)
			}
		}
	}
	return filepath.Join(dataDir, dirName)
}

// Dir 返回备份目录路径并确保存在。所有备份读写都经由这里，因此应用只需写
// system_configs 的 backup_dir 就能改变列表、创建、上传、恢复、清理、自动备份
// 与整目录数据包的位置；默认行为仍是 <data-dir>/backups。
func Dir(dataDir string) string {
	dir := resolveDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Error("创建备份目录失败: %v", err)
	}
	return dir
}

// Create 生成一个一致性数据库快照，返回文件名。
// 时间戳精确到秒，同秒内再次备份时自动追加 -1/-2 序号避免覆盖。
func Create(db *gorm.DB, dataDir string) (string, error) {
	backupNameMu.Lock()
	defer backupNameMu.Unlock()
	dir := Dir(dataDir)
	base := "backup_" + time.Now().Format("20060102_150405")
	target := filepath.Join(dir, base+".db")
	if _, err := os.Stat(target); err == nil {
		for i := 1; ; i++ {
			name := fmt.Sprintf("%s-%d.db", base, i)
			p := filepath.Join(dir, name)
			if _, err := os.Stat(p); os.IsNotExist(err) {
				target = p
				break
			}
			if i >= 99 {
				return "", fmt.Errorf("备份文件名冲突过多")
			}
		}
	}
	if err := dbdriver.Snapshot(db, target); err != nil {
		return "", fmt.Errorf("库快照失败: %w", err)
	}
	return filepath.Base(target), nil
}

// Item 是备份文件的列表视图。
type Item struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

// List 返回全部备份，新在前。
func List(dataDir string) ([]Item, error) {
	entries, err := os.ReadDir(Dir(dataDir))
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0)
	for _, e := range entries {
		if e.IsDir() || !namePattern.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, Item{
			Name:      e.Name(),
			Size:      info.Size(),
			CreatedAt: info.ModTime(),
		})
	}
	sort.Slice(items, func(i, j int) bool { return newerBackupName(items[i].Name, items[j].Name) })
	return items, nil
}

// Prune 按保留数量清理最旧的备份，返回删除的文件数。
func Prune(dataDir string, keep int) (int, error) {
	if keep < 1 {
		keep = 1
	}
	items, err := List(dataDir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for i := keep; i < len(items); i++ {
		if err := os.Remove(filepath.Join(Dir(dataDir), items[i].Name)); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// Restore 用指定备份覆盖主库文件（config.C.DBPath），返回恢复前
// 自动创建的安全备份名。执行序列：
//
//  1. 先 VACUUM INTO 一份"恢复前快照"——恢复动作本身可回退；
//  2. 关闭数据库连接（SQLite 不允许在打开状态下替换自身文件，MaxOpenConns=1
//     关闭后不再有活跃句柄）；
//  3. 新库先落同目录临时文件，再把旧 WAL/SHM 与旧主库移入唯一事务目录，
//     最后提交新主库；失败逆序回滚，成功后才清理事务目录中的旧文件；
//  4. 进程退出。飞牛对 checkport=true 的应用监控端口，进程退出后自动拉起，
//     重启后即运行在恢复出的数据上；非守护场景（make dev、裸进程）需手动重启。
//
// 步骤 2 之后连接已断，失败时仍安排退出，但必须同时返回明确错误；
// 不得再写成功审计或 ok:true，避免管理员把旧库误当恢复完成。
var restoreMu sync.Mutex
var errRestoreFailed = errors.New("恢复执行失败")

func Restore(dataDir, backupName string) (preBackup string, err error) {
	restoreMu.Lock()
	defer restoreMu.Unlock()
	if !namePattern.MatchString(backupName) {
		return "", fmt.Errorf("无效的备份文件名")
	}
	src := filepath.Join(Dir(dataDir), backupName)
	if _, err := os.Stat(src); err != nil {
		return "", fmt.Errorf("备份不存在")
	}
	// 上传与服务器既有备份共用同一校验：垃圾文件、损坏库或缺 users 表的
	// SQLite 文件必须在恢复前快照和关闭主库之前被拒绝。
	if err := verifyBackupFile(src); err != nil {
		return "", fmt.Errorf("备份校验失败: %w", err)
	}

	// 1. 恢复前安全备份（复用 Create 的同秒序号逻辑，不覆盖既有文件）。
	preBackup, err = Create(dbRef, dataDir)
	if err != nil {
		return "", fmt.Errorf("创建恢复前安全备份失败: %w", err)
	}

	// 主库路径：config.C.DBPath 在正常启动时由 config.Parse 填好；测试或未初始化
	// 场景回退到 <data-dir>/db/<应用名>.db 的框架默认布局。
	target := config.C.DBPath
	if target == "" {
		target = filepath.Join(dataDir, "db", version.Ident.DBFileName())
	}
	if _, err := os.Stat(target); err != nil {
		return "", fmt.Errorf("找不到主数据库文件: %w", err)
	}

	// 2. 关闭连接池，释放主库文件句柄。
	sqlDB, err := dbRef.DB()
	if err != nil {
		return "", fmt.Errorf("获取底层连接失败: %w", err)
	}
	if err := sqlDB.Close(); err != nil {
		logger.Error("关闭数据库连接失败（继续恢复）: %v", err)
	}

	// 3. 新库先完整落盘，再将旧 WAL/SHM 和旧主库停放进事务目录，最后提交。
	// 新主库就位时旧 sidecar 已离开活动路径，不会形成新主库 + 旧 WAL/SHM。
	if err := replaceDatabaseFile(src, target, renameDatabaseFile); err != nil {
		logger.Error("恢复数据库失败: %v", err)
		go exitHook()
		return preBackup, fmt.Errorf("%w: %v（进程仍将退出，请检查日志与恢复前快照）", errRestoreFailed, err)
	}
	logger.Info("数据库已从 %s 恢复（恢复前快照 %s），进程即将退出等待自动重启", backupName, preBackup)

	// 4. 异步退出：让 HTTP 响应先写回客户端。
	go exitHook()
	return preBackup, nil
}

// exitHook 恢复流程结束后的退出动作，测试里替换以拦截 os.Exit。
var exitHook = fatalExit
var renameDatabaseFile = os.Rename

func fatalExit() {
	time.Sleep(300 * time.Millisecond)
	logger.Info("恢复完成，进程退出（等待飞牛守护自动拉起）")
	os.Exit(0)
}

// restoreFileMove 记录一次旧文件停放；回滚时按相反顺序恢复原路径。
// 它同时是单库恢复事务日志的条目（JSON 落盘，崩溃后续命用）。
type restoreFileMove struct {
	Active string `json:"active"`
	Parked string `json:"parked"`
}

// replaceDatabaseFile 在主库同目录建立唯一事务目录，新库完整落盘后，依次把
// 旧 WAL、旧 SHM、旧主库移出活动路径，最后才 rename 新主库到 target。
// 提交前任何错误都逆序回滚；回滚失败会报告所有错误并保留事务目录供人工恢复。
// 事务日志（journal.json）在每次 rename 前落盘，进程若在换库途中被强杀，
// 下次启动由 RecoverInterruptedSingleRestore 按日志回滚或清理。
// 提交成功后旧 sidecar 已不在 SQLite 活动文件名上，清理事务目录不会污染新库。
func replaceDatabaseFile(src, target string, rename func(oldPath, newPath string) error) error {
	parent := filepath.Dir(target)
	txnDir, err := os.MkdirTemp(parent, ".restore-*")
	if err != nil {
		return fmt.Errorf("创建恢复事务目录失败: %w", err)
	}
	oldDir := filepath.Join(txnDir, "old")
	if err := os.Mkdir(oldDir, 0o755); err != nil {
		_ = os.RemoveAll(txnDir)
		return fmt.Errorf("创建旧库停放目录失败: %w", err)
	}
	newMain := filepath.Join(txnDir, "new.db")
	journal := &restoreJournal{
		Version: restoreJournalVersion,
		Phase:   restorePhaseSwapping,
		Target:  target,
		NewMain: newMain,
	}

	var moves []restoreFileMove
	abort := func(cause error) error {
		var rollbackErrs []error
		for i := len(moves) - 1; i >= 0; i-- {
			move := moves[i]
			if _, statErr := os.Lstat(move.Parked); statErr != nil {
				if os.IsNotExist(statErr) {
					continue // 停放未真正落地（例如 rename 失败），原路径未动
				}
				rollbackErrs = append(rollbackErrs, fmt.Errorf("检查停放旧文件 %s: %w", move.Parked, statErr))
				continue
			}
			// 已提交后又失败时活动路径上可能是新数据，先移除再恢复旧文件。
			if _, statErr := os.Lstat(move.Active); statErr == nil {
				if rmErr := os.Remove(move.Active); rmErr != nil {
					rollbackErrs = append(rollbackErrs, fmt.Errorf("移除新数据 %s: %w", move.Active, rmErr))
					continue
				}
			} else if !os.IsNotExist(statErr) {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("检查活动路径 %s: %w", move.Active, statErr))
				continue
			}
			if err := rename(move.Parked, move.Active); err != nil {
				rollbackErrs = append(rollbackErrs,
					fmt.Errorf("恢复 %s 到 %s: %w", move.Parked, move.Active, err))
			}
		}
		if len(rollbackErrs) > 0 {
			// 不能删除事务目录：其中可能留有唯一一份旧主库或 sidecar。
			return fmt.Errorf("%w；回滚失败（事务目录已保留 %s）: %w",
				cause, txnDir, errors.Join(rollbackErrs...))
		}
		if err := os.RemoveAll(txnDir); err != nil {
			return fmt.Errorf("%w；回滚完成但清理事务目录 %s 失败: %w", cause, txnDir, err)
		}
		return cause
	}

	if err := copyFile(src, newMain); err != nil {
		return abort(fmt.Errorf("复制备份文件失败: %w", err))
	}
	if err := writeRestoreJournal(txnDir, journal); err != nil {
		return abort(fmt.Errorf("写入恢复事务日志失败: %w", err))
	}

	park := func(active string, optional bool) error {
		if optional {
			if _, statErr := os.Lstat(active); statErr != nil {
				if os.IsNotExist(statErr) {
					return nil
				}
				return statErr
			}
		}
		parked := filepath.Join(oldDir, filepath.Base(active))
		// 先落“即将停放”的意图：两步之间被强杀时，日志已经说明旧文件可能
		// 离开了原路径，启动恢复据此把停放文件放回；没搬过的跳过。
		journal.Moves = append(journal.Moves, restoreFileMove{Active: active, Parked: parked})
		if err := writeRestoreJournal(txnDir, journal); err != nil {
			journal.Moves = journal.Moves[:len(journal.Moves)-1]
			return fmt.Errorf("写入恢复事务日志失败: %w", err)
		}
		if err := rename(active, parked); err != nil {
			if optional && os.IsNotExist(err) {
				journal.Moves = journal.Moves[:len(journal.Moves)-1]
				_ = writeRestoreJournal(txnDir, journal)
				return nil
			}
			return err
		}
		moves = append(moves, restoreFileMove{Active: active, Parked: parked})
		return nil
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		active := target + suffix
		if err := park(active, true); err != nil {
			return abort(fmt.Errorf("移动旧数据库 sidecar %s 失败: %w", suffix, err))
		}
	}
	if err := park(target, false); err != nil {
		return abort(fmt.Errorf("移动旧主库失败: %w", err))
	}
	journal.Phase = restorePhaseInstalling
	if err := writeRestoreJournal(txnDir, journal); err != nil {
		return abort(fmt.Errorf("写入恢复事务日志失败: %w", err))
	}
	if err := rename(newMain, target); err != nil {
		return abort(fmt.Errorf("提交新主库失败: %w", err))
	}
	journal.Phase = restorePhaseCommitted
	if err := writeRestoreJournal(txnDir, journal); err != nil {
		// 提交标记没落盘就不能当成功返回：按回滚处理，避免下次启动误回滚
		// 或留下无法判断的现场。
		return abort(fmt.Errorf("提交恢复事务日志失败: %w", err))
	}

	if err := os.RemoveAll(txnDir); err != nil {
		// 已写 committed 日志：新主库与 sidecar 活动路径一致，旧文件只是回收残留，
		// 下次启动由 RecoverInterruptedSingleRestore 按 committed 阶段清理。
		logger.Error("恢复提交成功，但清理事务目录 %s 失败: %v", txnDir, err)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := out.ReadFrom(in); err != nil {
		return err
	}
	return out.Sync()
}

// keepCount 读取保留数量配置，非法值回退默认 7。
func keepCount(db *gorm.DB) int {
	keep := 7
	if db == nil {
		return keep
	}
	if v, err := sysconfig.GetConfig(db, "backup_keep_count", 0); err == nil && v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			keep = n
		}
	}
	return keep
}

// autoEnabled 读取自动备份开关（默认开启）。
func autoEnabled(db *gorm.DB) bool {
	if db == nil {
		return false
	}
	v, err := sysconfig.GetConfig(db, "backup_auto_enabled", 0)
	if err != nil || v == "" {
		return true
	}
	return v != "false"
}

func runAutoBackup() {
	db, dataDir := dbRef, dataRef
	if db == nil || dataDir == "" {
		return
	}
	if !autoEnabled(db) {
		return
	}
	name, err := Create(db, dataDir)
	if err != nil {
		logger.Error("自动备份失败: %v", err)
		return
	}
	if n, err := Prune(dataDir, keepCount(db)); err != nil {
		logger.Error("备份清理失败: %v", err)
	} else if n > 0 {
		logger.Info("自动备份 %s 完成，清理了 %d 个过期备份", name, n)
	}
}

// RegisterRoutes 挂载管理员备份接口，并记住运行时依赖供自动备份任务使用。
func RegisterRoutes(admin *gin.RouterGroup, db *gorm.DB, dataDir string) {
	dbRef, dataRef = db, dataDir
	registerBackupHandlers(admin, db, dataDir)
}

// RegisterSpaceRoutes 与 RegisterRoutes 挂同一批备份接口，但门槛由调用方的
// 中间件决定（不强制全局 admin）。用途：空间型应用（如 familyhub）把备份
// 管理交给「空间管理员」而不是全局超管——开源多租户下第二位注册者建家庭
// 后也应有备份能力（2026-11-30 浏览器全链路测试发现 403 后增设）。
func RegisterSpaceRoutes(g *gin.RouterGroup, db *gorm.DB, dataDir string) {
	dbRef, dataRef = db, dataDir
	registerBackupHandlers(g, db, dataDir)
}

func registerBackupHandlers(g *gin.RouterGroup, db *gorm.DB, dataDir string) {
	g.GET("/backups", func(c *gin.Context) {
		items, err := List(dataDir)
		if err != nil {
			response.ErrorInternal(c, "读取备份列表失败")
			return
		}
		response.Success(c, gin.H{
			"items":          items,
			"dir":            Dir(dataDir),
			"auto_enabled":   autoEnabled(db),
			"interval_hours": backupIntervalHours(db),
			"keep_count":     keepCount(db),
			"schedule":       scheduleView(db),
		})
	})

	g.PUT("/backups/schedule", handleUpdateBackupSchedule(db))

	g.POST("/backups", func(c *gin.Context) {
		name, err := Create(db, dataDir)
		if err != nil {
			logger.Error("手动备份失败: %v", err)
			response.ErrorInternal(c, "备份失败："+err.Error())
			return
		}
		if n, err := Prune(dataDir, keepCount(db)); err == nil && n > 0 {
			logger.Info("备份 %s 完成，清理了 %d 个过期备份", name, n)
		}
		audit.Log(db, c, "backup_create", "backup", 0, name)
		response.Success(c, gin.H{"name": name})
	})

	g.POST("/backups/upload", handleUploadBackup(db, dataDir))

	// 整目录数据包接口与单库备份同层挂载、共用同一套鉴权（bundle.go）。
	registerBundleHandlers(g, db, dataDir)

	g.GET("/backups/:name/download", func(c *gin.Context) {
		name := c.Param("name")
		if !namePattern.MatchString(name) {
			response.ErrorBadRequest(c, "无效的备份文件名")
			return
		}
		path := filepath.Join(Dir(dataDir), name)
		if _, err := os.Stat(path); err != nil {
			response.ErrorNotFound(c, "备份不存在")
			return
		}
		c.FileAttachment(path, name)
	})

	g.POST("/backups/:name/restore", func(c *gin.Context) {
		name := c.Param("name")
		pre, err := Restore(dataDir, name)
		if err != nil {
			if errors.Is(err, errRestoreFailed) {
				response.ErrorInternal(c, err.Error())
			} else {
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}
		audit.Log(db, c, "backup_restore", "backup", 0, name)
		response.Success(c, gin.H{"ok": true, "pre_backup": pre, "restarting": true})
	})

	g.DELETE("/backups/:name", func(c *gin.Context) {
		name := c.Param("name")
		if !namePattern.MatchString(name) {
			response.ErrorBadRequest(c, "无效的备份文件名")
			return
		}
		path := filepath.Join(Dir(dataDir), name)
		if _, err := os.Stat(path); err != nil {
			response.ErrorNotFound(c, "备份不存在")
			return
		}
		if err := os.Remove(path); err != nil {
			response.ErrorInternal(c, "删除备份失败")
			return
		}
		audit.Log(db, c, "backup_delete", "backup", 0, name)
		response.Success(c, gin.H{"ok": true})
	})
}

func init() {
	scheduler.Register(scheduler.Job{
		Name: "auto_backup",
		// 每 5 分钟检查一次到期状态；Daily 字段保留旧的 03:00 语义供 introspection，
		// scheduler 在 Interval 非零时以 Interval 为准。启动时立即检查，无备份则补跑。
		Interval:   backupCheckInterval,
		Daily:      "03:00",
		RunAtStart: true,
		Run:        runAutoBackupInterval,
	})

	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         "backup_auto_enabled",
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeBool,
		Default:     "true",
		Group:       "备份",
		Sort:        210,
		Label:       "自动备份",
		Description: "按自动备份频率创建数据库快照，存放于数据目录 backups/ 下",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         backupIntervalKey,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeSelect,
		Default:     "0",
		Options:     []string{"0", "1", "3", "6", "12", "24", "72", "168"},
		Group:       "备份",
		Sort:        220,
		Label:       "自动备份频率",
		Description: "多久自动备份一次：0 为每天 03:00（原默认），其余为每 N 小时，到点未备会在 5 分钟内自动补上",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         ConfigMigrateBackup,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeBool,
		Default:     "true",
		Group:       "备份",
		Sort:        230,
		Label:       "结构变更前备份",
		Description: "启动时若检测到有待执行迁移或库结构将要变化，先自动拍一份数据库快照再改表；关闭后升级改表没有自动回滚点，不建议关",
	})
	// 库结构指纹是底座内部状态：注册成 internal，配置接口既不返回也不允许写，
	// 免得被误当成一个可调节项（改它会直接改变"要不要备份"的判断）。
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:      configSchemaFingerprint,
		Scope:    sysconfig.ScopeSystem,
		Type:     sysconfig.TypeString,
		Internal: true,
		Group:    "备份",
		Sort:     240,
		Label:    "库结构指纹",
	})

	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         "backup_keep_count",
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeInt,
		Default:     "7",
		Group:       "备份",
		Sort:        250,
		Label:       "备份保留数量",
		Description: "自动/手动备份超出该数量时自动清理最旧的备份",
	})
}
