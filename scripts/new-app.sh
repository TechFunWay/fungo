#!/usr/bin/env bash
# new-app.sh —— 生成一个依赖 Fungo 底座的新应用骨架。
#
# 与 smallgo/scripts/new-app.sh 的区别：那个把框架复制一份当模板，这个只写业务代码，
# 公共能力通过 go.mod 引用 fungo。
#
# 用法：
#   ./scripts/new-app.sh <仓库名> "<显示名>" [默认端口|-] [生成目录] ["<一句话描述>"]
# 例：
 #   ./scripts/new-app.sh notes "我的笔记" 8915
#
 # 端口分配：家族端口按 8900 起顺序取下一个空位，占用情况以父仓库
 # .agents/apps/INDEX.md 的「端口家族」表为准；撞上已占用/预留端口会直接拒绝生成
 # （确认要复用就显式 FORCE_PORT=1）。
# 应用身份与打包元数据的唯一真源是生成的 server/appmanifest.json：
# VERSION / app.json / fnpack/manifest 三份产物由 cmd/gen-manifest 派生，禁止手改；
# 发版只改 appmanifest.json 的 version（+ CHANGELOG.md），然后 make gen。
#
# 生成后自动跑 go mod tidy + go build 自检，失败就保留现场并明确报出失败阶段。
set -euo pipefail

MOD=github.com/TechFunWay/fungo
# 底座版本：发新 tag 后同步这里（父仓库 review 保留项 #7）。
# 要用**未发版**的底座能力（core/daemon、core/businessconfig、整目录数据包…）时，
# 按记忆 fungo-library.md 的口径用 APPFORGE_LOCAL=<fungo 目录> 生成本地 replace，
# 不要提交 replace，发版时改回正式版本号。
LIB_VERSION="${LIB_VERSION:-v0.0.6}"
# 当前模板已改用 core/ 布局（并依赖 core/daemon、core/businessconfig、preset/standard），
# 这些能力从 v0.0.7 起才有；v0.0.6 及之前仍是 kit/ 旧布局，按旧版本号生成会在
# go mod tidy / go build 阶段失败。发 v0.0.7 后把 LIB_VERSION 同步到 >= 这里即可放行。
TEMPLATE_MIN_LIB_VERSION="v0.0.7"

