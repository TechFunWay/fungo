// Package search 是「全局搜索」内核件：一个输入框搜遍全部启用模块（人 / 物 / 事），
// 第一版用 LIKE 聚合，FTS5 作为可选后端预留（设计文档 1.5「搜索」与需求 FR-107）。
//
// ## 它解决什么
//
// 各业务模块（家务、清单、日历、资产……）各自知道自己的表和权限，底座不该、也无法知道
// 「哪张表的哪几列算正文、谁能看到这一行」。所以这里只做三件事：
//
//  1. 注册表：模块在自己的 SetupAuth 里 Register 一个 Searcher，声明模块 ID、实体类型、
//     字段映射与可见性过滤回调（Spec.Visible）；
//  2. 聚合器 Query(...)：按模块 ID / 实体类型挑源，限并发 + 单源超时调用，统一成
//     {module, kind, id, title, subtitle, score}，单个源失败只降级不整单失败；
//  3. HTTP 面：GET /api/search?q=&module=&limit=（响应带 partial 与每个失败源的原因）。
//
// ## 权限口径（底座不猜权限）
//
//   - 谁能看到哪一行只有模块自己知道，所以 Spec.Visible 是必填的：没写可见性过滤
//     就不许注册（NewTableSearcher 直接 panic），逼调用方显式表态，杜绝「忘了加
//     space_id 条件，把全家数据搜给游客」这种事故。确实全员可见的源要显式写
//     Public: true（而不是留空），这样 code review 时一眼能看到「这里声明了公开」。
//   - 被 core/apps 停用的模块不得出现在结果里：聚合时现查 apps.Unavailable（自己被停用，
//     或依赖链上有模块被停用），并在响应的 skippedModules 里如实上报；
//     HTTP 层显式指定停用模块则直接 404 + 业务码 1004（与模块守卫同一口径）。
//   - 当前用户与空间由 handler 从 gin 上下文取出后放进 Request 原样透传，
//     聚合层自己不拿它们做任何判定。本包不 import core/authz 与 core/space
//     （同层不互相依赖）：空间 ID 只认上下文里已由空间中间件写好的值。
//
// ## 分层位置（已登记：L3）
//
// 向下依赖：L0（response / logger / refuri / utils）、L2（apps，读停用快照），
// 以及调用方递进来的 *gorm.DB。本包与 core/server、core/timeline 同属 **L3 跨模块聚合件**：
// 只许被 core/server 与各应用 import，任何 core/* 都不许 import 本包。
// 这一档已经写进 appforge/AGENTS.md 的分层表（search 要 apps 的停用快照，是显式例外）。
//
// 边界由 layering_test.go 钉住：出现 import core/server / core/space / core/authz /
// core/version，或在 init() 里读应用身份、写裸业务码，测试直接红。
//
// ## 应用接线（四步）
//
//	// 1. 模块在自己的 SetupAuth 里声明可搜索源（需要 db 句柄时也在这里拿）
//	apps.Register(apps.App{
//	    Name: "memo", RoutePrefix: "/memo",
//	    SetupAuth: func(api *gin.RouterGroup, db *gorm.DB) {
//	        search.RegisterTable(search.Spec{
//	            Module: "memo", Kind: "note", Table: "memo_items",
//	            Title: "title", Subtitle: "body",
//	            Columns: []search.Column{
//	                {Name: "title", Weight: 4}, {Name: "body", Weight: 1},
//	            },
//	            // 2. 可见性过滤：语义必须与模块自己的列表接口一致
//	            Visible: func(tx *gorm.DB, q search.Request) *gorm.DB {
//	                return tx.Where("space_id = ? AND deleted_at IS NULL", q.SpaceID)
//	            },
//	        })
//	        // 3. 挂全局搜索端点
//	        search.RegisterRoutes(api, db)
//	    },
//	})
//	// 4. 前端一个输入框：GET /api/search?q=感冒
//
// 表名由 version.Ident 派生的模块（如 core/businessconfig 那种 <短名>_xxx 表）不要写死
// 表名，用 TableFunc 每次检索现算：
//
//	spec.TableFunc = businessconfig.TableName  // 调用时解析，符合底座身份延迟读取规矩
//
// ## 性能：为什么默认 LIKE 够用，什么时候必须换 FTS5
//
// LIKE 的检索模式是 %关键词%，**前置通配符让 B-tree 索引完全用不上**，SQLite 只能逐行比对。
// 但代价被两件事钉住了：可见性索引先把范围压到「本空间」，候选闸门（CandidateLimit）
// 再让扫描凑够 N 条匹配就停。下面是本机 M 系芯片 + NVMe + 默认闸门 200 行的实测
// （就是 scale_test.go 里那几条用例跑出来的数字，换机器同一量级）：
//
//	2 万行 × 300 字正文，单源一次搜索      ≈ 2ms
//	2 万行 × 300 字正文，5 源并发聚合      ≈ 10ms
//	20 万行 × 100 字正文，单源一次搜索      ≈ 1ms（表涨 10 倍耗时没涨，被候选闸门截住了）
//
// 结论：家用 / 个人规模（全家数据量通常 < 1 万行）LIKE 完全够用，LIKE 的成本函数是
// 「候选窗口 × 行宽」而不是「表大小」——前提是可见性列上有索引（见下面第 1 条）。
//
// 索引建议（LIKE 本身用不上索引，但**可见性 WHERE 与排序用得上**，这是 LIKE 方案不崩的前提）：
//
//  1. 每个可搜索表必须有 (space_id) 前缀复合索引，推荐 (space_id, deleted_at) 或
//     (space_id, updated_at DESC)：先把扫描范围压到「本空间未删除的近期行」再逐行 LIKE；
//  2. 检索列别放大字段：正文超长就单列存，别塞 JSON；JSON 里 LIKE 无法用任何手段
//     加速，还会让候选行变宽、把整行读进内存；需要精确筛的结构化标签拆子表；
//  3. 排序列（默认主键，可用 Spec.OrderBy 指到 updated_at）必须和可见性列在同一索引里，
//     否则「按列排序取 200 个匹配行」这一步自己就是全表排序；
//  4. 每源的 CandidateLimit（默认 200、硬上限 1000）是「最坏取多少个匹配行」的闸门：
//     LIMIT 在 WHERE 之后生效，SQLite 顺索引倒着走、凑够就停，所以它同时封住了
//     返回体量和扫描深度；宁可少召回，也不要一个慢查询把登录用户的搜索框卡住。
//  5. 禁止在可见性回调或打分环节里再查一次库（N+1）。需要的列必须在同一条 SELECT 取全。
//
// 出现下面任一情况就该换 FTS5（给 Spec.Backend 填 "fts5"，调用方与前端一行都不用改）：
//
//   - 单表 > 20 万行，或搜索 P95 稳定 > 300ms；
//   - 需要真正的分词、前缀补全、命中高亮、按相关度排序（bm25）；
//   - 检索词以两三个字为主且数据量大（LIKE 无所谓词长，FTS5 的 trigram 分词要 ≥3 字符）。
//
// FTS5 的现实前提（实测，本仓库的 gorm.io/driver/sqlite → mattn/go-sqlite3）：
// **FTS5 需要编译标签 sqlite_fts5 才会进二进制**，默认不带，建表会直接报
// no such module: fts5；而且中文要用 tokenize='trigram'，两字词命中不了（实测）。所以：
//
//   - 默认后端永远是 LIKE：不新增任何第三方依赖，不改 go.mod，装上就能搜；
//   - FTS5 实现已备好（fts5.go 的 NewFTS5Backend，名字 "fts5"），但**不自建表**：
//     谁要用谁自己 RegisterBackend，并把 FTS5CreateSQL 给出的建表 + 触发器 + 回填
//     语句挂进该模块自己的 core/database 分域迁移；
//   - 运行时两级探测（驱动有没有 fts5 模块、该源虚表在不在）任一不过就逐源自动降级
//     LIKE，只记一次 WARN 日志，不报错、不标 partial、绝不让搜索整块 500；
//   - 换标签编译后本包代码不用改：go test -tags sqlite_fts5 ./core/search/ 已经全绿
//     （含真索引端到端用例）。
//
// ## 禁止事项（写模块时别踩）
//
//   - 不许把用户输入拼进 SQL：值一律参数绑定；表名与列名只能来自代码常量，
//     并且 NewTableSearcher 用白名单正则卡死（见 like.go 顶部三条硬约束）；
//   - 不许逐行回查详情（N+1）：需要的列在一条 SELECT 里取全，跨模块详情让前端按
//     route 自己请求各模块接口；
//   - 不许在包级变量或 init() 里读 version.Ident（底座硬规矩）：本包不内置任何应用身份，
//     表名与模块 ID 全部由调用方传入，动态表名走 TableFunc 每次现算；
//   - 不许在本包写裸业务码：一律引 core/response 的常量（本件目前只用 1004）。
package search
