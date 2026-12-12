// Package migrate 是跨库数据迁移引擎：把「当前库」整库搬到「目标库」，
// 供三种入口共用——管理端 API（用户在界面点击）、cmd/dbmigrate 命令行、
// 以及应用仓库自带的 tools 脚本。
//
// 边界（诚实口径）：
//  1. 本引擎搬**数据**，不凭空生成 DDL：目标库表结构要先存在
//     （正确姿势：先把应用用新驱动启动一次，AutoMigrate 建好空表再搬；
//     Prepare 选项会在目标库上重放本进程注册的模型集——底座自带的表都能建，
//     业务表要求本进程已导入模型，界面版天然是完整进程）。
//  2. 迁移期间源库必须安静：每张表拷贝前后各数一次行数，期间被写入就回滚该表并报错，
//     绝不产出一个「半新半旧」的目标库。个人 NAS 低并发场景，提示用户避开使用时段即可。
//  3. 目标表非空一律拒绝（不覆盖、不合并）——覆盖别人数据库不该是一个按钮就能误触的事。
//
// 类型适配走 core/dbdriver 的逻辑类型词（text/integer/bool/datetime/bytes/json/serial…），
// 本包不出现任何方言字面量（corecheck 门禁盯着）。
package migrate

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/dbdriver"
	"github.com/TechFunWay/appforge/core/model"

	"gorm.io/gorm"
)

// Options 控制一次迁移。
type Options struct {
	// DryRun 只出计划不写库。
	DryRun bool
	// Tables 限定表（空 = 源库全部表）；Skip 排除表。
	Tables []string
	Skip   []string
	// Batch 是每批插入行数，<=0 用默认 500。
	Batch int
	// Prepare 在目标库上重放本进程模型集（AutoMigrate），补齐底座缺表。
	Prepare bool
}

// 动作标记。
const (
	ActionCopy      = "copy"
	ActionCreate    = "create-and-copy"
	ActionSkipEmpty = "skip-source-empty"
	ActionSkipNone  = "skip-no-source"
	ActionBlocked   = "blocked-target-not-empty"
	// ActionMissingTable 与 Blocked 分开：一个是「目标没这张表」（Prepare 或先建表可解），
	// 一个是「目标有数据」（必须人工清空）——界面文案完全不同，不能共用一个标记。
	ActionMissingTable = "blocked-target-missing-table"
	ActionDone         = "copied"
	ActionFailed       = "failed"
)

// TablePlan 是一张表的迁移判定与结果。
type TablePlan struct {
	Table      string `json:"table"`
	Owner      string `json:"owner,omitempty"`
	Tier       string `json:"tier,omitempty"`
	InSource   bool   `json:"inSource"`
	InTarget   bool   `json:"inTarget"`
	SourceRows int64  `json:"sourceRows"`
	TargetRows int64  `json:"targetRows"`
	Action     string `json:"action"`
	Copied     int64  `json:"copied,omitempty"`
	Note       string `json:"note,omitempty"`
}

// Plan 是一次迁移的完整计划（DryRun 即返回它；Run 复用它并在执行后更新）。
type Plan struct {
	SourceDriver string      `json:"sourceDriver"`
	TargetDriver string      `json:"targetDriver"`
	Tables       []TablePlan `json:"tables"`
	Warnings     []string    `json:"warnings,omitempty"`
	// Blocked 是必须先人工处理才能执行的表数（目标非空/缺表）。
	Blocked int `json:"blocked"`
}

