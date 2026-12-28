VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo v0.1.0)
PREFIX  ?= $(HOME)/.local
BINDIR  ?= $(PREFIX)/bin
LDFLAGS := -s -w -X main.Version=$(VERSION)

.PHONY: build build-all build-macos-app install test clean clean-cache stage-npm

build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/hive ./cmd/hive

build-all:
	@mkdir -p dist/bin
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bin/hive-darwin-arm64 ./cmd/hive
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bin/hive-darwin-amd64 ./cmd/hive
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bin/hive-linux-amd64 ./cmd/hive
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bin/hive-linux-arm64 ./cmd/hive
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bin/hive-windows-amd64.exe ./cmd/hive
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/bin/hive-windows-arm64.exe ./cmd/hive

build-macos-app: build
	bash scripts/build-macos-app.sh

install: build
	./bin/hive install --bin-dir "$(BINDIR)"

test:
	go test -count=1 -v ./...

stage-npm: build
	bash scripts/stage-npm.sh --version "$(VERSION)" --out dist/npm

clean:
	rm -rf bin/ dist/ coverage.out

clean-cache:
	rm -rf desktop/hive-gpui/target/debug dist/ .build-cache/gocache
