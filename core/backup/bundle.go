// bundle.go — 整目录数据包（bundle）：把主库快照与数据目录下的文件目录（默认 uploads，
// 可由调用方追加 attachments 等）装进同一个可校验 zip 归档。
//
// 为什么需要它：本包原有的 Create/Restore 只做 VACUUM INTO 的单库快照，完全不碰上传目录。
// 父仓库 2026-12-09 定调「数据迁移与升级必须整目录保护、可校验、可回滚」「不能出现数据库已换、
// 附件没换的半成品」（见 .agents/memory/data-migration-safety.md），单库备份与该口径直接冲突。
// 数据包在生成时就记录每个文件的相对路径 / 大小 / SHA256 与 SQLite 完整性检查结果，
// 恢复时库与文件目录一起换、任一步失败一起回滚（实现见 bundle_restore.go）。
//
// 与既有单库备份并存：数据包命名 bundle_YYYYMMDD_HHMMSS.zip，落在同一个 <data-dir>/backups
// 目录（不新开第三个存放位置）；因为扩展名与文件名正则不同，既有的 List / Prune /
// /api/backups 接口行为与老备份文件格式都完全不变，老用户旧备份继续可用。
// 整目录能力默认关闭，由 sysconfig 的 backup_bundle_enabled 打开（冲突优先配置化）。
package backup

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/TechFunWay/appforge/core/audit"
	"github.com/TechFunWay/appforge/core/config"
	"github.com/TechFunWay/appforge/core/dbdriver"
	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/response"
	"github.com/TechFunWay/appforge/core/sysconfig"
	"github.com/TechFunWay/appforge/core/version"
)

const (
	// BundleFormat 是 manifest.format 的固定值；恢复时用它拒绝非本工具产出的归档。
	BundleFormat = "appforge-data-bundle"
	// BundleFormatVersion 是当前实现读写的归档格式版本（只增不减，读侧按版本兼容）。
	BundleFormatVersion = 1
	// BundleManifestPath 是归档内清单的固定路径，也是唯一的包级元数据来源。
	BundleManifestPath = "manifest.json"
	// bundleDatabaseDir / bundleFilesDir 是归档内两棵子树：主库快照与文件目录。
	bundleDatabaseDir = "database"
	bundleFilesDir    = "files"

	// sysconfig 键。整目录能力默认关闭，老用户看到的接口与行为与今天一致。
	bundleEnabledKey = "backup_bundle_enabled"
	bundleDirsKey    = "backup_bundle_dirs"
	bundleMaxSizeKey = "backup_bundle_max_mb"

	defaultBundleDirs    = "uploads"
	defaultBundleMaxMB   = 2048
	maxBundleEntries     = 200000
	maxBundleExpanded    = int64(20) << 30
	maxBundleManifestLen = int64(8) << 20
	// bundleProgressEvery 控制打包进度日志密度，避免大目录刷爆日志。
	bundleProgressEvery = 200
)

// bundleNamePattern 与单库备份的 namePattern 同构：同目录、同时间戳命名规则，
// 只是扩展名换成 .zip，因此不会互相混进对方的列表。
var bundleNamePattern = regexp.MustCompile(`^bundle_\d{8}_\d{6}(?:-\d+)?\.zip$`)

// bundleTreeNamePattern 限制目录名/表名只是一个安全的单段名字，杜绝 ../ 与绝对路径。
var bundleTreeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

var (
	// bundleOpMu 串行化「同一进程内」的打包与恢复。数据目录是单一真源，
	// 并行打两个包、或边恢复边打包必然互相踩文件，所以一把进程内互斥锁就够。
	// 多进程限制：这把锁不跨进程。同一数据目录被两个进程同时打开时无法互斥；
	// SQLite 自带文件锁会让第二进程的 VACUUM 先失败，但目录换名不是事务对象。
	// 底座目标场景（飞牛 / Docker / 桌面）都只跑一个进程，不受影响；确需多进程
	// 部署的应用，集成点是在自己的装配层再加一把 flock（见 bundle_restore.go 顶部）。
	bundleOpMu sync.Mutex

	// bundleMetaMu 保护应用注册进来的目录与必需表清单（init 期写、请求期读）。
	bundleMetaMu           sync.RWMutex
	bundleRegisteredDirs   []BundleDirSpec
	bundleRegisteredTables []string
	// bundleAdvisoryTables 是「运行时提示表」：本版本应用里有、旧包里没属正常，
	// 缺失只记 WARN 不拦恢复（历史备份必须继续可用，2026-12-11 定口径）。
	bundleAdvisoryTables []string

	// bundleMaxUploadBytes 是上传数据包的请求体上限（2 GiB）。做成变量仅便于测试
	// 用小上限覆盖；生产默认与 rental 全盘备份口径一致。
	bundleMaxUploadBytes int64 = 2 << 30
)

// BundleDirSpec 描述一个参与数据包的目录。Name 是归档内的树名（也是配置里的目录名），
// Root 非空时覆盖默认解析（默认解析见 bundleTreeRoot）。
type BundleDirSpec struct {
	Name string
	Root string
}

// RegisterBundleDir 让调用方追加一个参与打包与恢复的目录，例如 attachments。
// 调用时机：应用模块的 init() 或装配阶段（必须早于任何请求）。
// 失败语义：目录名不合法时忽略并打错误日志，不 panic——注册期没有可返回的错误通道。
// 同名重复注册时后给的 Root 生效（便于测试覆盖路径）。
func RegisterBundleDir(name string, root ...string) {
	if !bundleTreeNamePattern.MatchString(name) {
		logger.Error("忽略非法的数据包目录名: %q", name)
		return
	}
	resolved := ""
	if len(root) > 0 {
		resolved = strings.TrimSpace(root[0])
	}
	bundleMetaMu.Lock()
	defer bundleMetaMu.Unlock()
	for i := range bundleRegisteredDirs {
		if bundleRegisteredDirs[i].Name == name {
			if resolved != "" {
				bundleRegisteredDirs[i].Root = resolved
			}
			return
		}
	}
	bundleRegisteredDirs = append(bundleRegisteredDirs, BundleDirSpec{Name: name, Root: resolved})
}

// RegisterBundleRequiredTable 追加一张「数据包主库里必须存在」的表（硬必备）。
// 调用时机：业务模块 init()（例如合同管家把 contracts 加进来）。
// 失败语义：非法名忽略并打错误日志；表在待恢复的包里缺失时，校验阶段直接报错、不换库。
//
// 不要用这一档登记底座自己新增的表：硬必备会卡住「升级之前打的旧包」的恢复
// （旧包里当然没有新表），等于底座一升级就把用户的历史备份判成废文件。
// 底座新增表走 RegisterBundleAdvisoryTable；这一档只留给「本应用从第一天起就该有、
// 缺了就说明这个包压根不是本应用的」业务表。
func RegisterBundleRequiredTable(table string) {
	registerBundleTable(&bundleRegisteredTables, table, "必需")
}

// RegisterBundleAdvisoryTable 追加一张「运行时提示表」：缺失只在恢复前记一条 WARN、
// **不阻断恢复**。底座把自己每轮新增的表登记在这里（业务config 表、时间线表等），
// 既保留「这个包比当前版本旧」的可见性，又不会把老备份变成装不回去的死档。
//
// 调用时机：底座装配（core/server）或业务模块 init()。
func RegisterBundleAdvisoryTable(table string) {
	registerBundleTable(&bundleAdvisoryTables, table, "提示")
}