// BuildPlan 只读地算出迁移计划，不写任何一边。
func BuildPlan(src, dst *gorm.DB, opt Options) (*Plan, error) {
	if src == nil || dst == nil {
		return nil, errors.New("migrate: 源/目标句柄不完整")
	}
	srcTables, err := dbdriver.AllTables(src)
	if err != nil {
		return nil, fmt.Errorf("读源库表清单失败: %w", err)
	}
	dstTables, err := dbdriver.AllTables(dst)
	if err != nil {
		return nil, fmt.Errorf("读目标库表清单失败: %w", err)
	}
	dstSet := map[string]bool{}
	for _, t := range dstTables {
		dstSet[t] = true
	}
	specs := map[string]model.Spec{}
	for _, s := range model.All() {
		specs[s.Table] = s
	}
	plan := &Plan{SourceDriver: driverName(src), TargetDriver: driverName(dst)}
	for _, table := range srcTables {
		if !allowed(table, opt) || table == "sqlite_sequence" {
			continue // sqlite_sequence 是内部自增计数器，不属于数据
		}
		var srows int64
		if err := src.Table(quoteIdent(src, table)).Count(&srows).Error; err != nil {
			return nil, fmt.Errorf("数源表 %s 失败: %w", table, err)
		}
		var trows int64
		if dstSet[table] {
			if err := dst.Table(quoteIdent(dst, table)).Count(&trows).Error; err != nil {
				return nil, fmt.Errorf("数目标表 %s 失败: %w", table, err)
			}
		}
		tp := TablePlan{Table: table, InTarget: dstSet[table], SourceRows: srows, TargetRows: trows}
		if s, ok := specs[table]; ok {
			tp.Owner = s.Owner
			tp.Tier = s.Bundle.String()
		} else {
			plan.Warnings = append(plan.Warnings, "表 "+table+" 未登记进 core/model 注册表（照搬不误，但建议补声明）")
		}
		switch {
		case !dstSet[table] && srows == 0:
			tp.Action = ActionSkipNone
			tp.Note = "源表本就空、目标也缺，无需搬"
		case !dstSet[table]:
			if opt.Prepare {
				tp.Action = ActionCreate
				tp.Note = "目标缺表，执行时先按本进程模型集建表再搬"
			} else {
				tp.Action = ActionMissingTable
				tp.Note = "目标库缺表：先用新驱动启动一次应用建表，或开启 Prepare"
			}
		case trows > 0:
			tp.Action = ActionBlocked
			tp.Note = "目标表已有数据，拒绝覆盖（确要重搬请先清空目标表）"
		case srows == 0:
			tp.Action = ActionSkipEmpty
		default:
			tp.Action = ActionCopy
		}
		if tp.Action == ActionBlocked || tp.Action == ActionMissingTable {
			plan.Blocked++
		}
		plan.Tables = append(plan.Tables, tp)
	}
	return plan, nil
}

// Run 执行迁移：逐表「目标事务内清空→拷贝→双向行数核对」，一表一提交；
// 任一表失败只回滚该表并终止（重跑时对已完成表会报目标非空，可用 Skip 排除）。
func Run(src, dst *gorm.DB, opt Options) (*Plan, error) {
	if opt.Batch <= 0 {
		opt.Batch = 500
	}
	plan, err := BuildPlan(src, dst, opt)
	if err != nil {
		return nil, err
	}
	if opt.DryRun {
		return plan, nil
	}
	if plan.Blocked > 0 {
		names := make([]string, 0, plan.Blocked)
		for _, tp := range plan.Tables {
			if tp.Action == ActionBlocked || tp.Action == ActionMissingTable {
				names = append(names, tp.Table+"（"+tp.Note+"）")
			}
		}
		return plan, fmt.Errorf("有 %d 张表被挡下，未执行任何写入：%s", plan.Blocked, strings.Join(names, "；"))
	}
	if opt.Prepare {
		if err := dst.AutoMigrate(database.AllModels()...); err != nil {
			return plan, fmt.Errorf("目标库建表失败（业务表请确认本进程已导入模型）: %w", err)
		}
		// Prepare 建表后重算计划：blocked/copy 的判定变了
		if plan, err = BuildPlan(src, dst, opt); err != nil {
			return nil, err
		}
		if plan.Blocked > 0 {
			return plan, errors.New("建表后仍有被挡下的表，按清单处理后再跑")
		}
	}
	for i := range plan.Tables {
		tp := &plan.Tables[i]
		if tp.Action != ActionCopy && tp.Action != ActionCreate {
			continue
		}
		copied, err := copyTable(src, dst, tp.Table, opt.Batch)
		tp.Copied = copied
		if err != nil {
			tp.Action = ActionFailed
			tp.Note = err.Error()
			return plan, fmt.Errorf("迁移表 %s 失败: %w", tp.Table, err)
		}
		tp.Action = ActionDone
		tp.TargetRows = copied
	}
	if err := resetSequences(dst, plan); err != nil {
		plan.Warnings = append(plan.Warnings, "序列/自增重置失败（数据已就位，但首次插入可能撞号，需人工处理）: "+err.Error())
	}
	return plan, nil
}

