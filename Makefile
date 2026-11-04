.PHONY: test test-go test-race test-web build build-go build-web run deploy

BINARY ?= build/mailcrate
GO_BUILD_CACHE ?= $(CURDIR)/.cache/go-build

# 如果存在项目内工具链（.toolchain/），优先使用它，这样无需 root 安装
# Go/make，也不会写入只读的 $HOME。可用 `source .toolchain/env.sh` 交互使用。
TOOLCHAIN ?= $(CURDIR)/.toolchain
ifneq ($(wildcard $(TOOLCHAIN)/go/bin/go),)
export GOROOT := $(TOOLCHAIN)/go
export PATH := $(GOROOT)/bin:$(TOOLCHAIN)/bin:$(PATH)
GOMODCACHE ?= $(CURDIR)/.cache/gomod
GOPATH ?= $(CURDIR)/.cache/gopath
GOPROXY ?= https://goproxy.cn,direct
GOSUMDB ?= sum.golang.google.cn
GOTOOLCHAIN ?= local
export GOMODCACHE GOPATH GOPROXY GOSUMDB GOTOOLCHAIN
endif

test: test-go test-web

test-go:
	GOCACHE=$(GO_BUILD_CACHE) go test ./... -count=1

test-race:
	GOCACHE=$(GO_BUILD_CACHE) CGO_ENABLED=1 go test -race ./... -count=1

test-web:
	cd web && npm test -- --run

build: build-web build-go

build-web:
	cd web && npm run build

build-go:
	mkdir -p $(dir $(BINARY))
	# 固定静态链接，避免本机装了 gcc 后被 cgo 改成动态链接、影响生产机兼容性。
	GOCACHE=$(GO_BUILD_CACHE) CGO_ENABLED=0 go build -trimpath -ldflags "-w" -o $(BINARY) ./cmd/server

run: build-web
	GOCACHE=$(GO_BUILD_CACHE) go run ./cmd/server

deploy:
	bash deploy/dev.sh
