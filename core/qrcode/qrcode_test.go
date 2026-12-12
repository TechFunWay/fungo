package qrcode

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/scheduler"
	"github.com/TechFunWay/appforge/core/sysconfig"
)

// 测试夹具的指纹是本地算好写死的（sha256 前 8 位十六进制）：
// 一旦实现换成别的算法/长度，这些断言就会红，等于把统计口径钉住。
const (
	fpEmpty   = "e3b0c442" // sha256("")
	fpAbc     = "ba7816bf" // sha256("abc")
	fpChinese = "13273630" // sha256("中文二维码")
	fpSecret  = "6b971920" // sha256(secret)
)

// doQR 发一次出图请求；router 由调用方决定挂在哪套库/配置上。
func doQR(t *testing.T, router http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Accept", "image/png")
	router.ServeHTTP(w, req)
	return w
}

// TestDefaultDoesNotStorePlaintext 要求 5 第一条：默认只落指纹/字节数/尺寸/时间。
func TestDefaultDoesNotStorePlaintext(t *testing.T) {
	db := newQRDB(t)
	router := newPublicRouter(db)

	if w := doQR(t, router, "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", w.Code, w.Body.String())
	}

	rows := allStats(t, db)
	if len(rows) != 1 {
		t.Fatalf("统计行数 = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Content != "" {
		t.Fatalf("默认口径不许留原文，实际留了 %q", row.Content)
	}
	if got := rawContent(t, db, row.ID); got != "" {
		t.Fatalf("库里的 content 列 = %q, want 空串", got)
	}
	if row.Fingerprint != fpSecret {
		t.Fatalf("fingerprint = %q, want %q", row.Fingerprint, fpSecret)
	}
	if row.ContentBytes != len(secret) {
		t.Fatalf("content_bytes = %d, want %d", row.ContentBytes, len(secret))
	}
	if row.Size != defaultSizePx {
		t.Fatalf("size = %d, want %d", row.Size, defaultSizePx)
	}
	if row.CreatedAt.IsZero() {
		t.Fatal("created_at 为空")
	}
}

// TestFingerprintIsSha256Prefix 钉死指纹算法与长度：它是统计口径的唯一真源。
func TestFingerprintIsSha256Prefix(t *testing.T) {
	cases := []struct {
		content string
		want    string
	}{
		{"", fpEmpty},
		{"abc", fpAbc},
		{"中文二维码", fpChinese},
		{secret, fpSecret},
	}
	for _, tc := range cases {
		got := Fingerprint(tc.content)
		if got != tc.want {
			t.Errorf("Fingerprint(%q) = %s, want %s", tc.content, got, tc.want)
		}
		if len(got) != fingerprintHexLen {
			t.Errorf("Fingerprint(%q) 长度 = %d, want %d", tc.content, len(got), fingerprintHexLen)
		}
	}
}

// TestRetainSwitchControlsPlaintext 要求 5 第二条前半：显式打开开关后原文才入库，
// 关掉之后下一个请求立刻停止留存。
func TestRetainSwitchControlsPlaintext(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigRetainContent, "true")
	router := newPublicRouter(db)

	if w := doQR(t, router, "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	rows := allStats(t, db)
	if len(rows) != 1 {
		t.Fatalf("统计行数 = %d, want 1", len(rows))
	}
	if rows[0].Content != secret {
		t.Fatalf("开关打开后应留存原文，实际 = %q", rows[0].Content)
	}

	mustSetConfig(t, db, ConfigRetainContent, "false")
	if w := doQR(t, router, "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := allStats(t, db)[1].Content; got != "" {
		t.Fatalf("关掉开关后仍在写入原文: %q", got)
	}
}