// registerBundleTable 是两档清单共用的去重追加。表名会被当标识符查 sqlite_master，
// 非法名一律拒绝并记日志，绝不让一个坏名字影响恢复主流程。
func registerBundleTable(list *[]string, table, label string) {
	if !bundleTreeNamePattern.MatchString(table) {
		logger.Error("忽略非法的数据包%s表名: %q", label, table)
		return
	}
	bundleMetaMu.Lock()
	defer bundleMetaMu.Unlock()
	for _, existing := range *list {
		if existing == table {
			return
		}
	}
	*list = append(*list, table)
}

// bundleAdvisoryTablesSnapshot 返回当前登记的提示表副本（调用方可安全持有）。
func bundleAdvisoryTablesSnapshot() []string {
	bundleMetaMu.RLock()
	defer bundleMetaMu.RUnlock()
	return append([]string(nil), bundleAdvisoryTables...)
}

// bundleRequiredTables 返回底座核心表 + 业务追加表。底座只要求 users 与 system_configs：
// 前者是登录体系地基（与单库备份 verifyBackupFile 同口径），后者承载 sysconfig 键值，
// 缺了恢复后应用起不来。upgrade_records 刻意不在其中（启动迁移会补建，与 rental 同判断）。
// bundleRequiredTablesFor 返回校验某个包时应生效的必备表：当前运行时要求 ∪
// 包内清单声明的要求。取并集是因为清单由打包方写出、可能来自旧版本或别的部署，
// 只信清单等于让包自己决定要不要有 users 表。
func bundleRequiredTablesFor(manifest *BundleManifest) []string {
	if manifest == nil {
		return bundleRequiredTables()
	}
	tables := bundleRequiredTables()
	for _, declared := range manifest.Database.RequiredTables {
		seen := false
		for _, existing := range tables {
			if existing == declared {
				seen = true
				break
			}
		}
		if !seen {
			tables = append(tables, declared)
		}
	}
	return tables
}

func bundleRequiredTables() []string {
	tables := []string{"users", "system_configs"}
	bundleMetaMu.RLock()
	defer bundleMetaMu.RUnlock()
	for _, extra := range bundleRegisteredTables {
		seen := false
		for _, existing := range tables {
			if existing == extra {
				seen = true
				break
			}
		}
		if !seen {
			tables = append(tables, extra)
		}
	}
	return tables
}

// ---------- manifest 结构（包格式规范的权威定义，JSON key 即字段名） ----------

// BundleAppInfo 记录生成包的应用身份，恢复时用于「换应用 / 换机」的粗校验。
type BundleAppInfo struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit,omitempty"`
}

// BundleDatabaseInfo 描述归档内的主库快照。Path 是归档内相对路径，
// FileName 是恢复后要落回的主库文件名，IntegrityCheck 是打包当时的 PRAGMA 结果。
type BundleDatabaseInfo struct {
	Path           string   `json:"path"`
	FileName       string   `json:"file_name"`
	Size           int64    `json:"size"`
	SHA256         string   `json:"sha256"`
	IntegrityCheck string   `json:"integrity_check"`
	TableCount     int      `json:"table_count"`
	RequiredTables []string `json:"required_tables"`
}

// BundleTreeInfo 描述归档内一棵文件目录树（uploads / attachments / …）。
type BundleTreeInfo struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	FileCount  int    `json:"file_count"`
	TotalBytes int64  `json:"total_bytes"`
}

// BundleFileEntry 是单个文件的校验条目：相对归档根的路径 + 大小 + SHA256。
// 恢复时逐条比对，任何一条对不上都不许换库换目录。
type BundleFileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// BundleSkippedDir 记录「配置要求、但打包时磁盘上不存在或路径不合法」的目录，
// 让包的可疑之处留痕，而不是静默消失。
type BundleSkippedDir struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// BundleLimits 把打包当时生效的上限写进包，便于事后判断某个包为什么做不出来。
type BundleLimits struct {
	MaxEntries       int   `json:"max_entries"`
	MaxExpandedBytes int64 `json:"max_expanded_bytes"`
	MaxUploadBytes   int64 `json:"max_upload_bytes"`
}

// BundleManifest 是归档内 manifest.json 的全部内容。
type BundleManifest struct {
	Format        string             `json:"format"`
	FormatVersion int                `json:"format_version"`
	CreatedAt     time.Time          `json:"created_at"`
	App           BundleAppInfo      `json:"app"`
	Reason        string             `json:"reason,omitempty"`
	Database      BundleDatabaseInfo `json:"database"`
	Trees         []BundleTreeInfo   `json:"trees"`
	Files         []BundleFileEntry  `json:"files"`
	SkippedDirs   []BundleSkippedDir `json:"skipped_dirs,omitempty"`
	Limits        BundleLimits       `json:"limits"`
	ElapsedMillis int64              `json:"elapsed_ms"`
}

// BundleOptions 是打包的可选项，零值即可用（目录取配置、不带进度回调）。
type BundleOptions struct {
	// Dirs 追加本次参与打包的目录名（在配置与注册目录之外），例如 "attachments"。
	Dirs []string
	// Reason 写进 manifest，用于区分 manual / pre_restore / upgrade 等来源。
	Reason string
	// Progress 可选进度回调；每完成一个文件时调用。
	Progress func(BundleProgress)
}

