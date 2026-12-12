// Package timeline 是跨模块「家庭时间线」聚合件：把各业务模块在 core/eventbus 上
// 发布的领域事实（topic 为 模块.实体.动作 三段式）镜像成 timeline_events 表里可
// 翻页的时间线条目，同时给应用留一个显式写入口 Append，并提供 GET /api/timeline
// 的只读聚合视图（空间维度 + occurred_at+id 复合游标分页 + kind/module 过滤）。
//
// 设计出处：父仓库 docs/family-system-detail-design.md 1.5（timeline_events 与
// GET /api/timeline）、docs/family-system-plan.md 的「模块 ID 是单一真源」口径
// （事件主题模块段 = 表前缀 = 模块 ID，见 docs/family-system-design.md 3.4）。
//
// 分层（AGENTS.md 依赖分层）：本件是业务无关件，放 L2（与 notify / space /
// businessconfig 同层）。向下 import core/database、core/eventbus、core/sysconfig、
// kit/scheduler（L1）与 core/response、core/logger（L0）；对同层 core/space 只复用
// SpaceScope 中间件（本轮任务明确指定的成员守卫，单向依赖、不成环、不改 core/space）。
//
// 默认关闭（2026-12-11 定）：sysconfig 开关 timeline_enabled 默认 false。关闭时
// 总线镜像回调空转不写库，GET /api/timeline 返回 404 + 业务码 1004
// （response.CodeModuleDisabled）；管理员开启后下一条事件即生效，无需重启。
//
// 集成点（本包不改其他 core 包，需要装配处接三行，详见交付报告）：
//
//	// core/server 装配 authGroup 之后、scheduler.Start() 之前：
//	timeline.Install(db, eventbus.Default)  // 订阅总线，镜像事件为时间线行
//	timeline.RegisterRoutes(authGroup, db)  // GET /api/timeline
//	timeline.RegisterCleanup(db)            // 按保留天数清理的任务（幂等注册）
//
// 与 core/refuri 的边界（重要，另一个包正在并行落地）：subject_ref 的完整语义
// （类型注册、存在性解析、前端跳转）归 core/refuri；本包**刻意不 import core/refuri**，
// 只做「三段冒号分隔、段非空、总长不超上限」的基础形态校验（见 checkSubjectRef），
// 保证两包可以并行合入、互不阻塞。将来要收紧校验，把 checkSubjectRef 的实现换成
// refuri.Parse 即可，调用点不变。
package timeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 配置键。命名沿用底座既有风格（log_retention_days / backup_auto_enabled /
// qrcode_retain_content）：模块前缀 + 名词短语，全小写下划线。
const (
	// ConfigEnabled 是家庭时间线总开关，system 作用域，默认 false（默认关闭）。
	// 它只管两件事：事件总线的镜像回调是否写库、GET /api/timeline 是否放开。
	// Append 是应用显式写入，不受开关限制——管理员关的是「自动留痕」，不是人写的条目。
	ConfigEnabled = "timeline_enabled"
	// ConfigRetentionDays 是时间线行的保留天数，按 occurred_at 收敛，0 表示永久保留
	// （与 log_retention_days 同口径）。
	ConfigRetentionDays = "timeline_retention_days"
	// DefaultRetentionDays 是保留天数的注册默认值。
	DefaultRetentionDays = 90
)

// 字段上限（SQLite 不强制 VARCHAR 长度，这里是代码侧校验与截断的口径）。
const (
	// MaxNameLen 是 module / kind / action 单段的最大字符数。
	MaxNameLen = 40
	// MaxSubjectRefLen 是 subject_ref 最大字节数，取值口径与 core/refuri 的 MaxRefLen
	// 一致（160），但不 import 那个包，见包注释的边界说明。
	MaxSubjectRefLen = 160
	// MaxTitleRunes 是标题最大字符数（镜像事件超长截断，不丢整条事件）。
	MaxTitleRunes = 200
	// MaxDetailBytes 是 detail（JSON 文本）最大字节数，挡住把整个大对象塞进事件载荷；
	// 超长载荷不落 detail（行仍写入，标题与结构字段不丢）。
	MaxDetailBytes = 64 << 10
	// MaxDedupKeyLen 是显式去重键最大字节数（自动派生键固定 64 位十六进制）。
	MaxDedupKeyLen = 64
)

// namePattern 是 module / kind / action 的合法形态：小写字母、数字、下划线，
// 与 core/eventbus 对 topic 段的校验同一口径（模块 ID 即表前缀即主题段，单一真源）。
var namePattern = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