// TestRetentionPeriodConfigurable 要求 5 第二条后半：原文保留期可配置、有上下界、
// 脏值回落默认；统计行保留天数独立配置，0 = 永久保留统计行。
func TestRetentionPeriodConfigurable(t *testing.T) {
	db := newQRDB(t)

	if got := Policy(db).ContentRetentionDays; got != DefaultContentRetentionDays {
		t.Fatalf("默认原文保留天数 = %d, want %d", got, DefaultContentRetentionDays)
	}

	mustSetConfig(t, db, ConfigContentRetentionDays, "3")
	if got := Policy(db).ContentRetentionDays; got != 3 {
		t.Fatalf("ContentRetentionDays = %d, want 3", got)
	}

	mustSetConfig(t, db, ConfigContentRetentionDays, "0")
	if got := Policy(db).ContentRetentionDays; got != 1 {
		t.Fatalf("ContentRetentionDays(0) = %d, want 1（原文没有 0 天这个选项）", got)
	}

	mustSetConfig(t, db, ConfigContentRetentionDays, "9999")
	if got := Policy(db).ContentRetentionDays; got != maxContentRetentionDays {
		t.Fatalf("ContentRetentionDays(9999) = %d, want 上限 %d", got, maxContentRetentionDays)
	}

	mustSetConfig(t, db, ConfigContentRetentionDays, "abc")
	if got := Policy(db).ContentRetentionDays; got != DefaultContentRetentionDays {
		t.Fatalf("ContentRetentionDays(abc) = %d, want 默认 %d", got, DefaultContentRetentionDays)
	}

	mustSetConfig(t, db, ConfigStatRetentionDays, "7")
	if got := Policy(db).StatRetentionDays; got != 7 {
		t.Fatalf("StatRetentionDays = %d, want 7", got)
	}
	mustSetConfig(t, db, ConfigStatRetentionDays, "0")
	if got := Policy(db).StatRetentionDays; got != 0 {
		t.Fatalf("StatRetentionDays(0) = %d, want 0", got)
	}
}

// TestPolicyFailsClosedWithoutConfigRows 配置行还没落库（首次启动 / 没跑
// InitDefaultConfigs）时的口径：一律按注册表默认值，失败只往「不留原文」倒。
func TestPolicyFailsClosedWithoutConfigRows(t *testing.T) {
	db := newQRDBWithoutConfigs(t)
	policy := Policy(db)
	if policy.RetainPlaintext {
		t.Fatal("配置行缺失时默认必须是不留存原文")
	}
	if policy.StatRetentionDays != DefaultStatRetentionDays ||
		policy.ContentRetentionDays != DefaultContentRetentionDays {
		t.Fatalf("缺配置时的兜底口径不对: %+v", policy)
	}

	if w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery(secret)); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if rows := allStats(t, db); len(rows) != 1 || rows[0].Content != "" {
		t.Fatalf("兜底口径下写了原文或没写统计: %+v", rows)
	}
}

// TestAppRegistrationWiresRetentionHooks 钉住「模块自带保留期」这条接线：
// 应用只要空白导入本包，SetupAdmin 统计端点与 Migrate 里的清理任务注册就都在位，
// 不需要改 core/server。以后谁把这两个钩子摘掉，这条测试会红。
func TestAppRegistrationWiresRetentionHooks(t *testing.T) {
	var found *apps.App
	all := apps.All()
	for i := range all {
		if all[i].Name == moduleName {
			found = &all[i]
		}
	}
	if found == nil {
		t.Fatalf("apps 注册表里没有 %s 模块", moduleName)
	}
	if found.Setup == nil || found.SetupAdmin == nil || found.Migrate == nil {
		t.Fatalf("模块钩子不全: Setup=%v SetupAdmin=%v Migrate=%v",
			found.Setup != nil, found.SetupAdmin != nil, found.Migrate != nil)
	}

	// Migrate 跑一次就该把清理任务挂上（sync.Once，重复调用安全）。
	if err := found.Migrate(newQRDB(t)); err != nil {
		t.Fatalf("模块 Migrate 报错: %v", err)
	}
	registered := 0
	for _, job := range scheduler.All() {
		if job.Name == "qrcode-stat-cleanup" {
			registered++
		}
	}
	if registered == 0 {
		t.Fatal("模块 Migrate 没有注册保留期清理任务")
	}
}

