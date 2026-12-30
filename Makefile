GO ?= go
PLATFORMS := linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64 windows-arm64

.PHONY: build package

build:
	mkdir -p bin
	$(GO) build -trimpath -o bin/server .
	@if [ "$$($(GO) env GOOS)" = windows ]; then cp bin/server bin/server.exe; fi

package:
	@set -eu; \
	name=$$(jq -er .name plugin.json); \
	version=$$(jq -er .version plugin.json); \
	output="$(CURDIR)/dist"; \
	staging=$$(mktemp -d); \
	trap 'rm -rf "$$staging"' EXIT; \
	mkdir -p "$$output"; \
	for platform in $(PLATFORMS) any; do \
		bundle="$$staging/$$platform"; \
		mkdir -p "$$bundle"; \
		cp plugin.json mcp.json LICENSE "$$bundle/"; \
		cp -R skills "$$bundle/"; \
		if [ -d assets ]; then cp -R assets "$$bundle/"; fi; \
		if [ "$$platform" != any ]; then \
			os=$${platform%-*}; arch=$${platform#*-}; \
			mkdir "$$bundle/bin"; \
			server="$$bundle/bin/server"; \
			if [ "$$os" = windows ]; then \
				server="$$server.exe"; \
				jq '.mcpServers[].command = "./bin/server.exe"' mcp.json > "$$bundle/mcp.json"; \
			fi; \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" $(GO) build -trimpath -buildvcs=false -ldflags="-buildid=" -o "$$server" .; \
		fi; \
		find "$$bundle" -type d -exec chmod 0755 {} +; \
		find "$$bundle" -type f -exec chmod 0644 {} +; \
		find "$$bundle" -type f -path "$$bundle/bin/server*" -exec chmod 0755 {} +; \
		find "$$bundle" -type f -exec env TZ=UTC touch -t 202001010000.00 {} +; \
		find "$$bundle" -depth -type d -exec env TZ=UTC touch -t 202001010000.00 {} +; \
		archive="$$staging/$$name-$$version-$$platform.zip"; \
		(cd "$$bundle" && find . -type f | sed 's|^\./||' | LC_ALL=C sort | TZ=UTC ZIPOPT= zip -q -X -@ "$$archive"); \
		mv "$$archive" "$$output/"; \
	done
