// fts5.go 是 FTS5 后端的**预留实现**（设计文档 1.5：v1 LIKE，后续统一 FTS5）。
//
// 现状与决策：本仓库当前的 sqlite 驱动没有编译进 fts5 模块，实测
// `CREATE VIRTUAL TABLE ... USING fts5` 直接报 `no such module: fts5`
// （带 -tags sqlite_fts5 重编依赖才有）。所以：
//
//  1. 默认后端永远是 LIKE，本件不引入任何新第三方依赖，也不改 go.mod；
//  2. FTS5 走「可选后端 + 运行时探测」：谁要实现 fts5，谁在 init() 里
//     RegisterBackend 一个实现自己编译产物的后端；Spec.Backend = "fts5" 时
//     若没人登记、或探测不可用，就逐源自动降级 LIKE（见 backends.go、like.go），
//     调用方与前端一行都不用改；
//  3. 这里提供的是**骨架与建表/同步 SQL**，把上线 FTS5 时需要做的脏活
//     （external-content 虚表、三条同步触发器、回填、转义、bm25 打分、
//     逐源可用性探测缓存）先固定下来，避免将来各模块各写一套。
//
// 上线 FTS5 的完整步骤（给 lead / 后续接手的人，本包不需要动代码）：
//
//  1. 编译期：go build -tags sqlite_fts5（Makefile / scripts/build-all 加标签），
//     并在启动时自检一次（见下）；
//  2. 建虚表：每个要换 FTS5 的表跑一次迁移（SQL 由 FTS5CreateSQL 给出，
//     挂进该模块自己的 core/database 分域迁移，不要塞进本包）；
//  3. 注册：search.RegisterBackend(search.NewFTS5Backend());
//  4. 切源：把该模块 Spec.Backend 改成 "fts5"（或整件默认后端换掉），
//     没建好虚表的源会自动降级，不会报错；
//  5. 验收：对同一批数据比对 LIKE 与 FTS5 的命中集合（FTS5 用 trigram 分词时
//     短词、符号词的语义与 LIKE 不完全等价），并看 P95 是否真的下来。
package search

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"gorm.io/gorm"
)

// BackendFTS5 是 FTS5 后端的名字。Spec.Backend 填它即可声明「这个源想用全文索引」。
const BackendFTS5 = "fts5"

// fts5ProbeSQL 用来探测当前库到底有没有 fts5 能力：pragma_module_list 在 SQLite
// 3.16+ 提供，比硬试建表安全。探测语句本身在没编译 fts5 的库里也不会报错，
// 只会查出 0 行。
const fts5ProbeSQL = "SELECT count(*) FROM pragma_module_list WHERE name = 'fts5'"

// fts5SchemaProbe 用来确认某个具体虚表存在（external content 表在 schema 里是 table）。
const fts5SchemaProbe = "SELECT count(*) FROM pragma_table_info(?)"

