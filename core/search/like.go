// like.go 是默认检索后端 LIKE 的实现，以及模块登记可搜索源用的 Spec / TableSearcher。
//
// 这里是全件的 SQL 注入防线，改这个文件前先读完三条硬约束：
//
//  1. 标识符白名单：SQLite 不能用占位符代替表名/列名，所以标识符只能在
//     NewTableSearcher 时用 isIdent 严格校验（^[A-Za-z_][A-Za-z0-9_]{0,62}$），
//     不合格直接 panic；运行时 TableFunc 现算出来的表名同样再校验一次。
//     用户输入永远进不了标识符位置。
//  2. 值一律参数绑定：所有来自请求的文本都走 ? 占位符，绝不拼进 SQL 文本。
//  3. LIKE 通配符转义：检索词先过 EscapeLike，把 % _ [ ] 和转义符本身转义掉，
//     SQL 里统一带 ESCAPE 子句，用户搜 % 或 _ 时按字面量匹配（有测试覆盖）。
package search

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gorm.io/gorm"
)

// BackendLike 是默认后端名。Spec.Backend 留空就是它。
const BackendLike = "like"

// 打分常量：同一列里「完全相等 > 前缀 > 任意位置命中」，多词累加。
const (
	// ScoreExact 是字段与某个词完全相等时的额外加分。
	ScoreExact = 2.0
	// ScorePrefix 是字段以某个词开头时的额外加分。
	ScorePrefix = 0.5
	// DefaultWeight 是未指定权重时的列权重。
	DefaultWeight = 1.0

	defaultFieldLen       = 120 // 单字段返回的默认长度上限（rune）
	defaultCandidateLimit = 200 // 一次最多捞进内存打分的行数
	maxCandidateLimit     = 1000
)

// identPattern 是 SQL 标识符白名单。
var identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// isIdent 判断字符串能否安全地当 SQL 标识符使用。
func isIdent(s string) bool { return identPattern.MatchString(s) }

// quoteIdentFor 按方言给标识符加引号：MySQL 默认 sql_mode 下双引号是字符串字面量，
// 必须用反引号；SQLite/PostgreSQL 用双引号。调用前必须已经过 isIdent 校验。
func quoteIdentFor(driver, s string) string {
	if driver == "mysql" {
		return "`" + s + "`"
	}
	return `"` + s + `"`
}

// quoteIdent 给标识符加双引号（SQLite/PostgreSQL 口径；FTS5 只跑 SQLite）。
// 调用前必须已经过 isIdent 校验。
func quoteIdent(s string) string { return quoteIdentFor("", s) }

