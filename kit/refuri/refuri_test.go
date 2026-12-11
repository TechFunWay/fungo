package refuri

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestParseValid(t *testing.T) {
	cases := []struct {
		raw  string
		want Ref
	}{
		{"chores:task:42", Ref{Module: "chores", Entity: "task", ID: "42"}},
		{"space:member:7", Ref{Module: "space", Entity: "member", ID: "7"}},
		{"Chores:Task:42", Ref{Module: "chores", Entity: "task", ID: "42"}},
		{"  chores:task:42  ", Ref{Module: "chores", Entity: "task", ID: "42"}},
		{"media:image:abc-_1.2@3", Ref{Module: "media", Entity: "image", ID: "abc-_1.2@3"}},
		// ID 段大小写敏感：令牌不能被小写化，否则解不回原对象。
		{"ledger:entry:AbC123", Ref{Module: "ledger", Entity: "entry", ID: "AbC123"}},
	}
	for _, tc := range cases {
		got, err := Parse(tc.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("Parse(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want error
	}{
		{"空串", "", ErrEmptyRef},
		{"只有空白", "   ", ErrEmptyRef},
		{"缺一段", "chores:task", ErrInvalidRef},
		{"多一段", "chores:task:42:x", ErrInvalidRef},
		{"ID 为空", "chores:task:", ErrInvalidRef},
		{"模块为空", ":task:42", ErrInvalidRef},
		{"模块数字开头", "1chores:task:42", ErrInvalidRef},
		{"模块含连字符", "co-res:task:42", ErrInvalidRef},
		{"模块含空格", "co res:task:42", ErrInvalidRef},
		{"ID 含冒号", "chores:task:a:b", ErrInvalidRef},
		{"ID 含斜杠", "chores:task:a/b", ErrInvalidRef},
		{"ID 含中文", "chores:task:任务", ErrInvalidRef},
		{"ID 超长", "chores:task:" + strings.Repeat("x", MaxIDLen+1), ErrInvalidRef},
		{"整体超长", "chores:task:" + strings.Repeat("1", MaxIDLen) + strings.Repeat(" ", 0), nil},
	}
	for _, tc := range cases {
		_, err := Parse(tc.raw)
		if tc.raw == "chores:task:"+strings.Repeat("1", MaxIDLen) {
			if err != nil {
				t.Fatalf("%s：恰好达上限的 ID 应当合法：%v", tc.name, err)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s：Parse(%q) 错误 = %v, want %v", tc.name, tc.raw, err, tc.want)
		}
	}
}

func TestRefHelpers(t *testing.T) {
	ref := MustParse("chores:task:42")
	if ref.String() != "chores:task:42" {
		t.Fatalf("String 规范化失败: %q", ref.String())
	}
	if ref.Type() != "chores:task" {
		t.Fatalf("Type = %q", ref.Type())
	}
	if !ref.Valid() {
		t.Fatal("已解析引用应当有效")
	}
	if (Ref{}).Valid() || !(Ref{}).IsZero() {
		t.Fatal("零值引用必须无效且 IsZero 为真")
	}
	if !ref.SameType(MustParse("chores:task:43")) || ref.SameType(MustParse("ledger:entry:1")) {
		t.Fatal("SameType 判定错误")
	}

	defer func() {
		if recover() == nil {
			t.Fatal("MustParse 对非法输入必须 panic，让启动期暴露问题")
		}
	}()
	_ = MustParse("坏引用")
}

func TestTypeRegistry(t *testing.T) {
	RegisterEntityType(Type{Module: "Chores", Entity: "TASK", DisplayName: "家务任务", Route: "/chores/tasks/{id}"})
	// 完全相同的重复声明必须静默容忍：多个 init() 或测试重跑都可能声明两次。
	RegisterEntityType(Type{Module: "chores", Entity: "task", DisplayName: "家务任务", Route: "/chores/tasks/{id}"})

	got, ok := LookupType("chores", "task")
	if !ok || got.DisplayName != "家务任务" {
		t.Fatalf("LookupType 失败: %+v ok=%v", got, ok)
	}
	if route := MustParse("chores:task:9").Route(); route != "/chores/tasks/9" {
		t.Fatalf("Route 拼接 = %q", route)
	}
	if name := MustParse("chores:task:9").DisplayName(); name != "家务任务" {
		t.Fatalf("DisplayName = %q", name)
	}
	if unknown := MustParse("nope:nope:1").Route(); unknown != "" {
		t.Fatalf("未登记类型的 Route 应为空串，得到 %q", unknown)
	}
	if _, ok := LookupType("chores", "ghost"); ok {
		t.Fatal("未登记的实体不应命中")
	}

	// 同键不同定义 → 装配错误，必须 panic。
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("同键不同定义应当 panic")
			}
		}()
		RegisterEntityType(Type{Module: "chores", Entity: "task", DisplayName: "抢注的名字", Route: "/chores/tasks/{id}"})
	}()
}