// BundleProgress 是进度回调的载荷。
type BundleProgress struct {
	Phase string `json:"phase"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// BundleCreateResult 是打包成功后的摘要，HTTP 层直接回给前端。
type BundleCreateResult struct {
	Name          string             `json:"name"`
	Size          int64              `json:"size"`
	FileCount     int                `json:"file_count"`
	TotalBytes    int64              `json:"total_bytes"`
	Database      BundleDatabaseInfo `json:"database"`
	Trees         []BundleTreeInfo   `json:"trees"`
	SkippedDirs   []BundleSkippedDir `json:"skipped_dirs,omitempty"`
	ElapsedMillis int64              `json:"elapsed_ms"`
}

// BundleItem 是数据包列表项：只读 manifest，不做全量校验（校验发生在上传与恢复）。
type BundleItem struct {
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	CreatedAt     time.Time `json:"created_at"`
	FormatVersion int       `json:"format_version"`
	AppVersion    string    `json:"app_version"`
	Reason        string    `json:"reason,omitempty"`
	FileCount     int       `json:"file_count"`
	TotalBytes    int64     `json:"total_bytes"`
	DatabaseSize  int64     `json:"database_size"`
	Integrity     string    `json:"integrity_check"`
	Trees         []string  `json:"trees"`
	ManifestValid bool      `json:"manifest_valid"`
	ManifestError string    `json:"manifest_error,omitempty"`
}

// ---------- 配置读取 ----------

// bundleEnabled 读取整目录数据包开关（默认关闭）。db 为 nil 时也返回 false，
// 保证未接库的早期调用不会误开能力。
func bundleEnabled(db *gorm.DB) bool {
	if db == nil {
		return false
	}
	v, err := sysconfig.GetConfig(db, bundleEnabledKey, 0)
	if err != nil || strings.TrimSpace(v) == "" {
		return false
	}
	return v != "false" && v != "0"
}

// bundleMaxArchiveSourceBytes 返回「主库快照 + 文件目录」允许的最大源字节数。
// 配置缺失或非法（非数字、<=0）时回退默认 2048 MiB；再封顶 1 TiB 防止乘法溢出。
func bundleMaxArchiveSourceBytes(db *gorm.DB) int64 {
	mb := int64(defaultBundleMaxMB)
	if db != nil {
		if v, err := sysconfig.GetConfig(db, bundleMaxSizeKey, 0); err == nil && v != "" {
			if n, convErr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); convErr == nil && n >= 1 {
				mb = n
			}
		}
	}
	if mb > 1<<20 { // 1<<20 MB == 1 TiB
		mb = 1 << 20
	}
	return mb << 20
}

// bundleDirNames 返回本次参与打包的目录名（去重、字典序稳定）。
// 来源：配置 backup_bundle_dirs ∪ 应用 RegisterBundleDir ∪ 调用方 opts.Dirs；
// 三者皆空时回退默认 uploads。非法名字直接丢弃并打日志，不参与任何路径拼接。
func bundleDirNames(db *gorm.DB, extra []string) []string {
	seen := map[string]bool{}
	names := make([]string, 0, 4)
	add := func(raw string) {
		name := strings.TrimSpace(raw)
		if name == "" {
			return
		}
		if !bundleTreeNamePattern.MatchString(name) {
			logger.Error("忽略非法的数据包目录名: %q", name)
			return
		}
		if seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}
	if db != nil {
		if v, err := sysconfig.GetConfig(db, bundleDirsKey, 0); err == nil && strings.TrimSpace(v) != "" {
			for _, part := range strings.Split(v, ",") {
				add(part)
			}
		}
	}
	bundleMetaMu.RLock()
	registered := append([]BundleDirSpec(nil), bundleRegisteredDirs...)
	bundleMetaMu.RUnlock()
	for _, spec := range registered {
		add(spec.Name)
	}
	for _, name := range extra {
		add(name)
	}
	if len(names) == 0 {
		for _, part := range strings.Split(defaultBundleDirs, ",") {
			add(part)
		}
	}
	sort.Strings(names)
	return names
}

// bundleTreeRoot 解析目录名到磁盘路径。解析顺序：RegisterBundleDir 的显式 Root →
// "uploads" 用 config.C.UploadDir → <data-dir>/<name>。
// 失败语义：名字非法、解析结果等于数据目录根、或与备份目录 / 数据库文件所在目录
// 重叠时返回错误——防止「把备份打进备份」这类递归事故。
func bundleTreeRoot(dataDir, name string) (string, error) {
	if !bundleTreeNamePattern.MatchString(name) {
		return "", fmt.Errorf("非法的目录名: %q", name)
	}
	root := ""
	bundleMetaMu.RLock()
	for _, spec := range bundleRegisteredDirs {
		if spec.Name == name && spec.Root != "" {
			root = spec.Root
		}
	}
	bundleMetaMu.RUnlock()
	if root == "" {
		if name == "uploads" && strings.TrimSpace(config.C.UploadDir) != "" {
			root = config.C.UploadDir
		} else {
			root = filepath.Join(dataDir, name)
		}
	}
	clean := filepath.Clean(root)
	if clean == filepath.Clean(dataDir) {
		return "", fmt.Errorf("目录 %s 不能等于数据目录根", name)
	}
	for _, forbidden := range []string{Dir(dataDir), filepath.Dir(databaseFilePath(dataDir))} {
		fp := filepath.Clean(forbidden)
		if clean == fp || bundlePathWithin(fp, clean) || bundlePathWithin(clean, fp) {
			return "", fmt.Errorf("目录 %s 与备份或数据库目录重叠，拒绝处理: %s", name, clean)
		}
	}
	return clean, nil
}

// bundlePathWithin 判断 target 是否严格位于 base 之内（不含相等）。
func bundlePathWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// databaseFilePath 返回主库文件路径：正常启动时 config.C.DBPath 已由 config.Parse 填好；
// 未初始化场景回退框架默认布局 <data-dir>/db/<应用名>.db（与 Restore 同口径）。
func databaseFilePath(dataDir string) string {
	if strings.TrimSpace(config.C.DBPath) != "" {
		return config.C.DBPath
	}
	return filepath.Join(dataDir, "db", version.Ident.DBFileName())
}

// ---------- 打包 ----------

// CreateBundle 生成一个整目录数据包，是对外的打包入口。
// 调用时机：管理员点「含附件备份」、升级脚本留底、业务模块自己在迁移前调用。
// 失败语义：返回 error 时不会留下任何半成品归档——包内容先在临时工作目录写全并自检，
// 通过后才 rename 成正式名。重试幂等：每次尝试都生成新的唯一文件名，不覆盖旧包。
// 并发语义：同一进程内与恢复互斥；已有打包/恢复在跑时立即返回「正在进行中」错误。
func CreateBundle(db *gorm.DB, dataDir string, opts BundleOptions) (BundleCreateResult, error) {
	// 整目录数据包的主库部分是"拍一个库文件、之后原子换回去"，服务型库没有这个对象。
	// 不在入口挡住，MySQL/PG 上会照常打出一个缺主库的包，用户直到恢复那天才发现——
	// 这是最坏的一类静默失败。服务型库请走逻辑导出（cmd/dbmigrate，下一批）。
	if err := requireDatabaseFile(db, "打整目录数据包"); err != nil {
		return BundleCreateResult{}, err
	}
	if !bundleOpMu.TryLock() {
		return BundleCreateResult{}, errBundleBusy
	}
	defer bundleOpMu.Unlock()
	return createBundleLocked(db, dataDir, opts)
}

// createBundleLocked 是打包主体；调用方必须已持有 bundleOpMu（恢复流程里的
// 「恢复前整目录快照」就走这条，避免自锁）。
func createBundleLocked(db *gorm.DB, dataDir string, opts BundleOptions) (BundleCreateResult, error) {
	var result BundleCreateResult
	if db == nil || strings.TrimSpace(dataDir) == "" {
		return result, errors.New("数据库或数据目录未就绪，无法生成数据包")
	}
	started := time.Now()
	dbPath := databaseFilePath(dataDir)
	if _, err := os.Stat(dbPath); err != nil {
		return result, fmt.Errorf("找不到主数据库文件: %w", err)
	}
	dbName := filepath.Base(dbPath)
	work, err := os.MkdirTemp(Dir(dataDir), ".bundle-work-*")
	if err != nil {
		return result, fmt.Errorf("创建打包工作目录失败: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	// 主库快照走驱动能力（SQLite 的实现是 VACUUM INTO）：与单库备份同一套一致性语义。
	// 驱动没有物理快照能力时明确失败——绝不静默打出一个缺主库的数据包。
	snapshot := filepath.Join(work, dbName)
	if err := dbdriver.Snapshot(db, snapshot); err != nil {
		return result, fmt.Errorf("主库快照失败: %w", err)
	}
	integrity, tableCount, err := inspectBundleDatabase(snapshot, bundleRequiredTables())
	// 清单里同时写下当时生效的必备表，供事后审计与跨版本恢复核对。
	if err != nil {
		return result, fmt.Errorf("主库快照校验失败: %w", err)
	}

	archive := filepath.Join(work, "bundle.zip")
	out, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return result, fmt.Errorf("创建归档失败: %w", err)
	}
	zw := zip.NewWriter(out)
	manifest := &BundleManifest{
		Format:        BundleFormat,
		FormatVersion: BundleFormatVersion,
		CreatedAt:     started.Local(),
		App: BundleAppInfo{
			Name:      version.AppName,
			Version:   version.Version,
			GitCommit: version.GitCommit,
		},
		Reason: strings.TrimSpace(opts.Reason),
		Trees:  []BundleTreeInfo{},
		Files:  []BundleFileEntry{},
		Limits: BundleLimits{
			MaxEntries:       maxBundleEntries,
			MaxExpandedBytes: maxBundleExpanded,
			MaxUploadBytes:   bundleMaxUploadBytes,
		},
	}
	closeAll := func(cause error) error {
		_ = zw.Close()
		_ = out.Close()
		return cause
	}

	dbEntry, err := addBundleArchiveFile(zw, path.Join(bundleDatabaseDir, dbName), snapshot)
	if err != nil {
		return result, closeAll(fmt.Errorf("写入主库快照失败: %w", err))
	}
	manifest.Database = BundleDatabaseInfo{
		Path:           dbEntry.Path,
		FileName:       dbName,
		Size:           dbEntry.Size,
		SHA256:         dbEntry.SHA256,
		IntegrityCheck: integrity,
		TableCount:     tableCount,
		RequiredTables: bundleRequiredTables(),
	}

	maxBytes := bundleMaxArchiveSourceBytes(db)
	total := dbEntry.Size
	reported := 0
	for _, name := range bundleDirNames(db, opts.Dirs) {
		root, rootErr := bundleTreeRoot(dataDir, name)
		if rootErr != nil {
			manifest.SkippedDirs = append(manifest.SkippedDirs, BundleSkippedDir{Name: name, Reason: rootErr.Error()})
			logger.Warn("数据包跳过目录 %s: %v", name, rootErr)
			continue
		}
		if _, statErr := os.Lstat(root); statErr != nil {
			if os.IsNotExist(statErr) {
				manifest.SkippedDirs = append(manifest.SkippedDirs, BundleSkippedDir{Name: name, Reason: "目录不存在，未打包"})
				logger.Warn("数据包跳过目录 %s：磁盘上不存在", name)
				continue
			}
			return result, closeAll(fmt.Errorf("检查目录 %s 失败: %w", name, statErr))
		}
		tree, files, treeErr := addBundleTree(zw, name, root, maxBytes-total, func(progress BundleProgress) {
			if opts.Progress == nil {
				return
			}
			if progress.Files-reported >= bundleProgressEvery {
				reported = progress.Files
				opts.Progress(progress)
			}
		})
		if treeErr != nil {
			return result, closeAll(fmt.Errorf("打包目录 %s 失败: %w", name, treeErr))
		}
		if opts.Progress != nil {
			opts.Progress(BundleProgress{Phase: name, Files: tree.FileCount, Bytes: tree.TotalBytes})
		}
		manifest.Trees = append(manifest.Trees, tree)
		manifest.Files = append(manifest.Files, files...)
		total += tree.TotalBytes
		if total > maxBytes {
			return result, closeAll(fmt.Errorf("数据包内容超过体积上限 %d 字节（配置项 %s，单位 MB）", maxBytes, bundleMaxSizeKey))
		}
	}

	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return result, closeAll(fmt.Errorf("生成 manifest 失败: %w", err))
	}
	if err := writeBundleManifestEntry(zw, raw); err != nil {
		return result, closeAll(fmt.Errorf("写入 manifest 失败: %w", err))
	}
	if err := zw.Close(); err != nil {
		return result, closeAll(fmt.Errorf("收尾归档失败: %w", err))
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return result, fmt.Errorf("落盘归档失败: %w", err)
	}
	if err := out.Close(); err != nil {
		return result, fmt.Errorf("关闭归档失败: %w", err)
	}

	// 发布前自检：自己产出的包必须能通过和上传/恢复完全相同的校验。
	if _, err := verifyBundleArchive(archive); err != nil {
		return result, fmt.Errorf("数据包自检失败: %w", err)
	}
	info, err := os.Stat(archive)
	if err != nil {
		return result, fmt.Errorf("读取数据包大小失败: %w", err)
	}
	name := uniqueBundleName(Dir(dataDir))
	final := filepath.Join(Dir(dataDir), name)
	if err := os.Rename(archive, final); err != nil {
		return result, fmt.Errorf("发布数据包失败: %w", err)
	}
	bundleSyncDir(Dir(dataDir))

	elapsed := time.Since(started)
	manifest.ElapsedMillis = elapsed.Milliseconds()
	fileCount := 0
	for _, tree := range manifest.Trees {
		fileCount += tree.FileCount
	}
	logger.Info("数据包 %s 生成完成：库 %s（%d 字节，完整性 %s，%d 张表）+ %d 个目录共 %d 个文件 %.2f MB，跳过 %d 个目录，耗时 %s，原因 %s",
		name, dbName, dbEntry.Size, integrity, tableCount, len(manifest.Trees), fileCount,
		float64(total)/(1<<20), len(manifest.SkippedDirs), elapsed.Round(time.Millisecond), bundleReasonOr(manifest.Reason))
	return BundleCreateResult{
		Name:          name,
		Size:          info.Size(),
		FileCount:     fileCount,
		TotalBytes:    total,
		Database:      manifest.Database,
		Trees:         manifest.Trees,
		SkippedDirs:   manifest.SkippedDirs,
		ElapsedMillis: manifest.ElapsedMillis,
	}, nil
}

// bundleReasonOr 把空 reason 归一成 manual，只用于日志。
func bundleReasonOr(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return "manual"
	}
	return reason
}

// uniqueBundleName 与 uniqueBackupName 同规则（同秒追加 -N），保证同目录内互不覆盖。
func uniqueBundleName(dir string) string {
	base := "bundle_" + time.Now().Format("20060102_150405")
	target := base + ".zip"
	for i := 1; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, target)); os.IsNotExist(err) {
			return target
		}
		target = fmt.Sprintf("%s-%d.zip", base, i)
	}
}

// addBundleTree 流式写入一棵目录树：逐文件 io.Copy，绝不整目录读进内存；
// 边写边算 SHA256。返回该树的统计与全部校验条目。
// 空目录也会作为一棵 0 文件的树写进清单——恢复时同样换出空目录，语义明确。
// 失败语义：任何 I/O 错误、条目数超限、或超出剩余字节额度都直接返回错误，
// 由调用方丢弃整个临时归档，绝不产出「写了一半的包」。
// 符号链接与非普通文件一律跳过（不跟随、不打包），防止归档里出现越界或设备文件。
func addBundleTree(zw *zip.Writer, name, root string, remaining int64, report func(BundleProgress)) (BundleTreeInfo, []BundleFileEntry, error) {
	info := BundleTreeInfo{Name: name, Path: path.Join(bundleFilesDir, name)}
	files := make([]BundleFileEntry, 0, 16)
	err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == root {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			logger.Warn("数据包跳过非普通文件: %s", full)
			return nil
		}
		if info.FileCount+1 > maxBundleEntries {
			return fmt.Errorf("文件数超过上限 %d", maxBundleEntries)
		}
		stat, statErr := entry.Info()
		if statErr != nil {
			return fmt.Errorf("读取文件信息失败 %s: %w", full, statErr)
		}
		if info.TotalBytes+stat.Size() > remaining {
			return fmt.Errorf("文件目录总大小超过剩余额度（额度 %d 字节，已用 %d 字节，当前文件 %d 字节: %s）",
				remaining, info.TotalBytes, stat.Size(), full)
		}
		rel, relErr := filepath.Rel(root, full)
		if relErr != nil {
			return fmt.Errorf("计算相对路径失败 %s: %w", full, relErr)
		}
		archivePath := path.Join(bundleFilesDir, name, filepath.ToSlash(rel))
		if err := validateBundleFilePath(name, archivePath); err != nil {
			return err
		}
		fileEntry, copyErr := addBundleArchiveFile(zw, archivePath, full)
		if copyErr != nil {
			return fmt.Errorf("写入文件失败 %s: %w", archivePath, copyErr)
		}
		files = append(files, fileEntry)
		info.FileCount++
		info.TotalBytes += fileEntry.Size
		if report != nil {
			report(BundleProgress{Phase: name, Files: info.FileCount, Bytes: info.TotalBytes})
		}
		return nil
	})
	if err != nil {
		return BundleTreeInfo{}, nil, err
	}
	return info, files, nil
}

// addBundleArchiveFile 把一个磁盘文件流式写入归档并返回校验条目。
func addBundleArchiveFile(zw *zip.Writer, archivePath, sourcePath string) (BundleFileEntry, error) {
	f, err := os.Open(sourcePath)
	if err != nil {
		return BundleFileEntry{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return BundleFileEntry{}, err
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: archivePath, Method: zip.Deflate, Modified: stat.ModTime()})
	if err != nil {
		return BundleFileEntry{}, err
	}
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(w, hash), f)
	if err != nil {
		return BundleFileEntry{}, err
	}
	if written != stat.Size() {
		return BundleFileEntry{}, fmt.Errorf("写入长度与文件大小不一致 %s: %d != %d", archivePath, written, stat.Size())
	}
	return BundleFileEntry{Path: archivePath, Size: written, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

// writeBundleManifestEntry 写入 manifest.json（Store 不压缩，便于人肉查看与 diff）。
func writeBundleManifestEntry(zw *zip.Writer, raw []byte) error {
	if int64(len(raw)) > maxBundleManifestLen {
		return fmt.Errorf("manifest 超过 %d 字节上限", maxBundleManifestLen)
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: BundleManifestPath, Method: zip.Store, Modified: time.Now()})
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	return nil
}

// ---------- 路径与清单校验 ----------

// validateBundleArchivePath 校验归档内任意条目名：必须相对、已规范化、非越界、
// 只能是 manifest.json / database/<file> / files/<tree>/...。
func validateBundleArchivePath(name string) error {
	if name == "" {
		return errors.New("归档条目名为空")
	}
	if strings.Contains(name, "\x00") {
		return fmt.Errorf("归档条目名含空字节: %q", name)
	}
	if path.IsAbs(name) || filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return fmt.Errorf("归档条目名必须是相对路径: %s", name)
	}
	if cleaned := path.Clean(name); cleaned != name {
		return fmt.Errorf("归档条目名未规范化: %s", name)
	}
	if cleaned := path.Clean(name); cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return fmt.Errorf("归档条目名越界，拒绝: %s", name)
	}
	if name == BundleManifestPath {
		return nil
	}
	if strings.HasPrefix(name, bundleDatabaseDir+"/") {
		rest := strings.TrimPrefix(name, bundleDatabaseDir+"/")
		if rest == "" || strings.Contains(rest, "/") {
			return fmt.Errorf("主库条目路径不合法: %s", name)
		}
		if !bundleFileNamePattern.MatchString(rest) {
			return fmt.Errorf("主库文件名不合法: %s", name)
		}
		return nil
	}
	if !strings.HasPrefix(name, bundleFilesDir+"/") {
		return fmt.Errorf("归档条目路径不在允许的目录内: %s", name)
	}
	rest := strings.TrimPrefix(name, bundleFilesDir+"/")
	tree := strings.SplitN(rest, "/", 2)[0]
	if !bundleTreeNamePattern.MatchString(tree) || rest == tree {
		return fmt.Errorf("文件条目缺少目录名或不合法: %s", name)
	}
	return nil
}

// validateBundleFilePath 在 validateBundleArchivePath 之上再约束「必须属于指定树」。
func validateBundleFilePath(tree, name string) error {
	if err := validateBundleArchivePath(name); err != nil {
		return err
	}
	if !strings.HasPrefix(name, path.Join(bundleFilesDir, tree)+"/") {
		return fmt.Errorf("文件条目 %s 不属于目录 %s", name, tree)
	}
	return nil
}

// bundleFileNamePattern 限制主库文件名单段且以 .db 结尾（与底座默认布局一致）。
var bundleFileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,127}\.db$`)

