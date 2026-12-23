# Lazarus build and quality gates (§8.5, §8.6).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)
GOBIN   ?= $(shell go env GOPATH)/bin
PREFIX  ?= $(HOME)/.local
export PATH := $(GOBIN):$(PATH)

.PHONY: build build-all install check fmt vet lint test race golden hookbench linux vuln test-env-up test-env-down crash-test clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/lazarus ./cmd/lazarus

build-all:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/lazarus-darwin-arm64 ./cmd/lazarus
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/lazarus-darwin-amd64 ./cmd/lazarus
	lipo -create -output bin/lazarus-darwin-universal bin/lazarus-darwin-arm64 bin/lazarus-darwin-amd64
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/lazarus-linux-amd64 ./cmd/lazarus
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/lazarus-linux-arm64 ./cmd/lazarus

# Copies the binary to ~/.local/bin (user-level, idempotent). `lazarus install` does the rest.
install: build
	mkdir -p $(PREFIX)/bin
	cmp -s bin/lazarus $(PREFIX)/bin/lazarus || install -m 0755 bin/lazarus $(PREFIX)/bin/lazarus

fmt:
	@out=$$(gofmt -l . ; $(GOBIN)/goimports -l -local github.com/mr-vaibh/lazarus . 2>/dev/null | grep -v '^internal/adapters/terminal/iterm2/pb/'); \
	if [ -n "$$out" ]; then echo "needs formatting:"; echo "$$out"; exit 1; fi

vet:
	go vet ./...

lint:
	$(GOBIN)/staticcheck ./...
	golangci-lint run ./...

test:
	go test ./...

race:
	go test -race ./...

golden:
	go test ./internal/core/restore/ -run Golden

hookbench: build
	LAZARUS_HOOKBENCH=1 go test -p 1 ./cmd/lazarus/ -run TestHookStartupBudget -count=1 -v

linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go vet ./...

vuln:
	$(GOBIN)/govulncheck ./...

check: fmt vet lint race golden hookbench linux vuln
	@echo "make check: all gates passed"

test-env-up:
	scripts/test-env.sh up

test-env-down:
	scripts/test-env.sh down

crash-test: build
	scripts/crash-scenario.sh

clean:
	rm -rf bin