// FTS5CreateSQL 给出把一张普通表接上 FTS5 全文索引所需的三段 SQL：
// 建虚表、建同步触发器、回填一次。
//
// 用途：应用在自己的分域迁移里跑它（一次即可），本件不建表——表属于业务模块，
// 底座只负责查。参数都是标识符，必须由调用方保证来自代码常量，不要传用户输入。
//
// 调用时机：模块启用 FTS5 时的一次性迁移；升级老库也走它（IF NOT EXISTS 幂等）。
//
// 失败语义：不执行 SQL，只拼语句；执行失败由调用方的迁移框架报错。
func FTS5CreateSQL(base, fts string, columns []string) []string {
	if base == "" || fts == "" || len(columns) == 0 {
		return nil
	}
	if !isIdent(base) || !isIdent(fts) {
		return nil
	}
	for _, c := range columns {
		if !isIdent(c) {
			return nil
		}
	}
	const q = "'"
	colDefs := make([]string, 0, len(columns))
	colNames := make([]string, 0, len(columns))
	newVals := make([]string, 0, len(columns))
	oldVals := make([]string, 0, len(columns))
	for _, c := range columns {
		colDefs = append(colDefs, quoteIdent(c))
		colNames = append(colNames, quoteIdent(c))
		newVals = append(newVals, "new."+quoteIdent(c))
		oldVals = append(oldVals, "old."+quoteIdent(c))
	}
	return []string{
		fmt.Sprintf("CREATE VIRTUAL TABLE IF NOT EXISTS %s USING fts5(%s, content=%s, content_rowid=id, tokenize=%strigram%s);",
			quoteIdent(fts), strings.Join(colDefs, ", "), quoteIdent(base), q, q),
		fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS %s_ai AFTER INSERT ON %s BEGIN INSERT INTO %s(rowid, %s) VALUES (new.id, %s); END;",
			fts, base, fts, strings.Join(colNames, ", "), strings.Join(newVals, ", ")),
		fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS %s_ad AFTER DELETE ON %s BEGIN INSERT INTO %s(%s, rowid, %s) VALUES(%sdelete%s, old.id, %s); END;",
			fts, base, fts, fts, strings.Join(colNames, ", "), q, q, strings.Join(oldVals, ", ")),
		// UPDATE 必须拆成「删旧行索引 + 插新行索引」两段（external content 表没有自动同步）。
		// 删旧行必须用 FTS5 的 'delete' 命令并带上 old 列值：UPDATE 触发器中 content 表
		// 已经是新值，普通 DELETE FROM 虚表既可能被拒（unsafe use of virtual table），
		// 也可能按新值操作导致旧词留在倒排索引里。
		fmt.Sprintf("CREATE TRIGGER IF NOT EXISTS %s_au AFTER UPDATE ON %s BEGIN INSERT INTO %s(%s, rowid, %s) VALUES (%sdelete%s, old.id, %s); INSERT INTO %s(rowid, %s) VALUES (new.id, %s); END;",
			fts, base, fts, fts, strings.Join(colNames, ", "), q, q, strings.Join(oldVals, ", "), fts, strings.Join(colNames, ", "), strings.Join(newVals, ", ")),
		fmt.Sprintf("INSERT INTO %s(%s) VALUES(%srebuild%s);", fts, fts, q, q),
	}
}

// fts5Backend 是默认提供的 FTS5 实现。**它不会自己建表**，也不假设驱动编了什么：
// 探测不过就返回 Available=false，由调用方逐源降级 LIKE。
type fts5Backend struct {
	mu      sync.Mutex
	capable map[string]bool // 已确认「虚表存在」的表名；否定结果不缓存（补跑迁移后下一请求就该升上去）
}

// fts5 的编译能力是整个进程级事实（取决于二进制怎么编出来的），用 sync.Once 只探一次，
// 避免每次搜索、每个源都跑一遍 pragma_module_list。
var (
	fts5CompiledOnce sync.Once
	fts5Compiled     bool
	fts5CompiledWhy  string
)

// fts5CompiledIn 报告当前二进制的 sqlite 有没有带 fts5 模块。
//
// 用途：本件的可用性探测，也可给应用做启动自检（「以为在用全文索引其实在用 LIKE」
// 是最难发现的部署差异，值得在启动日志里明确说一句）。
//
// 失败语义：探测语句本身出错时按「没有 fts5」处理并给出原因（安全侧：退成 LIKE）。
func fts5CompiledIn(db *gorm.DB) (bool, string) {
	fts5CompiledOnce.Do(func() {
		var n int
		if err := db.Raw(fts5ProbeSQL).Scan(&n).Error; err != nil {
			fts5CompiledWhy = "探测 fts5 模块失败: " + err.Error()
			return
		}
		fts5Compiled = n > 0
		if !fts5Compiled {
			fts5CompiledWhy = "当前 sqlite 未编译 fts5（需要 -tags sqlite_fts5 重新构建）"
		}
	})
	return fts5Compiled, fts5CompiledWhy
}

// NewFTS5Backend 造一个 FTS5 后端实例（带探测缓存）。
//
// 调用时机：应用决定启用全文索引时在 init() 里 search.RegisterBackend(search.NewFTS5Backend())。
func NewFTS5Backend() Backend {
	return &fts5Backend{capable: map[string]bool{}}
}

// Name 实现 Backend。
func (*fts5Backend) Name() string { return BackendFTS5 }