// validateBundleManifest 校验清单自身的语义一致性（不涉及文件内容）。
// 失败语义：格式、版本、主库路径、树名重复、文件路径归属、SHA256 形状任一不符都报错。
func validateBundleManifest(m *BundleManifest) error {
	if m == nil {
		return errors.New("manifest 为空")
	}
	if m.Format != BundleFormat {
		return fmt.Errorf("不是 AppForge 数据包（format=%q）", m.Format)
	}
	if m.FormatVersion < 1 || m.FormatVersion > BundleFormatVersion {
		return fmt.Errorf("数据包格式版本 %d 不受支持（当前最高 %d）", m.FormatVersion, BundleFormatVersion)
	}
	if m.App.Name != "" && version.AppName != "" && m.App.Name != version.AppName {
		return fmt.Errorf("数据包属于应用 %s，当前应用是 %s，不是本应用的包", m.App.Name, version.AppName)
	}
	if m.Database.FileName == "" || !bundleFileNamePattern.MatchString(m.Database.FileName) {
		return fmt.Errorf("清单里的主库文件名不合法: %q", m.Database.FileName)
	}
	wantDBPath := path.Join(bundleDatabaseDir, m.Database.FileName)
	if m.Database.Path != wantDBPath {
		return fmt.Errorf("清单里的主库路径应为 %s，实际 %s", wantDBPath, m.Database.Path)
	}
	if m.Database.Size < 0 {
		return fmt.Errorf("清单里的主库大小非法: %d", m.Database.Size)
	}
	if m.Database.IntegrityCheck != "ok" {
		return fmt.Errorf("打包当时主库完整性检查就没有通过: %s", m.Database.IntegrityCheck)
	}
	for _, table := range m.Database.RequiredTables {
		if !bundleTreeNamePattern.MatchString(table) {
			return fmt.Errorf("清单里的必需表名不合法: %q", table)
		}
	}
	trees := map[string]bool{}
	for _, tree := range m.Trees {
		if !bundleTreeNamePattern.MatchString(tree.Name) {
			return fmt.Errorf("清单里的目录名不合法: %q", tree.Name)
		}
		if trees[tree.Name] {
			return fmt.Errorf("清单里目录重复: %s", tree.Name)
		}
		trees[tree.Name] = true
		if tree.Path != path.Join(bundleFilesDir, tree.Name) {
			return fmt.Errorf("目录 %s 的归档路径应为 %s，实际 %s", tree.Name, path.Join(bundleFilesDir, tree.Name), tree.Path)
		}
		if tree.FileCount < 0 || tree.TotalBytes < 0 {
			return fmt.Errorf("目录 %s 的统计值非法", tree.Name)
		}
	}
	paths := map[string]bool{}
	for _, f := range m.Files {
		if err := validateBundleArchivePath(f.Path); err != nil {
			return err
		}
		if paths[f.Path] {
			return fmt.Errorf("清单里文件重复: %s", f.Path)
		}
		paths[f.Path] = true
		tree := strings.SplitN(strings.TrimPrefix(f.Path, bundleFilesDir+"/"), "/", 2)[0]
		if !trees[tree] {
			return fmt.Errorf("文件 %s 属于未在清单声明的目录 %s", f.Path, tree)
		}
		if f.Size < 0 {
			return fmt.Errorf("文件 %s 的大小非法: %d", f.Path, f.Size)
		}
		if !bundleSHA256Pattern.MatchString(f.SHA256) {
			return fmt.Errorf("文件 %s 的 SHA256 格式非法: %q", f.Path, f.SHA256)
		}
	}
	if paths[m.Database.Path] {
		return fmt.Errorf("主库路径与文件条目重复: %s", m.Database.Path)
	}
	if !bundleSHA256Pattern.MatchString(m.Database.SHA256) {
		return fmt.Errorf("主库的 SHA256 格式非法: %q", m.Database.SHA256)
	}
	return nil
}

var bundleSHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ---------- 校验（打包自检、上传、恢复共用同一条代码路径） ----------

// verifyBundleArchive 在**不解包**的前提下完整校验一个数据包：
//  1. manifest 存在且语义合法；
//  2. 归档条目集合与 manifest 声明完全一致（不多、不少、不重）；
//  3. 每个条目的大小与 SHA256 逐字节复核（流式，内存占用恒定）；
//  4. 主库快照落到临时文件后跑 SQLite 头 + integrity_check + 必备表；
//  5. 拒绝加密条目与符号链接 / 目录 / 设备等非普通文件条目。
//
// 调用时机：打包自检、上传落盘后、恢复解包前与解包后。
// 失败语义：返回错误并指出第一个不通过的条目；本函数不修改传入文件。
func verifyBundleArchive(archivePath string) (*BundleManifest, error) {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("打开数据包失败: %w", err)
	}
	defer reader.Close()
	if len(reader.File) > maxBundleEntries {
		return nil, fmt.Errorf("数据包条目数 %d 超过上限 %d", len(reader.File), maxBundleEntries)
	}
	manifest, err := readBundleManifest(&reader.Reader)
	if err != nil {
		return nil, err
	}
	wanted := map[string]BundleFileEntry{
		manifest.Database.Path: {
			Path:   manifest.Database.Path,
			Size:   manifest.Database.Size,
			SHA256: manifest.Database.SHA256,
		},
	}
	for _, f := range manifest.Files {
		if _, dup := wanted[f.Path]; dup {
			return nil, fmt.Errorf("清单里文件重复: %s", f.Path)
		}
		wanted[f.Path] = f
	}
	seen := map[string]bool{BundleManifestPath: true}
	var expanded int64
	var dbTemp string
	defer func() {
		if dbTemp != "" {
			_ = os.Remove(dbTemp)
		}
	}()
	for _, entry := range reader.File {
		if err := validateBundleArchivePath(entry.Name); err != nil {
			return nil, err
		}
		if entry.Name == BundleManifestPath {
			continue
		}
		if entry.Flags&1 != 0 {
			return nil, fmt.Errorf("数据包含加密条目，拒绝: %s", entry.Name)
		}
		if !entry.Mode().IsRegular() {
			return nil, fmt.Errorf("数据包含非普通文件条目（符号链接/目录等），拒绝: %s", entry.Name)
		}
		want, declared := wanted[entry.Name]
		if !declared {
			return nil, fmt.Errorf("数据包含 manifest 未声明的条目: %s", entry.Name)
		}
		if seen[entry.Name] {
			return nil, fmt.Errorf("数据包含重复条目: %s", entry.Name)
		}
		seen[entry.Name] = true
		if entry.UncompressedSize64 != uint64(want.Size) {
			return nil, fmt.Errorf("文件大小与 manifest 不符: %s（声明 %d 字节，实际 %d 字节）", entry.Name, want.Size, entry.UncompressedSize64)
		}
		if entry.UncompressedSize64 > uint64(maxBundleExpanded) {
			return nil, fmt.Errorf("单文件展开后超过上限: %s", entry.Name)
		}
		expanded += int64(entry.UncompressedSize64)
		if expanded > maxBundleExpanded {
			return nil, fmt.Errorf("数据包展开后总大小超过上限 %d 字节", maxBundleExpanded)
		}
		dst := ""
		if entry.Name == manifest.Database.Path {
			tmp, tmpErr := os.CreateTemp("", "appforge-bundle-db-*")
			if tmpErr != nil {
				return nil, fmt.Errorf("创建主库校验临时文件失败: %w", tmpErr)
			}
			dbTemp = tmp.Name()
			_ = tmp.Close()
			dst = dbTemp
		}
		if err := verifyBundleEntry(entry, want, dst); err != nil {
			return nil, err
		}
		if entry.Name == manifest.Database.Path {
			if _, _, err := inspectBundleDatabase(dbTemp, bundleRequiredTablesFor(manifest)); err != nil {
				return nil, fmt.Errorf("主库校验失败: %w", err)
			}
		}
	}
	for _, want := range wanted {
		if !seen[want.Path] {
			return nil, fmt.Errorf("数据包缺少 manifest 声明的条目: %s", want.Path)
		}
	}
	return manifest, nil
}

