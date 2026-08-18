.PHONY: test test-go test-web build build-go build-web run deploy

BINARY ?= build/mailcrate
GO_BUILD_CACHE ?= $(CURDIR)/.cache/go-build

test: test-go test-web

test-go:
	GOCACHE=$(GO_BUILD_CACHE) go test ./... -count=1

test-web:
	cd web && npm test -- --run

build: build-web build-go

build-web:
	cd web && npm run build

build-go:
	mkdir -p $(dir $(BINARY))
	GOCACHE=$(GO_BUILD_CACHE) go build -trimpath -ldflags "-s -w" -o $(BINARY) ./cmd/server

run: build-web
	GOCACHE=$(GO_BUILD_CACHE) go run ./cmd/server

deploy:
	bash deploy/dev.sh
