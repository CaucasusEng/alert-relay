# alert-relay Makefile. POSIX recipes: the dev host runs Git Bash with
# GNU Make 4.4.1. Everything builds with CGO_ENABLED=0; only test-race (CI, Linux)
# turns cgo on because -race needs a C compiler.

.DEFAULT_GOAL := help

export CGO_ENABLED := 0

MODULE      := github.com/NoobforAl/alert-relay
BIN_DIR     := bin
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
EXE         := $(if $(filter Windows_NT,$(OS)),.exe,)
BIN         := $(BIN_DIR)/alert-relay$(EXE)
LDFLAGS     := -s -w -X main.version=$(VERSION)
# Release builds: static, no VCS stamp, stripped, trimmed paths, and the minified web assets embedded
# (-tags minassets, built by `make assets`). The Dockerfile uses the same flags.
BUILDFLAGS  := -trimpath -buildvcs=false -tags minassets

# Web tooling (tools/web: eslint, prettier, pinned in package-lock.json; nothing of it is embedded).
WEB_NM      := tools/web/node_modules
ESLINT      := node $(WEB_NM)/eslint/bin/eslint.js
PRETTIER    := node $(WEB_NM)/prettier/bin/prettier.cjs
WEB_DIR     := internal/httpapi/web
WEB_FILES   := $(WEB_DIR)/static/*.js $(WEB_DIR)/static/*.css $(WEB_DIR)/webtest/walkthrough/*.mjs                tools/web/eslint.config.mjs tools/web/selftest/run.mjs tools/web/types/api.js
WEB_LINT    := $(ESLINT) --config tools/web/eslint.config.mjs --max-warnings 0 --report-unused-disable-directives                -f $(WEB_NM)/eslint-formatter-unix/index.js $(WEB_DIR) tools/web/eslint.config.mjs
FUZZTIME    ?= 20s
DEV_CONFIG  ?= config.dev.yaml
DEV_FULL_CONFIG ?= config.dev.full.yaml
CONFIG      ?= config.yaml

# Tool pins. gosec: github.com/securego/gosec/v2, resolved with `go list -m`.
GOLANGCI_LINT_VERSION := 2.14.0
GOVULNCHECK_VERSION   := v1.8.0
GOSEC_VERSION         := v2.30.0

# Extra Go linters (lint-extra): staticcheck, nilaway, errcheck, shadow, wrapcheck, deadcode and revive,
# pinned as `tool` lines in tools/go/go.mod (its own module, so the app's go.mod stays clean) and run with
# `go tool -modfile`. Upgrade one with: cd tools/go && go get -tool <module>@<version> && go mod tidy
GO_TOOL     := go tool -modfile=tools/go/go.mod
# The packages lint-extra checks: everything except the test-only helper packages (testutil, storetest,
# sourcetest, queuetest, webtest, test/...). _test.go files are skipped by each tool's own test flag.
LINT_PKGS    = $(shell go list ./... | grep -vE '/(testutil|[a-z]+test)(/|$$)|/alert-relay/test/')

.PHONY: help build assets run web-tools web-tools-check lint-web lint-web-selftest fix-web fmt-web fmt-web-check dev-config dev-config-full dev dev-private dev-seed dev-demo dev-demo-reset dev-senders-up dev-senders-alerts dev-senders-down dev-docker-check dev-infra-up dev-infra-down dev-infra-reset dev-full dev-demo-full fix test test-pg test-race fuzz lint lint-extra lint-staticcheck lint-nilaway lint-errcheck lint-shadow lint-wrapcheck lint-deadcode lint-revive vuln sec fmt fmt-check \
        tidy tidy-check sync-samples golden-update docs-check check \
        docker-build docker-lint docker-smoke compose-up compose-up-sqlite compose-up-redis compose-down tools clean

help: ## List the targets (default)
	@awk 'BEGIN {FS = ":.*## "; printf "Usage: make <target>\n\nTargets:\n"} \
	  /^[a-zA-Z0-9_-]+:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

assets: ## Write the minified web assets to internal/httpapi/web/dist (embedded only with -tags minassets)
	go run ./$(WEB_DIR)/gen dist

build: assets ## Build bin/alert-relay for release (static, trimpath, stripped, minified web assets, version stamped)
	go build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/alert-relay

run: build ## Build and run with ./config.yaml (override: make run CONFIG=path)
	./$(BIN) serve --config $(CONFIG)

# dev-config makes sure the git-ignored DEV_CONFIG exists (a copy of deploy/config.dev.yaml,
# never overwritten) and tells you when it has drifted from the shipped dev defaults.
# dev-config-full does the same for the Postgres + Redis mode (DEV_FULL_CONFIG).
dev-config:
	@if [ ! -f "$(DEV_CONFIG)" ]; then \
	  cp deploy/config.dev.yaml "$(DEV_CONFIG)"; \
	  echo "created $(DEV_CONFIG) from deploy/config.dev.yaml (DEV ONLY secrets, git-ignored)"; \
	elif ! cmp -s "$(DEV_CONFIG)" deploy/config.dev.yaml; then \
	  echo "$(DEV_CONFIG) differs from deploy/config.dev.yaml: delete it to pick up the latest dev defaults"; \
	fi
	@mkdir -p data

dev-config-full:
	@if [ ! -f "$(DEV_FULL_CONFIG)" ]; then \
	  cp deploy/config.dev.full.yaml "$(DEV_FULL_CONFIG)"; \
	  echo "created $(DEV_FULL_CONFIG) from deploy/config.dev.full.yaml (DEV ONLY secrets, git-ignored)"; \
	elif ! cmp -s "$(DEV_FULL_CONFIG)" deploy/config.dev.full.yaml; then \
	  echo "$(DEV_FULL_CONFIG) differs from deploy/config.dev.full.yaml: delete it to pick up the latest dev defaults"; \
	fi
	@mkdir -p data

# dev_run starts the service with the config given as $(1): air live reload when
# installed, else go run.
define dev_run
	@if command -v air >/dev/null 2>&1; then \
	  echo "dev: air found, live reload on"; \
	  ALERT_RELAY_ALLOW_DEV=1 exec air -build.cmd "go build -o tmp/alert-relay$(EXE) ./cmd/alert-relay" \
	    -build.entrypoint "./tmp/alert-relay$(EXE)" \
	    -build.args_bin "serve,--config,$(1)" \
	    -build.include_ext "go,yaml,tmpl,html,js,css,sql" \
	    -build.exclude_dir "bin,tmp,data,docs,testdata,deploy,.git,node_modules,dist" \
	    -build.send_interrupt true -build.kill_delay 5s; \
	else \
	  echo "dev: air not installed, falling back to go run (no live reload)"; \
	  ALERT_RELAY_ALLOW_DEV=1 exec go run ./cmd/alert-relay serve --config "$(1)"; \
	fi
endef

dev: dev-config ## Run for local development (SQLite, local queue; air live reload if installed, else go run) with config.dev.yaml
	$(call dev_run,$(DEV_CONFIG))

# DEV ONLY: like `make dev`, but with the admin on its own loopback listener (http://localhost:8081) and the
# webhooks on :8082, the way a private first setup looks in production.
dev-private: export ALERT_RELAY_ADMIN__LISTEN := 127.0.0.1:8081
dev-private: export ALERT_RELAY_SERVER__LISTEN := 127.0.0.1:8082
dev-private: export ALERT_RELAY_SERVER__PUBLIC_URL := http://localhost:8082
dev-private: dev-config ## Run for local development with the admin on 127.0.0.1:8081 and the webhooks on :8082
	$(call dev_run,$(DEV_CONFIG))

# The throwaway PostgreSQL and Redis of the full dev mode (deploy/docker-compose.dev.yml,
# project alert-relay-dev, 127.0.0.1:55432 and 127.0.0.1:56379 only).
DEV_COMPOSE := docker compose -p alert-relay-dev -f deploy/docker-compose.dev.yml

dev-docker-check:
	@docker info >/dev/null 2>&1 || { echo "Docker is not running: start Docker Desktop (or the docker daemon) and retry" >&2; exit 1; }

dev-infra-up: dev-docker-check ## DEV ONLY: start the throwaway Postgres (127.0.0.1:55432) and Redis (127.0.0.1:56379) in Docker, wait until healthy
	$(DEV_COMPOSE) up -d --wait

dev-infra-down: dev-docker-check ## DEV ONLY: stop the dev Postgres and Redis (the Postgres data volume is kept)
	$(DEV_COMPOSE) down

dev-infra-reset: dev-docker-check ## DEV ONLY: stop the dev Postgres and Redis and DELETE the Postgres data volume
	$(DEV_COMPOSE) down -v

dev-full: dev-infra-up dev-config-full ## Run for local development with Postgres + Redis queue (starts them first) and config.dev.full.yaml
	$(call dev_run,$(DEV_FULL_CONFIG))

dev-demo-full: dev-infra-up dev-config-full ## DEV ONLY: delete and re-seed the demo data in the Postgres dev database
	ALERT_RELAY_ALLOW_DEV=1 go run ./cmd/alert-relay dev demo --reset --config "$(DEV_FULL_CONFIG)"

# DEV ONLY: real Grafana and Alertmanager containers that send to `make dev` (needs Docker and Python 3).
dev-senders-up: ## DEV ONLY: create two endpoints on the running dev server and start real Grafana (:3000) and Alertmanager (:9093) sending to them
	python deploy/dev-senders/senders.py setup
	docker compose -f deploy/docker-compose.senders.yml up -d

dev-senders-alerts: ## DEV ONLY: fire random alerts through Alertmanager until Ctrl-C (Grafana fires its own random alerts)
	python deploy/dev-senders/senders.py alerts

dev-senders-down: ## DEV ONLY: stop Grafana and Alertmanager and delete the generated configs
	docker compose -f deploy/docker-compose.senders.yml down -v
	rm -rf deploy/dev-senders/.generated deploy/dev-senders/grafana/provisioning/alerting/contact-points.yaml

dev-seed: dev-config ## DEV ONLY: seed a dev endpoint (needs ALERT_RELAY_DEV_BOT_TOKEN, CHAT_ID=<id> or ALERT_RELAY_DEV_CHAT_ID; SEED_ARGS="--source grafana --name g")
	ALERT_RELAY_ALLOW_DEV=1 go run ./cmd/alert-relay dev seed --config "$(DEV_CONFIG)" $(if $(CHAT_ID),--chat-id $(CHAT_ID)) $(SEED_ARGS)

dev-demo: dev-config ## DEV ONLY: fill the dev database with demo data (endpoints "Demo: ...", 7 days of deliveries); safe to repeat
	ALERT_RELAY_ALLOW_DEV=1 go run ./cmd/alert-relay dev demo --config "$(DEV_CONFIG)"

dev-demo-reset: dev-config ## DEV ONLY: delete the demo data (only "Demo: ..." objects) and seed it again
	ALERT_RELAY_ALLOW_DEV=1 go run ./cmd/alert-relay dev demo --reset --config "$(DEV_CONFIG)"

web-tools: ## Install the pinned web tools (npm ci in tools/web: eslint, prettier, ...)
	npm ci --prefix tools/web

web-tools-check:
	@test -f $(WEB_NM)/eslint/bin/eslint.js || { echo "web tools are not installed: run make web-tools" >&2; exit 1; }

lint-web: web-tools-check fmt-web-check ## ESLint (clean code, JSDoc, security rules) and prettier --check on the web JS and CSS; templates are checked too
	$(WEB_LINT)

lint-web-selftest: web-tools-check ## Prove the web lint rules fire on a deliberately bad sample (tools/web/selftest)
	node tools/web/selftest/run.mjs

fmt-web: web-tools-check ## Format the web JS, CSS and .mjs with prettier and normalise the HTML templates
	$(PRETTIER) --write $(WEB_FILES)
	go run ./$(WEB_DIR)/gen fmt

fmt-web-check: web-tools-check ## Fail if the web JS, CSS or templates are not formatted
	$(PRETTIER) --check $(WEB_FILES)
	go run ./$(WEB_DIR)/gen fmt -check

fix-web: web-tools-check ## eslint --fix, then prettier --write, on the web code
	-$(ESLINT) --config tools/web/eslint.config.mjs --fix $(WEB_DIR) tools/web/eslint.config.mjs
	$(MAKE) fmt-web

fix: ## Auto-fix everything: go fix, gofmt -s, go mod tidy, golangci-lint fmt and run --fix, web eslint --fix and prettier, then go vet
	go fix ./...
	gofmt -s -w .
	go mod tidy
	@if command -v golangci-lint >/dev/null 2>&1; then \
	  if golangci-lint fmt --help >/dev/null 2>&1; then \
	    echo "golangci-lint fmt"; golangci-lint fmt || exit $$?; \
	  else \
	    echo "golangci-lint fmt is not available (needs golangci-lint v2), skipped"; \
	  fi; \
	  echo "golangci-lint run --fix"; golangci-lint run --fix || exit $$?; \
	else \
	  echo "golangci-lint not installed, lint auto-fix skipped (make tools lists the pins)"; \
	fi
	@if [ -f $(WEB_NM)/eslint/bin/eslint.js ]; then $(MAKE) fix-web; else echo "web tools not installed (make web-tools), web fix skipped"; fi
	go vet ./...

# make test PKG=./internal/render RUN=TestFit runs one package, or one test, instead of everything.
PKG ?= ./...

test: ## go test $(PKG) (default ./...; narrow with PKG=./internal/render RUN=TestName). SQLite always; Postgres tests skip without ALERT_RELAY_TEST_PG_DSN or a healthy Docker
	@if [ -z "$$ALERT_RELAY_TEST_PG_DSN" ] && ! { command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; }; then \
	  echo "note: no Postgres (set ALERT_RELAY_TEST_PG_DSN or start Docker): Postgres tests will be skipped"; \
	fi
	go test $(PKG)$(if $(RUN), -run '$(RUN)')

test-pg: ## Postgres suites that must not skip (needs ALERT_RELAY_TEST_PG_DSN or Docker)
	ALERT_RELAY_REQUIRE_PG=1 go test ./internal/store/... ./test/...

test-race: ## go test -race ./... (CI only: needs cgo and a C compiler, Linux)
	CGO_ENABLED=1 go test -race ./...

fuzz: ## Run every Fuzz* target for FUZZTIME (default 20s each)
	@set -e; \
	for f in $$(grep -rl --include='*_test.go' '^func Fuzz' internal test 2>/dev/null || true); do \
	  d=$$(dirname "$$f"); \
	  for t in $$(grep -ho '^func Fuzz[A-Za-z0-9_]*' "$$f" | sed 's/^func //'); do \
	    echo "fuzz $$d $$t ($(FUZZTIME))"; \
	    go test "./$$d" -run '^$$' -fuzz "^$$t$$" -fuzztime $(FUZZTIME); \
	  done; \
	done

lint: lint-web ## golangci-lint run, and lint-web
	golangci-lint run

lint-extra: ## Run the extra Go linters (staticcheck, nilaway, errcheck, shadow, wrapcheck, deadcode, revive) on non-test code; runs all, fails if any fails
	@rc=0; for t in staticcheck nilaway errcheck shadow wrapcheck deadcode revive; do \
	  echo "== $$t"; $(MAKE) --no-print-directory lint-$$t || rc=1; \
	done; exit $$rc

lint-staticcheck: ## staticcheck on non-test code
	$(GO_TOOL) staticcheck -tests=false $(LINT_PKGS)

lint-nilaway: ## nilaway (possible nil dereferences) on non-test code, findings in this module only
	$(GO_TOOL) nilaway -test=false -include-pkgs=$(MODULE) $(LINT_PKGS)

lint-errcheck: ## errcheck (unchecked errors) on non-test code
	$(GO_TOOL) errcheck -ignoretests $(LINT_PKGS)

lint-shadow: ## shadow (shadowed variables) on non-test code
	$(GO_TOOL) shadow -test=false $(LINT_PKGS)

lint-wrapcheck: ## wrapcheck (errors from other packages returned without wrapping) on non-test code
	$(GO_TOOL) wrapcheck -test=false $(LINT_PKGS)

# deadcode always exits 0, so any output fails the target. -test counts tests as callers, so code used
# only by tests is not reported as dead, and the test-only helper packages are left out of the report.
lint-deadcode: ## deadcode (functions unreachable from main or tests), test helper packages excluded
	@out=$$($(GO_TOOL) deadcode -test ./...) || exit $$?; \
	out=$$(printf '%s\n' "$$out" | grep -vE '^(internal[\\/](testutil|[a-z/\\]*[a-z]+test)[\\/]|test[\\/])' || true); \
	if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

lint-revive: ## revive with tools/go/revive.toml (same rules as .golangci.yml) on non-test code
	$(GO_TOOL) revive -config tools/go/revive.toml $(LINT_PKGS)

vuln: ## govulncheck ./...
	govulncheck ./...

sec: ## gosec -quiet ./...
	gosec -quiet ./...

fmt: ## gofmt -s -w .
	gofmt -s -w .

fmt-check: ## Fail if gofmt -l . is not empty
	@out=$$(gofmt -l .); \
	if [ -n "$$out" ]; then echo "gofmt needed for:"; echo "$$out"; exit 1; fi

tidy: ## go mod tidy
	go mod tidy

tidy-check: ## Fail if go mod tidy would change go.mod or go.sum (CI)
	@tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	cp go.mod "$$tmp/go.mod"; if [ -f go.sum ]; then cp go.sum "$$tmp/go.sum"; else : > "$$tmp/go.sum"; fi; \
	go mod tidy; \
	rc=0; \
	cmp -s go.mod "$$tmp/go.mod" || rc=1; \
	if [ -f go.sum ]; then cmp -s go.sum "$$tmp/go.sum" || rc=1; else [ ! -s "$$tmp/go.sum" ] || rc=1; fi; \
	if [ $$rc -ne 0 ]; then echo "go mod tidy changed go.mod/go.sum"; cp "$$tmp/go.mod" go.mod; [ -s "$$tmp/go.sum" ] && cp "$$tmp/go.sum" go.sum; exit 1; fi

# Samples are curated byte-for-byte copies of testdata/<source>/<file> in
# internal/source/<source>/samples/. This refreshes every sample that already
# exists; add a new one once with: make sync-samples SAMPLES="alertmanager/v4_firing.json"
sync-samples: ## Refresh internal/source/*/samples/ from testdata/ (SAMPLES="src/file.json ..." adds new ones)
	@set -e; \
	for s in $(SAMPLES); do \
	  name=$${s%%/*}; file=$${s#*/}; \
	  mkdir -p "internal/source/$$name/samples"; \
	  cp "testdata/$$s" "internal/source/$$name/samples/$$file"; echo "added $$s"; \
	done; \
	for dir in internal/source/*/samples; do \
	  [ -d "$$dir" ] || continue; \
	  name=$$(basename "$$(dirname "$$dir")"); \
	  for f in "$$dir"/*; do \
	    [ -f "$$f" ] || continue; \
	    src="testdata/$$name/$$(basename "$$f")"; \
	    if [ -f "$$src" ]; then cp "$$src" "$$f"; echo "synced $$src"; \
	    else echo "warning: $$f has no counterpart $$src" >&2; fi; \
	  done; \
	done

golden-update: ## Rewrite render goldens (go test ./internal/render -update); review the diff
	go test ./internal/render -update

docs-check: ## Test that every config key is documented in docs/webhook/README.md
	go test ./internal/config -run '^TestDocsCoverage$$' -count=1

check: fmt-check fmt-web-check lint test vuln sec ## fmt-check, fmt-web-check, lint (Go and web), test, vuln, sec

docker-build: ## Build the image alert-relay:$(VERSION)
	docker build -f deploy/Dockerfile -t alert-relay:$(VERSION) --build-arg VERSION=$(VERSION) \
	  --label org.opencontainers.image.revision=$$(git rev-parse --verify --quiet HEAD 2>/dev/null || echo unknown) .

docker-lint: ## Lint deploy/Dockerfile with hadolint (runs the hadolint image; needs Docker)
	docker run --rm -i hadolint/hadolint:latest < deploy/Dockerfile

docker-smoke: ## Build the image, boot the Compose SQLite variant, POST a fixture, expect 202 (needs Docker)
	sh deploy/smoke.sh

compose-up: ## docker compose up -d --build (Postgres variant; needs deploy/.env, see deploy/.env.example)
	@test -f deploy/.env || { echo "deploy/.env is missing: cp deploy/.env.example deploy/.env and fill it in"; exit 1; }
	docker compose -f deploy/docker-compose.yml up -d --build

compose-up-sqlite: ## docker compose up -d --build alert-relay-sqlite (single container, SQLite on a volume)
	@test -f deploy/.env || { echo "deploy/.env is missing: cp deploy/.env.example deploy/.env and fill it in"; exit 1; }
	docker compose -f deploy/docker-compose.yml up -d --build alert-relay-sqlite

compose-up-redis: ## docker compose --profile redis up -d --build alert-relay-redis (Postgres + Redis queue transport; needs REDIS_PASSWORD)
	@test -f deploy/.env || { echo "deploy/.env is missing: cp deploy/.env.example deploy/.env and fill it in"; exit 1; }
	docker compose -f deploy/docker-compose.yml --profile redis up -d --build alert-relay-redis

compose-down: ## docker compose down (all variants; volumes are kept)
	docker compose -f deploy/docker-compose.yml --profile sqlite --profile redis down

tools: ## Install the pinned tools (govulncheck, gosec) and print the golangci-lint pin
	go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	go install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)
	@echo "golangci-lint $(GOLANGCI_LINT_VERSION) is installed separately (https://golangci-lint.run/welcome/install/)"

clean: ## Remove build output (bin/, tmp/, generated web assets) and coverage files
	rm -rf $(BIN_DIR) tmp coverage.out coverage.html $(WEB_DIR)/dist