// TestMalformedInputDoesNotPanic 要求 5 第四条：非法输入不许 panic。
func TestMalformedInputDoesNotPanic(t *testing.T) {
	db := newQRDB(t)
	mustSetConfig(t, db, ConfigRetainContent, "true") // 开着留存也要一样稳
	router := newPublicRouter(db)

	long := strings.Repeat("a", 4096)
	cases := []struct {
		name   string
		target string
		code   int
	}{
		{"缺 content", "/api/qrcode", http.StatusBadRequest},
		{"空 content", "/api/qrcode?content=", http.StatusBadRequest},
		{"超长 content", "/api/qrcode?content=" + long, http.StatusBadRequest},
		{"size 非数字", "/api/qrcode?content=abc&size=abc", http.StatusOK},
		{"size 负数", "/api/qrcode?content=abc&size=-1", http.StatusOK},
		{"size 零", "/api/qrcode?content=abc&size=0", http.StatusOK},
		{"size 巨大", "/api/qrcode?content=abc&size=99999999", http.StatusOK},
		{"size 溢出 int64", "/api/qrcode?content=abc&size=999999999999999999999999", http.StatusOK},
		{"非法 UTF-8 字节", "/api/qrcode?content=%ff%fe%fd", http.StatusOK},
		{"控制字符", "/api/qrcode?content=a%00b%01c", http.StatusOK},
		{"超长中文", "/api/qrcode?content=" + strings.Repeat("复", 600), http.StatusOK},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s panic: %v", tc.target, r)
				}
			}()
			w := doQR(t, router, tc.target)
			if w.Code != tc.code {
				t.Fatalf("status = %d body=%s, want %d", w.Code, w.Body.String(), tc.code)
			}
			if tc.code != http.StatusOK {
				// 错误响应也不许回显原文。
				if strings.Contains(w.Body.String(), "SECRET") || strings.Contains(w.Body.String(), "aaaa") {
					t.Fatalf("错误响应回显了输入内容: %s", w.Body.String())
				}
				return
			}
			if ct := w.Header().Get("Content-Type"); ct != "image/png" {
				t.Fatalf("Content-Type = %q, want image/png", ct)
			}
			if !bytes.HasPrefix(w.Body.Bytes(), []byte{0x89, 0x50, 0x4e, 0x47}) {
				t.Fatalf("响应不是 PNG 头: % x", w.Body.Bytes()[:4])
			}
		})
	}
}

// TestRedactKeepsPlaintextOutOfErrorMessage 要求 4：错误信息/日志里不许出现原文。
// 模拟一个「驱动把绑定参数拼进了错误文本」的坏情形，redact 必须把它换回指纹。
func TestRedactKeepsPlaintextOutOfErrorMessage(t *testing.T) {
	nasty := "insert into qr_code_stats failed: value " + secret + " too large"
	out := redact(nasty, secret)
	if strings.Contains(out, secret) {
		t.Fatalf("redact 没抹掉原文: %s", out)
	}
	if !strings.Contains(out, fpSecret) {
		t.Fatalf("redact 应该用指纹替换，便于和库里的统计行对上: %s", out)
	}
	// 空值路径不能把内容塞回去，也不能 panic。
	if got := redact("", secret); got != "" {
		t.Fatalf("redact 空消息应原样返回: %q", got)
	}
	if got := redact(secret, ""); got != secret {
		t.Fatalf("content 为空时不该改动消息: %q", got)
	}
}

// TestStatWriteFailureStillReturnsImage 容错：统计写不进去也不能把出图请求带崩，
// 且失败日志路径不许 panic。
func TestStatWriteFailureStillReturnsImage(t *testing.T) {
	db := newQRDB(t)
	if err := db.Exec("DROP TABLE qr_code_stats").Error; err != nil {
		t.Fatalf("drop table: %v", err)
	}

	w := doQR(t, newPublicRouter(db), "/api/qrcode?content="+urlQuery(secret))
	if w.Code != http.StatusOK {
		t.Fatalf("统计落库失败必须不影响出图：status = %d body=%s", w.Code, w.Body.String())
	}
}

