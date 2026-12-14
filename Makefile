# Nook build entry points. `make help` lists them.

VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
REVISION ?= $(shell git rev-parse --verify -q HEAD 2>/dev/null || echo unknown)
SOURCE   ?= $(shell git remote get-url origin 2>/dev/null)
IMAGE    ?= nook
PLATFORMS ?= linux/arm64,linux/amd64
LDFLAGS  := -s -w -X main.version=$(VERSION)

# Lint tools are pinned here and run with `go run`: they are not dependencies
# of the binaries and never enter go.mod.
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.9.0

# Optional project-local toolchain (Go + Node unpacked under .tools/, or
# .tools/arm64/ on an arm64 machine such as the Raspberry Pi).
TOOLS := .tools
ifeq ($(shell uname -m),aarch64)
TOOLS := .tools/arm64
endif
ifneq ($(wildcard $(TOOLS)/go/bin/go),)
export PATH   := $(CURDIR)/$(TOOLS)/go/bin:$(CURDIR)/$(TOOLS)/node/bin:$(PATH)
export GOROOT := $(CURDIR)/$(TOOLS)/go
export GOPATH := $(CURDIR)/.tools/gopath
endif

# Listed rather than ./... so that a data directory left inside the tree (owned by the
# container user, unreadable) can never break the build.
PKGS := ./cmd/... ./internal/... ./web/...

export CGO_ENABLED := 0

.PHONY: help web build test lint image image-local release clean

help:
	@echo "make web      build the frontend into web/dist (needed before build/test)"
	@echo "make build    build bin/nookd and bin/nook-sync for this machine"
	@echo "make test     run all Go tests"
	@echo "make lint     go vet, staticcheck, govulncheck, svelte-check, npm audit"
	@echo "make image    build the multi-arch Docker image ($(PLATFORMS))"
	@echo "make image-local  build the image for this machine only, as $(IMAGE):latest"
	@echo "make release  cross-compile into dist/: the nook-sync daemon, and nookd for bare-metal installs"

web/node_modules: web/package.json web/package-lock.json
	cd web && npm ci
	@touch $@

web: web/node_modules
	cd web && npm run build

build: web
	go build -trimpath -ldflags="$(LDFLAGS)" -o bin/nookd ./cmd/nookd
	go build -trimpath -ldflags="$(LDFLAGS)" -o bin/nook-sync ./cmd/nook-sync

test: web
	go test $(PKGS)

lint: web
	test -z "$$(gofmt -l cmd internal web/embed.go)"
	go vet $(PKGS)
	go run $(STATICCHECK) $(PKGS)
	go run $(GOVULNCHECK) $(PKGS)
	cd web && npm run check
	cd web && npm audit --omit=dev

IMAGE_ARGS = --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION) \
	--build-arg CREATED=$(shell date -u +%Y-%m-%dT%H:%M:%SZ) --build-arg SOURCE=$(SOURCE)

# PUSH=1 pushes the result to the registry named in IMAGE (what CI does on a tag).
image:
	docker buildx build --platform $(PLATFORMS) $(IMAGE_ARGS) $(if $(PUSH),--push) \
		-t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

# For this machine only, loaded into the local Docker: what deploy/docker-compose.yml runs.
image-local:
	docker build $(IMAGE_ARGS) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

# nookd is only needed outside Docker (deploy/install.sh); it embeds the frontend.
release: web
	GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/nookd-linux-arm64 ./cmd/nookd
	GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/nookd-linux-amd64 ./cmd/nookd
	GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/nook-sync-linux-amd64       ./cmd/nook-sync
	GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/nook-sync-linux-arm64       ./cmd/nook-sync
	GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/nook-sync-windows-amd64.exe ./cmd/nook-sync
	cd dist && sha256sum nookd-* nook-sync-* > SHA256SUMS

clean:
	rm -rf bin dist web/dist
