// Command corecheck 打印底座的分层与装配预算报告，并校验全部治理规则。
//
// 用法：
//
//	make boundary          # 只看报告 + 有问题就非零退出
//	go run ./cmd/corecheck -report
//
// 它与 internal/corecheck 的测试是同一套规则：测试保证「每次 go test 都检查」，
// 这个命令保证「人也能随手看一眼现在到底几件、预算还剩多少」。
package main

import (
	"fmt"
	"os"

	"github.com/TechFunWay/fungo/internal/corecheck"
)

func main() {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "拿不到工作目录:", err)
		os.Exit(2)
	}
	deps, err := corecheck.LoadImports(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	files, err := corecheck.ReadCoreSources(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	serverKits, err := corecheck.KitsCount(root, "./core/server")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	serverThird, err := corecheck.ThirdPartyCount(root, "./core/server")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	presetKits, err := corecheck.KitsCount(root, "./preset/standard")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	presetThird, err := corecheck.ThirdPartyCount(root, "./preset/standard")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	fmt.Print(corecheck.Report(serverKits, serverThird, presetKits, presetThird))

	problems := corecheck.Check(deps)
	problems = append(problems, corecheck.PureThirdPartyHits(files)...)
	problems = append(problems, corecheck.RawBusinessCodeHits(files)...)
	problems = append(problems, corecheck.DialectLiteralHits(files)...)
	problems = append(problems, corecheck.ReservedColumnHits(files)...)
	budget := corecheck.BudgetProblems(serverKits, serverThird, presetKits, presetThird)
	if len(problems) == 0 && len(budget) == 0 {
		fmt.Println("\n治理检查：全部通过")
		return
	}
	fmt.Printf("\n治理检查：%d 处违规\n", len(problems)+len(budget))
	for _, p := range problems {
		fmt.Printf("  - core/%s：%s\n", p.Pkg, p.Reason)
	}
	for _, p := range budget {
		fmt.Printf("  - %s：%s\n", p.Pkg, p.Reason)
	}
	os.Exit(1)
}