// ErrEntryInvalid 是条目校验失败的哨兵错误。所有字段级校验错误都用 %w 包着它，
// 调用方可以用 errors.Is 区分「输入不合法」（该改调用方代码）与「数据库故障」
// （该记日志重试）。
var ErrEntryInvalid = errors.New("timeline: 条目不合法")

// TimelineEvent 是一行家庭时间线。表名 timeline_events（前缀 timeline = 模块 ID）。
//
// 索引（按主查询建）：
//   - idx_timeline_space_occurred (space_id, occurred_at DESC)：主查询
//     「某空间按发生时间倒序游标翻页」走它；kind/module 过滤在 space_id 前缀上
//     收敛后再过滤（家用规模单空间条目量级内够用，再大加覆盖索引不迟）。
//   - idx_timeline_dedup (space_id, dedup_key) UNIQUE：同一条事件重复投递不写
//     重复行的落点，配合写入侧 ON CONFLICT DO NOTHING。
type TimelineEvent struct {
	ID uint `gorm:"primarykey" json:"id"`

	// SpaceID 是所属空间（家庭/个人）。所有读写都必须先过空间成员守卫（SpaceScope）。
	SpaceID uint `gorm:"not null;uniqueIndex:idx_timeline_dedup,priority:1;index:idx_timeline_space_occurred,priority:1" json:"space_id"`

	// Module 是产出该条目的模块 ID（镜像事件 = topic 第一段）。
	Module string `gorm:"size:40;not null" json:"module"`
	// Kind 是条目子类型；镜像事件取 topic 第二段（实体），显式写入由应用自定义，可空。
	Kind string `gorm:"size:40;not null;default:''" json:"kind"`
	// Action 是动作段；镜像事件取 topic 第三段（created/completed…），可空。
	Action string `gorm:"size:40;not null;default:''" json:"action"`

	// ActorUserID 是操作者账号 ID（镜像事件 = event.ActorID）；0 表示系统/未知来源。
	ActorUserID uint `gorm:"not null;default:0" json:"actor_user_id"`
	// SubjectRef 是受影响对象的引用，形如 模块:实体:ID；可空。校验口径见 checkSubjectRef。
	SubjectRef string `gorm:"size:160;not null;default:''" json:"subject_ref"`
	// Title 是给人看的一行标题。
	Title string `gorm:"size:200;not null" json:"title"`
	// Detail 是事件载荷的 JSON 文本；库里存原始字符串，接口上也原样是字符串，由前端自行解析。
	Detail string `gorm:"type:text" json:"detail"`

	// OccurredAt 是事件发生时间。写入侧统一收敛为 UTC：驱动按 RFC3339 文本存取，
	// 同一偏移量下「字典序 = 时间序」，游标比较才可靠（见 routes.go 游标注释）。
	OccurredAt time.Time `gorm:"not null;index:idx_timeline_space_occurred,priority:2,sort:desc" json:"occurred_at"`
	// CreatedAt 是落库时间（可能晚于 OccurredAt：补录、迁移、重试）。
	CreatedAt time.Time `json:"created_at"`

	// DedupKey 是幂等去重键（space_id 维度内唯一）。空则按字段自动派生；
	// 只进库不进接口（json:"-"）。
	DedupKey string `gorm:"size:64;not null;uniqueIndex:idx_timeline_dedup,priority:2" json:"-"`
}

// TableName 固定表名 timeline_events。表名里没有应用身份（身份派生表名是
// businessconfig 那种「每应用一张表」的做法；时间线是全家族一张的跨模块聚合件）。
func (TimelineEvent) TableName() string { return "timeline_events" }

func init() {
	database.RegisterModels(&TimelineEvent{})
	// 两个默认值都是静态字符串字面量、不涉及应用身份（version.Ident），
	// 所以不需要 core/sysconfig 的 DefaultFunc 延迟解析。
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         ConfigEnabled,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeBool,
		Default:     "false",
		Group:       "system",
		Label:       "家庭时间线",
		Description: "默认关闭：开启后订阅事件总线，把领域事件镜像为时间线行，并放开 GET /api/timeline 读取",
	})
	sysconfig.RegisterConfig(sysconfig.ConfigDef{
		Key:         ConfigRetentionDays,
		Scope:       sysconfig.ScopeSystem,
		Type:        sysconfig.TypeInt,
		Default:     strconv.Itoa(DefaultRetentionDays),
		Group:       "system",
		Label:       "时间线保留天数",
		Description: "时间线行按发生时间保留的天数，0 表示永久保留；到期由后台清理任务删除",
	})
}

