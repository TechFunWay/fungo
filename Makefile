GO  ?= go
BIN := tmp/minimal

.PHONY: all build test test-web vet fmt example run clean
all: vet test test-web build

build:
	$(GO) build ./...

test:
	$(GO) test ./...

test-web:
	node --test web/*.test.mjs

vet:
	$(GO) vet ./...

fmt:
	gofmt -w kit examples cmd scripts

fmt-check:
	test -z "$$(gofmt -l kit examples cmd scripts)" || (gofmt -l kit examples cmd scripts; exit 1)

example:
	$(GO) build -o $(BIN) ./examples/minimal

run: example
	./$(BIN) -port 8080 -data-dir tmp/rundata -log-console

clean:
	find tmp -mindepth 1 ! -name .gitkeep -delete
