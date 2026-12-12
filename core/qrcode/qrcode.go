// Package qrcode 是底座的「怎么写一个业务模块」范本：一个包里同时演示了
// 注册模型、贡献一次性数据迁移、挂公开与管理端路由、读系统配置、挂后台清理任务
// 五个扩展点。抄这个包起新模块时，请连同下面这段留存口径一起抄走。
//
// 数据留存口径（2026-12-11 定，父仓库 appforge 审查保留项 #5）：
//
//	默认**不留存请求原文**。每次出图只落 sha256(content) 十六进制前 8 位指纹、
//	原文字节数、出图尺寸与时间；要留原文必须由管理员显式打开 qrcode_retain_content，
//	而且打开之后原文仍然有保留期（上限 30 天），到期由清理任务抹掉。
//
// 为什么要这么改：二维码内容经常就是敏感串——带 token 的登录链接、含手机号的
// vCard、内网地址。老写法每个请求往库里存一份原文，既让库无上限膨胀，
// 又把「用户扫过什么」永久留在磁盘上，还会跟着备份文件一起被复制走。
//
// 新增业务模块照抄这四条：
//   - 原文只进一个字段，且带 json:"-"，就算有人把模型直接丢进响应也吐不出明文；
//   - 日志与错误信息只带指纹、字节数、尺寸，绝不拼接原文；
//   - 对外统计用显式视图结构体（见 stats.go），不 response.Success(rows) 把模型丢出去；
//   - 任何留存都要有保留期，并按 RegisterCleanup 的写法挂进调度器收敛（本模块已经通过
//     apps.App.Migrate 自挂，空白导入即生效）。
package qrcode

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TechFunWay/appforge/core/apps"
	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/response"

	"github.com/gin-gonic/gin"
	"github.com/skip2/go-qrcode"
	"gorm.io/gorm"
)

// moduleName 是 apps 注册表与清理任务空转判断共用的模块标识。
const moduleName = "qrcode"

const (
	defaultSizePx   = 256
	maxSizePx       = 1024
	maxContentBytes = 2048
)

// QRCodeStat 是本模块贡献给 database.RegisterModels 的统计表。
//
// 各列的留存语义（改这张表之前先读，都是踩过坑的）：
//
//   - Content：历史遗留的原文列。默认永远写空串，只有 qrcode_retain_content=true
//     才写内容。带 json:"-"，模型被直接序列化也出不去。
//   - Fingerprint：sha256(原文) 十六进制前 8 位，是唯一默认可留的内容衍生物。
//   - ContentBytes：原文字节数，够看体积分布、够发现异常输入，不含内容本身。
//
// 为什么保留 Content 这一列、而不是新起一列再把旧列弃用：老库里旧列已经装着历史明文，
// 另起新列会让「原文」在同一个库里有两种来源、两套清理逻辑，漏一条就等于没修。
// 直接把旧列复用成「显式开启后的原文列」，语义连续，也不用重建表。
//
// 迁移口径（存量库不许启动即失败）：新增的 Fingerprint / ContentBytes 刻意
// **不带 not null、不带 default、不建唯一索引**。AutoMigrate 先于 RunUpgrades 跑，
// 在 SQLite 上给已有数据的表加 NOT NULL 无默认值的列会直接失败，唯一索引会在
// 老行全是空值时冲突——这正是 core/database 0.0.6 回填迁移踩过的坑（它把唯一索引
// 放进迁移而不是 tag 里）。空值读出来是 Go 零值，代码按零值处理。
type QRCodeStat struct {
	ID uint `gorm:"primarykey"`

	// Content 只在显式开启原文留存时写入，默认空串。见包注释的四条硬约束。
	Content string `json:"-" gorm:"not null"`

	Fingerprint  string    `json:"fingerprint" gorm:"index"`
	ContentBytes int       `json:"content_bytes"`
	Size         int       `json:"size"`
	CreatedAt    time.Time `json:"created_at" gorm:"index"`
}

func init() {
	database.RegisterModels(&QRCodeStat{})
	apps.Register(apps.App{
		Name:        moduleName,
		DisplayName: "二维码",
		Icon:        "qr",
		RoutePrefix: "/qrcode",
		NavPosition: 200,
		Setup:       setupRoutes,
		SetupAdmin:  setupAdminRoutes,
		// Migrate 由 core/server 在 RunUpgrades 之后、scheduler.Start() 之前调用，
		// 所以保留期清理任务挂在这里——模块自带清理，不需要改 core/server 一行代码。
		// （另一条路是在 core/server 里像 audit.RegisterCleanup(db) 那样显式接一行，
		// 两者等价，RegisterCleanup 内部是 sync.Once，重复调用只注册一个任务。）
		Migrate: func(db *gorm.DB) error {
			RegisterCleanup(db)
			return nil
		},
	})
}

func setupRoutes(api *gin.RouterGroup, db *gorm.DB) {
	api.GET("/qrcode", HandleQRCode(db))
}

// HandleQRCode 按 content 查询参数生成 PNG。size 收进 [1, maxSizePx]，
// 挡住 ?size=100000 这类把 CPU/内存钉死的恶意请求。
func HandleQRCode(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		content := c.Query("content")
		if content == "" {
			response.ErrorBadRequest(c, "请输入内容")
			return
		}
		if len(content) > maxContentBytes {
			response.ErrorBadRequest(c, "内容不能超过 2048 字节")
			return
		}

		size := parseSize(c.Query("size"))

		png, err := qrcode.Encode(content, qrcode.Medium, size)
		if err != nil {
			// 只带指纹与数字：go-qrcode 的报错文案不含原文，redact 再兜一道底。
			logger.Error("qrcode: 生成失败 fingerprint=%s bytes=%d size=%d: %s",
				Fingerprint(content), len(content), size, redact(err.Error(), content))
			response.ErrorInternal(c, "生成二维码失败")
			return
		}

		recordStat(db, content, size)

		c.Data(http.StatusOK, "image/png", png)
	}
}

// parseSize 把 size 参数解析成 [1, maxSizePx] 的像素值；缺省、非法、非正数都用默认值。
func parseSize(raw string) int {
	size := defaultSizePx
	if n, err := strconv.Atoi(raw); err == nil {
		switch {
		case n <= 0:
		case n > maxSizePx:
			size = maxSizePx
		default:
			size = n
		}
	}
	return size
}

// recordStat 写一行统计：默认只有指纹、字节数、尺寸、时间。
// 统计是尽力而为——写失败只记日志，绝不把出图请求带崩；日志里只有数字与指纹，没有原文。
func recordStat(db *gorm.DB, content string, size int) {
	if db == nil {
		return
	}
	stat := newStat(content, size)
	if RetainPlaintext(db) {
		stat.Content = content
	}
	if err := db.Create(&stat).Error; err != nil {
		// SQLite 的约束报错只含表名/列名、不含绑定值；redact 是第二道保险：
		// 万一换了驱动或某层把参数拼进错误文本，落到日志里的也只能是指纹。
		logger.Error("qrcode: 统计入库失败 fingerprint=%s bytes=%d size=%d: %s",
			stat.Fingerprint, stat.ContentBytes, size, redact(err.Error(), content))
	}
}

// redact 把任意文本里出现的原文替换成它的指纹，专给日志与错误信息兜底。
// 敏感内容不留痕的硬规矩：**任何**带得动 content 的路径都不许把 content 写进日志。
// 用指纹替换而不是整段删掉，是为了排查时仍然能把日志和库里的统计行对上。
func redact(msg, content string) string {
	if msg == "" || content == "" {
		return msg
	}
	return strings.ReplaceAll(msg, content, Fingerprint(content))
}
