// Package eventbus 是进程内的领域事件总线：模块只发布事实（chore.occurrence.completed），
// 感兴趣的模块自行订阅——积分加分、通知触发、时间线留痕都不需要改发布方代码。
// 这是「数据相互关联调用」的四条通道里最核心的一条。
//
// 语义约定（2026-11-29 问答定稿）：
//   - 同步分发 + panic recover：单个订阅者 panic 不带崩发布方与进程；
//   - 耗时订阅者自己起 goroutine，总线不做异步队列（家用规模不需要）；
//   - 订阅方按 topic + 载荷里的 space_id 自行过滤；
//   - 禁用模块的 handler 由模块自行做空转检查（apps.IsDisabled）。
package eventbus

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/logger"
)

// Event 是一次领域事实。Topic 形如 "chore.occurrence.completed"，
// 模块段必须与发布模块的 ID 一致（单一真源，见设计 3.4）。
type Event struct {
	Topic      string    `json:"topic"`
	SpaceID    uint      `json:"space_id"`
	ActorID    uint      `json:"actor_id"`
	OccurredAt time.Time `json:"occurred_at"`
	// RefURI 指向领域实体的统一引用，形态必须是 core/refuri 的三段式
	// 「模块:实体:ID」（如 "chores:task:42"），让消费方不用 import 发布方的包就能回查。
	// 本包不 import core/refuri（总线要保持极低的依赖面），所以这里不校验形态；
	// 需要收紧或反查标题时用 refuri.Parse / refuri.Resolve。
	// 旧文档里的两段式示例（"chore_occurrence:42"）已废弃：底座里只允许一种引用写法。
	RefURI string `json:"ref_uri"`
	Data   any    `json:"data,omitempty"`
}

// Handler 是订阅回调。同步执行；panic 被总线恢复并记录，不会传染。
type Handler func(Event)

// Bus 是一张 topic → handlers 的注册表。
type Bus struct {
	mu       sync.RWMutex
	subs     map[string][]Handler
	wildcard []Handler // 订阅全部事件（时间线留痕用）
}

// New 返回空总线。
func New() *Bus {
	return &Bus{subs: make(map[string][]Handler)}
}

// Default 是进程级缺省总线。底座接线（如时间线落库）与模块共享它；
// 需要隔离命名空间的测试可以自建。
var Default = New()

// validateTopic 校验 "module.entity.action" 三段式。
func validateTopic(topic string) error {
	if len(topic) == 0 {
		return fmt.Errorf("eventbus: topic 为空")
	}
	parts := strings.Split(topic, ".")
	if len(parts) != 3 {
		return fmt.Errorf("eventbus: topic %q 必须是 module.entity.action 三段式", topic)
	}
	for _, part := range parts {
		if part == "" {
			return fmt.Errorf("eventbus: topic %q 必须是 module.entity.action 三段式（每段非空）", topic)
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '_' {
				return fmt.Errorf("eventbus: topic %q 含非法字符（只允许小写字母/数字/下划线/点）", topic)
			}
		}
	}
	return nil
}

// Subscribe 注册精确 topic 的订阅。重复注册同一 topic 是合法的（多个消费者）。
func (b *Bus) Subscribe(topic string, h Handler) {
	if h == nil {
		return
	}
	if err := validateTopic(topic); err != nil {
		// 编译期就写错的 topic 必须炸在开发脸上，而不是运行期静默丢事件。
		panic(err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[topic] = append(b.subs[topic], h)
}

// SubscribeAll 注册通配订阅（时间线落库、调试日志）。返回后所有 Publish 都会送达。
func (b *Bus) SubscribeAll(h Handler) {
	if h == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.wildcard = append(b.wildcard, h)
}

// Publish 同步分发事件：先 wildcard 后精确订阅，逐个 recover。
// 事件零值字段（OccurredAt）自动补当前时间。
func (b *Bus) Publish(e Event) {
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now()
	}
	if err := validateTopic(e.Topic); err != nil {
		log.Printf("%v", err)
		return
	}
	b.mu.RLock()
	handlers := make([]Handler, 0, len(b.wildcard)+len(b.subs[e.Topic]))
	handlers = append(handlers, b.wildcard...)
	handlers = append(handlers, b.subs[e.Topic]...)
	b.mu.RUnlock()

	for _, h := range handlers {
		b.dispatch(h, e)
	}
}

// dispatch 单个订阅者的 panic 隔离。
func (b *Bus) dispatch(h Handler, e Event) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("eventbus: handler panicked on %s: %v", e.Topic, r)
		}
	}()
	h(e)
}

// Publish 向 Default 总线发布事件。
func Publish(e Event) { Default.Publish(e) }

// Subscribe 在 Default 总线上订阅。
func Subscribe(topic string, h Handler) { Default.Subscribe(topic, h) }
