.PHONY: build dist test lint fmt

build:
	go build -o bin/karga ./cmd/karga

# dist builds the archives scripts/install.sh installs, and their checksums.txt.
DIST_TARGETS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
dist:
	rm -rf dist && mkdir -p dist
	set -e; for t in $(DIST_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; name=karga_$${os}_$${arch}; \
		mkdir -p dist/$$name; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "-s -w" -o dist/$$name/karga ./cmd/karga; \
		COPYFILE_DISABLE=1 tar --no-xattrs -czf dist/$$name.tar.gz -C dist/$$name karga -C $(CURDIR) README.md USAGE.md CHANGELOG.md LICENSE; rm -rf dist/$$name; \
	done
	cd dist && if command -v sha256sum >/dev/null; then sha256sum *.tar.gz; else shasum -a 256 *.tar.gz; fi > checksums.txt
	@echo "install: KARGA_DOWNLOAD_URL=file://$(CURDIR)/dist sh scripts/install.sh"

test:
	go test -race ./...

lint:
	golangci-lint run

fmt:
	golangci-lint fmt