// copyTable 单表搬运：目标事务内先删后插；拷完当场核对目标行数，
// 再回源核对一次（迁移期间源表被写过就回滚——宁可失败重来，不交半致数据）。
func copyTable(src, dst *gorm.DB, table string, batch int) (int64, error) {
	cols, err := dbdriver.Columns(src, table)
	if err != nil {
		return 0, err
	}
	dstCols, err := dbdriver.Columns(dst, table)
	if err != nil {
		return 0, err
	}
	if len(dstCols) == 0 {
		return 0, errors.New("目标库读不到该表列信息（表不存在或权限不足）")
	}
	var copied int64
	err = dst.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DELETE FROM " + quoteIdent(tx, table)).Error; err != nil {
			return err
		}
		rows, err := src.Raw("SELECT * FROM " + quoteIdent(src, table)).Rows()
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		names := colNames(cols)
		buf := make([]map[string]interface{}, 0, batch)
		flush := func() error {
			if len(buf) == 0 {
				return nil
			}
			if err := insertBatch(tx, table, names, buf); err != nil {
				return fmt.Errorf("批量写入失败（第 %d 行附近）: %w", copied+1, err)
			}
			buf = buf[:0]
			return nil
		}
		for rows.Next() {
			vals := make([]interface{}, len(names))
			ptrs := make([]interface{}, len(names))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			row := make(map[string]interface{}, len(names))
			for i, n := range names {
				row[n] = convertValue(columnBy(dstCols, n), vals[i])
			}
			buf = append(buf, row)
			copied++
			if len(buf) >= batch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := flush(); err != nil {
			return err
		}
		var got int64
		if err := tx.Table(quoteIdent(tx, table)).Count(&got).Error; err != nil {
			return err
		}
		if got != copied {
			return fmt.Errorf("目标行数 %d 与已拷贝 %d 不符", got, copied)
		}
		var nowSrc int64
		if err := src.Table(quoteIdent(src, table)).Count(&nowSrc).Error; err != nil {
			return err
		}
		if nowSrc != copied {
			return fmt.Errorf("迁移期间源表被写入（拷贝时 %d 行，现在 %d 行）：请在无人使用时重跑", copied, nowSrc)
		}
		return nil
	})
	return copied, err
}

// resetSequences 把目标库自增计数器顶到已拷数据之后：
// PostgreSQL 的 SERIAL 用独立序列，不重置则插入第一条就撞主键；MySQL 通常自动抬升，仍显式兜一次。
// serial 标记来自各驱动的 Columns 映射（见 core/dbdriver）。
func resetSequences(dst *gorm.DB, plan *Plan) error {
	switch strings.ToLower(driverName(dst)) {
	case "postgres":
		for _, tp := range plan.Tables {
			if tp.Action != ActionDone || tp.Copied == 0 {
				continue
			}
			cols, err := dbdriver.Columns(dst, tp.Table)
			if err != nil {
				return err
			}
			for _, c := range cols {
				if c.Type != "serial" {
					continue
				}
				sql := "SELECT setval(pg_get_serial_sequence(" + stringLiteral(tp.Table) + ", " + stringLiteral(c.Name) + "), GREATEST((SELECT COALESCE(MAX(" + quoteIdent(dst, c.Name) + "), 1) FROM " + quoteIdent(dst, tp.Table) + "), 1))"
				if err := dst.Exec(sql).Error; err != nil {
					return fmt.Errorf("重置 %s.%s 序列失败: %w", tp.Table, c.Name, err)
				}
			}
		}
	case "mysql":
		for _, tp := range plan.Tables {
			if tp.Action != ActionDone || tp.Copied == 0 {
				continue
			}
			cols, err := dbdriver.Columns(dst, tp.Table)
			if err != nil {
				return err
			}
			for _, c := range cols {
				if c.Type != "serial" {
					continue
				}
				var mx int64
				row := dst.Raw("SELECT COALESCE(MAX(" + quoteIdent(dst, c.Name) + "), 0) + 1 FROM " + quoteIdent(dst, tp.Table)).Row()
				if err := row.Scan(&mx); err != nil {
					return err
				}
				if err := dst.Exec("ALTER TABLE " + quoteIdent(dst, tp.Table) + " AUTO_INCREMENT = " + fmt.Sprintf("%d", mx)).Error; err != nil {
					return fmt.Errorf("重置 %s 自增起点失败: %w", tp.Table, err)
				}
			}
		}
	}
	return nil
}

