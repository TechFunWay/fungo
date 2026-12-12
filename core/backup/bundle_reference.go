// bundle_reference.go — 「库内引用」与「包内文件」的一致性校验。
//
// 父仓库 2026-12-09 整目录口径第 4 条：迁移前后必须核对数据库里记录的 file_path
// 能否在目标目录找到，缺失要明确列出，不能静默忽略。底座不知道业务表结构，
// 所以做成注册式规则：业务模块在 init() 里声明「哪张表的哪一列存的是哪棵目录树下的
// 相对路径」，数据包在校验与恢复阶段自动逐条核对。
//
// 集成点（各应用在自己的包里加一行即可，无需改本包）：
//
//	func init() {
//	    backup.RegisterBundleDir("attachments")
//	    backup.RegisterBundleRequiredTable("contracts")
//	    backup.RegisterBundleReferenceRule(backup.BundleReferenceRule{
//	        Table: "contract_files", Column: "file_path", Tree: "attachments",
//	        Prefixes: []string{"/uploads/", "/api/uploads/"},
//	    })
//	}
//
// 没有任何规则时一致性校验退化为「包内文件与清单一致」，仍然安全：
// 库与目录照样整体换、整体回滚，只是不额外核对业务引用。
package backup

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/TechFunWay/appforge/core/logger"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	// bundleReferenceScanLimit 是单张表最多扫描的引用条数，避免超大表把恢复拖死。
	bundleReferenceScanLimit = 200000
	// bundleReferenceReportLimit 是错误信息里最多列出的缺失条目数（总数仍会报出）。
	bundleReferenceReportLimit = 5
)

// BundleReferenceRule 声明一类文件引用：表 Table 的 Column 列里存的相对路径，
// 指向数据包中 Tree 这棵目录树的根。
type BundleReferenceRule struct {
	Table  string `json:"table"`
	Column string `json:"column"`
	Tree   string `json:"tree"`
	// Prefixes 是历史前缀（如 "/uploads/"、"uploads/"）：核对前按顺序剥掉第一个命中的，
	// 用来满足「旧路径必须兼容」。
	Prefixes []string `json:"prefixes,omitempty"`
}

// BundleMissingReference 是一条「库里说该有、包里没有」的记录。
type BundleMissingReference struct {
	Table string `json:"table"`
	ID    int64  `json:"id"`
	Tree  string `json:"tree"`
	Path  string `json:"path"`
}

var (
	bundleReferenceMu   sync.RWMutex
	bundleReferenceList []BundleReferenceRule
)

// RegisterBundleReferenceRule 追加一条文件引用规则。
// 调用时机：业务模块 init() 或装配阶段（必须早于任何打包/恢复请求）。
// 失败语义：表名/列名/树名不合法时忽略并打错误日志；三个标识符都要过白名单正则，
// 通过后才拼进 SQL，避免把业务字符串直接注入查询。
func RegisterBundleReferenceRule(rule BundleReferenceRule) {
	if !bundleTreeNamePattern.MatchString(rule.Table) || !bundleTreeNamePattern.MatchString(rule.Tree) {
		logger.Error("忽略非法的数据包引用规则: 表 %q 目录 %q", rule.Table, rule.Tree)
		return
	}
	if !bundleTreeNamePattern.MatchString(rule.Column) {
		logger.Error("忽略非法的数据包引用规则: 列 %q", rule.Column)
		return
	}
	bundleReferenceMu.Lock()
	defer bundleReferenceMu.Unlock()
	for _, existing := range bundleReferenceList {
		if sameBundleReferenceRule(existing, rule) {
			return
		}
	}
	bundleReferenceList = append(bundleReferenceList, rule)
}

// sameBundleReferenceRule 逐字段比较两条规则：结构体含切片，不能用 == 直接比。
func sameBundleReferenceRule(a, b BundleReferenceRule) bool {
	if a.Table != b.Table || a.Column != b.Column || a.Tree != b.Tree {
		return false
	}
	if len(a.Prefixes) != len(b.Prefixes) {
		return false
	}
	for i := range a.Prefixes {
		if a.Prefixes[i] != b.Prefixes[i] {
			return false
		}
	}
	return true
}

// BundleReferenceRules 返回当前生效规则的副本（供列表接口与测试核对）。
func BundleReferenceRules() []BundleReferenceRule {
	bundleReferenceMu.RLock()
	defer bundleReferenceMu.RUnlock()
	return append([]BundleReferenceRule(nil), bundleReferenceList...)
}

