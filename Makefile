SHELL := /bin/sh

VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS    := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)

# build always targets the machine it is invoked on (single local target).
LOCAL_GOOS   := $(shell go env GOOS)
LOCAL_GOARCH := $(shell go env GOARCH)
GO_BIN_DIR   := golang/bin
LOCAL_BIN    := $(GO_BIN_DIR)/backup-$(LOCAL_GOOS)-$(LOCAL_GOARCH)

.PHONY: check lint shell-lint go-lint test shell-test go-test shell-check \
        build build-linux-amd64 build-linux-arm64 build-all \
        usage shell-usage readme-html clean

# Run before every commit: static analysis + all end-to-end tests.
check: lint test

lint: shell-lint go-lint

shell-lint:
	@if command -v shellcheck >/dev/null 2>&1; then \
		shellcheck -s sh -e SC2012,SC2094 shell/backup.sh shell/tests/run_tests.sh; \
	else \
		echo "shellcheck not installed, skipping shell lint"; \
	fi

go-lint:
	cd golang && go vet ./...

test: shell-test go-test

shell-test:
	./shell/tests/run_tests.sh

go-test:
	cd golang && go test -count=1 ./...

shell-check: shell-lint shell-test

# Build the Go implementation for the current machine only (auto-detected).
build:
	@mkdir -p $(GO_BIN_DIR)
	@echo "Building Go binary for $(LOCAL_GOOS)/$(LOCAL_GOARCH) -> $(LOCAL_BIN)"
	@cd golang && CGO_ENABLED=0 GOOS=$(LOCAL_GOOS) GOARCH=$(LOCAL_GOARCH) \
		go build -trimpath -ldflags "$(LDFLAGS)" -o "bin/backup-$(LOCAL_GOOS)-$(LOCAL_GOARCH)" .

# Explicit cross-build targets used by CI / release automation.
build-linux-amd64:
	@mkdir -p $(GO_BIN_DIR)
	cd golang && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o bin/backup-linux-amd64 .

build-linux-arm64:
	@mkdir -p $(GO_BIN_DIR)
	cd golang && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
		go build -trimpath -ldflags "$(LDFLAGS)" -o bin/backup-linux-arm64 .

build-all: build-linux-amd64 build-linux-arm64

usage: build
	./$(LOCAL_BIN) --help

shell-usage:
	./shell/backup.sh --help

readme-html:
	python3 shell/docs/render_readme_html.py

clean:
	rm -rf golang/bin dist shell/__pycache__ shell/docs/__pycache__
