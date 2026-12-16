package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/TechFunWay/fungo/core/manifest"
)

// 用 medcare 的真实参数渲染整套 fnpack 文件，与 medcare/fnpack/ 逐字节比对。
func main() {
	m := &manifest.Manifest{
		Name: "medcare", DisplayName: "用药管理", Version: "0.1.37",
		Desc:  "面向用药人与监护人的家庭协作用药本：药品批次库存、用药计划、到点提醒与打卡、处方单 AI 识别、邮件/钉钉/飞书通知与依从性统计",
		Port:  8913,
		Intro: "用药管理是家庭协作用药本：支持多用药本、邀请成员、药品库存、用药计划、打卡调整、处方 AI 识别与邮件/钉钉/飞书提醒。安装完成后，首次访问并注册的用户将成为管理员。运行数据（数据库、上传文件、日志）保存在应用数据目录中。",
	}
	files, err := m.RenderFnpackFiles()
	if err != nil {
		fmt.Println("渲染失败:", err)
		os.Exit(2)
	}
	refDir := os.Args[1]

	// 模板有意领先金样（medcare 线上文件）的位置：这些模板改动对应父仓库
	// 后续定调，存量应用不迁移、不改代码，所以金样还是旧版；对照时单独计数，
	// 不计入漂移，但必须打印出来让人看见，避免"金样永远不一致"变成无人过问的债。
	intentionalAhead := map[string]string{
		"cmd/main":             "就绪门禁改判健康响应体 code:0 + status:ok、去掉「网关 socket 建好即就绪」的短路、直连/网关两套前端目录（www 与 ui）与就绪超时可配（FNOS_READY_TIMEOUT）",
		"cmd/install_callback": "安装回调显式 exec main start 并等待就绪（2026-12-07 飞牛就绪门禁）",
		"cmd/upgrade_callback": "升级回调显式 exec main start 并等待就绪（2026-12-07 飞牛就绪门禁）",
		"cmd/config_callback":  "配置回调改用 exec main restart，把退出码透传给飞牛（2026-12-07 飞牛就绪门禁）",
		"wizard/config":        "新增 wizard_host 监听地址项（留空安全默认，填 0.0.0.0 放开全部地址含 IPv6；飞牛审核要求默认只绑局域网 IPv4）",
	}

	bad := 0
	for _, name := range []string{"cmd/main", "cmd/config_callback", "cmd/config_init", "cmd/install_callback", "cmd/install_init", "cmd/port_config", "cmd/uninstall_callback", "cmd/uninstall_init", "cmd/upgrade_callback", "cmd/upgrade_init", "config/privilege", "config/resource", "app/ui/config", "wizard/config", "wizard/install", "wizard/uninstall", "wizard/upgrade"} {
		want, err := os.ReadFile(filepath.Join(refDir, name))
		if err != nil {
			fmt.Println("读金样失败", name, err)
			bad++
			continue
		}
		got, ok := files[name]
		if !ok {
			fmt.Printf("缺模板  %s\n", name)
			bad++
			continue
		}
		if string(got.Data) == string(want) {
			fmt.Printf("一致    %s\n", name)
			continue
		}
		if reason, ok := intentionalAhead[name]; ok {
			fmt.Printf("领先    %s（金样 %d 字节 / 渲染 %d 字节）— 有意差异：%s\n", name, len(want), len(got.Data), reason)
			continue
		}
		bad++
		fmt.Printf("漂移    %s（金样 %d 字节 / 渲染 %d 字节）\n", name, len(want), len(got.Data))
		// 打印第一处差异上下文
		a, b := []byte(want), got.Data
		for i := 0; i < len(a) && i < len(b); i++ {
			if a[i] != b[i] {
				lo := i - 40
				if lo < 0 {
					lo = 0
				}
				fmt.Printf("   首差 @%d 金样: %q\n            渲染: %q\n", i, string(a[lo:min(i+40, len(a))]), string(b[lo:min(i+40, len(b))]))
				break
			}
		}
	}
	fmt.Println("漂移文件数:", bad)
	if bad > 0 {
		os.Exit(1)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