// Available 实现 Backend：分两层查——这个库有没有 fts5 模块，以及这个源的
// 虚表在不在。任何一层不满足都返回 false + 人话原因（会进降级日志）。
//
// 结果按 虚表名 缓存：可用是稳定事实；不可用不缓存（用户补跑迁移后下一请求就该升上去）。
func (b *fts5Backend) Available(db *gorm.DB, t *TableSearcher) (bool, string) {
	if db == nil {
		return false, "没有数据库句柄"
	}
	fts := t.spec.FTS5.Table
	if fts == "" {
		return false, "Spec 没声明 FTS5.Table"
	}
	if !isIdent(fts) {
		return false, "FTS5 虚表名非法: " + fts
	}
	b.mu.Lock()
	if b.capable[fts] {
		b.mu.Unlock()
		return true, ""
	}
	b.mu.Unlock()

	if ok, why := fts5CompiledIn(db); !ok {
		return false, why
	}
	var cols int
	if err := db.Raw(fts5SchemaProbe, fts).Scan(&cols).Error; err != nil {
		return false, "探测虚表失败: " + err.Error()
	}
	if cols == 0 {
		return false, "FTS5 虚表 " + fts + " 还不存在（先跑 FTS5CreateSQL 迁移）"
	}

	b.mu.Lock()
	if b.capable == nil {
		b.capable = map[string]bool{}
	}
	b.capable[fts] = true
	b.mu.Unlock()
	return true, ""
}