// EscapeLike 转义 LIKE 模式里的特殊字符，配合 SQL 的 ESCAPE 子句使用。
//
// 用途：把用户输入当字面量匹配，挡住「搜一个 % 命中全部记录」和
// 「用 _ 顶掉任意单字符拼出跨字段模式」两类问题。
//
// 调用时机：任何自己拼 LIKE 模式的地方。本包的 buildWhere 已内置，
// 只有模块自己写 Searcher 时才需要显式调用。
//
// 失败语义：不会失败。逐 rune 一次性加转义，不存在「先替换 % 再把新加的反斜杠
// 二次转义」的问题（用 strings.NewReplacer 分两轮替换才会踩那个坑）。
func EscapeLike(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '\\', '%', '_', '[', ']':
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Column 是一个参与检索与展示的字段映射。
type Column struct {
	// Name 是数据库列名（必须通过标识符白名单）。
	Name string
	// Weight 是命中权重，留空按 1。标题类字段建议 3，正文类建议 1。
	Weight float64
	// MaxRunes 限制该字段进结果的长度，留空按 120 字。正文列不截断会把一次搜索
	// 的响应体撑到几百 KB，也会让手机端列表一行刷屏。
	MaxRunes int
}

// FTS5Spec 是 FTS5 后端的虚表映射（预留，实现与上线步骤见 fts5.go 顶部）。
type FTS5Spec struct {
	// Table 是 external-content 虚表名，如 "chore_items_fts"。
	Table string
	// Columns 是虚表里的检索列；留空复用 Spec.Columns 的列名。
	Columns []string
}

// Spec 描述一个「表级可搜索源」：模块只声明表、字段映射与可见性过滤，
// 不需要写任何检索 SQL。
//
// 必填：Module、Kind、Columns（至少 1 列），以及下列取表方式之一：
//   - Table     表名与应用身份无关时用；
//   - TableFunc 表名由 version.Ident 派生时用（如 businessconfig.TableName()）。
//     底座硬规矩是不许在包级变量/init() 里读身份，所以这类表**必须**用 TableFunc，
//     每次检索现算现校验。
//
// 可见性：Visible 必填。这是「底座不猜权限」的落点——聚合层只把 SpaceID / UserID /
// Role 原样递过来，谁能看到哪一行由模块自己的过滤回调决定，口径必须与本模块的
// 列表接口一致（否则搜索就成了越权读取的旁路）。确实全员可见的源要显式 Public: true
// 才允许不填 Visible，避免「忘了加条件」变成静默越权。
type Spec struct {
	Module    string
	Kind      string
	Table     string
	TableFunc func() string
	ID        string   // 主键列名，默认 "id"
	Title     string   // 标题列名，默认第一个检索列
	Subtitle  string   // 副标题列名，默认空（不返回副标题）
	Columns   []Column // 字段映射：参与 LIKE 检索的列与权重
	Visible   func(tx *gorm.DB, q Request) *gorm.DB
	Public    bool
	// OrderBy 是候选窗口的排序列名（默认用主键，即优先搜最近的数据）。
	// 只接受一个已声明的标识符，不接受自由 SQL 片段。
	OrderBy string
	// CandidateLimit 是一次最多捞多少行进内存打分，默认 200、硬上限 1000。
	CandidateLimit int
	// Backend 选择后端：空或 "like" 用默认后端；"fts5" 用虚表后端（不可用自动降级）。
	Backend string
	// FTS5 是 fts5 后端的映射；Backend 不是 "fts5" 时忽略。
	FTS5 FTS5Spec
}

// TableSearcher 是按 Spec 工作的通用搜索源，多数模块直接用它，不必实现 Searcher。
type TableSearcher struct {
	spec  Spec
	id    string
	title string
}

// NewTableSearcher 校验 Spec 并造出搜索源。
//
// 调用时机：模块 init() 或 SetupAuth；随后交给 Register（或用 RegisterTable 一步到位）。
//
// 失败语义：Module / Kind / 表名 / 列名 / 可见性配置不合法直接 panic——这是装配期
// 错误，宁可起不来，也别运行期悄悄搜不到东西或漏权。
func NewTableSearcher(spec Spec) *TableSearcher {
	spec.Module = strings.TrimSpace(spec.Module)
	spec.Kind = strings.TrimSpace(spec.Kind)
	if spec.Module == "" || spec.Kind == "" {
		panic("search: Spec 的 Module 与 Kind 必填")
	}
	if spec.Table == "" && spec.TableFunc == nil {
		panic("search: 源 " + spec.Module + "/" + spec.Kind + " 必须给 Table 或 TableFunc 之一")
	}
	if spec.Table != "" && !isIdent(spec.Table) {
		panic("search: 表名非法: " + spec.Table)
	}
	if len(spec.Columns) == 0 {
		panic("search: 源 " + spec.Module + "/" + spec.Kind + " 至少要有 1 个检索列")
	}
	if spec.ID == "" {
		spec.ID = "id"
	}
	if !isIdent(spec.ID) {
		panic("search: 主键列名非法: " + spec.ID)
	}
	for i := range spec.Columns {
		if !isIdent(spec.Columns[i].Name) {
			panic("search: 检索列名非法: " + spec.Module + "/" + spec.Kind + " -> " + spec.Columns[i].Name)
		}
		if spec.Columns[i].Weight <= 0 {
			spec.Columns[i].Weight = DefaultWeight
		}
		if spec.Columns[i].MaxRunes <= 0 {
			spec.Columns[i].MaxRunes = defaultFieldLen
		}
	}
	if spec.Title == "" {
		spec.Title = spec.Columns[0].Name
	}
	if !isIdent(spec.Title) {
		panic("search: 标题列名非法: " + spec.Title)
	}
	if spec.Subtitle != "" && !isIdent(spec.Subtitle) {
		panic("search: 副标题列名非法: " + spec.Subtitle)
	}
	if spec.OrderBy != "" && !isIdent(spec.OrderBy) {
		panic("search: 排序列名非法: " + spec.OrderBy)
	}
	if spec.Visible == nil && !spec.Public {
		panic("search: 源 " + spec.Module + "/" + spec.Kind + " 没给 Visible 过滤回调；全员可见的源要显式设 Public: true（底座不猜权限，也不默认放行）")
	}
	if spec.Visible != nil && spec.Public {
		panic("search: 源 " + spec.Module + "/" + spec.Kind + " 同时给了 Visible 与 Public: true，语义冲突")
	}
	if spec.CandidateLimit <= 0 {
		spec.CandidateLimit = defaultCandidateLimit
	}
	if spec.CandidateLimit > maxCandidateLimit {
		spec.CandidateLimit = maxCandidateLimit
	}
	if spec.Backend == "" {
		spec.Backend = BackendLike
	}
	// 标题与副标题必须在检索列清单里，否则下面的 SELECT 不会带上它们、取不到值。
	if !spec.declares(spec.Title) {
		spec.Columns = append([]Column{{Name: spec.Title, Weight: DefaultWeight, MaxRunes: defaultFieldLen}}, spec.Columns...)
	}
	if spec.Subtitle != "" && !spec.declares(spec.Subtitle) {
		spec.Columns = append(spec.Columns, Column{Name: spec.Subtitle, Weight: DefaultWeight, MaxRunes: defaultFieldLen})
	}
	if spec.FTS5.Table != "" && !isIdent(spec.FTS5.Table) {
		panic("search: FTS5 虚表名非法: " + spec.FTS5.Table)
	}
	for _, c := range spec.FTS5.Columns {
		if !isIdent(c) {
			panic("search: FTS5 虚表列名非法: " + c)
		}
	}
	return &TableSearcher{spec: spec, id: spec.ID, title: spec.Title}
}

// declares 判断某列是否已在检索列清单里。
func (s Spec) declares(name string) bool {
	for _, c := range s.Columns {
		if c.Name == name {
			return true
		}
	}
	return false
}

// RegisterTable 是 NewTableSearcher + Register 的一步写法。
//
// 调用时机：模块 init() 或 SetupAuth。
func RegisterTable(spec Spec) *TableSearcher {
	s := NewTableSearcher(spec)
	Register(s)
	return s
}

// Module 实现 Searcher。
func (t *TableSearcher) Module() string { return t.spec.Module }

// Kind 实现 Searcher。
func (t *TableSearcher) Kind() string { return t.spec.Kind }

// Backend 返回该源声明使用的后端名。
func (t *TableSearcher) Backend() string { return t.spec.Backend }

// Spec 返回登记时的配置副本（给后端与测试读）。
func (t *TableSearcher) Spec() Spec { return t.spec }

// tableName 解析表名。TableFunc 每次检索现算（不在构造期固化），
// 因为应用身份可能在 init() 之后才被 version.Configure 注入——底座硬规矩。
func (t *TableSearcher) tableName() (string, error) {
	name := t.spec.Table
	if t.spec.TableFunc != nil {
		name = strings.TrimSpace(t.spec.TableFunc())
	}
	if name == "" {
		return "", fmt.Errorf("search: 源 %s/%s 解析出空表名", t.spec.Module, t.spec.Kind)
	}
	if !isIdent(name) {
		return "", fmt.Errorf("search: 源 %s/%s 的表名非法: %q", t.spec.Module, t.spec.Kind, name)
	}
	return name, nil
}

// Search 实现 Searcher：解析表名 → 选后端 → 交给后端跑一条 SQL。
//
// 失败语义：表名解析失败、后端未注册、查询报错都返回 error，由聚合层记进
// failures 并把整次响应标成 partial；无结果返回空切片 + nil。
func (t *TableSearcher) Search(ctx context.Context, q Request) ([]Hit, error) {
	if q.Term == "" {
		return nil, errors.New("search: 检索词为空")
	}
	table, err := t.tableName()
	if err != nil {
		return nil, err
	}
	backend := backendFor(t, q)
	if ok, _ := backend.Available(q.DB, t); !ok {
		// 后端在当前库上不可用（例如 FTS5 虚表还没建）：逐源降级回 LIKE，
		// 让「索引还没建好」退化成「慢一点但能搜」，而不是整块功能不可用。
		degradeLog(t, backend.Name())
		backend = likeBackend{}
	}
	return backend.Search(ctx, q, t, table)
}

// buildWhere 生成候选检索条件：每个词一组「任一检索列 LIKE」的 OR，词之间 AND。
//
// 返回 SQL 片段与参数绑定用的实参——标识符按方言加引号且已过白名单，值全部走 ?。
func buildWhere(columns []Column, tokens []string, driver string) (string, []interface{}) {
	suffix := likeClauseSuffixFor(driver)
	groups := make([]string, 0, len(tokens))
	args := make([]interface{}, 0, len(tokens)*len(columns))
	for _, tk := range tokens {
		ors := make([]string, 0, len(columns))
		pattern := "%" + EscapeLike(tk) + "%"
		for _, c := range columns {
			ors = append(ors, quoteIdentFor(driver, c.Name)+suffix)
			args = append(args, pattern)
		}
		groups = append(groups, "("+strings.Join(ors, " OR ")+")")
	}
	return strings.Join(groups, " AND "), args
}

// likeClauseSuffixFor 返回带 ESCAPE 的 LIKE/ILIKE 片段尾巴。
//
// 转义符仍是反斜杠（与 EscapeLike 同源），但 MySQL 的字符串字面量里反斜杠
// 本身是转义符：ESCAPE '\' 会把结尾引号吃掉，整条语句语法错误。MySQL 必须
// 写成 '\\' 才能表达一个反斜杠；SQLite 与 PostgreSQL（standard_conforming_strings
// 默认开启）按字面量处理，写单个反斜杠即可。
func likeClauseSuffixFor(driver string) string {
	if driver == "mysql" {
		return ` LIKE ? ESCAPE '\\'`
	}
	if driver == "postgres" {
		// PostgreSQL 的 LIKE 区分大小写，而内存打分与 SQLite/MySQL 默认都按不区分大小写，
		// 统一用 ILIKE 保持一致。
		return ` ILIKE ? ESCAPE '\'`
	}
	return ` LIKE ? ESCAPE '\'`
}

// selectColumns 拼出候选查询要捞的列（主键 + 全部检索列），去重保序并起好别名。
func selectColumns(table, id string, columns []Column, driver string) []string {
	wanted := make([]string, 0, len(columns)+1)
	wanted = append(wanted, qualified(table, id, driver)+" AS id")
	seen := map[string]bool{id: true}
	for _, c := range columns {
		if seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		wanted = append(wanted, qualified(table, c.Name, driver)+" AS "+quoteIdentFor(driver, c.Name))
	}
	return wanted
}

// qualified 拼 表名.列名（两者都已过白名单校验），引号按方言。
func qualified(table, column, driver string) string {
	return quoteIdentFor(driver, table) + "." + quoteIdentFor(driver, column)
}

// likeBackend 是默认后端：LIKE + ESCAPE 转义 + 参数绑定。
//
// 为什么默认是它：SQLite 一定带 LIKE，不需要编译选项、不需要建索引、不需要迁移，
// 装好底座就能搜。家用规模（量级测算见 doc.go）足够快。
type likeBackend struct{}

// Name 实现 Backend。
func (likeBackend) Name() string { return BackendLike }

// Available 实现 Backend：LIKE 永远可用（不依赖任何编译选项或虚表）。
func (likeBackend) Available(db *gorm.DB, t *TableSearcher) (bool, string) { return true, "" }

// Search 实现 Backend：一条 SQL 捞候选（禁止 N+1），再在内存里打分排序。
//
// 只发一条查询：主键与全部检索列在同一条 SELECT 里取全，绝不「先查 ID 再逐行取详情」；
// 跨模块的详情跳转交给前端按 route 自己去请求各自的模块接口。
func (likeBackend) Search(ctx context.Context, q Request, t *TableSearcher, table string) ([]Hit, error) {
	db := q.DB
	if db == nil {
		return nil, ErrNoDB
	}
	tokens := Tokenize(q.Term, MaxTokens)
	if len(tokens) == 0 {
		return nil, errors.New("search: 检索词切分后为空")
	}
	driver := ""
	if db.Dialector != nil {
		driver = db.Dialector.Name()
	}
	where, args := buildWhere(t.spec.Columns, tokens, driver)
	order := t.spec.ID
	if t.spec.OrderBy != "" {
		order = t.spec.OrderBy
	}
	tx := db.WithContext(ctx).Table(table)
	if t.spec.Visible != nil {
		tx = t.spec.Visible(tx, q)
	}
	var rows []map[string]interface{}
	res := tx.Select(selectColumns(table, t.spec.ID, t.spec.Columns, driver)).
		Where(where, args...).
		Order(qualified(table, order, driver) + " DESC").
		Limit(t.spec.CandidateLimit).
		Find(&rows)
	if res.Error != nil {
		return nil, fmt.Errorf("search: 源 %s/%s 检索失败（表 %q）: %w", t.spec.Module, t.spec.Kind, table, res.Error)
	}
	hits := scoreRows(t.spec, rows, tokens)
	if q.Limit > 0 && len(hits) > q.Limit {
		hits = hits[:q.Limit]
	}
	return hits, nil
}

// scoreRows 把候选行统一成 Hit 并按相关度排序。
//
// 打分规则：逐词、逐列累加「列权重 ×（完全相等 +2 / 前缀 +0.5 / 命中 +1）」；
// 命中的列越多、词越多，分越高。同分按 模块 → 类型 → ID 字典序，结果稳定可测。
func scoreRows(spec Spec, rows []map[string]interface{}, rawTokens []string) []Hit {
	tokens := lowerTokens(rawTokens)
	out := make([]Hit, 0, len(rows))
	for _, row := range rows {
		hit := Hit{Module: spec.Module, Kind: spec.Kind}
		hit.ID = FieldString(row["id"], 0)
		if hit.ID == "" {
			continue
		}
		var score float64
		for _, c := range spec.Columns {
			// 打分必须用完整原值：先按 MaxRunes 截断再匹配会让超长字段里靠后的关键词
			// 被 SQL 命中却在内存打分得 0 分而被丢弃。
			full := FieldString(row[c.Name], 0)
			if full == "" {
				continue
			}
			if c.Name == spec.Title {
				hit.Title = clipField(full, c.MaxRunes)
			}
			if spec.Subtitle != "" && c.Name == spec.Subtitle {
				hit.Subtitle = clipField(full, c.MaxRunes)
			}
			score += scoreField(full, tokens) * c.Weight
		}
		if score <= 0 {
			continue // 没有任何列真正含词（NULL/大小写之外的意外），不进结果
		}
		hit.Score = score
		out = append(out, hit)
	}
	SortHits(out)
	return out
}

// SortHits 稳定排序：分数降序 → 模块 → 类型 → ID。聚合层与单源都用它，
// 保证同一份输入永远得到同一个顺序（导出给自定义 Searcher 复用同一口径）。
func SortHits(hits []Hit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Module != hits[j].Module {
			return hits[i].Module < hits[j].Module
		}
		if hits[i].Kind != hits[j].Kind {
			return hits[i].Kind < hits[j].Kind
		}
		return hits[i].ID < hits[j].ID
	})
}