// Enabled 报告家庭时间线开关当前是否打开（读 sysconfig 的 timeline_enabled）。
// 调用时机：总线镜像回调、GET /api/timeline 等任何需要判断「自动留痕是否生效」的地方。
// 失败语义：读不到配置（库还没初始化、键没落库、db 为 nil）一律回落到注册默认值
// false——失败永远往「关闭」方向倒，绝不会因为配置抖动多留数据。
func Enabled(db *gorm.DB) bool {
	if db == nil {
		return registeredDefaultEnabled()
	}
	raw, err := sysconfig.GetConfig(db, ConfigEnabled, 0)
	if err != nil {
		return registeredDefaultEnabled()
	}
	return raw == "true"
}

// registeredDefaultEnabled 取注册表里的默认值，供库还没落这一行时使用。
func registeredDefaultEnabled() bool {
	def, ok := sysconfig.GetConfigDef(ConfigEnabled)
	return ok && def.DefaultValue() == "true"
}

// Entry 是 Append 的入参：应用显式写一条时间线时需要给的全部字段。
type Entry struct {
	// SpaceID 必填：条目所属空间。
	SpaceID uint
	// Module 必填：模块 ID（[a-z0-9_]，≤40），口径与主题段、表前缀同源。
	Module string
	// Kind 可选：条目子类型（如实体名 occurrence / member）；给了就必须是同样的合法形态。
	Kind string
	// Action 可选：动作段（如 completed）；给了就必须是同样的合法形态。
	Action string
	// ActorUserID 可选：操作者账号 ID；0 表示系统来源。
	ActorUserID uint
	// SubjectRef 可选：受影响对象引用，形如 模块:实体:ID。边界见 checkSubjectRef。
	SubjectRef string
	// Title 必填：给人看的一行标题（超长返回校验错误，与镜像路径的截断不同——
	// 显式写入是应用主动给的，宁可让调用方改，不偷偷裁）。
	Title string
	// Detail 可选：JSON 文本（业务上下文快照）。非空时必须是合法 JSON 且 ≤64KB。
	Detail string
	// OccurredAt 可选：事件发生时间，零值 = 当前时间；落库统一收敛为 UTC。
	OccurredAt time.Time
	// DedupKey 可选：调用方自己的幂等键（如投递记录 ID）。同一个 (SpaceID, DedupKey)
	// 只落一行——重试队列补投场景用它，可以无脑重放。留空则按内容+时间自动派生：
	// 同内容同发生时间重复调 Append 也只落一行。
	DedupKey string
}

// Append 显式写入一条时间线条目（应用主动留痕用；事件自动镜像走 Install 订阅，
// 不需要调这里）。
//
// 调用时机：业务代码在完成动作后想留下家庭可见的一行；以及重试队列补投——
// 带上稳定 DedupKey 即可无脑重放（幂等）。
//
// 失败语义：
//   - 字段不合法（缺必填、形态错、detail 非 JSON、超限）返回包装 ErrEntryInvalid
//     的错误，不碰数据库；
//   - 数据库故障返回底层错误（由调用方决定记日志还是重试）；
//   - 去重命中（同键已存在）不算失败：返回已存在的那一行，不报错；
//   - 不受 timeline_enabled 开关限制（关的是自动留痕，不是人写的条目）。
func Append(db *gorm.DB, e Entry) (*TimelineEvent, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: 缺少数据库连接", ErrEntryInvalid)
	}
	row, err := e.toRow()
	if err != nil {
		return nil, err
	}
	return insertRow(db, row)
}