// Search 实现 Backend：用 FTS5 MATCH 拿候选行 ID，再一条 SQL 按 ID 批量取回展示字段。
//
// 注意这里**必须**两条语句：虚表只存索引不存原值（external content 表取列不可靠），
// 第二条是回原表取 title/body。这两条是「一次索引查 + 一次批量取回」，
// 不是 N+1——取回只按候选 ID 集合做一次 IN 查询。
func (b *fts5Backend) Search(ctx context.Context, q Request, t *TableSearcher, table string) ([]Hit, error) {
	db := q.DB
	if db == nil {
		return nil, ErrNoDB
	}
	fts := t.spec.FTS5.Table
	expr := FTS5MatchExpr(q.Term, t.spec.FTS5.Columns)
	if expr == "" {
		// 检索词里有短词（trigram 命中不了）或整串是空白：当场降级 LIKE，
		// 而不是回一句「搜不到」——用户视角下「2 个字搜不出东西」就是功能坏了。
		degradeLog(t, BackendFTS5)
		return likeBackend{}.Search(ctx, q, t, table)
	}

	// 第一步：索引里拿候选 rowid + bm25 相关度（越小越相关，取负号变成分数）。
	// 列名用双引号包起来，且避开 id/score 这种可能与原表列撞车的裸名（别名歧义会让
	// gorm 扫出意外的键）。ORDER BY 里也不能直接引用 SELECT 别名之外的表达式。
	selectSQL := fmt.Sprintf("SELECT rowid AS %s, -1.0 * bm25(%s) AS %s FROM %s WHERE %s MATCH ? ORDER BY %s DESC LIMIT ?",
		quoteIdent(colRowID), quoteIdent(fts), quoteIdent(colRank), quoteIdent(fts), quoteIdent(fts), quoteIdent(colRank))
	tx := db.WithContext(ctx).Raw(selectSQL, expr, t.spec.CandidateLimit)
	rows, err := collectRows(tx)
	if err != nil {
		return nil, fmt.Errorf("search: 源 %s/%s 的 fts5 索引查询失败: %w", t.spec.Module, t.spec.Kind, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}

	// 第二步：回原表按 ID 批量取值，可见性过滤仍由模块的 Visible 负责（不能省）。
	ids := make([]string, 0, len(rows))
	scores := map[string]float64{}
	for _, row := range rows {
		id := FieldString(row[colRowID], 0)
		if id == "" {
			continue
		}
		ids = append(ids, id)
		if s, ok := row[colRank].(float64); ok {
			scores[id] = s
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	base := db.WithContext(ctx).Table(table)
	if t.spec.Visible != nil {
		base = t.spec.Visible(base, q)
	}
	var data []map[string]interface{}
	// FTS5 只跑 SQLite，标识符用 SQLite 的双引号口径。
	const driver = "sqlite"
	res := base.Select(selectColumns(table, t.spec.ID, t.spec.Columns, driver)).
		Where(qualified(table, t.spec.ID, driver)+" IN ?", ids).
		Find(&data)
	if res.Error != nil {
		return nil, fmt.Errorf("search: 源 %s/%s 的 fts5 取回查询失败: %w", t.spec.Module, t.spec.Kind, res.Error)
	}
	// bm25 已经是「越相关分越高」的数值，直接当 Score 用；打分只补 LIKE/FTS5 共有的
	// 字段权重语义（列权重 × 是否标题命中），不再重复算命中次数。
	hits := applyFTS5Scores(t.spec, data, scores)
	SortHits(hits)
	if q.Limit > 0 && len(hits) > q.Limit {
		hits = hits[:q.Limit]
	}
	return hits, nil
}

// applyFTS5Scores 把索引分数与字段值合成统一 Hit。
func applyFTS5Scores(spec Spec, rows []map[string]interface{}, scores map[string]float64) []Hit {
	out := make([]Hit, 0, len(rows))
	for _, row := range rows {
		id := FieldString(row["id"], 0)
		if id == "" {
			continue
		}
		hit := Hit{Module: spec.Module, Kind: spec.Kind, ID: id}
		var weight float64
		for _, c := range spec.Columns {
			value := FieldString(row[c.Name], c.MaxRunes)
			if value == "" {
				continue
			}
			if c.Name == spec.Title {
				hit.Title = value
				weight += c.Weight * 2 // 标题命中在 fts5 里额外加权，保持与 LIKE 的直觉一致
			} else {
				weight += c.Weight
			}
			if spec.Subtitle != "" && c.Name == spec.Subtitle {
				hit.Subtitle = value
			}
		}
		hit.Score = scores[id] * weight
		out = append(out, hit)
	}
	return out
}

// FTS5MatchExpr 把检索词转成 FTS5 的 MATCH 表达式。
//
// 规则：
//   - 每个词用双引号包成字符串字面量（内部双引号按 FTS5 规则翻倍），彻底避开
//     FTS5 自己的查询语法（NEAR / AND / OR / 前缀星号 / 列过滤）。实测过：
//     不包引号的输入带引号就报 `fts5: syntax error near "\\"`，那是必须挡掉的
//     用户可达路径，不是可选优化；
//   - 多词之间用 AND，与 LIKE 后端「每个词都要命中」语义一致，
//     换后端不会让同一句查询的结果集突然变化；
//   - columns 非空时按列过滤（`(c1:"词" OR c2:"词")`），只索引声明过的列；
//   - trigram 分词器至少要 3 个字符才可能命中，短词一律返回空串，
//     调用方据此降级 LIKE（FTS5 查空 vs LIKE 能查到，宁可用后者）。
//
// 失败语义：无有效词、或有词短于 3 字符时返回空串（不报错，交调用方降级）。
func FTS5MatchExpr(query string, columns []string) string {
	tokens := Tokenize(query, MaxTokens)
	if len(tokens) == 0 {
		return ""
	}
	for _, tk := range tokens {
		if len([]rune(tk)) < fts5MinTokenRunes {
			return ""
		}
	}
	quoted := make([]string, 0, len(tokens))
	for _, tk := range tokens {
		literal := quoteFTS5Literal(tk)
		if len(columns) == 0 {
			quoted = append(quoted, literal)
			continue
		}
		perCol := make([]string, 0, len(columns))
		for _, c := range columns {
			if !isIdent(c) {
				return ""
			}
			perCol = append(perCol, c+":"+literal)
		}
		quoted = append(quoted, "("+strings.Join(perCol, " OR ")+")")
	}
	return strings.Join(quoted, " AND ")
}

// 索引查询里两个内部列名（不与业务列混用，避免歧义）。
const (
	colRowID = "__rowid"
	colRank  = "__rank"
)
const fts5MinTokenRunes = 3

// quoteFTS5Literal 把一段任意文本包成 FTS5 字符串字面量。
func quoteFTS5Literal(s string) string {
	return "\"" + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// collectRows 执行一条返回多列的查询，统一成 map 切片（与 LIKE 后端同一读取方式，
// 便于两种后端共用打分逻辑）。
func collectRows(tx *gorm.DB) ([]map[string]interface{}, error) {
	rows, err := tx.Rows()
	if err != nil {
		return nil, err
	}
	defer closeRows(rows)
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, 16)
	for rows.Next() {
		raw := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]interface{}, len(cols))
		for i, name := range cols {
			v := raw[i]
			if b, ok := v.([]byte); ok {
				m[name] = string(b)
			} else {
				m[name] = v
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// closeRows 关闭结果集（单独抽出来是为了让上面那条链路在 panic 时也不漏句柄）。
func closeRows(rows interface{ Close() error }) {
	if rows != nil {
		_ = rows.Close()
	}
}