// scoreField 对一个字段值打分（所有词累加，大小写不敏感）。
//
// 词表要求是已经过 lowerTokens 预小写的；这里不再对词做 ToLower，
// 免得在「行 × 列 × 词」的三层循环里反复给同一个词分配字符串。
func scoreField(value string, lowerTokens []string) float64 {
	lower := strings.ToLower(value)
	var total float64
	for _, lt := range lowerTokens {
		switch {
		case lower == lt:
			total += 1 + ScoreExact
		case strings.HasPrefix(lower, lt):
			total += 1 + ScorePrefix
		case strings.Contains(lower, lt):
			total += 1
		}
	}
	return total
}

// lowerTokens 把检索词一次性小写化供热打分循环复用。
func lowerTokens(tokens []string) []string {
	out := make([]string, len(tokens))
	for i, tk := range tokens {
		out[i] = strings.ToLower(tk)
	}
	return out
}

// FieldString 把 SQLite 返回的任意列值压成展示字符串并按 rune 截断（0 不截断）。
//
// 用途：自定义 Searcher 组装 Hit 时统一处理整数/浮点/布尔/[]byte/NULL，
// 避免每个模块自己写一遍类型断言（漏掉 []byte 是常见坑，SQLite 文本列
// 经 database/sql 扫进 map[string]interface{} 时就是 []byte）。
func FieldString(v interface{}, maxRunes int) string {
	var s string
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		s = value
	case []byte:
		s = string(value)
	case int:
		s = strconv.Itoa(value)
	case int64:
		s = strconv.FormatInt(value, 10)
	case float64:
		s = strconv.FormatFloat(value, 'f', -1, 64)
	case bool:
		if value {
			s = "true"
		} else {
			s = "false"
		}
	default:
		s = fmt.Sprint(value)
	}
	s = collapseSpaces(s)
	return clipField(s, maxRunes)
}

// clipField 按 rune 上限截断展示值（0 不截断），超长时补省略号提示前端。
func clipField(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…" // … 让前端一眼看出是被截断的
}

// 编译期确认通用源与默认后端实现了各自接口。
var (
	_ Searcher = (*TableSearcher)(nil)
	_ Backend  = likeBackend{}
)