// verifyBundleEntry 流式读取一个条目，比对大小与 SHA256；dstPath 非空时同时落盘。
func verifyBundleEntry(entry *zip.File, want BundleFileEntry, dstPath string) error {
	src, err := entry.Open()
	if err != nil {
		return fmt.Errorf("读取条目失败 %s: %w", entry.Name, err)
	}
	defer src.Close()
	hash := sha256.New()
	var writers []io.Writer
	writers = append(writers, hash)
	if dstPath != "" {
		out, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return fmt.Errorf("创建临时文件失败: %w", err)
		}
		defer out.Close()
		writers = append(writers, out)
	}
	written, err := io.Copy(io.MultiWriter(writers...), io.LimitReader(src, maxBundleExpanded+1))
	if err != nil {
		return fmt.Errorf("读取条目失败 %s: %w", entry.Name, err)
	}
	if written != want.Size {
		return fmt.Errorf("文件实际大小与 manifest 不符: %s（声明 %d 字节，读出 %d 字节）", entry.Name, want.Size, written)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want.SHA256 {
		return fmt.Errorf("文件 SHA256 与 manifest 不符: %s（声明 %s，实际 %s）", entry.Name, want.SHA256, got)
	}
	return nil
}

// readBundleManifest 从归档里读出并校验 manifest（不解包其他内容）。
// 失败语义：缺失、重复、超限、JSON 非法、语义不一致都返回错误。
func readBundleManifest(r *zip.Reader) (*BundleManifest, error) {
	var found *zip.File
	for i := range r.File {
		if r.File[i].Name != BundleManifestPath {
			continue
		}
		if found != nil {
			return nil, errors.New("数据包里有多个 manifest.json")
		}
		found = r.File[i]
	}
	if found == nil {
		return nil, errors.New("数据包缺少 manifest.json，不是整目录数据包")
	}
	if found.UncompressedSize64 > uint64(maxBundleManifestLen) {
		return nil, fmt.Errorf("manifest 超过 %d 字节上限", maxBundleManifestLen)
	}
	rc, err := found.Open()
	if err != nil {
		return nil, fmt.Errorf("读取 manifest 失败: %w", err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxBundleManifestLen+1))
	if err != nil {
		return nil, fmt.Errorf("读取 manifest 失败: %w", err)
	}
	if int64(len(raw)) > maxBundleManifestLen {
		return nil, fmt.Errorf("manifest 超过 %d 字节上限", maxBundleManifestLen)
	}
	manifest := &BundleManifest{}
	if err := json.Unmarshal(raw, manifest); err != nil {
		return nil, fmt.Errorf("解析 manifest 失败: %w", err)
	}
	if err := validateBundleManifest(manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

// ReadBundleManifest 对外暴露「只读清单」能力：升级门禁、审计脚本可以在不校验
// 全量的前提下先看包里有什么。失败语义：包不可读或清单不合法时返回错误，
// 调用方不得据此继续恢复。
func ReadBundleManifest(archivePath string) (*BundleManifest, error) {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("打开数据包失败: %w", err)
	}
	defer reader.Close()
	return readBundleManifest(&reader.Reader)
}

// inspectBundleDatabase 以只读方式检查一个 SQLite 文件：文件头、integrity_check、
// 表数量与必备表。失败语义：任一项不通过都返回错误；只读连接不修改被检查文件，
// 也不会产生 WAL/SHM。
func inspectBundleDatabase(dbPath string, required []string) (integrity string, tableCount int, err error) {
	f, err := os.Open(dbPath)
	if err != nil {
		return "", 0, fmt.Errorf("打开数据库失败: %w", err)
	}
	head := make([]byte, len(sqliteHeader))
	_, readErr := io.ReadFull(f, head)
	closeErr := f.Close()
	if readErr != nil {
		return "", 0, fmt.Errorf("读取数据库文件头失败: %w", readErr)
	}
	if closeErr != nil {
		return "", 0, fmt.Errorf("关闭数据库文件失败: %w", closeErr)
	}
	if string(head) != sqliteHeader {
		return "", 0, errors.New("不是有效的 SQLite 数据库文件")
	}
	dsn, err := bundleReadOnlyDSN(dbPath)
	if err != nil {
		return "", 0, err
	}
	probe, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		return "", 0, fmt.Errorf("打开数据库失败: %w", err)
	}
	sqlDB, err := probe.DB()
	if err != nil {
		return "", 0, fmt.Errorf("获取数据库连接失败: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)
	rows, err := sqlDB.Query("PRAGMA integrity_check")
	if err != nil {
		return "", 0, fmt.Errorf("完整性检查失败: %w", err)
	}
	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			_ = rows.Close()
			return "", 0, fmt.Errorf("读取完整性检查结果失败: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", 0, fmt.Errorf("读取完整性检查结果失败: %w", err)
	}
	if err := rows.Close(); err != nil {
		return "", 0, fmt.Errorf("关闭完整性检查结果失败: %w", err)
	}
	if len(results) != 1 || results[0] != "ok" {
		return "", 0, fmt.Errorf("完整性检查未通过: %s", strings.Join(results, "; "))
	}
	if err := sqlDB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table'").Scan(&tableCount); err != nil {
		return results[0], 0, fmt.Errorf("统计表数量失败: %w", err)
	}
	for _, table := range required {
		if !bundleTreeNamePattern.MatchString(table) {
			return results[0], tableCount, fmt.Errorf("非法的必备表名: %q", table)
		}
		var n int
		if err := sqlDB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil {
			return results[0], tableCount, fmt.Errorf("检查表 %s 失败: %w", table, err)
		}
		if n == 0 {
			return results[0], tableCount, fmt.Errorf("数据库里缺少 %s 表，不是本应用的数据库备份", table)
		}
	}
	return results[0], tableCount, nil
}

// bundleMissingTables 只读探测一份 SQLite 库里缺了哪些给定表，用于「运行时提示表」告警。
//
// 与 inspectBundleDatabase 的硬校验刻意分开：这里**永不报错**，缺失只是信息，
// 由调用方决定是记日志还是回给前端。任何打开/查询失败（库文件本身有问题、
// 被别的进程锁住）一律返回 nil —— 提示性检查不该让恢复流程多出新的失败面，
// 真正该拦的问题硬校验那一关已经拦下了。
func bundleMissingTables(dbPath string, tables []string) []string {
	if len(tables) == 0 {
		return nil
	}
	dsn, err := bundleReadOnlyDSN(dbPath)
	if err != nil {
		return nil
	}
	probe, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		return nil
	}
	sqlDB, err := probe.DB()
	if err != nil {
		return nil
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)

	pattern := bundleTreeNamePattern
	var missing []string
	for _, table := range tables {
		if !pattern.MatchString(table) {
			continue
		}
		var n int
		if err := sqlDB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil {
			continue
		}
		if n == 0 {
			missing = append(missing, table)
		}
	}
	return missing
}

