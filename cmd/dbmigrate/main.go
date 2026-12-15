// Command dbmigrate 把「源库」整库数据搬到「目标库」：先计划、再执行、逐表核对。
//
// 它不生成 DDL——目标库表结构由应用用新驱动启动一次自动建好（AutoMigrate）。
// 正确顺序（界面版 /api/admin/migrate 同此）：
//
//  1. 停应用，备份数据目录
//  2. 用目标驱动启动一次应用（新空库自动建表），停掉
//  3. 跑本工具核对逐表行数
//  4. 正式切配置（-db-driver / -db-dsn）启动
//
// 业务表说明：本工具链的是底座模型集；应用的业务表请用应用仓库自带的
// tools 脚本（import 业务包与 preset/dbswitch 后调 migrate.Run）——那里模型齐全。
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/TechFunWay/fungo/core/dbdriver"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/migrate"

	_ "github.com/TechFunWay/fungo/core/dbdriver/drvmysql"
	_ "github.com/TechFunWay/fungo/core/dbdriver/drvpostgres"
	_ "github.com/TechFunWay/fungo/core/dbdriver/drvsqlite"
	_ "github.com/TechFunWay/fungo/preset/standard"

	"gorm.io/gorm"
)

func main() {
	var fromDriver, fromDSN, fromPath, toDriver, toDSN, tables, skip string
	var dryRun, prepare, yes bool
	flag.StringVar(&fromDriver, "from-driver", "sqlite", "源驱动：sqlite / mysql / postgres")
	flag.StringVar(&fromDSN, "from-dsn", "", "源连接串（服务型库必填）")
	flag.StringVar(&fromPath, "from-path", "", "源 SQLite 文件路径（from-driver=sqlite 时用）")
	flag.StringVar(&toDriver, "to-driver", "", "目标驱动（必填）")
	flag.StringVar(&toDSN, "to-dsn", "", "目标连接串（必填）")
	flag.BoolVar(&dryRun, "dry-run", false, "只看计划不写入")
	flag.BoolVar(&prepare, "prepare", false, "先在目标库重放底座模型集建表")
	flag.BoolVar(&yes, "yes", false, "跳过交互确认（脚本模式）")
	flag.StringVar(&tables, "tables", "", "只搬这些表（逗号分隔，默认全部）")
	flag.StringVar(&skip, "skip", "", "跳过这些表（逗号分隔）")
	flag.Parse()
	if err := run(fromDriver, fromDSN, fromPath, toDriver, toDSN, dryRun, prepare, yes, tables, skip); err != nil {
		fmt.Fprintln(os.Stderr, "dbmigrate:", err)
		os.Exit(1)
	}
}

func run(fromDriver, fromDSN, fromPath, toDriver, toDSN string, dryRun, prepare, yes bool, tables, skip string) error {
	if toDriver == "" || toDSN == "" {
		return errors.New("必须给 -to-driver 与 -to-dsn（先停应用→新驱动启动建表→再跑本工具）")
	}
	if strings.EqualFold(toDriver, "sqlite") {
		return errors.New("目标不能是 sqlite：文件库之间走数据备份/恢复，不用本工具")
	}
	// 可插拔件的 Models 钩子（authz_templates、业务配置表等）不会在包 init 自动
	// 登记，必须在这里跑一遍，-prepare 的 AutoMigrate 才能建齐底座表。
	feature.RunModels()
	src, err := openDB(fromDriver, fromDSN, fromPath)
	if err != nil {
		return fmt.Errorf("源库: %w", err)
	}
	defer closeDB(src)
	dst, err := openDB(toDriver, toDSN, "")
	if err != nil {
		return fmt.Errorf("目标库: %w", err)
	}
	defer closeDB(dst)
	opt := migrate.Options{DryRun: dryRun, Prepare: prepare, Tables: splitList(tables), Skip: splitList(skip)}
	plan, err := migrate.BuildPlan(src, dst, opt)
	if err != nil {
		return err
	}
	printPlan(plan)
	if dryRun {
		return nil
	}
	if plan.Blocked > 0 {
		return fmt.Errorf("有 %d 张表被挡下，先按上面清单处理", plan.Blocked)
	}
	if !yes {
		fmt.Print("确认开始迁移？输入 yes 继续: ")
		var answer string
		_, _ = fmt.Scanln(&answer)
		if strings.TrimSpace(answer) != "yes" {
			return errors.New("已取消")
		}
	}
	plan, err = migrate.Run(src, dst, opt)
	if plan != nil {
		printPlan(plan)
	}
	if err != nil {
		return err
	}
	fmt.Println("完成。请把应用配置切到目标库（-db-driver/-db-dsn）后重启。")
	return nil
}

func openDB(driver, dsn, path string) (*gorm.DB, error) {
	if strings.EqualFold(driver, "sqlite") && strings.TrimSpace(path) != "" && dsn == "" {
		dsn = path
	}
	return dbdriver.Open(driver, dbdriver.Options{Path: path, DSN: dsn})
}

func closeDB(db *gorm.DB) {
	if db == nil {
		return
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func printPlan(plan *migrate.Plan) {
	fmt.Printf("源 %s -> 目标 %s，共 %d 张表，挡下 %d 张\n", plan.SourceDriver, plan.TargetDriver, len(plan.Tables), plan.Blocked)
	for _, tp := range plan.Tables {
		owner := tp.Owner
		if owner == "" {
			owner = "（未登记）"
		}
		fmt.Printf("  %-28s %-16s 源%7d 目标%7d  %s %s\n", tp.Table, owner, tp.SourceRows, tp.TargetRows, tp.Action, tp.Note)
	}
	for _, warn := range plan.Warnings {
		fmt.Println("  提示:", warn)
	}
}