// checkBundleReferences 用只读连接打开待恢复的库，按规则核对每条引用能否在 roots
// 给出的目录里找到。roots 由调用方提供（恢复前指向暂存目录）。
// 返回值：missing 是缺失清单（非空即不得恢复）；error 只用于「根本没法查」
// （打不开库、SQL 失败、规则指向的目录树压根不在包里）。
// 语义：表或列在库结构里不存在时跳过该规则并记日志——旧版本的包允许缺新模块，
// 缺的表由启动迁移补建，这与单库备份恢复的 AutoMigrate 补齐策略一致。
func checkBundleReferences(dbPath string, roots func(tree string) (string, bool)) ([]BundleMissingReference, error) {
	rules := BundleReferenceRules()
	if len(rules) == 0 {
		return nil, nil
	}
	dsn, err := bundleReadOnlyDSN(dbPath)
	if err != nil {
		return nil, err
	}
	probe, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		return nil, fmt.Errorf("打开待恢复数据库失败: %w", err)
	}
	sqlDB, err := probe.DB()
	if err != nil {
		return nil, fmt.Errorf("获取待恢复数据库连接失败: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)

	var missing []BundleMissingReference
	for _, rule := range rules {
		root, ok := roots(rule.Tree)
		if !ok {
			return nil, fmt.Errorf("引用规则要求目录 %s（表 %s.%s），但数据包里没有这棵目录树", rule.Tree, rule.Table, rule.Column)
		}
		if !bundleTableExists(sqlDB, rule.Table) {
			logger.Warn("数据包引用校验跳过不存在的表: %s", rule.Table)
			continue
		}
		if !bundleColumnExists(sqlDB, rule.Table, rule.Column) {
			logger.Warn("数据包引用校验跳过不含列 %s 的表: %s", rule.Column, rule.Table)
			continue
		}
		// 主键列优先用 id（业务表统一由 GORM 建 id）；没有 id 的表退回 rowid。
		idExpr := "rowid"
		if bundleColumnExists(sqlDB, rule.Table, "id") {
			idExpr = `"id"`
		}
		query := fmt.Sprintf(`SELECT %s, "%s" FROM "%s" WHERE "%s" IS NOT NULL AND CAST("%s" AS TEXT) <> "" ORDER BY %s LIMIT %d`,
			idExpr, rule.Column, rule.Table, rule.Column, rule.Column, idExpr, bundleReferenceScanLimit)
		rows, err := sqlDB.Query(query)
		if err != nil {
			return nil, fmt.Errorf("查询表 %s 的文件引用失败: %w", rule.Table, err)
		}
		var checked, skipped int
		for rows.Next() {
			var id sql.NullInt64
			var value string
			if err := rows.Scan(&id, &value); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("读取表 %s 的文件引用失败: %w", rule.Table, err)
			}
			rel, verify := normalizeBundleReference(rule.Tree, value, rule.Prefixes)
			if !verify {
				// 绝对路径、越界路径、空值都不是「相对包内目录」的引用，无法核对。
				skipped++
				continue
			}
			checked++
			if _, err := os.Lstat(filepath.Join(root, rel)); err == nil {
				continue
			}
			missing = append(missing, BundleMissingReference{Table: rule.Table, ID: id.Int64, Tree: rule.Tree, Path: rel})
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("读取表 %s 的文件引用失败: %w", rule.Table, err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("关闭表 %s 的查询失败: %w", rule.Table, err)
		}
		logger.Info("数据包引用校验：表 %s.%s → %s/ 核对 %d 条，跳过不可核对 %d 条",
			rule.Table, rule.Column, rule.Tree, checked, skipped)
	}
	return missing, nil
}

// bundleMissingReferenceError 把缺失清单格式化成一句能直接给管理员看的中文。
func bundleMissingReferenceError(missing []BundleMissingReference) error {
	parts := make([]string, 0, bundleReferenceReportLimit+1)
	for i, m := range missing {
		if i >= bundleReferenceReportLimit {
			break
		}
		parts = append(parts, fmt.Sprintf("%s(id=%d) 指向 %s/%s", m.Table, m.ID, m.Tree, m.Path))
	}
	if len(missing) > bundleReferenceReportLimit {
		parts = append(parts, fmt.Sprintf("……另有 %d 条未列出", len(missing)-bundleReferenceReportLimit))
	}
	return fmt.Errorf("包内文件缺失 %d 个（数据库引用了包里没有的文件）：%s", len(missing), strings.Join(parts, "；"))
}

// bundleTableExists 判断表是否存在。查询本身出错按「不存在」处理，
// 由上层日志暴露，绝不因为探测失败就误判恢复可用。
func bundleTableExists(sqlDB *sql.DB, table string) bool {
	var n int
	if err := sqlDB.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// bundleColumnExists 判断表的某一列是否存在。
func bundleColumnExists(sqlDB *sql.DB, table, column string) bool {
	rows, err := sqlDB.Query(fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dfltValue interface{}
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return false
		}
		if name == column {
			return true
		}
	}
	return false
}

// normalizeBundleReference 把库里的路径值归一成「相对包内目录」的路径。
// 返回 (相对路径, 是否需要核对)。以下情况判为「不可核对」直接跳过（不算失败）：
// 空串、以 / 开头的绝对路径、含 .. 的越界路径、Windows 盘符路径。
// 反斜杠统一成正斜杠；含 % 时先做一次 URL 解码（老数据里存的是下载地址）。
func normalizeBundleReference(tree, value string, prefixes []string) (string, bool) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return "", false
	}
	raw = strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		if parsed, err := url.Parse(raw); err == nil {
			raw = parsed.Path
		}
	}
	if strings.Contains(raw, "%") {
		if decoded, err := url.PathUnescape(raw); err == nil {
			raw = decoded
		}
	}
	for _, prefix := range prefixes {
		prefix = strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/")
		if prefix == "" {
			continue
		}
		if trimmed := strings.TrimPrefix(raw, prefix); trimmed != raw {
			raw = trimmed
			break
		}
	}
	raw = strings.TrimPrefix(raw, "/")
	raw = strings.TrimPrefix(raw, tree+"/")
	raw = strings.TrimPrefix(raw, "./")
	if raw == "" || strings.HasPrefix(raw, "/") {
		return "", false
	}
	if filepath.IsAbs(raw) || filepath.VolumeName(raw) != "" {
		return "", false
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}