// bundleReadOnlyDSN 把任意路径转成只读 file: URI。与 verifyBackupFile 同一套处理：
// 必须绝对路径（否则相对路径会被当成 file://host），并兼容 Windows 卷名。
func bundleReadOnlyDSN(dbPath string) (string, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return "", fmt.Errorf("解析绝对路径失败: %w", err)
	}
	uriPath := filepath.ToSlash(absPath)
	if filepath.VolumeName(absPath) != "" && !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	return (&url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro"}).String(), nil
}

// bundleSyncDir 尽力 fsync 一个目录（把 rename 的结果真正落到磁盘目录项）。失败只记日志。
func bundleSyncDir(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		logger.Warn("同步目录 %s 失败: %v", dir, err)
	}
}

// ---------- 列表 ----------

// ListBundles 返回备份目录里的全部数据包（新在前）。只读 manifest，不做全量校验；
// 读不出清单的文件仍会列出并带 ManifestValid=false 与原因，方便管理员发现坏包。
// 注意：数据包不参与 Prune——保留数量策略只管单库备份，避免自动清理把唯一一份
// 带附件的包删掉（要删由管理员显式删）。
func ListBundles(dataDir string) ([]BundleItem, error) {
	entries, err := os.ReadDir(Dir(dataDir))
	if err != nil {
		return nil, err
	}
	items := make([]BundleItem, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !bundleNamePattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		item := BundleItem{
			Name:      entry.Name(),
			Size:      info.Size(),
			CreatedAt: info.ModTime(),
			Trees:     []string{},
		}
		manifest, err := ReadBundleManifest(filepath.Join(Dir(dataDir), entry.Name()))
		if err != nil {
			item.ManifestError = err.Error()
			items = append(items, item)
			continue
		}
		item.ManifestValid = true
		item.FormatVersion = manifest.FormatVersion
		item.AppVersion = manifest.App.Version
		item.Reason = manifest.Reason
		item.DatabaseSize = manifest.Database.Size
		item.Integrity = manifest.Database.IntegrityCheck
		for _, tree := range manifest.Trees {
			item.Trees = append(item.Trees, tree.Name)
			item.FileCount += tree.FileCount
			item.TotalBytes += tree.TotalBytes
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name > items[j].Name })
	return items, nil
}

