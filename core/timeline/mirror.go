// mirror.go 是事件总线 → 时间线的镜像订阅：Install 一次性订阅全部事件，
// 把每条带空间归属的领域事实落成一行 timeline_events。
package timeline

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/TechFunWay/fungo/core/eventbus"
	"github.com/TechFunWay/fungo/core/logger"

	"gorm.io/gorm"
)

// installedBuses 记录已经镜像订阅过的总线（按总线实例幂等）。
// 为什么不用单个包级 sync.Once：底座测试与未来的隔离命名空间会自建 Bus，
// 包级 Once 会让第二个 Bus 永远装不上；按总线记账保留了「同一总线恰好一次」的
// sync.Once 语义，又允许多总线。mu 保护 map，Once 负责每个总线的恰好一次订阅。
var (
	installMu      sync.Mutex
	installedBuses = map[*eventbus.Bus]*sync.Once{}
)

// Install 让时间线订阅给定总线：每条 Publish 的事件若带空间归属且开关打开，
// 就镜像成一行 timeline_events。
//
// 调用时机：装配处（core/server 或应用 main）建库 + AutoMigrate 之后、开始处理
// 请求之前调一次即可，传 eventbus.Default 接入缺省总线。对同一总线重复调用幂等
// （按总线记 Once，不会二次订阅导致逻辑翻倍）。传 nil 总线回落到 eventbus.Default。
//
// 失败语义：Install 本身不返回错误——订阅是注册行为，不该挡启动；**落库失败
// 全部在本包内消化**：回调自带 panic 隔离，写库出错只记 WARN（时间线是旁路留痕，
// 绝不能把发布方的主流程带崩；eventbus 是同步分发、没有队列可退，失败即丢弃 +
// WARN，需要可靠补投的场景由应用显式带 DedupKey 调 Append）。
func Install(db *gorm.DB, bus *eventbus.Bus) {
	if bus == nil {
		bus = eventbus.Default
	}
	installMu.Lock()
	once, ok := installedBuses[bus]
	if !ok {
		once = &sync.Once{}
		installedBuses[bus] = once
	}
	installMu.Unlock()
	once.Do(func() {
		bus.SubscribeAll(func(e eventbus.Event) {
			// panic 隔离：镜像逻辑炸了也只丢这一条留痕，绝不外溢到发布方。
			defer func() {
				if r := recover(); r != nil {
					logger.Warn("timeline: 镜像回调 panic 已隔离 topic=%s: %v", e.Topic, r)
				}
			}()
			if err := Mirror(db, e); err != nil {
				logger.Warn("timeline: 事件镜像落库失败 topic=%s space=%d: %v", e.Topic, e.SpaceID, err)
			}
		})
	})
}

// Mirror 把一条事件镜像成一行时间线（开关关闭/无空间归属/topic 非法都不写、不算错）。
//
// 调用时机：Install 的订阅回调是主用法；应用若有自己的搬运逻辑（从旧库回灌、
// 跨进程补投）也可以直接调它，行为与总线镜像完全一致。
//
// 失败语义：
//   - 开关关闭、事件无空间归属（SpaceID==0）、topic 段非法：返回 nil 且不写库
//     （这三类是「本来就不该留痕」，不是错误，避免 WARN 刷屏）；
//   - db 为 nil、字段校验不过或数据库故障：返回错误，由调用方决定记日志还是重试。
func Mirror(db *gorm.DB, e eventbus.Event) error {
	if db == nil {
		return errors.New("timeline: Mirror 缺少数据库连接")
	}
	if !Enabled(db) {
		return nil
	}
	// 全局事件没有空间归属就不进家庭时间线（时间线按 space_id 分片存储）。
	if e.SpaceID == 0 {
		return nil
	}
	module, kind, action, ok := splitTopic(e.Topic)
	if !ok {
		return nil
	}
	occurred := e.OccurredAt
	if occurred.IsZero() {
		// 与时间线写入主路径（toRow）保持同一兜底：零值会排到列表最后，
		// 还会被清理任务按「早于保留期」立刻删掉，等于静默丢事件。
		occurred = time.Now()
	}
	row := &TimelineEvent{
		SpaceID:     e.SpaceID,
		Module:      module,
		Kind:        kind,
		Action:      action,
		ActorUserID: e.ActorID,
		SubjectRef:  clampSubjectRef(e.RefURI),
		Title:       eventTitle(e, module, kind, action),
		Detail:      eventDetail(e),
		OccurredAt:  occurred.UTC(),
	}
	// 幂等键按整行内容派生（含发生时间到纳秒）：同一条事件重复投递必然同键，
	// 由 (space_id, dedup_key) 唯一索引 + ON CONFLICT DO NOTHING 挡掉重复行。
	row.DedupKey = buildDedupKey(row)
	_, err := insertRow(db, row)
	return err
}

// splitTopic 把 module.entity.action 拆成三段并逐段过形态校验。
// eventbus 发布前已校验 topic，这里再校验是防御直接调 Mirror 的路径。
func splitTopic(topic string) (module, kind, action string, ok bool) {
	parts := strings.Split(topic, ".")
	if len(parts) != 3 {
		return "", "", "", false
	}
	for _, p := range parts {
		if !namePattern.MatchString(p) {
			return "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], true
}

// eventTitle 给镜像事件生成一行可见标题：
//   - 载荷是对象且带非空字符串 title / name 字段 → 用它（业务方最懂怎么称呼自己）；
//   - 否则回落到完整 topic（「chore.occurrence.completed」也读得懂，绝不空着）。
//
// 超长按 MaxTitleRunes 截断——镜像路径宁缺勿丢：裁标题不丢整条事件。
func eventTitle(e eventbus.Event, module, kind, action string) string {
	fallback := module + "." + kind + "." + action
	if s := stringField(e.Data, "title", "name"); s != "" {
		fallback = s
	}
	return truncateRunes(fallback, MaxTitleRunes)
}

// eventDetail 把事件载荷序列化成 JSON 文本。
// 序列化失败或超长（>MaxDetailBytes）时不落 detail——行照写，坏载荷不该挡住整条留痕。
func eventDetail(e eventbus.Event) string {
	if e.Data == nil {
		return ""
	}
	raw, err := json.Marshal(e.Data)
	if err != nil || len(raw) > MaxDetailBytes {
		return ""
	}
	return string(raw)
}

// clampSubjectRef 处理镜像事件的 RefURI：合规原样保留；超长按 rune 边界截断。
// 镜像路径不做三段形态硬校验（发布方格式各异，挡在门口不如先留着好排查——
// 形态收紧的位置在 checkSubjectRef 与将来的 refuri.Parse）。
func clampSubjectRef(ref string) string {
	if len(ref) <= MaxSubjectRefLen {
		return ref
	}
	cut := ref[:MaxSubjectRefLen]
	for len(cut) > 0 && !utf8.RuneStart(ref[len(cut)]) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// stringField 依次尝试把载荷转成对象、取第一个非空的字符串字段。
// 载荷常见形态两种：map[string]any（HTTP 绑定直发）与业务结构体（反射/JSON 兜底）。
func stringField(data any, keys ...string) string {
	if data == nil {
		return ""
	}
	if m, ok := data.(map[string]any); ok {
		return firstString(m, keys...)
	}
	// 结构体等非 map 载荷走一次 JSON 往返；失败就当没有标题字段。
	raw, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	return firstString(m, keys...)
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return ""
}

// truncateRunes 按字符数截断（SQLite 里中文标题按字计数更贴近「200 字」的口径）。
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	count := 0
	for i := range s {
		if count == max {
			return s[:i]
		}
		count++
	}
	return s
}
