GO  ?= go
BIN := tmp/minimal
# 金样参考目录：默认取同级的 medcare 线上 fnpack；没有就跳过（CI 不依赖它）。
GOLDEN_REF ?= ../medcare/fnpack
# web-check 默认扫底座自己的前端目录。
WEB_TARGET ?= web

.PHONY: all build test test-race test-web web-check boundary vet fmt fmt-check tidy-check golden example run clean
all: vet boundary test-race test-web web-check build

build:
	$(GO) build ./...

test:
	$(GO) test ./...

# test-race：底座并发件多（实时、调度、通知、守护、备份恢复），竞态是硬门槛。
test-race:
	$(GO) test -race -count=1 ./...

# Node 26 不吃「传目录」的写法，必须把测试文件列出来；两处目录都要有。
TEST_JS := $(shell ls web/*.test.mjs scripts/*.test.mjs 2>/dev/null)
test-web:
	@test -n "$(TEST_JS)" || (echo "没找到前端测试文件" >&2; exit 1)
	node --test $(TEST_JS)

# web-check：对某个前端目录跑家族硬约束门禁（禁原生弹窗、登录回车提交、输入框字号、热区…）。
# 用法：make web-check                          # 扫底座自己的 web/
#      make web-check WEB_TARGET=../rental/web/src   # 扫某个应用（存量应用首跑多半会红，先按报告清单清）
# 底座治理门禁：分层方向、依赖白名单、纯件零第三方、裸业务码、装配预算。
# 单仓多包的"按需"全靠它兜着——回退一旦发生，这里会红。
boundary:
	$(GO) run ./cmd/corecheck

web-check:
	node scripts/check-web-conventions.mjs $(WEB_TARGET)

vet:
	$(GO) vet ./...

tidy-check:
	@cp go.mod tmp/go.mod.bak && cp go.sum tmp/go.sum.bak
	@$(GO) mod tidy
	@diff -u tmp/go.mod.bak go.mod && diff -u tmp/go.sum.bak go.sum \
		&& echo "go.mod / go.sum 与源码一致" \
		|| (echo "上面是 go mod tidy 的差异，先提交它" >&2; false)

fmt:
	gofmt -w core examples cmd scripts

fmt-check:
	test -z "$$(gofmt -l core examples cmd scripts)" || (gofmt -l core examples cmd scripts; exit 1)

# golden：fnpack 模板与线上金样逐字节对照。模板有意领先金样时会打印原因且不算失败；
# 出现别的漂移就是真回归，必须处理（见 RELEASE.md 的发布前门禁）。
golden:
	@if [ -d "$(GOLDEN_REF)" ]; then $(GO) run ./scripts/golden-fnpack "$(GOLDEN_REF)"; \
	else echo "跳过：找不到金样参考 $(GOLDEN_REF)（用 GOLDEN_REF=... make golden 指定）"; fi

example:
	$(GO) build -o $(BIN) ./examples/minimal

run: example
	./$(BIN) -port 8080 -data-dir tmp/rundata -log-console

clean:
	find tmp -mindepth 1 ! -name .gitkeep -delete