// toRow 校验 + 规范化：把 Entry 变成可落库的一行（UTC 收敛、去重键补全）。
func (e Entry) toRow() (*TimelineEvent, error) {
	if e.SpaceID == 0 {
		return nil, fmt.Errorf("%w: space_id 必填", ErrEntryInvalid)
	}
	if !namePattern.MatchString(e.Module) {
		return nil, fmt.Errorf("%w: module 必须是 1-%d 位小写字母/数字/下划线（当前 %q）", ErrEntryInvalid, MaxNameLen, e.Module)
	}
	if e.Kind != "" && !namePattern.MatchString(e.Kind) {
		return nil, fmt.Errorf("%w: kind 必须是 1-%d 位小写字母/数字/下划线（当前 %q）", ErrEntryInvalid, MaxNameLen, e.Kind)
	}
	if e.Action != "" && !namePattern.MatchString(e.Action) {
		return nil, fmt.Errorf("%w: action 必须是 1-%d 位小写字母/数字/下划线（当前 %q）", ErrEntryInvalid, MaxNameLen, e.Action)
	}
	if err := checkSubjectRef(e.SubjectRef); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(e.Title)
	if title == "" {
		return nil, fmt.Errorf("%w: 标题不能为空", ErrEntryInvalid)
	}
	if utf8.RuneCountInString(title) > MaxTitleRunes {
		return nil, fmt.Errorf("%w: 标题超过 %d 字符", ErrEntryInvalid, MaxTitleRunes)
	}
	detail := strings.TrimSpace(e.Detail)
	if detail != "" {
		if len(detail) > MaxDetailBytes {
			return nil, fmt.Errorf("%w: detail 超过 %d 字节", ErrEntryInvalid, MaxDetailBytes)
		}
		if !json.Valid([]byte(detail)) {
			return nil, fmt.Errorf("%w: detail 必须是合法 JSON 文本", ErrEntryInvalid)
		}
	}
	if len(e.DedupKey) > MaxDedupKeyLen {
		return nil, fmt.Errorf("%w: 去重键超过 %d 字节", ErrEntryInvalid, MaxDedupKeyLen)
	}

	occurred := e.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now()
	}
	row := &TimelineEvent{
		SpaceID:     e.SpaceID,
		Module:      e.Module,
		Kind:        e.Kind,
		Action:      e.Action,
		ActorUserID: e.ActorUserID,
		SubjectRef:  e.SubjectRef,
		Title:       title,
		Detail:      detail,
		OccurredAt:  occurred.UTC(),
		DedupKey:    strings.TrimSpace(e.DedupKey),
	}
	if row.DedupKey == "" {
		row.DedupKey = buildDedupKey(row)
	}
	return row, nil
}

// insertRow 落一行：ON CONFLICT DO NOTHING 保证 (space_id, dedup_key) 重复投递
// 不写重复行。去重命中时回读已存在的那一行返回——调用方拿到的是「这条时间线现在
// 长什么样」，而不是一个空洞的成功。
func insertRow(db *gorm.DB, row *TimelineEvent) (*TimelineEvent, error) {
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
	if res.Error != nil {
		return nil, fmt.Errorf("timeline: 写入时间线失败: %w", res.Error)
	}
	if res.RowsAffected == 1 {
		return row, nil
	}
	var existing TimelineEvent
	if err := db.Where("space_id = ? AND dedup_key = ?", row.SpaceID, row.DedupKey).First(&existing).Error; err != nil {
		return nil, fmt.Errorf("timeline: 去重回读失败: %w", err)
	}
	return &existing, nil
}

// checkSubjectRef 是 subject_ref 的基础形态校验：三段冒号分隔、每段非空、总长
// ≤MaxSubjectRefLen；空串合法（不是每条时间线都必须挂在具体实体上）。
//
// 边界（务必读）：完整语义在 core/refuri——类型注册、存在性解析（Resolve）、
// 前端跳转都归它；本包**刻意不 import core/refuri**（该包并行落地，避免互相阻塞），
// 这里只挡最明显的脏数据。引用类型的最终裁决在各业务模块写入前自查（refuri.Parse）；
// 将来本包要收紧，把这里换成 refuri.Parse 即可，调用点不变。
func checkSubjectRef(ref string) error {
	if ref == "" {
		return nil
	}
	if len(ref) > MaxSubjectRefLen {
		return fmt.Errorf("%w: subject_ref 超过 %d 字节", ErrEntryInvalid, MaxSubjectRefLen)
	}
	parts := strings.Split(ref, ":")
	if len(parts) != 3 {
		return fmt.Errorf("%w: subject_ref 需形如 模块:实体:ID（当前 %q）", ErrEntryInvalid, ref)
	}
	for _, p := range parts {
		if p == "" {
			return fmt.Errorf("%w: subject_ref 段不能为空（当前 %q）", ErrEntryInvalid, ref)
		}
	}
	return nil
}

// buildDedupKey 按内容派生去重键：同一空间内「同内容 + 同发生时间」的条目天然是
// 同一事件（重复投递/重复提交），哈希成 64 位十六进制。分隔符用 \x1f（单元分隔符），防字段拼接歧义。
func buildDedupKey(row *TimelineEvent) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x1f%s\x1f%s\x1f%s\x1f%d\x1f%s\x1f%d\x1f%s",
		row.SpaceID, row.Module, row.Kind, row.Action,
		row.ActorUserID, row.SubjectRef, row.OccurredAt.UTC().UnixNano(), row.Detail)
	return hex.EncodeToString(h.Sum(nil))
}