if [[ $# -lt 2 ]]; then
  echo "用法: $0 仓库名 显示名 [默认端口|-] [生成目录]" >&2
  exit 1
fi

NAME=$1
DISPLAY=$2
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT=${4:-"$(dirname "$HERE")/$NAME"}
DESC=${5:-"${DISPLAY}：基于 Fungo 底座的应用（登录、权限、审计、备份、实时、统计由底座提供）"}

# 端口家族表在父仓库；脚手架靠它避免撞端口（本机日常实例按 89xx→99xx 换算，表里
# 出现过的号一律算占用）。
PARENT_DIR="$(dirname "$HERE")"
PORT_TABLE="$PARENT_DIR/.agents/apps/INDEX.md"

# port_used <端口>：家族端口表里是否已有这一行。
port_used() { [[ -f "$PORT_TABLE" ]] && grep -qE "^\| *$1 *\|" "$PORT_TABLE"; }

# version_ge <a> <b>：比较 vX.Y.Z（忽略预发布后缀），a >= b 返回 0。
version_ge() {
	local a=${1#v} b=${2#v}
	a=${a%%-*}; b=${b%%-*}
	local IFS=.
	local -a av=($a) bv=($b)
	local i x y
	for i in 0 1 2; do
		x=${av[i]:-0}; y=${bv[i]:-0}
		x=${x%%[!0-9]*}; y=${y%%[!0-9]*}
		[[ -n $x ]] || x=0
		[[ -n $y ]] || y=0
		if ((10#$x > 10#$y)); then return 0; fi
		if ((10#$x < 10#$y)); then return 1; fi
	done
	return 0
}

# pick_free_port：从 8915 起找第一个未被家族表占用的端口。默认端口以前硬编码 8915，
# points-hub 一占用就得改脚手架、连回归测试一起红；改成查表自取之后，家族再加应用
# 都不用动脚本。表读不到时退回 8915，由下面的冲突门禁兜住。
pick_free_port() {
	local candidate
	for candidate in $(seq 8915 8999); do
		port_used "$candidate" || { printf '%s' "$candidate"; return 0; }
	done
	printf '%s' 8915
}

# 第三个参数传 "-" 表示用默认端口（方便只指定生成目录的调用）。
DEFAULT_PICKED=0
if [[ $# -ge 3 && -n ${3:-} && ${3} != "-" ]]; then
	PORT=$3
else
	PORT=$(pick_free_port)
	DEFAULT_PICKED=1
fi

[[ $NAME =~ ^[a-z][a-z0-9-]{1,30}$ ]] || { echo "仓库名只能是小写字母、数字与连字符且以字母开头: $NAME" >&2; exit 1; }
[[ -n $DISPLAY ]] || { echo "显示名不能为空" >&2; exit 1; }
if [[ $DISPLAY == *$'\n'* || $DISPLAY == *$'\r'* || $DESC == *$'\n'* || $DESC == *$'\r'* ]]; then
	echo "显示名与一句话描述都不能包含换行" >&2
	exit 1
fi
[[ $PORT =~ ^[0-9]{1,5}$ ]] || { echo "端口必须是 1-65535 的数字: $PORT" >&2; exit 1; }
PORT=$((10#$PORT))
((PORT >= 1 && PORT <= 65535)) || { echo "端口必须在 1-65535 之间: $PORT" >&2; exit 1; }
[[ -e $OUT ]] && { echo "目标目录已存在，不覆盖: $OUT" >&2; exit 1; }

# 端口冲突门禁：**显式传进来的**端口若已在家族表里就拒绝生成（默认端口是查表挑出来的，
# 不会撞）。确认要复用某个已占用号时，显式 FORCE_PORT=1 越过这道闸。
if [[ $DEFAULT_PICKED != 1 && -z ${FORCE_PORT:-} ]] && port_used "$PORT"; then
	echo "端口 ${PORT} 已在父仓库端口家族表里登记：$(grep -m1 -E "^\| *${PORT} *\|" "$PORT_TABLE")" >&2
	echo "换一个未占用端口，或确认要复用时用 FORCE_PORT=1 重跑。" >&2
	exit 1
fi

# 底座版本门禁：未指本地底座（APPFORGE_LOCAL）时，钉死的 LIB_VERSION 必须满足模板最低要求，
# 否则生成后 go mod tidy/build 才发现缺包，现场已经落了一堆文件。
if [[ -z "${APPFORGE_LOCAL:-}" ]]; then
	if [[ ! $LIB_VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-].*)?$ ]]; then
		echo "LIB_VERSION 必须是形如 v0.0.7 的版本号（当前：${LIB_VERSION}）" >&2
		exit 1
	fi
	if ! version_ge "$LIB_VERSION" "$TEMPLATE_MIN_LIB_VERSION"; then
		cat >&2 <<EOF
错误：当前脚手架模板需要 fungo ${TEMPLATE_MIN_LIB_VERSION} 及以上（core/ 布局），但 LIB_VERSION=${LIB_VERSION} 是旧版。
直接生成会在自检的 go mod tidy/build 阶段失败。两种做法：
  1. 用本地未发版底座源码生成：APPFORGE_LOCAL=/path/to/fungo $0 ...（开发期保留 go.mod replace，提交前按注释换成正式版本号）；
  2. 等 ${TEMPLATE_MIN_LIB_VERSION} 发布后，把 scripts/new-app.sh 里的 LIB_VERSION 同步到该版本号再生成。
EOF
		exit 1
	fi
fi

PKG=${NAME//-/}
PKG=${PKG//./}
mkdir -p "$OUT/server/$PKG" "$OUT/tmp" "$OUT/scripts" "$OUT/deploy" "$OUT/.gitea/workflows"
: > "$OUT/tmp/.gitkeep"
echo "==> 生成 ${OUT}（Go 包名 ${PKG}，默认端口 ${PORT}）"

# 模板一律用带引号的 heredoc 写，这样 Go 结构体标签里的反引号不会被 shell 吃掉；
# 变量与制表符用占位符替换（BSD sed 不认 \t，所以先用 printf 造一个真制表符）。
TAB=$(printf "\t")

# sed 替换值里的反斜杠、& 和分隔符 | 都有特殊含义，用户输入必须先转义。
sed_replacement() {
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/|/\\|/g' -e 's/&/\\&/g'
}

# 清单是 JSON，不只sed：引号、反斜杠和控制字符必须按 JSON 字符串规则编码。
json_string() {
  local value=$1
  value=${value//\\/\\\\}
  value=${value//\"/\\\"}
  value=${value//$'\t'/\\t}
  value=${value//$'\b'/\\b}
  value=${value//$'\f'/\\f}
  printf '%s' "$value"
}

ESC_DISPLAY=$(sed_replacement "$DISPLAY")
ESC_DESC=$(sed_replacement "$DESC")
ESC_DISPLAY_JSON=$(sed_replacement "$(json_string "$DISPLAY")")
ESC_DESC_JSON=$(sed_replacement "$(json_string "$DESC")")

# 网关前缀（/app/techfunway-<仓库名>）在打包脚本与桌面入口校验里反复出现，统一一个占位符。
 GW="/app/techfunway-${NAME}"
 ESC_GW=$(sed_replacement "$GW")

REPLACE_TARGET=""
if [[ -n "${APPFORGE_LOCAL:-}" ]]; then
  REPLACE_TARGET="$(cd "${APPFORGE_LOCAL}" && pwd)"
  echo "==> 使用本地底座源码：${REPLACE_TARGET}（go.mod 里会加 replace，发版前必须删掉）"
fi

tpl() {
  sed -e "s|@NAME@|$NAME|g" -e "s|@PKG@|$PKG|g" -e "s|@DISPLAY@|$ESC_DISPLAY|g" \
      -e "s|@PORT@|$PORT|g" -e "s|@MOD@|$MOD|g" -e "s|@LIB@|$LIB_VERSION|g" \
      -e "s|@DESC@|$ESC_DESC|g" -e "s|@DISPLAY_JSON@|$ESC_DISPLAY_JSON|g" \
      -e "s|@DESC_JSON@|$ESC_DESC_JSON|g" -e "s|@GW@|$ESC_GW|g" \
      -e "s|@TAB@|$TAB|g"
}

tpl > "$OUT/server/go.mod" <<"GOSRC"
module @NAME@/server

go 1.26.5

require (
    @MOD@ @LIB@
    github.com/gin-gonic/gin v1.12.0
    gorm.io/gorm v1.31.1
)
GOSRC

# 未发版底座能力（core/daemon、core/businessconfig、整目录数据包…）用本地 replace 调试：
if [[ -n "$REPLACE_TARGET" ]]; then
  {
    printf '\n'
    printf '%s\n' '// 本地开发用：指向未发版的底座源码。发版时必须删掉这两行，改成正式版本号引用。'
    printf 'replace %s => %s\n' "$MOD" "$REPLACE_TARGET"
  } >> "$OUT/server/go.mod"
fi

tpl > "$OUT/server/main.go" <<"GOSRC"
package main

import (
@TAB@_ "embed"
@TAB@"fmt"
@TAB@"os"

@TAB@// 空白导入即注册：业务包在自己的 init() 里把模型、配置项与路由挂进底座。
@TAB@_ "@NAME@/server/@PKG@"

@TAB@"@MOD@/core/config"
@TAB@"@MOD@/core/daemon"
@TAB@"@MOD@/core/manifest"
@TAB@// 标准全家桶：一行空白导入即装配可插拔件（空间域、业务配置、家庭时间线、全局
@TAB@// 搜索、通知、备份、自更新、匿名统计）。不需要的件删掉这一行，改成只空白导入
@TAB@// 用得上的那几件（例如 _ "@MOD@/core/backup"）——没导入的件既不建表也不挂路由。
@TAB@_ "@MOD@/preset/standard"
@TAB@"@MOD@/core/server"
)

// appmanifest.json 是应用身份与打包元数据的唯一真源（清单坏了应用起不来，
// 这是特性不是缺陷：绝不带着错误身份继续跑）。
//go:embed appmanifest.json
var manifestData []byte

func main() {
@TAB@// 身份注入只此一处：端口、网关前缀、数据库文件名、发版仓库全部由清单推导。
@TAB@manifest.MustParse(manifestData).Inject()

@TAB@// 守护子命令：<应用> setup / start / stop / restart / status（start 支持 --open）。
@TAB@// 不是这几个子命令时 handled=false，继续走原来的前台启动，已有参数不受影响。
@TAB@// 交互式 setup 与后台守护是全应用规范（父仓库技能 app-setup，2026-12-09）。
@TAB@if handled, err := daemon.HandleCommand(os.Args[1:]); handled {
@TAB@@TAB@if err != nil {
@TAB@@TAB@@TAB@fmt.Fprintln(os.Stderr, err)
@TAB@@TAB@@TAB@os.Exit(1)
@TAB@@TAB@}
@TAB@@TAB@return
@TAB@}

@TAB@config.LoadDotEnv(".env", "server/.env")
@TAB@config.Parse()
@TAB@server.Start()
}
GOSRC

# 平台入口脚本（技能 app-setup）：macOS/Linux 用 .sh，Windows 用 .bat；
# 「启动.bat」双击即首次进 setup、已配置则后台启动并打开浏览器。
mkdir -p "$OUT/scripts/platform"
for pair in "setup.sh:setup" "start.sh:start --open" "stop.sh:stop" "restart.sh:restart" "status.sh:status"; do
  platform_file="${pair%%:*}"
  platform_sub="${pair#*:}"
sed -e "s|@NAME@|$NAME|g" -e "s|@SUB@|$platform_sub|g" > "$OUT/scripts/platform/$platform_file" <<'PLATFORMSH'
#!/usr/bin/env bash
# 交互式 setup 与后台守护入口（父仓库技能 app-setup）。子命令的实现全在底座 core/daemon 里。
set -euo pipefail
SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
# 仓库里脚本住在 scripts/platform/，应用根在上两级；发布包把脚本平铺在二进制旁，根就是脚本目录。
case "$SCRIPT_DIR" in
  */scripts/platform) ROOT_DIR="${SCRIPT_DIR%/scripts/platform}" ;;
  *) ROOT_DIR="$SCRIPT_DIR" ;;
esac
cd "$ROOT_DIR"
BIN="./@NAME@"
[ -x "$BIN" ] || BIN="./tmp/@NAME@"
if [ ! -x "$BIN" ]; then echo "找不到 @NAME@ 可执行文件，先跑 make build" >&2; exit 1; fi
exec "$BIN" @SUB@ "$@"
PLATFORMSH
  chmod +x "$OUT/scripts/platform/$platform_file"
done

# Windows 入口每行都要 CRLF，bat 假定与 exe 放在同一目录（打包脚本负责摆放）。
for pair in "启动.bat:" "setup.bat:setup" "停止.bat:stop"; do
  bat_file="${pair%%:*}"
  bat_sub="${pair#*:}"
  {
    printf '@echo off\r\n'
    printf 'chcp 65001 > nul\r\n'
    printf 'cd /d "%%~dp0"\r\n'
    printf 'if not exist "%s.exe" (echo 找不到 %s.exe，请先把它与本脚本放在同一目录 & pause & exit /b 1)\r\n' "@NAME@" "@NAME@"
    if [ -z "$bat_sub" ]; then
      printf 'if exist "%s.config.json" ("%s.exe" start --open) else ("%s.exe" setup)\r\n' "@NAME@" "@NAME@" "@NAME@"
    else
      printf '"%s.exe" %s\r\n' "@NAME@" "$bat_sub"
    fi
    printf 'pause\r\n'
  } | sed "s|@NAME@|$NAME|g" > "$OUT/scripts/platform/$bat_file"
done


tpl > "$OUT/server/appmanifest.json" <<"GOSRC"
{
  "name": "@NAME@",
  "displayName": "@DISPLAY_JSON@",
  "version": "0.1.0",
  "desc": "@DESC_JSON@",
  "port": @PORT@
}
GOSRC

tpl > "$OUT/server/$PKG/app.go" <<"GOSRC"
package @PKG@

import (
@TAB@"@MOD@/core/apps"
@TAB@"@MOD@/core/businessconfig"
@TAB@"@MOD@/core/database"
@TAB@"@MOD@/core/refuri"
@TAB@"@MOD@/core/search"
@TAB@"@MOD@/core/model"
@TAB@"@MOD@/core/space"
@TAB@"@MOD@/core/sysconfig"

@TAB@"github.com/gin-gonic/gin"
@TAB@"gorm.io/gorm"
)

// init 是本应用与底座的全部接线：注册模型、注册配置项、注册路由。
func init() {
@TAB@database.RegisterModels(&Item{})

@TAB@// 表元数据在 core/model 注册表声明一次（单一真源，2026-12-12）：数据包档位用「提示」——
@TAB@// 上线前打的旧包没这张表属正常，缺失只 WARN 不拦恢复；确有「第一天就该有、缺了就不是
@TAB@// 本应用的库」的表才用 model.BundleRequired（定了不可回退）。这份清单同时是
@TAB@// /api/tables 诊断与将来 cmd/dbmigrate 的数据源。
@TAB@model.Register(model.Spec{Table: "@PKG@_items", Owner: "app:@PKG@", Bundle: model.BundleAdvisory,
@TAB@@TAB@Comment: "@DISPLAY_JSON@ 条目"})

@TAB@sysconfig.RegisterConfig(sysconfig.ConfigDef{
@TAB@@TAB@Key:         "@PKG@_page_size",
@TAB@@TAB@Scope:       sysconfig.ScopeUser,
@TAB@@TAB@Type:        sysconfig.TypeInt,
@TAB@@TAB@Default:     "20",
@TAB@@TAB@Group:       "通用",
@TAB@@TAB@Sort:        10,
@TAB@@TAB@Label:       "@DISPLAY_JSON@ 每页条数",
@TAB@@TAB@Description: "列表分页大小，1 到 100",
@TAB@})

@TAB@// 业务配置：差异化的表现优先「加一条配置」，不要写死、不要复制两套逻辑、不要按版本
@TAB@// 分叉（父仓库 2026-12-10 定调）。默认值必须等于现有行为；管理页按 GET
@TAB@// /api/business-configs 返回的元数据自动渲染，管理员只能改值、不能改键与类型。
@TAB@businessconfig.RegisterDefaults(businessconfig.Def{
@TAB@@TAB@Key:         "@PKG@_list_order",
@TAB@@TAB@Name:        "列表排序",
@TAB@@TAB@Type:        businessconfig.TypeRadio,
@TAB@@TAB@Group:       "基础",
@TAB@@TAB@Description: "列表按什么顺序排；默认保持现状（新条目在前）",
@TAB@@TAB@Enabled:     true,
@TAB@@TAB@Sort:        10,
@TAB@@TAB@Default:     "desc",
@TAB@@TAB@Options: businessconfig.Options{Options: []businessconfig.Option{
@TAB@@TAB@@TAB@{Label: "新条目在前", Value: "desc"},
@TAB@@TAB@@TAB@{Label: "旧条目在前", Value: "asc"},
@TAB@@TAB@}},
@TAB@})

@TAB@apps.Register(apps.App{
@TAB@@TAB@Name:        "@PKG@",
@TAB@@TAB@DisplayName: "@DISPLAY_JSON@",
@TAB@@TAB@RoutePrefix: "/@PKG@",
@TAB@@TAB@NavPosition: 100,
@TAB@@TAB@Summary:     "@DESC_JSON@",
@TAB@@TAB@// 依赖别的模块时才写 Requires，值必须是**已注册的应用自身模块 ID**：
@TAB@@TAB@// 底座会按它做拓扑排序，被依赖模块停用则本模块一并不可用（GET /api/modules
@TAB@@TAB@// 里 available=false 并给出 missing）。指向一个没注册的模块会启动即失败。
@TAB@@TAB@// Requires: []string{"@PKG@_core"},
@TAB@@TAB@// 发布/订阅的事件主题一律「模块.实体.动作」三段，与表前缀、路由前缀同源。
@TAB@@TAB@// 发出去的事件会被底座 core/timeline 自动镜像成家庭时间线行（开关默认关）。
@TAB@@TAB@Events: []apps.EventSpec{
@TAB@@TAB@@TAB@{Topic: "@PKG@.item.created", Publish: true, Description: "新建条目"},
@TAB@@TAB@@TAB@{Topic: "@PKG@.item.deleted", Publish: true, Description: "删除条目"},
@TAB@@TAB@},
@TAB@@TAB@// SetupAuth 挂到认证组：未登录请求由底座中间件直接 401。
@TAB@@TAB@// 公开接口用 Setup，仅管理员接口用 SetupAdmin。
@TAB@@TAB@SetupAuth:     setupRoutes,
@TAB@})

@TAB@// 引用类型登记：别的模块要指向本模块的一条记录时，写 "@PKG@:item:42"（三段式，
@TAB@// core/refuri 统一解析与校验）。通知与时间线的跳转地址由这里的 Route 自动补，
@TAB@// 前端不必硬编码各模块的路由形状。
@TAB@refuri.RegisterEntityType(refuri.Type{
@TAB@@TAB@Module: "@PKG@", Entity: "item", DisplayName: "@DISPLAY_JSON@条目",
@TAB@@TAB@Route: "/@PKG@?id={id}", Description: "本模块的一条记录",
@TAB@})

@TAB@// 全局搜索源：登记之后用户在任何页面搜关键词都能命中本模块。
@TAB@// Visible 是**必填**的——底座不猜权限，谁能看到哪一行必须与列表接口同口径，
@TAB@// 否则搜索就成了越权读取的旁路。全员可见要显式写 Public: true。
@TAB@search.RegisterTable(search.Spec{
@TAB@@TAB@Module: "@PKG@", Kind: "item", Table: "@PKG@_items",
@TAB@@TAB@Title: "title", Subtitle: "note",
@TAB@@TAB@Columns: []search.Column{
@TAB@@TAB@@TAB@{Name: "title", Weight: 3, MaxRunes: 120},
@TAB@@TAB@@TAB@{Name: "note", Weight: 1, MaxRunes: 80},
@TAB@@TAB@},
@TAB@@TAB@Visible: func(tx *gorm.DB, q search.Request) *gorm.DB {
@TAB@@TAB@@TAB@// 与 handleList 同一条口径：只看自己的条目。
@TAB@@TAB@@TAB@return tx.Where("user_id = ?", q.UserID)
@TAB@@TAB@},
@TAB@})
}

// spaceIDOf 取当前空间：空间型应用由底座的当前空间/空间守卫中间件写进上下文，
// 不用空间的单租户应用拿到 0，时间线会把它当「无空间维度」的行处理。
func spaceIDOf(c *gin.Context) uint {
@TAB@return c.GetUint("spaceID")
}

// setupRoutes 收到的 api 已由底座挂好认证与审计中间件。
func setupRoutes(api *gin.RouterGroup, db *gorm.DB) {
@TAB@// CurrentSpaceOptional：能解析出当前空间就写进上下文（空间型应用），
@TAB@// 解析不出也照常放行（单租户小工具）——本模块发事件时带 space_id 全靠它。
@TAB@g := api.Group("/@PKG@", space.CurrentSpaceOptional(db))
@TAB@g.GET("", handleList(db))
@TAB@g.POST("", handleCreate(db))
@TAB@g.PUT("/:id", handleUpdate(db))
@TAB@g.DELETE("/:id", handleDelete(db))
}
GOSRC

tpl > "$OUT/server/$PKG/models.go" <<"GOSRC"
package @PKG@

import "time"

// Item 是示例业务表：按用户隔离。json 标签保持家族 snake_case 口径，
// 前端与测试都按小写字段取数。
type Item struct {
@TAB@ID        uint      `gorm:"primarykey" json:"id"`
@TAB@UserID    uint      `gorm:"index;not null" json:"user_id"`
@TAB@Title     string    `gorm:"size:200;not null" json:"title"`
@TAB@Note      string    `gorm:"size:2000" json:"note"`
@TAB@CreatedAt time.Time `json:"created_at"`
@TAB@UpdatedAt time.Time `json:"updated_at"`
}

// TableName 用模块 ID 做前缀（设计口径：模块 ID 是单一真源——表前缀、路由前缀、
// 事件主题、引用类型全用同一个 ID）。不显式声明的话 GORM 会给出一张叫 items 的表，
// 多模块共用一个库时迟早撞名。
func (Item) TableName() string { return "@PKG@_items" }
GOSRC

tpl > "$OUT/server/$PKG/handler.go" <<"GOSRC"
package @PKG@

import (
@TAB@"strconv"

@TAB@"@MOD@/core/audit"
@TAB@"@MOD@/core/businessconfig"
@TAB@"@MOD@/core/eventbus"
@TAB@"@MOD@/core/response"
@TAB@"@MOD@/core/utils"

@TAB@"github.com/gin-gonic/gin"
@TAB@"gorm.io/gorm"
)

func handleList(db *gorm.DB) gin.HandlerFunc {
@TAB@return func(c *gin.Context) {
@TAB@@TAB@userID := c.GetUint("userID")
@TAB@@TAB@if userID == 0 {
@TAB@@TAB@@TAB@response.ErrorUnauthorized(c, "未授权")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@page, pageSize := utils.NormalizePage(utils.Atoi(c.Query("page"), 1), utils.Atoi(c.Query("pageSize"), 20))

@TAB@@TAB@var total int64
@TAB@@TAB@if err := db.Model(&Item{}).Where("user_id = ?", userID).Count(&total).Error; err != nil {
@TAB@@TAB@@TAB@response.ErrorInternal(c, "统计失败")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@// 读业务配置：库里没有值、或值非法时，helper 内部回落到注册默认值并记日志。
@TAB@@TAB@order := "desc"
@TAB@@TAB@if businessconfig.String(db, "@PKG@_list_order") == "asc" {
@TAB@@TAB@@TAB@order = "asc"
@TAB@@TAB@}
@TAB@@TAB@var items []Item
@TAB@@TAB@if err := db.Where("user_id = ?", userID).Order("id " + order).
@TAB@@TAB@@TAB@Limit(pageSize).Offset(utils.Offset(page, pageSize)).Find(&items).Error; err != nil {
@TAB@@TAB@@TAB@response.ErrorInternal(c, "查询失败")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@response.SuccessPage(c, items, total, page, pageSize)
@TAB@}
}

type itemPayload struct {
@TAB@Title string `json:"title" binding:"required,max=200"`
@TAB@Note  string `json:"note" binding:"max=2000"`
}

func handleCreate(db *gorm.DB) gin.HandlerFunc {
@TAB@return func(c *gin.Context) {
@TAB@@TAB@userID := c.GetUint("userID")
@TAB@@TAB@if userID == 0 {
@TAB@@TAB@@TAB@response.ErrorUnauthorized(c, "未授权")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@var p itemPayload
@TAB@@TAB@if err := c.ShouldBindJSON(&p); err != nil {
@TAB@@TAB@@TAB@response.ErrorBadRequest(c, "标题必填，且不超过 200 字")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@item := Item{UserID: userID, Title: p.Title, Note: p.Note}
@TAB@@TAB@if err := db.Create(&item).Error; err != nil {
@TAB@@TAB@@TAB@response.ErrorInternal(c, "创建失败")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@audit.Log(db, c, "@PKG@_create", "Item", item.ID, p.Title)
@TAB@@TAB@// 发领域事件：主题与 core/apps 里声明的一致，底座的 core/timeline 会自动把它
@TAB@@TAB@// 镜像成时间线行（开关默认关闭）；引用用 core/refuri 的三段式，别的模块不必
@TAB@@TAB@// import 本模块就能回查。事件发失败不影响业务写入——总线自己吞 panic 与错误。
@TAB@@TAB@eventbus.Publish(eventbus.Event{
@TAB@@TAB@@TAB@Topic:   "@PKG@.item.created",
@TAB@@TAB@@TAB@SpaceID: spaceIDOf(c),
@TAB@@TAB@@TAB@ActorID: userID,
@TAB@@TAB@@TAB@RefURI:  "@PKG@:item:" + strconv.FormatUint(uint64(item.ID), 10),
@TAB@@TAB@@TAB@Data:    map[string]interface{}{"title": item.Title},
@TAB@@TAB@})
@TAB@@TAB@response.Success(c, item)
@TAB@}
}

func handleUpdate(db *gorm.DB) gin.HandlerFunc {
@TAB@return func(c *gin.Context) {
@TAB@@TAB@userID := c.GetUint("userID")
@TAB@@TAB@id := utils.Atoi(c.Param("id"), 0)
@TAB@@TAB@var p itemPayload
@TAB@@TAB@if err := c.ShouldBindJSON(&p); err != nil {
@TAB@@TAB@@TAB@response.ErrorBadRequest(c, "标题必填，且不超过 200 字")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@res := db.Model(&Item{}).Where("id = ? AND user_id = ?", id, userID).
@TAB@@TAB@@TAB@Updates(map[string]interface{}{"title": p.Title, "note": p.Note})
@TAB@@TAB@if res.Error != nil {
@TAB@@TAB@@TAB@response.ErrorInternal(c, "更新失败")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@if res.RowsAffected == 0 {
@TAB@@TAB@@TAB@response.ErrorNotFound(c, "记录不存在或无权修改")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@audit.Log(db, c, "@PKG@_update", "Item", uint(id), p.Title)
@TAB@@TAB@response.Success(c, gin.H{"id": id})
@TAB@}
}

func handleDelete(db *gorm.DB) gin.HandlerFunc {
@TAB@return func(c *gin.Context) {
@TAB@@TAB@userID := c.GetUint("userID")
@TAB@@TAB@id := utils.Atoi(c.Param("id"), 0)
@TAB@@TAB@res := db.Where("id = ? AND user_id = ?", id, userID).Delete(&Item{})
@TAB@@TAB@if res.Error != nil {
@TAB@@TAB@@TAB@response.ErrorInternal(c, "删除失败")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@if res.RowsAffected == 0 {
@TAB@@TAB@@TAB@response.ErrorNotFound(c, "记录不存在或无权删除")
@TAB@@TAB@@TAB@return
@TAB@@TAB@}
@TAB@@TAB@audit.Log(db, c, "@PKG@_delete", "Item", uint(id), "")
@TAB@@TAB@eventbus.Publish(eventbus.Event{
@TAB@@TAB@@TAB@Topic:   "@PKG@.item.deleted",
@TAB@@TAB@@TAB@SpaceID: spaceIDOf(c),
@TAB@@TAB@@TAB@ActorID: userID,
@TAB@@TAB@@TAB@RefURI:  "@PKG@:item:" + strconv.Itoa(id),
@TAB@@TAB@})
@TAB@@TAB@response.Success(c, gin.H{"id": id})
@TAB@}
}
GOSRC

# ---------------------------------------------------------------------------
# 发行工具链：三平台安装包、多平台 Docker 镜像、飞牛双入口 fpk。
# 依据父仓库约定：每次打包必须含 Windows/Linux/macOS 三平台产物与签名飞牛包（2026-12-09）；
# 产物名用 macos- 不用 darwin-（2026-12-02）；Go 编译用本机工具链、Linux 走 zig cc，
# 只有构建镜像才用 Docker（2026-12-06）；飞牛包同时带 www/ 与 ui/ 两套前端（2026-12-07 双入口）。
# ---------------------------------------------------------------------------

tpl > "$OUT/scripts/build-all.sh" <<"BUILDALL"
#!/usr/bin/env bash
# 全平台编译打包：Windows / Linux / macOS 三平台产物 + 部署文件，输出 release/v<版本>/。
# 顺序：先本脚本，再 scripts/build-fnpack.sh 与 scripts/build-docker-multi.sh。
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

# 校验和必须在每次追加产物后重算，避免 build-all 先生成、后续 fpk/docker 产物漏进 SHA256SUMS。
update_sha256sums() {
  local dir="$1"
  local tool=""
  if command -v sha256sum >/dev/null 2>&1; then tool="sha256sum"
  elif command -v shasum >/dev/null 2>&1; then tool="shasum -a 256"
  else echo "错误：找不到 sha256sum 或 shasum，无法生成 SHA256SUMS" >&2; return 1; fi
  local -a files=()
  local f base count=0
  for f in "$dir"/*; do
    [ -f "$f" ] || continue
    base="${f##*/}"
    [ "$base" = "SHA256SUMS" ] && continue
    files+=("$base")
    count=$((count + 1))
  done
  [ "$count" -gt 0 ] || return 0
  ( cd "$dir" && $tool "${files[@]}" > SHA256SUMS )
}

# CI / DSH 环境可能把 HOME 指到不可写目录，编译缓存显式落到仓库内。
export GOCACHE="${GOCACHE:-$ROOT_DIR/tmp/gocache}"
mkdir -p "$GOCACHE"

APP_NAME="@NAME@"
PKG_PREFIX="techfunway-@NAME@"
VERSION="$(sed "s/^v//" VERSION | tr -d "[:space:]")"
BUILD_TIME="$(date +%Y-%m-%dT%H:%M:%S)"
GIT_COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
LDFLAGS="-s -w -X @MOD@/core/version.Version=${VERSION} -X @MOD@/core/version.BuildTime=${BUILD_TIME} -X @MOD@/core/version.GitCommit=${GIT_COMMIT} -X @MOD@/core/version.AppName=${PKG_PREFIX}"

find_zig() {
  [ -n "${ZIG:-}" ] && return 0
  for cand in "$ROOT_DIR"/../tmp/tools/zig-*/zig "$HOME/tools/zig/zig" "$(command -v zig 2>/dev/null)"; do
    if [ -n "$cand" ] && [ -x "$cand" ]; then ZIG="$cand"; return 0; fi
  done
  return 1
}

# 二进制按路线 B 从同目录读前端，前端必须先构建。
if [ -d web ]; then
  echo "==> 构建前端（直连版）…"
  VITE_FNOS_APP=false npm --prefix web ci --no-audit --no-fund
  VITE_FNOS_APP=false npm --prefix web run build
  rm -rf server/static/dist
  mkdir -p server/static/dist
  cp -R web/dist/. server/static/dist/
else
  echo "!! 没有 web/ 目录：本次只出后端二进制；前端建好后重跑。" >&2
fi

BUILD_DIR="release/v${VERSION}"
rm -rf "$BUILD_DIR"
mkdir -p "$BUILD_DIR"

for PLATFORM in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  GOOS="${PLATFORM%%/*}"
  GOARCH="${PLATFORM##*/}"
  # 用户只认 macos，不认 Go 的 darwin 叫法；编译仍必须 GOOS=darwin。
  LABEL="${GOOS/darwin/macos}"
  OUTPUT_NAME="${PKG_PREFIX}-v${VERSION}-${LABEL}-${GOARCH}"
  echo "==> ${OUTPUT_NAME}"

  if [ "$GOOS" = "linux" ]; then
    find_zig || { echo "错误：未找到 zig（brew install zig，或设 ZIG=/path/to/zig）" >&2; exit 1; }
    export ZIG_GLOBAL_CACHE_DIR="${ZIG_GLOBAL_CACHE_DIR:-$ROOT_DIR/tmp/zig-cache}"
    export ZIG_LOCAL_CACHE_DIR="${ZIG_LOCAL_CACHE_DIR:-$ROOT_DIR/tmp/zig-cache-local}"
    mkdir -p "$ZIG_GLOBAL_CACHE_DIR" "$ZIG_LOCAL_CACHE_DIR"
    if [ "$GOARCH" = "amd64" ]; then ZIG_TARGET="x86_64-linux-musl"; else ZIG_TARGET="aarch64-linux-musl"; fi
    ( cd server && CGO_ENABLED=1 GOOS=linux GOARCH="$GOARCH" CC="$ZIG cc -target $ZIG_TARGET" \
        go build -ldflags "${LDFLAGS} -linkmode external -extldflags -static" -o "../tmp/${OUTPUT_NAME}" . )
  elif [ "$GOOS" = "windows" ]; then
    command -v x86_64-w64-mingw32-gcc >/dev/null || { echo "错误：先 brew install mingw-w64" >&2; exit 1; }
    ( cd server && CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32-gcc \
        go build -ldflags "${LDFLAGS} -extldflags -static" -o "../tmp/${OUTPUT_NAME}.exe" . )
  else
    ( cd server && CGO_ENABLED=1 GOOS=darwin GOARCH="$GOARCH" go build -ldflags "$LDFLAGS" -o "../tmp/${OUTPUT_NAME}" . )
  fi

  STAGE="${BUILD_DIR}/${OUTPUT_NAME}"
  mkdir -p "$STAGE"
  if [ "$GOOS" = "windows" ]; then
    cp "tmp/${OUTPUT_NAME}.exe" "${STAGE}/${APP_NAME}.exe"
    rm -f "tmp/${OUTPUT_NAME}.exe"
  else
    cp "tmp/${OUTPUT_NAME}" "${STAGE}/${APP_NAME}"
    rm -f "tmp/${OUTPUT_NAME}"
  fi
  if [ -d server/static/dist ]; then
    cp -R server/static/dist "${STAGE}/www"
  fi
  # 平台入口脚本与二进制同目录：Windows 双击「启动.bat」才成立（技能 app-setup）。
  if [ -d scripts/platform ]; then
    cp scripts/platform/* "${STAGE}/"
    chmod +x "${STAGE}"/*.sh 2>/dev/null || true
  fi
  find "$STAGE" -name ".DS_Store" -delete

  cd "$BUILD_DIR"
  if [ "$GOOS" = "windows" ]; then
    zip -qr "${OUTPUT_NAME}.zip" "${OUTPUT_NAME}"
  else
    COPYFILE_DISABLE=1 tar czf "${OUTPUT_NAME}.tar.gz" "${OUTPUT_NAME}"
  fi
  cd "$ROOT_DIR"
  rm -rf "$STAGE"
done

if [ -f deploy/docker-compose.yml ]; then
  sed "s|techfunways/@NAME@:latest|techfunways/@NAME@:v${VERSION}|g" deploy/docker-compose.yml > "${BUILD_DIR}/docker-compose.v${VERSION}.yml"
  cp deploy/docker-compose.yml "${BUILD_DIR}/docker-compose.latest.yml"
fi
cp CHANGELOG.md "${BUILD_DIR}/CHANGELOG.md"
if [ -f scripts/RELEASE-README.txt ]; then
  cp scripts/RELEASE-README.txt "${BUILD_DIR}/"
fi
update_sha256sums "$BUILD_DIR"

echo "==> 三平台产物完成：${BUILD_DIR}/"
ls -lh "$BUILD_DIR"
BUILDALL

chmod +x "$OUT/scripts/build-all.sh"

tpl > "$OUT/scripts/build-docker-multi.sh" <<"BUILDDOCKER"
#!/usr/bin/env bash
# 多平台镜像（linux/amd64 + linux/arm64）导出单一 OCI 归档，不推远端。
# 产物名带 docker- 前缀：有人把它当飞牛包导入过，报「格式错误」（2026-12-02 实测）。
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

# 校验和必须在每次追加产物后重算，避免 build-all 先生成、后续 fpk/docker 产物漏进 SHA256SUMS。
update_sha256sums() {
  local dir="$1"
  local tool=""
  if command -v sha256sum >/dev/null 2>&1; then tool="sha256sum"
  elif command -v shasum >/dev/null 2>&1; then tool="shasum -a 256"
  else echo "错误：找不到 sha256sum 或 shasum，无法生成 SHA256SUMS" >&2; return 1; fi
  local -a files=()
  local f base count=0
  for f in "$dir"/*; do
    [ -f "$f" ] || continue
    base="${f##*/}"
    [ "$base" = "SHA256SUMS" ] && continue
    files+=("$base")
    count=$((count + 1))
  done
  [ "$count" -gt 0 ] || return 0
  ( cd "$dir" && $tool "${files[@]}" > SHA256SUMS )
}

IMAGE="techfunways/@NAME@"
BUILDER="techfunway-@NAME@-multiarch"
VERSION="$(sed "s/^v//" VERSION | tr -d "[:space:]")"
OUTPUT_DIR="release/v${VERSION}"
OUTPUT_FILE="${OUTPUT_DIR}/techfunway-@NAME@-v${VERSION}-docker-multiarch.oci.tar"

command -v docker >/dev/null || { echo "错误：构建镜像需要 Docker（编译 Go 不用 Docker）" >&2; exit 1; }
mkdir -p "$OUTPUT_DIR"
rm -f "$OUTPUT_FILE"

# 合并 manifest 的单一 OCI 归档必须用 docker-container 驱动。
docker buildx inspect "$BUILDER" >/dev/null 2>&1 || docker buildx create --name "$BUILDER" --driver docker-container --use >/dev/null

docker buildx build \
  --builder "$BUILDER" \
  --platform linux/amd64,linux/arm64 \
  --build-arg "VERSION=${VERSION}" \
  --build-arg "APK_MIRROR=${APK_MIRROR:-}" \
  -t "${IMAGE}:v${VERSION}" -t "${IMAGE}:latest" \
  --output "type=oci,dest=${OUTPUT_FILE}" \
  .

update_sha256sums "$OUTPUT_DIR"

echo "==> 镜像归档：${OUTPUT_FILE}"
echo "推 Docker Hub：.agents/skills/app-release/scripts/push-dockerhub.sh @NAME@ ${VERSION} ${OUTPUT_FILE}"
BUILDDOCKER

tpl > "$OUT/scripts/build-fnpack.sh" <<"BUILDFNPACK"
#!/usr/bin/env bash
# 飞牛 fpk（x86_64 + arm64、签名），并同时带两套前端（2026-12-07 双入口定调）：
#   app/www —— 直连端口版：应用自身账号，Vite base 为 /
#   app/ui  —— 网关前缀版：飞牛注入身份，Vite base 为 @GW@/
# 用法: ./scripts/build-fnpack.sh [amd64|arm64|both]
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"
export GOCACHE="${GOCACHE:-$ROOT_DIR/tmp/gocache}"
mkdir -p "$GOCACHE"

# 校验和必须在每次追加产物后重算，避免 build-all 先生成、后续 fpk/docker 产物漏进 SHA256SUMS。
update_sha256sums() {
  local dir="$1"
  local tool=""
  if command -v sha256sum >/dev/null 2>&1; then tool="sha256sum"
  elif command -v shasum >/dev/null 2>&1; then tool="shasum -a 256"
  else echo "错误：找不到 sha256sum 或 shasum，无法生成 SHA256SUMS" >&2; return 1; fi
  local -a files=()
  local f base count=0
  for f in "$dir"/*; do
    [ -f "$f" ] || continue
    base="${f##*/}"
    [ "$base" = "SHA256SUMS" ] && continue
    files+=("$base")
    count=$((count + 1))
  done
  [ "$count" -gt 0 ] || return 0
  ( cd "$dir" && $tool "${files[@]}" > SHA256SUMS )
}

fnpack_build() {
  command -v fnpack >/dev/null 2>&1 || { echo "错误：未找到 fnpack 命令（需要 1.3.3+）" >&2; return 1; }
  if ! fnpack cert --help >/dev/null 2>&1; then
    echo "错误：fnpack 缺少 cert 子命令（需要 fnpack 1.3.3+），不产出无法签名的包" >&2
    return 1
  fi
  if fnpack cert status 2>&1 | grep -qi "not configured"; then
    if [ "${FNPACK_ALLOW_UNSIGNED:-}" = "1" ]; then
      echo "⚠️  未导入飞牛开发者证书，按 FNPACK_ALLOW_UNSIGNED=1 产出 --nosign 调试包（此包不能提交上架）" >&2
      fnpack build --nosign
    else
      echo "错误：未导入飞牛开发者证书，拒绝产出未签名包；本地调试请显式设 FNPACK_ALLOW_UNSIGNED=1" >&2
      return 1
    fi
  else
    fnpack build
  fi
}

TARGETS="${1:-both}"
if [ -z "${ZIG:-}" ]; then
  for cand in "$ROOT_DIR"/../tmp/tools/zig-*/zig "$HOME/tools/zig/zig" "$(command -v zig 2>/dev/null)"; do
    if [ -n "$cand" ] && [ -x "$cand" ]; then ZIG="$cand"; break; fi
  done
fi
[ -n "${ZIG:-}" ] && [ -x "$ZIG" ] || { echo "错误：未找到 zig（brew install zig，或设 ZIG=/path/to/zig）" >&2; exit 1; }
export ZIG_GLOBAL_CACHE_DIR="${ZIG_GLOBAL_CACHE_DIR:-$ROOT_DIR/tmp/zig-cache}"
export ZIG_LOCAL_CACHE_DIR="${ZIG_LOCAL_CACHE_DIR:-$ROOT_DIR/tmp/zig-cache-local}"
mkdir -p "$ZIG_GLOBAL_CACHE_DIR" "$ZIG_LOCAL_CACHE_DIR"

FNOS_PKG_NAME="techfunway-@NAME@"
# VERSION 文件写 v0.1.0；这里必须剥掉前导 v，否则 release 目录会变成 vv0.1.0，
# 而且 -X version.Version 注入「v0.1.0」，与 build-all / docker 产物报的「0.1.0」对不上
# （2026-12-14 points-hub 打飞牛包实测；产物名再手动加回 v，与 rental 等存量脚本同一口径）。
VERSION="$(sed "s/^v//" VERSION | tr -d "[:space:]")"
BUILD_TIME="$(date +%Y-%m-%dT%H:%M:%S)"
GIT_COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
LDFLAGS="-s -w -X @MOD@/core/version.Version=${VERSION} -X @MOD@/core/version.BuildTime=${BUILD_TIME} -X @MOD@/core/version.GitCommit=${GIT_COMMIT} -X @MOD@/core/version.AppName=${FNOS_PKG_NAME}"

[ -d web ] || { echo "错误：飞牛包必须同时带 www/ 与 ui/ 两套前端，先建 web/ 再打包。" >&2; exit 1; }
for icon in fnpack/ICON.PNG fnpack/ICON_256.PNG; do
  [ -f "$icon" ] || { echo "错误：缺 $icon，先按技能 icon-design 渲染图标。" >&2; exit 1; }
done

echo "==> 构建两套前端…"
rm -rf tmp/fnos-direct-web tmp/fnos-gateway-web
mkdir -p tmp/fnos-direct-web tmp/fnos-gateway-web
npm --prefix web ci --no-audit --no-fund >/dev/null
VITE_FNOS_APP=false npm --prefix web run build >/dev/null
cp -R web/dist/. tmp/fnos-direct-web/
VITE_FNOS_APP=true VITE_BASE_PATH="@GW@/" npm --prefix web run build >/dev/null
cp -R web/dist/. tmp/fnos-gateway-web/

BUILD_DIR="release/v${VERSION}"
mkdir -p "$BUILD_DIR"

build_one() {
  ARCH="$1"; FILE_ARCH="$2"; ZTARGET="$3"; FNOS_PLATFORM="$4"
  echo "==> 编译 linux/${ARCH}（zig cc）…"
  ( cd server && CGO_ENABLED=1 GOOS=linux GOARCH="${ARCH}" CC="${ZIG} cc -target ${ZTARGET}" \
      go build -ldflags "${LDFLAGS} -linkmode external -extldflags -static" -o "../tmp/@NAME@-linux-${ARCH}" . )

  PACK="${BUILD_DIR}/@NAME@_${ARCH}"
  rm -rf "${PACK}"
  mkdir -p "${PACK}/app"
  cp -r fnpack/cmd fnpack/config fnpack/wizard "${PACK}/"
  cp -r fnpack/app/ui "${PACK}/app/"
  cp fnpack/ICON.PNG fnpack/ICON_256.PNG "${PACK}/"
  cp "tmp/@NAME@-linux-${ARCH}" "${PACK}/app/@NAME@"
  chmod +x "${PACK}/app/@NAME@"
  cp -R tmp/fnos-direct-web/. "${PACK}/app/www/"
  cp -R tmp/fnos-gateway-web/. "${PACK}/app/ui/"
  sed "s|^platform.*|platform                   = ${FNOS_PLATFORM}|" fnpack/manifest > "${PACK}/manifest"
  if ! sed -i "" "s|^version.*|version                    = ${VERSION}|" "${PACK}/manifest" 2>/dev/null; then
    sed -i "s|^version.*|version                    = ${VERSION}|" "${PACK}/manifest"
  fi
  find "${PACK}" -name ".DS_Store" -delete

  ( cd "${PACK}" && fnpack_build )
  if [ -f "${PACK}/${FNOS_PKG_NAME}.fpk" ]; then
    mv "${PACK}/${FNOS_PKG_NAME}.fpk" "${BUILD_DIR}/${FNOS_PKG_NAME}_v${VERSION}_${FILE_ARCH}.fpk"
  elif [ -f "${BUILD_DIR}/${FNOS_PKG_NAME}.fpk" ]; then
    mv "${BUILD_DIR}/${FNOS_PKG_NAME}.fpk" "${BUILD_DIR}/${FNOS_PKG_NAME}_v${VERSION}_${FILE_ARCH}.fpk"
  else
    echo "错误：没找到打出来的 fpk" >&2
    return 1
  fi
  rm -rf "${PACK}" "tmp/@NAME@-linux-${ARCH}"
  echo "完成 ${FNOS_PKG_NAME}_v${VERSION}_${FILE_ARCH}.fpk"
}

case "${TARGETS}" in
  amd64|x86) build_one amd64 x86 x86_64-linux-musl x86 ;;
  arm64)     build_one arm64 arm64 aarch64-linux-musl arm ;;
  both)      build_one amd64 x86 x86_64-linux-musl x86; build_one arm64 arm64 aarch64-linux-musl arm ;;
  *) echo "用法: $0 [amd64|arm64|both]" >&2; exit 1 ;;
esac

update_sha256sums "$BUILD_DIR"

rm -rf tmp/fnos-direct-web tmp/fnos-gateway-web
echo "==> 飞牛包完成：" && ls -lh "${BUILD_DIR}"/*.fpk
BUILDFNPACK

chmod +x "$OUT/scripts/build-docker-multi.sh" "$OUT/scripts/build-fnpack.sh"

tpl > "$OUT/scripts/RELEASE-README.txt" <<"RELREADME"
这是 @DISPLAY@（@NAME@）的发行目录。每个文件是什么、哪个能装飞牛：

  techfunway-@NAME@-v<版本>-windows-amd64.zip        Windows：解压后跑「启动.bat」，或命令行 @NAME@ start
  techfunway-@NAME@-v<版本>-macos-<架构>.tar.gz      macOS：解压后 ./@NAME@ start（这是网页服务，不是双击运行的程序）
  techfunway-@NAME@-v<版本>-linux-<架构>.tar.gz      Linux：解压后 ./@NAME@ start
  techfunway-@NAME@_v<版本>_x86.fpk / _arm64.fpk      飞牛 fnOS 应用中心安装包：只有 .fpk 能装飞牛
  techfunway-@NAME@-v<版本>-docker-multiarch.oci.tar  Docker 镜像归档：不是飞牛包，别导入应用中心
  docker-compose.v<版本>.yml                         Docker 编排，钉死本版本（推荐）
  docker-compose.latest.yml                          Docker 编排，跟随最新版
  CHANGELOG.md                                       本版本更新日志
  SHA256SUMS                                         校验和：shasum -a 256 -c SHA256SUMS

第一次用请先跑交互式 setup（逐项确认端口与数据目录），或直接看 README 的「安装与使用（零基础照着做）」。
RELREADME

tpl > "$OUT/Dockerfile" <<"DOCKERFILE"
# 多阶段：Node 构建前端 → Go 构建后端（CGO + SQLite）→ Alpine 运行。
# 只有构建镜像才用 Docker；日常编译走本机工具链（scripts/build-all.sh）。
ARG VERSION=dev
ARG APK_MIRROR=

FROM node:22-alpine AS frontend
WORKDIR /src/web
COPY web/package*.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
ENV VITE_FNOS_APP=false
RUN npm run build

FROM golang:1.26-alpine AS backend
ARG VERSION
ARG APK_MIRROR=
RUN if [ -n "$APK_MIRROR" ]; then sed -i "s#https://dl-cdn.alpinelinux.org/alpine#$APK_MIRROR#" /etc/apk/repositories; fi \
    && apk add --no-cache gcc musl-dev
WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
RUN CGO_ENABLED=1 go build \
    -ldflags "-s -w -X @MOD@/core/version.Version=${VERSION} -X @MOD@/core/version.AppName=techfunway-@NAME@" \
    -o /out/@NAME@ .

FROM alpine:3.20
ARG APK_MIRROR=
ENV TZ=Asia/Shanghai
RUN if [ -n "$APK_MIRROR" ]; then sed -i "s#https://dl-cdn.alpinelinux.org/alpine#$APK_MIRROR#" /etc/apk/repositories; fi \
    && apk add --no-cache ca-certificates tzdata wget \
    && adduser -D -u 1000 appuser
WORKDIR /app
COPY --from=backend /out/@NAME@ ./@NAME@
COPY --from=frontend /src/web/dist ./www
RUN mkdir -p /app/data && chown -R appuser:appuser /app
USER appuser
EXPOSE @PORT@
VOLUME ["/app/data"]
ENTRYPOINT ["/app/@NAME@"]
CMD ["-port", "@PORT@", "-data-dir", "/app/data", "-web-dir", "/app/www", "-device-type", "docker"]
DOCKERFILE

tpl > "$OUT/deploy/docker-compose.yml" <<"COMPOSEV"
services:
  @NAME@:
    image: techfunways/@NAME@:latest
    container_name: @NAME@
    restart: unless-stopped
    ports:
      - "@PORT@:@PORT@"
    volumes:
      - ./data:/app/data
    environment:
      TZ: Asia/Shanghai
      DEVICE_TYPE: docker
    healthcheck:
      test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:@PORT@/api/health | grep -q ok"]
      interval: 30s
      timeout: 3s
      retries: 3
COMPOSEV

tpl > "$OUT/deploy/docker-compose.latest.yml" <<"COMPOSEL"
services:
  @NAME@:
    image: techfunways/@NAME@:latest
    container_name: @NAME@
    restart: unless-stopped
    ports:
      - "@PORT@:@PORT@"
    volumes:
      - ./data:/app/data
    environment:
      TZ: Asia/Shanghai
      DEVICE_TYPE: docker
COMPOSEL

tpl > "$OUT/.gitignore" <<"GOSRC"
tmp/*
!tmp/.gitkeep
data/
db/
logs/
uploads/
dist/
build/
release/
node_modules/
*.fpk
*.db
*.log
.DS_Store
.idea/
.zcode/
.mimocode/
GOSRC

tpl > "$OUT/CHANGELOG.md" <<"GOSRC"
# @DISPLAY@ 更新日志

## v0.1.0（未发布）

### 新增

- 基于 Fungo 底座的首个骨架：条目列表、新建、修改、删除，按用户隔离。
GOSRC

tpl > "$OUT/README.md" <<"GOSRC"
# @DISPLAY@（@NAME@）

基于 Fungo 底座的应用：账号与登录、角色权限、系统配置、审计、备份与上传恢复、自更新、
实时通道、匿名统计都来自依赖 @MOD@，本仓库只有业务代码。

```bash
cd server && go mod tidy && go run . -port @PORT@ -data-dir ../data -log-console
make build && make run   # 构建前自动校验打包元数据与 appmanifest.json 一致
make gen                 # 从 server/appmanifest.json 重新派生 VERSION / app.json / fnpack/manifest
```

## 安装与使用（零基础照着做）

> 它是一个**网页服务**，不是双击就能用的程序：装完先启动，再用浏览器打开页面。
> 下面是骨架，起仓后请按技能 `readme-install-guide` 把九节补全（破除「双击」误解 →
> 选安装方式 → Windows → macOS → Linux → Docker → 飞牛 fpk → 启动参数逐项大白话 →
> 数据备份与升级 → 常见问题）。

| 方式 | 拿到的文件 | 启动后访问 |
|---|---|---|
| Windows | `techfunway-@NAME@-v<版本>-windows-amd64.zip` | 解压后运行 `启动.bat`，浏览器开 `http://localhost:@PORT@` |
| macOS | `techfunway-@NAME@-v<版本>-macos-<架构>.tar.gz` | `tar xzf …` → `./@NAME@ setup` → `./@NAME@ start --open` |
| Linux | `techfunway-@NAME@-v<版本>-linux-<架构>.tar.gz` | 同上 |
| Docker | `docker-compose.v<版本>.yml` | `docker compose up -d` |
| 飞牛 fnOS | `techfunway-@NAME@_v<版本>_x86.fpk` 或 `_arm64.fpk` | 应用中心手动安装，从飞牛桌面打开 |

**只有 `.fpk` 能装飞牛**；`-docker-multiarch.oci.tar` 是 Docker 镜像归档，
导入应用中心会报「格式错误」。
GOSRC

tpl > "$OUT/AGENTS.md" <<"GOSRC"
# @DISPLAY@（@NAME@）

- 底座：依赖 `@MOD@`；公共能力一律复用，**不要把框架代码复制回本仓库**。
- 业务代码在 `server/@PKG@/`，通过 `apps.Register` 自注册；当前用户取 `c.GetUint("userID")`。
- 应用身份与打包元数据只在 `server/appmanifest.json` 声明一次（包名 techfunway-@NAME@、
  端口 @PORT@、网关前缀、版本、描述、发版仓库全部由它推导）。
- VERSION / app.json / fnpack/manifest 是派生产物，**禁止手改**：改完清单跑 `make gen`，
  `make build` 与 CI 都会用 `make check-meta` 做一致性门禁。
- 发版流程：改 `server/appmanifest.json` 的 version + 写 `CHANGELOG.md` 新小节 → `make gen`。
- fnpack 全目录（manifest + 生命周期脚本 + wizard + 桌面入口）都是清单派生产物，禁止手改；
  只有图标需要人工按技能 `icon-design` 放入 fnpack/ICON*.PNG 与 app/ui/images/。
- 提交备注：`类型(@DISPLAY@)：备注`，全中文两字类型，见技能 `commit-notes`。

## 家族硬约束（起仓第一天就要对，别等 review 返工）

- **飞牛双入口**（2026-12-07）：直连 TCP 只跑 `/api/*` 与 www/ 前端（应用自身账号，
  主动剥离 `X-Trim-*`，未知 API 一律 404 不回落 SPA）；网关 socket 只跑 `@GW@/api/*`
  与 ui/ 前端（飞牛注入身份）。底座已内建：同时传 `-web-dir` 与 `-gateway-web-dir`
  且两者不同即自动启用，**应用侧不要再自己拆路由**。
- **交互式 setup 与后台守护**（2026-12-09，技能 app-setup）：`setup / start / stop /
  restart / status` 与 `start --open`；配置存 `@NAME@.config.json`（0600、原子写），
  PID 与日志落数据目录，启动后轮询 `/api/health` 就绪才算起来；停止前核对 PID 不误杀；
  Windows 用 `启动.bat / setup.bat / 停止.bat`。
- **前端**：禁止 `alert() / confirm() / prompt()`（用 ConfirmDialog / Toast / Modal）；
  手机端一切控件紧凑（按钮 32~36px、卡片 p-2.5、输入框字号仍 ≥16px、触控热区 ≥40px）；
  宽屏内页铺满侧栏之外的全部宽度，不要收窄成窄栏居中；登录用原生 `<form @submit.prevent>`
  + `type="submit"` 让回车可提交（同表单其他按钮写 `type="button"`）；注册页
  「首次使用说明」默认折叠。见技能 `mobile-ui`。
- **打包与发版**（技能 app-release）：每次打包都要 Windows/Linux/macOS 三平台产物 +
  签名飞牛包（x86/arm64），缺任一平台不得交付；产物名用 `macos-` 不用 `darwin-`；
  镜像归档名带 `docker-` 前缀；发版必须推 Docker Hub 的 `v<版本>` 与 `latest` 两个 tag
  并回拉验证；飞牛更新日志首行写版本号、四节齐全、不写「支持作者」。
- **数据**：备份必须可恢复且支持本地上传恢复（技能 `backup-restore`）；迁移与升级要
  整目录保护（库 + uploads/附件一起）、可校验、可回滚（2026-12-09）。
- **差异化需求用业务配置控制**（2026-12-10）：同一功能因房东/场景不同要开关或调参时，
  加一条业务配置，不要写死、不要复制两套逻辑，默认值必须保持现有行为。
- **验收顺序**（2026-12-05）：先用默认端口 @PORT@ 本机起服务、无头浏览器真实点击，
  再打飞牛包装到 151 x86 与 30 ARM 复核；本机 `99xx` 常驻实例不能代替 `89xx` 验收。
- **交付前七维复查**：对需求 / 看边界 / 查安全 / 评性能 / 审可维护性 / 补测试 / 做监控，
  证据写进需求清单与应用档案（父仓库 AGENTS.md 第十节）。
GOSRC

tpl > "$OUT/Makefile" <<"GOSRC"
GO ?= go
APP := @NAME@
LDFLAGS := -s -w -X @MOD@/core/version.Version=$(shell cat VERSION) -X @MOD@/core/version.AppName=techfunway-@NAME@

# APPFORGE_DIR：底座仓库的本地位置，用来调前端门禁脚本；换机器时改这里或传变量。
APPFORGE_DIR ?= ../fungo

.PHONY: build build-web build-linux build-all build-docker build-docker-multi fnpack run setup start stop restart status test test-race web-check vet tidy gen check-meta
# gen：从 server/appmanifest.json（+ CHANGELOG.md）派生 VERSION / app.json / fnpack/manifest
gen:
@TAB@cd server && $(GO) run @MOD@/cmd/gen-manifest -dir .. -write
# check-meta：构建期一致性门禁（产物与真源漂移就失败，CI 必跑）
check-meta:
@TAB@cd server && $(GO) run @MOD@/cmd/gen-manifest -dir .. -check
build: check-meta
@TAB@cd server && CGO_ENABLED=1 $(GO) build -ldflags "$(LDFLAGS)" -o ../tmp/$(APP) .
# build-web：只构建直连版前端（桌面与 Docker 的静态资源都来自这里）
build-web:
@TAB@VITE_FNOS_APP=false npm --prefix web ci --no-audit --no-fund
@TAB@VITE_FNOS_APP=false npm --prefix web run build
@TAB@rm -rf server/static/dist
@TAB@mkdir -p server/static/dist
@TAB@cp -R web/dist/. server/static/dist/
# build-linux：本机架构 Linux 二进制，快速验证迁移与 CGO；正式产物走 build-all
build-linux:
@TAB@cd server && CGO_ENABLED=1 GOOS=linux GOARCH=amd64 $(GO) build -ldflags "$(LDFLAGS)" -o ../tmp/$(APP)-linux-amd64 .
# build-all：Windows / Linux / macOS 三平台产物（2026-12-09 硬要求，测试包也不豁免）
build-all: check-meta
@TAB@bash scripts/build-all.sh
# 只有构建镜像才用 Docker；编译 Go 一律本机工具链（2026-12-06 定调）
build-docker:
@TAB@docker build -t techfunways/@NAME@:$(shell sed 's/^v//' VERSION) -t techfunways/@NAME@:latest .
build-docker-multi:
@TAB@bash scripts/build-docker-multi.sh
# fnpack：飞牛 x86_64 + arm64 签名包，带 www/ 与 ui/ 两套前端（2026-12-07 双入口）
fnpack: check-meta
@TAB@bash scripts/build-fnpack.sh both
run: build
@TAB@./tmp/$(APP) -port @PORT@ -data-dir ./data -log-console
# setup：交互式配置向导（监听地址、端口、数据目录、前端目录、上传目录、日志模式…），
# 实现全在底座 core/daemon 里，本仓库不写守护代码（技能 app-setup）。
setup: build
@TAB@./tmp/$(APP) setup
start: build
@TAB@./tmp/$(APP) start --open
stop:
@TAB@./tmp/$(APP) stop
restart:
@TAB@./tmp/$(APP) restart
status:
@TAB@./tmp/$(APP) status
test:
@TAB@cd server && $(GO) test ./...
# test-race：并发件（实时、调度、备份、通知）必须过竞态
test-race:
@TAB@cd server && $(GO) test -race -count=1 ./...
# web-check：跑家族前端硬约束门禁（禁原生弹窗、登录回车提交、输入框字号、图标热区）。
# 命中就按报告逐条改，不要关掉门禁。
web-check:
@TAB@node $(APPFORGE_DIR)/scripts/check-web-conventions.mjs web/src
vet:
@TAB@cd server && $(GO) vet ./...
tidy:
@TAB@cd server && $(GO) mod tidy
GOSRC

tpl > "$OUT/.gitea/workflows/ci.yml" <<"GOSRC"
name: CI

on:
  push:
    branches: [main]
  pull_request:

jobs:
  go:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: "1.26"
      - name: 离线内网构建时才需要改写公共库地址
        run: |
          if [ -n "${APPFORGE_SSH:-}" ]; then git config --global url."$APPFORGE_SSH".insteadOf https://github.com/TechFunWay/fungo; fi
      - run: cd server && go mod tidy
      - run: cd server && go vet ./...
      - name: 打包元数据与真源一致性门禁
        run: cd server && go run @MOD@/cmd/gen-manifest -dir .. -check
      - run: cd server && go build ./...
      - name: 单测（含竞态）
        run: cd server && go test -race -count=1 ./...
      - name: 前端硬约束门禁（找不到底座脚本就明确跳过）
        run: |
          DIR="${APPFORGE_DIR:-../fungo}"
          if [ -f "$DIR/scripts/check-web-conventions.mjs" ]; then
            node "$DIR/scripts/check-web-conventions.mjs" web/src
          else
            echo "跳过前端门禁：把 APPFORGE_DIR 指到 fungo 仓库即可启用"
          fi
      - name: 桌面交叉编译冒烟（CGO 关掉只验语法与依赖）
        run: |
          cd server
          CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o /dev/null ./...
          CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o /dev/null ./...
GOSRC

# 顺序有讲究：go run 依赖 go.sum，必须先 tidy 再调 gen-manifest。
echo "==> 自检：整理格式 + go mod tidy + 派生元数据 + go build + 一致性校验"
cd "$OUT/server"
gofmt -w .
gen_manifest() { go run "${MOD}/cmd/gen-manifest" -dir .. "$@"; }
self_check_failed() {
  echo "!! 自检阶段失败：$1。生成目录已保留在 ${OUT}，可根据上方错误排查。" >&2
  exit 2
}
go mod tidy || self_check_failed "go mod tidy"
gen_manifest -write || self_check_failed "派生打包元数据"
go build ./... || self_check_failed "go build ./..."
gen_manifest -check || self_check_failed "打包元数据一致性校验"
# 发行工具链自检：文件齐、脚本能过 bash -n、模板占位符没有漏网的。
# 只验脚手架自己产出的文件；VERSION / app.json / fnpack 全目录由 gen-manifest 派生，
# 上面已经用 gen_manifest -check 验过一致性。
for required in CHANGELOG.md README.md AGENTS.md Dockerfile Makefile \
  scripts/build-all.sh scripts/build-docker-multi.sh scripts/build-fnpack.sh scripts/RELEASE-README.txt \
  deploy/docker-compose.yml deploy/docker-compose.latest.yml; do
  [[ -f "$OUT/$required" ]] || self_check_failed "缺生成文件 $required"
done
for script in "$OUT"/scripts/*.sh "$OUT"/scripts/platform/*.sh; do
  bash -n "$script" || self_check_failed "脚本语法 $script"
done
# Windows 入口必须是 CRLF，且三个脚本齐备（技能 app-setup 的平台入口一节）。
for bat in "启动.bat" "setup.bat" "停止.bat"; do
  [[ -f "$OUT/scripts/platform/$bat" ]] || self_check_failed "缺 $bat"
  if [[ "$(head -1 "$OUT/scripts/platform/$bat" | tr -d '\r')" == "$(head -1 "$OUT/scripts/platform/$bat")" ]]; then
    self_check_failed "$bat 不是 CRLF 换行"
  fi
done
for derived in "$OUT"/Dockerfile "$OUT"/deploy/docker-compose.yml "$OUT"/deploy/docker-compose.latest.yml "$OUT"/Makefile "$OUT"/.gitea/workflows/ci.yml "$OUT"/scripts/build-all.sh "$OUT"/scripts/build-fnpack.sh "$OUT"/scripts/build-docker-multi.sh; do
  if grep -q "@NAME@\|@MOD@\|@PORT@\|@GW@\|@DISPLAY@" "$derived"; then
    self_check_failed "模板占位符残留 $derived"
  fi
done
echo "==> 通过（VERSION / app.json / fnpack 全目录 / 发行脚本 / compose 都已生成并校验）"

cat <<"GOSRC"

生成完成。已就绪：
  server/appmanifest.json   身份与元数据唯一真源（VERSION / app.json / fnpack/manifest 由它派生）
  server/main.go            embed 清单 + Inject 注入底座
  server/<包名>/            业务包：模型 + 分页列表 + 增改删 + 审计
  VERSION / app.json / fnpack/**（派生产物：manifest + 生命周期脚本 + wizard + 桌面入口，
  全部由 gen-manifest 从清单渲染，改清单后 make gen）
  Makefile（gen / check-meta / build-all / fnpack / setup / start / stop / restart / status）
  scripts/build-all.sh + build-docker-multi.sh + build-fnpack.sh + platform/*.sh 与 启动.bat
  Dockerfile / deploy/docker-compose*.yml / CHANGELOG / README / AGENTS / .gitignore / tmp/
  server/main.go 已接 core/daemon 守护子命令；业务包已示范 core/businessconfig 注册与读取

还没做（底座不代劳，按顺序补齐）：
  1. 前端 web/：底座不抽运行时组件库，但给了**可复制的模板与纯模块**（都在底座仓库 web/ 下）：
     web/vue/ 六个 SFC（ConfirmDialog、Toast、Modal、SupportModal、LoginView、RegisterView）
     复制进 web/src/components 与 web/src/views；web/api-response.js（统一响应解包与业务码文案，
     含「HTTP 200 但回 HTML」的 SPA 回落拦截）、web/app-url.js（网关前缀 appHref：新窗口/整页
     跳转必须走它，否则丢前缀）、web/control-sizes.js（手机端紧凑尺寸常量表）、
     web/support-policy.js、web/sse-client.js 复制进 web/src/utils；写完跑 `make web-check`
     过门禁。飞牛双入口要两套构建产物：直连版（VITE_FNOS_APP=false，base=/）与网关版
     （VITE_FNOS_APP=true，VITE_BASE_PATH=@GW@/）——build-fnpack.sh 已按这个口径写好
  2. 图标：design/ 母版 + web/public/ + fnpack/ICON*.PNG + fnpack/app/ui/images/ 四处分发
     （技能 icon-design，scripts/build-fnpack.sh 会因缺图标直接拒绝打包）
  3. 未发版能力的引用口径（**重要**）：双入口、启动就绪门禁、core/daemon、core/businessconfig
     都只在底座 main 分支上，还没打 tag。直接按 @LIB@ 生成会拿到旧模板：飞牛包仍是
     「单入口 + 起进程就返回」的老架构。所以要么先发 v0.0.7（并同步这里的 LIB_VERSION），
     要么用 APPFORGE_LOCAL=$PWD/../fungo 生成、开发期保留 replace，
     **提交前把 replace 行删掉换成正式版本号引用**（父仓库记忆 fungo-library.md 口径）
  4. 父仓库建档：.gitignore 第 1 节加一行 <仓库名>/、.agents/apps/<仓库名>.md 档案、
     .agents/requirements/apps/<仓库名>.md 需求清单、.agents/apps/INDEX.md 端口表登记
  5. 建仓与推送：内网 Gitea 建仓（内网身份 + --local），发版库 GitHub/Gitee 用 techfunway 身份；
     推外网前必须跑 .agents/skills/app-release/scripts/scan-public.py，退出码非 0 不许推
  6. 本机常驻实例：用 .agents/skills/local-app-instance/scripts/new-local-instance.sh
     建 develop/apps/<仓库名>/，端口按 89xx→99xx 换算（技能 local-app-instance）