// ---------- HTTP 接口（全部挂在既有 adminGroup 下，与 /api/backups 同层） ----------

// bundleCreateRequest 是 POST /api/backups/bundle 的可选请求体。
type bundleCreateRequest struct {
	Dirs   []string `json:"dirs"`
	Reason string   `json:"reason"`
}

// bundleGate 是数据包端点的统一开关。默认关闭：老用户即使打到新端点也只会拿到
// 一条说清怎么打开的 403，不会出现「不知道怎么就多了一份看不懂的包」。
func bundleGate(c *gin.Context, db *gorm.DB) bool {
	if bundleEnabled(db) {
		return true
	}
	response.ErrorForbidden(c, "整目录数据包能力未启用：请在系统配置里把 "+bundleEnabledKey+" 设为 true")
	return false
}

// registerBundleHandlers 挂载数据包接口。由 registerBackupHandlers 调用，
// 因此 RegisterRoutes（全局管理员）与 RegisterSpaceRoutes（空间管理员）两条入口
// 自动获得同样的能力，鉴权门槛沿用调用方的中间件，本包不额外放宽。
func registerBundleHandlers(g *gin.RouterGroup, db *gorm.DB, dataDir string) {
	g.GET("/backups/bundle", handleListBundles(db, dataDir))
	g.POST("/backups/bundle", handleCreateBundle(db, dataDir))
	g.POST("/backups/bundle/upload", handleUploadBundle(db, dataDir))
	g.GET("/backups/bundle/:name/download", handleDownloadBundle(dataDir))
	g.DELETE("/backups/bundle/:name", handleDeleteBundle(db, dataDir))
	g.POST("/backups/bundle/:name/restore", handleRestoreBundle(db, dataDir))
}

func handleListBundles(db *gorm.DB, dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !bundleGate(c, db) {
			return
		}
		items, err := ListBundles(dataDir)
		if err != nil {
			response.ErrorInternal(c, "读取数据包列表失败")
			return
		}
		response.Success(c, gin.H{
			"items":        items,
			"dir":          Dir(dataDir),
			"enabled":      true,
			"dirs":         bundleDirNames(db, nil),
			"max_mb":       bundleMaxArchiveSourceBytes(db) >> 20,
			"database":     databaseFilePath(dataDir),
			"max_entries":  maxBundleEntries,
			"upload_limit": bundleMaxUploadBytes,
		})
	}
}

func handleCreateBundle(db *gorm.DB, dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !bundleGate(c, db) {
			return
		}
		var req bundleCreateRequest
		if c.Request.ContentLength > 0 {
			raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<16))
			if err != nil {
				response.ErrorBadRequest(c, "读取请求体失败")
				return
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				response.ErrorBadRequest(c, "请求体不是合法 JSON（可以完全留空）")
				return
			}
		}
		if runes := []rune(strings.TrimSpace(req.Reason)); len(runes) > 64 {
			req.Reason = string(runes[:64])
		}
		result, err := CreateBundle(db, dataDir, BundleOptions{
			Dirs:     req.Dirs,
			Reason:   req.Reason,
			Progress: bundleHTTPProgress(dataDir),
		})
		if err != nil {
			logger.Error("手动数据包失败: %v", err)
			if errors.Is(err, errBundleBusy) {
				response.Error(c, 409, 409, err.Error())
				return
			}
			response.ErrorInternal(c, "数据包生成失败："+err.Error())
			return
		}
		audit.Log(db, c, "backup_bundle_create", "backup", 0, result.Name)
		response.Success(c, result)
	}
}

// bundleHTTPProgress 返回一个把进度写日志的回调（大目录打包可能要几分钟，
// 没有进度就只有干等的日志，运维没法判断是卡住还是在跑）。
func bundleHTTPProgress(dataDir string) func(BundleProgress) {
	last := time.Now()
	return func(p BundleProgress) {
		if time.Since(last) < 2*time.Second {
			return
		}
		last = time.Now()
		logger.Info("数据包进度：目录 %s 已写 %d 个文件 / %.2f MB（数据目录 %s）",
			p.Phase, p.Files, float64(p.Bytes)/(1<<20), dataDir)
	}
}

func handleDownloadBundle(dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		if !bundleNamePattern.MatchString(name) {
			response.ErrorBadRequest(c, "无效的数据包文件名")
			return
		}
		path := filepath.Join(Dir(dataDir), name)
		if _, err := os.Stat(path); err != nil {
			response.ErrorNotFound(c, "数据包不存在")
			return
		}
		c.FileAttachment(path, name)
	}
}

func handleDeleteBundle(db *gorm.DB, dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		if !bundleNamePattern.MatchString(name) {
			response.ErrorBadRequest(c, "无效的数据包文件名")
			return
		}
		target := filepath.Join(Dir(dataDir), name)
		if _, err := os.Stat(target); err != nil {
			response.ErrorNotFound(c, "数据包不存在")
			return
		}
		// 恢复进行中不许删：可能正在读同一个文件。
		if !bundleOpMu.TryLock() {
			response.Error(c, 409, 409, errBundleBusy.Error())
			return
		}
		defer bundleOpMu.Unlock()
		if err := os.Remove(target); err != nil {
			response.ErrorInternal(c, "删除数据包失败")
			return
		}
		audit.Log(db, c, "backup_bundle_delete", "backup", 0, name)
		response.Success(c, gin.H{"ok": true})
	}
}

func init() {
	// 三项配置全部新增、默认保持老行为：能力关闭、只带 uploads、上限 2048 MB。
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         bundleEnabledKey,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeBool,
		Default:     "false",
		Group:       "backup",
		Label:       "整目录数据包",
		Description: "把主库与 uploads 等文件目录打成可校验的 bundle_*.zip，恢复时库与文件一起换、失败一起回滚（2026-12-09 整目录保护口径）",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         bundleDirsKey,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeString,
		Default:     defaultBundleDirs,
		Group:       "backup",
		Label:       "数据包包含目录",
		Description: "逗号分隔的目录名，默认 uploads；业务追加的目录由代码 RegisterBundleDir 注册，如 attachments",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         bundleMaxSizeKey,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeInt,
		Default:     strconv.Itoa(defaultBundleMaxMB),
		Group:       "backup",
		Label:       "数据包体积上限(MB)",
		Description: "主库快照加文件目录的总字节上限，超过直接报错，不允许悄悄做出半个包",
	})
}
