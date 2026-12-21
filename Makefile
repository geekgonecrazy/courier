.PHONY: all proto web build server seed dev test check tidy

GO ?= go
BIN_DIR ?= bin
SERVER_BIN := $(BIN_DIR)/server
SEED_BIN := $(BIN_DIR)/seed-user

all: build

proto:
	buf generate

tidy:
	$(GO) mod tidy

# Cache-bust ID for the PWA (git short hash). Explicit override possible:
#   make web BUILD_ID=abc1234
# Only meaningful when the git tree is the deployed code — CI passes its own.
BUILD_ID ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

web:
	cd web && BUILD_ID=$(BUILD_ID) npm ci && BUILD_ID=$(BUILD_ID) npm run build
	cd web && node scripts/check-build-assets.mjs
	rm -rf webfs/dist
	mkdir -p webfs/dist
	cp -R web/build/. webfs/dist/

GO_LDFLAGS := -s -w -X github.com/geekgonecrazy/courier/webfs.BuildID=$(BUILD_ID)

build: web
	mkdir -p $(BIN_DIR)
	$(GO) build -ldflags "$(GO_LDFLAGS)" -o $(SERVER_BIN) ./cmd/server
	$(GO) build -o $(SEED_BIN) ./cmd/seed-user

# Rebuilds the frontend first: the web build is EMBEDDED in the binary, so a
# server built without `web` ships whatever stale dist was lying around —
# which is how installs end up stuck on an old UI while APIs serve fresh data.
server: web
	mkdir -p $(BIN_DIR)
	$(GO) build -ldflags "$(GO_LDFLAGS)" -o $(SERVER_BIN) ./cmd/server

seed:
	mkdir -p $(BIN_DIR)
	$(GO) build -o $(SEED_BIN) ./cmd/seed-user

# Run backend + frontend dev servers together. Backend on :8080, vite on :5173 with /v1 proxy.
dev:
	@echo "Run in two terminals:"
	@echo "  1) $(GO) run ./cmd/server"
	@echo "  2) cd web && npm run dev"

test:
	$(GO) test ./...
	$(GO) vet ./...

check: test
	cd web && npm run check

clean:
	rm -rf $(BIN_DIR) web/build web/.svelte-kit
