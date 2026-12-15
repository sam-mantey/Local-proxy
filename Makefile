.PHONY: all build deb test frontend headless dev clean

all: deb

## build: desktop app + headless binary into build/bin
build:
	./scripts/build.sh

## deb: build and package dist/lightproxy_<ver>_<arch>.deb
deb: build
	./scripts/package-deb.sh

## test: Go unit/integration tests and frontend typecheck
test:
	go vet ./internal/... ./cmd/...
	go test -race ./internal/...
	cd frontend && npm install --no-audit --no-fund && npx tsc -b && npm test

## headless: proxy + MCP without a GUI (no CGO/WebKit needed)
headless:
	CGO_ENABLED=0 go build -trimpath -o build/bin/lightproxy-headless ./cmd/lightproxy-headless

## dev: live-reload desktop app
dev:
	wails dev -tags webkit2_41

clean:
	rm -rf build/bin dist frontend/dist
