GO ?= go
CGO_ENABLED ?= 0
CONFIG ?=

ifeq ($(OS),Windows_NT)
SHELL := powershell.exe
.SHELLFLAGS := -NoProfile -Command
VERSION := $(shell Get-Content VERSION)
COMMIT := unknown
BUILD_TIME := unknown
BINARY := .\build\agent-exec-proxy.exe
else
VERSION := $(shell cat VERSION)
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BINARY := ./build/agent-exec-proxy
endif

ifndef VERSION
$(error Missing release version in VERSION)
endif

LDFLAGS := -s -w -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Version=$(VERSION) -X github.com/linlay/agent-exec-proxy/internal/buildinfo.Commit=$(COMMIT) -X github.com/linlay/agent-exec-proxy/internal/buildinfo.BuildTime=$(BUILD_TIME)

.PHONY: build build-all check run test test-race vet package-macos-pkg package-linux-deb package-linux-nfpm package-windows-msi clean

ifeq ($(OS),Windows_NT)
build:
	@New-Item -ItemType Directory -Path build -Force | Out-Null; $$env:CGO_ENABLED = '$(CGO_ENABLED)'; $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o '$(BINARY)' ./cmd/agent-exec-proxy; if ($$LASTEXITCODE -ne 0) { exit $$LASTEXITCODE }

build-all:
	@New-Item -ItemType Directory -Path dist\bin -Force | Out-Null; foreach ($$t in @('linux/amd64','linux/arm64','darwin/amd64','darwin/arm64','windows/amd64','windows/arm64')) { $$p = $$t.Split('/'); $$ext = if ($$p[0] -eq 'windows') { '.exe' } else { '' }; $$env:CGO_ENABLED='0'; $$env:GOOS=$$p[0]; $$env:GOARCH=$$p[1]; $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o "dist\bin\agent-exec-proxy-$$($$p[0])-$$($$p[1])$$ext" ./cmd/agent-exec-proxy; if ($$LASTEXITCODE -ne 0) { exit $$LASTEXITCODE } }

check: build
	@if ('$(CONFIG)' -ne '') { & '$(BINARY)' check -config '$(CONFIG)' } else { & '$(BINARY)' check }

run: build
	@if ('$(CONFIG)' -ne '') { & '$(BINARY)' serve -config '$(CONFIG)' } else { & '$(BINARY)' serve }

test:
	@$$env:CGO_ENABLED = '$(CGO_ENABLED)'; $(GO) test ./...; if ($$LASTEXITCODE -ne 0) { exit $$LASTEXITCODE }

test-race:
	@$(GO) test -race -count=1 ./...; if ($$LASTEXITCODE -ne 0) { exit $$LASTEXITCODE }

vet:
	@$$env:CGO_ENABLED = '$(CGO_ENABLED)'; $(GO) vet ./...; if ($$LASTEXITCODE -ne 0) { exit $$LASTEXITCODE }

package-windows-msi:
	@powershell -ExecutionPolicy Bypass -File packaging\windows\build-msi.ps1 -Arch amd64

clean:
	@Remove-Item -Recurse -Force build, dist -ErrorAction SilentlyContinue
else
build:
	mkdir -p build
	CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$(BINARY)" ./cmd/agent-exec-proxy

build-all:
	mkdir -p dist/bin
	@for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do \
		os=$${target%/*}; arch=$${target#*/}; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "Building $$os/$$arch..."; \
		CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" $(GO) build -trimpath -ldflags "$(LDFLAGS)" \
			-o "dist/bin/agent-exec-proxy-$$os-$$arch$$ext" ./cmd/agent-exec-proxy || exit 1; \
	done

check: build
	if [ -n "$(CONFIG)" ]; then "$(BINARY)" check -config "$(CONFIG)"; else "$(BINARY)" check; fi

run: build
	if [ -n "$(CONFIG)" ]; then "$(BINARY)" serve -config "$(CONFIG)"; else "$(BINARY)" serve; fi

test:
	CGO_ENABLED=$(CGO_ENABLED) $(GO) test ./...

test-race:
	$(GO) test -race -count=1 ./...

vet:
	CGO_ENABLED=$(CGO_ENABLED) $(GO) vet ./...

package-macos-pkg:
	VERSION="$(VERSION)" bash packaging/macos/build-pkg.sh

package-linux-deb:
	VERSION="$(VERSION)" ARCH=amd64 bash packaging/linux/build-deb.sh
	VERSION="$(VERSION)" ARCH=arm64 bash packaging/linux/build-deb.sh

package-linux-nfpm:
	mkdir -p dist/packages
	@for arch in amd64 arm64; do \
		bin="dist/bin/agent-exec-proxy-linux-$$arch"; \
		CGO_ENABLED=0 GOOS=linux GOARCH="$$arch" $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$$bin" ./cmd/agent-exec-proxy || exit 1; \
		VERSION="$(VERSION)" ARCH="$$arch" BINARY_PATH="$$bin" nfpm package -f packaging/linux/nfpm.yaml -p deb -t dist/packages/ || exit 1; \
		VERSION="$(VERSION)" ARCH="$$arch" BINARY_PATH="$$bin" nfpm package -f packaging/linux/nfpm.yaml -p rpm -t dist/packages/ || exit 1; \
	done

clean:
	rm -rf build dist
endif
