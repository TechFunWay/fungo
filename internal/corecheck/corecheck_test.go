package corecheck

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// repoRoot 返回仓库根目录（本文件在 internal/corecheck 下）。
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("拿不到当前文件路径")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestDependenciesFollowLayering(t *testing.T) {
	deps, err := LoadImports(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) < 30 {
		t.Fatalf("go list 只读到 %d 个件，明显不对（治理表有 %d 件）", len(deps), len(Packages))
	}
	for _, problem := range Check(deps) {
		t.Errorf("core/%s：%s", problem.Pkg, problem.Reason)
	}
}

// 纯件必须零第三方依赖：一个只放常量的包一旦 import gin，命令行与单测
// 为了拿常量就得背整个 HTTP 框架（实测 1.6MB → 16MB）。
func TestPurePackagesStayThirdPartyFree(t *testing.T) {
	files, err := ReadCoreSources(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	hits := PureThirdPartyHits(files)
	if len(PurePackages()) < 10 {
		t.Fatalf("纯件名单只有 %d 个，与治理表不符", len(PurePackages()))
	}
	for _, hit := range hits {
		t.Errorf("core/%s：%s", hit.Pkg, hit.Reason)
	}
}

// 业务码只许在 core/codes 登记（core/response 只保留同名别名）。
func TestNoRawBusinessCodesOutsideCodes(t *testing.T) {
	files, err := ReadCoreSources(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range RawBusinessCodeHits(files) {
		t.Errorf("%s：%s", hit.Pkg, hit.Reason)
	}
}

// 装配预算：件数一旦悄悄长回去，「按需」就又是口号。
func TestAssemblyBudget(t *testing.T) {
	root := repoRoot(t)
	cases := []struct {
		target   string
		maxKits  int
		maxThird int
	}{
		{"./core/server", Budget.MaxServerKits, Budget.MaxServerThirdParty},
		{"./preset/standard", Budget.MaxPresetKits, Budget.MaxPresetThirdParty},
	}
	for _, tc := range cases {
		kits, err := KitsCount(root, tc.target)
		if err != nil {
			t.Fatal(err)
		}
		third, err := ThirdPartyCount(root, tc.target)
		if err != nil {
			t.Fatal(err)
		}
		if kits > tc.maxKits {
			t.Errorf("%s 拉进 %d 个 core 件，超过预算 %d", tc.target, kits, tc.maxKits)
		}
		if third > tc.maxThird {
			t.Errorf("%s 拉进 %d 个第三方包，超过预算 %d（新引重依赖要写清理由并同步上调上限）", tc.target, third, tc.maxThird)
		}
		t.Logf("%s：%d 件 / 第三方 %d 个", tc.target, kits, third)
	}
}

// 预算不只是打印数字：超限必须变成 make boundary 的失败。
func TestBudgetProblemsFlagOverLimit(t *testing.T) {
	if got := BudgetProblems(1, 1, 1, 1); len(got) != 0 {
		t.Fatalf("未超限不应有问题: %+v", got)
	}
	got := BudgetProblems(
		Budget.MaxServerKits+1,
		Budget.MaxServerThirdParty+1,
		Budget.MaxPresetKits+1,
		Budget.MaxPresetThirdParty+1,
	)
	if len(got) != 4 {
		t.Fatalf("四项都超限应报 4 条，实际 %d: %+v", len(got), got)
	}
}

// 治理表自身必须自洽：白名单里的件都得已登记、且严格更底层。
func TestRegistryTableIsSelfConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, item := range Packages {
		if seen[item.Name] {
			t.Errorf("%s 在治理表里登记了两次", item.Name)
		}
		seen[item.Name] = true

		if strings.TrimSpace(item.Name) == "" {
			t.Error("治理表里有空件名")
		}
		if item.Tier < 0 || item.Tier > MaxTier() {
			t.Errorf("%s 的层级 %d 越界", item.Name, item.Tier)
		}
		for _, dep := range item.Deps {
			if TierOf(dep) < 0 {
				t.Errorf("%s 的白名单里有未登记的件 %s", item.Name, dep)
				continue
			}
			if TierOf(dep) >= item.Tier {
				t.Errorf("%s(T%d) 白名单里的 %s(T%d) 不比它更底层", item.Name, item.Tier, dep, TierOf(dep))
			}
			if item.Pure && TierOf(dep) >= 0 && !pureNamed(dep) {
				t.Errorf("%s 是纯件，白名单里却放了非纯件 %s", item.Name, dep)
			}
		}
	}
}

func pureNamed(name string) bool {
	for _, item := range Packages {
		if item.Name == name {
			return item.Pure
		}
	}
	return false
}

// 方言字面量只许待在驱动层（或写明理由的例外文件）。
// 这条是"换库不改代码"的地基：一旦有人在业务件里写 PRAGMA/VACUUM，抽象层就白拆了。
func TestDialectLiteralsStayInDrivers(t *testing.T) {
	files, err := ReadCoreSources(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range DialectLiteralHits(files) {
		t.Errorf("core/%s：%s", hit.Pkg, hit.Reason)
	}
}

// 保留字与反引号列名是本轮真机炸出来的两类跨库事故（MySQL 1064 / PG 语法错误），
// 全仓扫一遍确认清零；今后谁再写这种 SQL，这里直接红。
func TestNoUnescapedReservedColumns(t *testing.T) {
	files, err := ReadCoreSources(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range ReservedColumnHits(files) {
		t.Errorf("core/%s：%s", hit.Pkg, hit.Reason)
	}
}