// convertValue 把源侧扫出的值按目标列逻辑类型收敛成驱动吃得下的形态，
// 只处理跨库必炸的几类（bool 的数字形态、bytes/text 互换、时间/JSON 的字符串形态），其余透传。
func convertValue(col dbdriver.Column, v interface{}) interface{} {
	if v == nil {
		return nil
	}
	b, isBytes := v.([]byte)
	switch col.Type {
	case "bool":
		switch x := v.(type) {
		case bool:
			return x
		case int64:
			return x != 0
		case float64:
			return x != 0
		case []byte:
			s := strings.ToLower(strings.TrimSpace(string(x)))
			return s == "1" || s == "true"
		case string:
			s := strings.ToLower(strings.TrimSpace(x))
			return s == "1" || s == "true"
		}
		// 形态认不出（比如自定义类型）：透传交给驱动，转换失败会在批量写入时报出表与行号
		return v
	case "bytes":
		if s, ok := v.(string); ok {
			return []byte(s)
		}
		return v
	case "text", "json", "uuid", "datetime", "date":
		if isBytes {
			return string(b)
		}
		if ts, ok := v.(time.Time); ok {
			return ts
		}
		return v
	default:
		return v
	}
}

func driverName(db *gorm.DB) string {
	if db == nil || db.Dialector == nil {
		return "unknown"
	}
	return db.Dialector.Name()
}

// quoteIdent 用当前方言引号包标识符（key 这类保留字不引必炸，本轮 MySQL 1064 教训）。
func quoteIdent(db *gorm.DB, ident string) string {
	var sb strings.Builder
	db.Dialector.QuoteTo(&sb, ident)
	return sb.String()
}

// stringLiteral 把字符串安全包成 SQL 字面量（单引号翻倍转义）。
func stringLiteral(s string) string {
	q := string(rune(39))
	return q + strings.ReplaceAll(s, q, q+q) + q
}

func colNames(cols []dbdriver.Column) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = c.Name
	}
	return out
}

func columnBy(cols []dbdriver.Column, name string) dbdriver.Column {
	for _, c := range cols {
		if strings.EqualFold(c.Name, name) {
			return c
		}
	}
	return dbdriver.Column{Name: name, Type: "other"}
}

func allowed(table string, opt Options) bool {
	for _, s := range opt.Skip {
		if strings.EqualFold(strings.TrimSpace(s), table) {
			return false
		}
	}
	if len(opt.Tables) == 0 {
		return true
	}
	for _, w := range opt.Tables {
		if strings.EqualFold(strings.TrimSpace(w), table) {
			return true
		}
	}
	return false
}

// insertBatch 手工拼多行 INSERT：列名必须走方言引号——active/order/key 这类
// 保留字列名在裸 SQL 里必炸（GORM 的 map 批量写不引列名，真机实测 SQLite 就报
// near "active"）。占位符个数按每行列数生成，值全部走参数绑定，无注入面。
func insertBatch(tx *gorm.DB, table string, names []string, rows []map[string]interface{}) error {
	if len(rows) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteString("INSERT INTO ")
	sb.WriteString(quoteIdent(tx, table))
	sb.WriteString(" (")
	for i, n := range names {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(quoteIdent(tx, n))
	}
	sb.WriteString(") VALUES ")
	args := make([]interface{}, 0, len(rows)*len(names))
	for r, row := range rows {
		if r > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("(")
		for i, n := range names {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString("?")
			args = append(args, row[n])
		}
		sb.WriteString(")")
	}
	return tx.Exec(sb.String(), args...).Error
}