func TestTypeValidate(t *testing.T) {
	cases := []struct {
		name    string
		typ     Type
		wantErr bool
	}{
		{"合法", Type{Module: "a", Entity: "b", DisplayName: "甲", Route: "/x/{id}"}, false},
		{"没有路由也可以", Type{Module: "a", Entity: "c", DisplayName: "甲"}, false},
		{"模块非法", Type{Module: "1a", Entity: "b", DisplayName: "甲"}, true},
		{"缺显示名", Type{Module: "a", Entity: "d", DisplayName: "  "}, true},
		{"路由缺占位符", Type{Module: "a", Entity: "e", DisplayName: "甲", Route: "/x/static"}, true},
	}
	for _, tc := range cases {
		err := tc.typ.Validate()
		if tc.wantErr && err == nil {
			t.Fatalf("%s：应当校验失败", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Fatalf("%s：不应失败：%v", tc.name, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("RegisterEntityType 对非法定义必须 panic")
		}
	}()
	RegisterEntityType(Type{Module: "a", Entity: "bad", DisplayName: "甲", Route: "/no-placeholder"})
}

func TestResolve(t *testing.T) {
	RegisterEntityType(Type{Module: "pets", Entity: "cat", DisplayName: "猫", Route: "/pets/cats/{id}"})
	RegisterEntityType(Type{Module: "pets", Entity: "ghost", DisplayName: "没解析器的类型"})
	boom := errors.New("查库失败")
	RegisterResolver("pets", "cat", ResolverFunc(func(_ context.Context, handle any, ref Ref) (Resolution, error) {
		if handle == nil {
			return Resolution{}, boom
		}
		if ref.ID == "404" {
			return Resolution{Exists: false}, nil
		}
		return Resolution{Title: "咪咪 " + ref.ID, Exists: true, Summary: "活着"}, nil
	}))

	got, err := Resolve(context.Background(), "db", MustParse("pets:cat:7"))
	if err != nil || got.Title != "咪咪 7" || !got.Exists || got.Route != "/pets/cats/7" {
		t.Fatalf("Resolve = %+v err=%v", got, err)
	}
	// 解析器自己给了跳转地址时不被类型默认路由覆盖。
	RegisterEntityType(Type{Module: "pets", Entity: "dog", DisplayName: "狗", Route: "/pets/dogs/{id}"})
	RegisterResolver("pets", "dog", ResolverFunc(func(_ context.Context, _ any, _ Ref) (Resolution, error) {
		return Resolution{Title: "旺财", Exists: true, Route: "/archive/dog"}, nil
	}))
	if got, err := Resolve(context.Background(), "db", MustParse("pets:dog:1")); err != nil || got.Route != "/archive/dog" {
		t.Fatalf("自定义 Route 应被保留：%+v %v", got, err)
	}
	// 对象已删：Exists=false 且无错误，调用方要能显示「已失效」而不是整页报错。
	if got, err := Resolve(context.Background(), "db", MustParse("pets:cat:404")); err != nil || got.Exists {
		t.Fatalf("已删对象应 Exists=false 无错误：%+v %v", got, err)
	}
	if _, err := Resolve(context.Background(), "db", MustParse("pets:ghost:1")); !errors.Is(err, ErrNoResolver) {
		t.Fatalf("未注册解析器应报 ErrNoResolver：%v", err)
	}
	if _, err := Resolve(context.Background(), "db", MustParse("nope:nope:1")); !errors.Is(err, ErrUnknownType) {
		t.Fatalf("未知类型应报 ErrUnknownType：%v", err)
	}
	if _, err := Resolve(context.Background(), nil, MustParse("pets:cat:1")); !errors.Is(err, boom) {
		t.Fatalf("解析器内部错误应原样透出：%v", err)
	}
	ref, got, err := ResolveString(context.Background(), "db", "pets:cat:3")
	if err != nil || ref.ID != "3" || got.Title != "咪咪 3" {
		t.Fatalf("ResolveString: %+v %+v %v", ref, got, err)
	}
	if _, _, err := ResolveString(context.Background(), "db", "坏引用"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("ResolveString 应透出格式错误：%v", err)
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("重复注册解析器必须 panic")
			}
		}()
		RegisterResolver("pets", "cat", ResolverFunc(func(context.Context, any, Ref) (Resolution, error) { return Resolution{}, nil }))
	}()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("注册空解析器必须 panic")
			}
		}()
		RegisterResolver("pets", "bird", nil)
	}()
}

func TestTypesSorted(t *testing.T) {
	RegisterEntityType(Type{Module: "zeta", Entity: "one", DisplayName: "末"})
	RegisterEntityType(Type{Module: "alpha", Entity: "two", DisplayName: "首"})
	list := Types()
	if len(list) < 2 {
		t.Fatalf("注册结果太少: %d", len(list))
	}
	for i := 1; i < len(list); i++ {
		prev, cur := list[i-1], list[i]
		if prev.Module > cur.Module || (prev.Module == cur.Module && prev.Entity > cur.Entity) {
			t.Fatalf("Types 未按 模块:实体 升序：%s:%s 在 %s:%s 之前", prev.Module, prev.Entity, cur.Module, cur.Entity)
		}
	}
}

// 注册表会被并发读（每个请求都要查类型），必须无数据竞争。
func TestConcurrentRegistryAccess(t *testing.T) {
	RegisterEntityType(Type{Module: "race", Entity: "thing", DisplayName: "并发项", Route: "/race/{id}"})
	RegisterResolver("race", "thing", ResolverFunc(func(_ context.Context, _ any, ref Ref) (Resolution, error) {
		return Resolution{Title: ref.ID, Exists: true}, nil
	}))

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			raw := fmt.Sprintf("race:thing:%d", i)
			ref, err := Parse(raw)
			if err != nil {
				t.Errorf("Parse(%q): %v", raw, err)
				return
			}
			if _, err := Resolve(context.Background(), "db", ref); err != nil {
				t.Errorf("Resolve(%q): %v", raw, err)
			}
			_ = Types()
			_ = ref.Route()
		}(i)
	}
	wg.Wait()
}