// TestNilDBStillServes 没有库时只出图、不写统计、不 panic。
func TestNilDBStillServes(t *testing.T) {
	if w := doQR(t, newPublicRouter(nil), "/api/qrcode?content=abc"); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

// TestModelJSONNeverCarriesPlaintext 兜底：即便有人把模型直接丢进响应，原文也出不去。
func TestModelJSONNeverCarriesPlaintext(t *testing.T) {
	stat := newStat(secret, 256)
	stat.Content = secret // 模拟开启留存后的一行
	payload, err := json.Marshal(stat)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), secret) || strings.Contains(string(payload), "Content") {
		t.Fatalf("模型序列化泄漏原文: %s", payload)
	}
	for _, want := range []string{"fingerprint", "content_bytes", "size", "created_at"} {
		if !strings.Contains(string(payload), want) {
			t.Fatalf("模型序列化缺字段 %s: %s", want, payload)
		}
	}
}

// TestConfigRegisteredShape 钉住三个配置项的注册形状（作用域 / 类型 / 默认值 / 分组），
// 与 backup_auto_enabled 等既有项保持同一风格。
func TestConfigRegisteredShape(t *testing.T) {
	want := map[string]struct {
		typ sysconfig.ValueType
		def string
	}{
		ConfigRetainContent:        {sysconfig.TypeBool, "false"},
		ConfigStatRetentionDays:    {sysconfig.TypeInt, "30"},
		ConfigContentRetentionDays: {sysconfig.TypeInt, "7"},
	}
	for key, w := range want {
		def, ok := sysconfig.GetConfigDef(key)
		if !ok {
			t.Fatalf("%s 没注册", key)
		}
		if def.Scope != sysconfig.ScopeSystem {
			t.Errorf("%s scope = %s, want system", key, def.Scope)
		}
		if def.Type != w.typ {
			t.Errorf("%s type = %s, want %s", key, def.Type, w.typ)
		}
		if def.DefaultValue() != w.def {
			t.Errorf("%s default = %s, want %s", key, def.DefaultValue(), w.def)
		}
		if def.Public || def.Internal {
			t.Errorf("%s 不该是 public/internal: %+v", key, def)
		}
		if def.Group == "" || def.Label == "" || def.Description == "" {
			t.Errorf("%s 缺 group/label/description: %+v", key, def)
		}
	}
}

// TestSeedWritesNoPlaintextOnFreshDB 全新库跑完迁移之后，示范统计行也不许留原文
// （旧代码这里是硬编码写死一条明文 URL 的）。
func TestSeedWritesNoPlaintextOnFreshDB(t *testing.T) {
	db := newQRDBWithoutConfigs(t)
	if err := database.AutoMigrate(db); err != nil {
		t.Fatal(err)
	}
	if err := database.RunUpgrades(db, "0.1.0", database.Upgrades); err != nil {
		t.Fatalf("全新库跑迁移失败: %v", err)
	}
	rows := allStats(t, db)
	if len(rows) != 1 {
		t.Fatalf("示范统计行数 = %d, want 1", len(rows))
	}
	if rows[0].Content != "" {
		t.Fatalf("种子行留了原文: %q", rows[0].Content)
	}
	if rows[0].Fingerprint != Fingerprint("https://techfunway.wycto.cn") || rows[0].ContentBytes != 27 {
		t.Fatalf("种子行的指纹/字节数不对: %+v", rows[0])
	}
}

// urlQuery 只做测试用的最小 URL 转义（httptest 直接吃拼好的 target）。
func urlQuery(s string) string {
	r := strings.NewReplacer(" ", "%20", "&", "%26", "?", "%3F", "#", "%23", "+", "%2B", "=", "%3D")
	return r.Replace(s)
}
