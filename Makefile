# Scrapfly MCP — release/dev Makefile.
# Target names match the other Scrapfly SDK repos for
# muscle-memory parity.

VERSION ?=

.PHONY: init install dev build bump sync-version generate-antibot-schemas generate-docs release test help

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-28s\033[0m %s\n", $$1, $$2}'

init: ## Install toolchain prerequisites
	go version
	npm --version

install: ## Fetch Go dependencies
	go mod download
	go mod tidy

build: ## Build the scrapfly-mcp binary
	go build -o bin/scrapfly-mcp ./cmd/scrapfly-mcp

dev: build ## Build for local development

test: ## Run Go tests
	go test ./...

generate-antibot-schemas: ## Regenerate antibot tool schemas from browser_protocol.json
	python3 pkg/provider/scrapfly/gen_antibot_schemas.py browser_protocol.json > pkg/provider/scrapfly/antibot_schemas_gen.go
	gofmt -w pkg/provider/scrapfly/antibot_schemas_gen.go
	@echo "Generated pkg/provider/scrapfly/antibot_schemas_gen.go"

generate-docs: ## Generate Go documentation
	mkdir -p bin && go doc -all ./... > bin/docs.txt || true

sync-version: ## Rewrite server.json + ServerVersion from package.json
	@# package.json is the single source of truth. server.json feeds the MCP
	@# registry (which Glama and other directories sync from) and ServerVersion
	@# is what we report in `initialize`. Drifting them left the registry —
	@# and every directory scoring us — pinned on 1.0.0 while npm shipped 1.3.x.
	@v=$$(node -p "require('./package.json').version"); \
	node -e "const f='server.json',j=require('./'+f);j.version=process.argv[1];(j.packages||[]).forEach(p=>p.version=process.argv[1]);require('fs').writeFileSync(f,JSON.stringify(j,null,2)+'\n')" $$v; \
	sed -i.bak -E 's/const ServerVersion = "[^"]*"/const ServerVersion = "'$$v'"/' pkg/server/server.go && rm -f pkg/server/server.go.bak; \
	echo "sync-version: server.json + ServerVersion now $$v"

bump: ## make bump VERSION=x.y.z — update package.json version, commit, push
	@if [ -z "$(VERSION)" ]; then echo "Usage: make bump VERSION=x.y.z"; exit 2; fi
	@# Idempotent: skip `npm version` if package.json is already at the target: it
	@# errors "Version not changed" otherwise.
	@current=$$(node -p "require('./package.json').version"); \
	if [ "$$current" = "$(VERSION)" ]; then \
		echo "bump: package.json already at $(VERSION), skipping npm version"; \
	else \
		npm version $(VERSION) --no-git-tag-version; \
	fi
	@# sync-version runs on both branches, so server.json and ServerVersion always
	@# follow package.json.
	$(MAKE) sync-version
	@git add package.json server.json pkg/server/server.go; \
	git diff --cached --quiet || { git commit -m "bump version to $(VERSION)" && git push; }

release: ## make release [VERSION=x.y.z] — tag origin/main v<its package.json version> and push the tag: the Release workflow publishes it
	@# The version is stamped (make bump VERSION=x.y.z) and its CHANGELOG section
	@# written on main before. This target reads origin/main's files and writes nothing.
	git fetch origin main --tags
	@v=$$(git show origin/main:package.json | node -p "JSON.parse(require('fs').readFileSync(0, 'utf8')).version"); \
	if [ -n "$(VERSION)" ] && [ "$(VERSION)" != "$$v" ]; then \
		echo "release: origin/main's package.json is at $$v, not $(VERSION): make bump VERSION=$(VERSION) and land it on main first"; exit 2; \
	fi; \
	if [ "$$(git show origin/main:server.json | node -p "JSON.parse(require('fs').readFileSync(0, 'utf8')).version")" != "$$v" ] \
		|| ! git show origin/main:pkg/server/server.go | grep -q "const ServerVersion = \"$$v\""; then \
		echo "release: origin/main's server.json or ServerVersion is not $$v: make bump VERSION=$$v and land it on main first"; exit 1; \
	fi; \
	if ! git show origin/main:CHANGELOG.md | grep -qx "## $$v"; then \
		echo "release: origin/main's CHANGELOG.md has no '## $$v' section"; exit 1; \
	fi; \
	if git rev-parse -q --verify "refs/tags/v$$v" >/dev/null; then \
		echo "release: v$$v is tagged already"; exit 1; \
	fi; \
	git tag -a "v$$v" -m "Version $$v" origin/main && git push origin "v$$v"
