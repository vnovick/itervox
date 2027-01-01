.PHONY: all build cli-videos referee referee-action-test referee-ci-test verify evals evals-fast evals-live evals-record evals-promote chaos release-check release-hooks-clean govulncheck-check goreleaser-check dev test lint lint-go fmt vet web-deps web-typecheck web-lint web-format web-build web-bundle-budget web-test web-coverage web-spelling coverage clean benchmark settings-schema size-budget ui-drift no-os-exit no-bare-go deadcode dco-test check-changelog-split e2e fuzz

# Pin to the toolchain declared in go.mod so `go tool cover` and other tools
# always use go1.26.12, even on machines where /usr/local/go is an older version.
# Must stay in sync with the `go` directive in go.mod.
export GOTOOLCHAIN := go1.26.12
GO_PACKAGES := ./cmd/... ./internal/...
# Explicit go test timeout: internal/agent alone takes ~8-9 min under -race
# (SSH process-group tests), too close to go test's 10-minute default.
GO_TEST_TIMEOUT ?= 20m

all: build verify

# IMPORTANT: Always use `make build` instead of bare `go build ./cmd/itervox`.
# The Go binary embeds web/dist via //go:embed. If web/dist is missing, the binary
# compiles but panics at runtime with "embed: failed to sub web/dist".
# `make build` runs web-build first to ensure the frontend assets exist.
# `go build -o itervox ./cmd/itervox` produces the repo-root binary that
# Lane-3 e2e specs (`web/e2e/helpers/daemon.ts`) spawn — without -o the
# binary is discarded. The package build afterwards compiles every repo-owned
# Go package as a fail-fast sanity check without traversing web/node_modules.
build: web-deps web-build
	go build -o itervox ./cmd/itervox
	go build $(GO_PACKAGES)

# referee (cmd/referee) is the standalone build of `itervox referee` (both
# wrap internal/referee): lanes, audit, envcheck, diff, pin, run, keygen, verify. Not part of `build`
# (the root has a referee/ directory, the Action, so the binary goes to bin/).
referee:
	go build -o bin/referee ./cmd/referee

# cli-videos records the terminal videos in site/public/videos/cli/ with vhs
# (demo/cli-videos/README.md). VIDEO=name records one tape.
cli-videos: build referee
	@demo/cli-videos/record.sh $(VIDEO)

# referee-action-test runs the referee Action's step script against a fake
# referee binary (fail-on mapping, outputs). Needs bash.
referee-action-test:
	@bash referee/run_test.sh

# referee-ci-test runs the GitLab CI, CircleCI and Buildkite templates in
# referee/ci/ locally against the Action's fixture repository (builds
# cmd/referee; needs bash, git, ruby, tar and curl).
referee-ci-test:
	@bash referee/ci/templates_test.sh

# verify mirrors the gates CI runs (Web CI + Go CI). web-deps installs once,
# then each web target consumes the installed node_modules. The leaf web
# targets (web-typecheck, web-lint, web-format, web-test, web-coverage, web-build) do NOT
# install on their own so lefthook can run them in parallel without racing
# pnpm installs.
# web-build MUST run before vet/lint-go/test: internal/server/embed.go embeds
# internal/server/web/dist (gitignored), so on a fresh checkout every Go
# compile step fails with "pattern web/dist: no matching files found" until
# the frontend is built. Order is load-bearing — verify runs serially.
verify: web-deps web-build web-bundle-budget fmt vet lint-go test evals-fast web-typecheck web-lint web-format web-coverage web-spelling ui-drift size-budget no-os-exit no-bare-go deadcode verify-track-b-docs check-changelog-split deploy-test dco-test

# evals-fast runs the deterministic recorded-mode evals suite. Sub-second
# wall-clock; no API spend. Wired into `verify` so a prompt-change that
# breaks recorded scenarios fails the build (P1.a).
evals-fast:
	go test -race -count=1 -run '^TestMergeBotEvalsRecordedMode_AllScenariosPass$$|^TestReviewerEvalsRecordedMode_AllScenariosPass$$|^TestJudge|^TestReport|^TestAbsenceCheckFailsWhenPhrasePresent$$' ./internal/evals/...

# evals (#201) judges the same committed recordings through cmd/itervox-evals
# and saves the report as JSON to $(EVALS_RESULTS_DIR)/<ISO8601>.json (the
# newest 20 kept), which the dashboard's Repo Analysis -> Evals section
# reads. evals-live and evals-record save their reports there too. Runtime
# state: the directory carries its own .gitignore.
EVALS_RESULTS_DIR ?= .itervox/evals

evals:
	go run ./cmd/itervox-evals recorded -results-dir '$(EVALS_RESULTS_DIR)'

# Live evals (#189) run every scenario against a REAL agent CLI with the
# profile's current SOUL.md / INSTRUCTIONS.md and resolved rules, and judge
# the transcript with the recorded-mode judges. They spend tokens, so they are
# NOT part of verify and refuse to start without ITERVOX_EVALS_LIVE=1:
#
#   ITERVOX_EVALS_LIVE=1 make evals-live                 # judge a live run (transcripts in a temp dir)
#   ITERVOX_EVALS_LIVE=1 make evals-record               # re-record: writes recording.candidate.jsonl per fixture
#   make evals-promote SCENARIO=reviewer/approves-with-marker   # after review; SCENARIO=all for every candidate
#
# Knobs: EVALS_PROFILE, EVALS_SCENARIO, EVALS_COMMAND (agent CLI to run),
# EVALS_BACKEND (claude|codex), EVALS_WORKFLOW (eval your own project),
# EVALS_MAX_TURNS, EVALS_MAX_TOKENS (per scenario), EVALS_MAX_COST_USD
# (suite), EVALS_TIMEOUT (per scenario, e.g. 5m), FORCE=1 (promote a
# candidate that fails its judges). See docs/evals.md.
EVALS_WORKFLOW ?= internal/evals/project/WORKFLOW.md
EVALS_MAX_TURNS ?= 12
EVALS_MAX_TOKENS ?= 400000
EVALS_MAX_COST_USD ?= 3
EVALS_TIMEOUT ?= 5m
EVALS_LIVE_FLAGS = -workflow '$(EVALS_WORKFLOW)' -results-dir '$(EVALS_RESULTS_DIR)' -max-turns $(EVALS_MAX_TURNS) -max-tokens $(EVALS_MAX_TOKENS) \
	-max-cost-usd $(EVALS_MAX_COST_USD) -timeout $(EVALS_TIMEOUT) \
	$(if $(EVALS_PROFILE),-profile '$(EVALS_PROFILE)') $(if $(EVALS_SCENARIO),-scenario '$(EVALS_SCENARIO)') \
	$(if $(EVALS_COMMAND),-command '$(EVALS_COMMAND)') $(if $(EVALS_BACKEND),-backend '$(EVALS_BACKEND)')

evals-live:
	go run ./cmd/itervox-evals live $(EVALS_LIVE_FLAGS) $(if $(EVALS_OUT),-out '$(EVALS_OUT)')

evals-record:
	go run ./cmd/itervox-evals record $(EVALS_LIVE_FLAGS)

evals-promote:
	@if [ -z "$(SCENARIO)" ]; then echo "usage: make evals-promote SCENARIO=<profile>/<scenario>|all [FORCE=1]"; exit 2; fi
	go run ./cmd/itervox-evals promote $(if $(FORCE),-force) $(if $(filter all,$(SCENARIO)),-all,$(SCENARIO))

# Release preflight mirrors tag-time checks. Keep `verify` as the normal PR/local
# edit gate; this target additionally requires release tooling and a clean tree.
release-check: verify govulncheck-check goreleaser-check release-hooks-clean

govulncheck-check:
	govulncheck -tags dev $(GO_PACKAGES)

goreleaser-check:
	goreleaser check

release-hooks-clean:
	go mod tidy
	cd web && pnpm install --frozen-lockfile
	cd web && pnpm build
	git diff --exit-code
	git diff --cached --exit-code

# One design package: the Itervox look (tokens, surface classes, the
# Tailwind theme, the Starlight colour map, the logo and app icon) lives in
# @itervox/ui (web/packages/ui). Fails when the dashboard (web/src), the site
# (site/src) or the desktop app's pages (desktop/dist) define a token the
# package owns — only the desktop's copy of it (desktop/dist/ui/) and its
# translucency overrides (desktop/dist/theme-overrides.css) may — when
# tokens.css's system-setting light block drifts from its light block, or
# when a committed copy of a package file (the desktop's tokens, the
# favicons, the app icon) differs from it. The check's own test runs first.
ui-drift:
	@node --test --test-reporter=spec scripts/check-ui-drift_test.mjs
	@node scripts/check-ui-drift.mjs

# Guard against new os.Exit() outside cmd/itervox/exit.go — see CLAUDE.md.
no-os-exit:
	@bash scripts/check-no-os-exit.sh

# dco-test exercises scripts/check-dco.sh (the DCO sign-off check run by
# .github/workflows/dco.yml) against throwaway git repos. Needs bash + git.
dco-test:
	@bash scripts/check-dco_test.sh

# no-bare-go (CORE-008) fails on any production `go` statement that neither
# defers orchestrator.RecoverGoroutine / failFastOnPanic nor appears on the
# reasoned allowlist inside the script (e.g. orch.Run, which is never wrapped).
no-bare-go:
	@bash scripts/check-no-bare-go.sh

# deadcode (CORE-110/112) fails on any production-unreachable Go function
# (golang.org/x/tools/cmd/deadcode, pinned in the script) that is not on the
# reasoned scripts/deadcode-allowlist.txt, and on a stale allowlist entry.
# DEADCODE=/path/to/deadcode uses a local binary instead of `go run`.
deadcode:
	@bash scripts/check-deadcode.sh

# size-budget enforces hard caps on a small set of files we don't want growing
# unchecked. Caps reflect the 2026-04-28 working-tree LOC + a small headroom;
# tighten after each successful extraction (see todo_list_270426 T-20). Adding
# a new file to the budget should be a deliberate decision — the list lives
# inline so a `git blame` makes the cap's history obvious.
size-budget:
	@for pair in \
	  "cmd/itervox/main.go 2000" \
	  "cmd/itervox/adapter_settings.go 400" \
	  "cmd/itervox/init.go 600" \
	  "internal/server/handlers.go 1500" \
	  "web/src/components/itervox/IssueDetailSlide.tsx 460" \
	  "web/src/components/itervox/BoardColumn.tsx 360" \
	  "web/src/components/itervox/RunningSessionsTable.tsx 410" \
	  "web/src/pages/Settings/automations/AutomationEditorFields.tsx 280" \
	  "web/src/pages/Settings/automations/AutomationFilterFields.tsx 200" \
	  "web/src/pages/Settings/automations/AutomationInstructionsPanel.tsx 100" \
	  "web/src/pages/Settings/automations/automationEditorConstants.ts 160" \
	  "web/src/pages/Dashboard/index.tsx 405"; do \
	    set -- $$pair; n=$$(wc -l < $$1); \
	    if [ $$n -gt $$2 ]; then \
	      echo "size-budget: $$1 has $$n lines, cap is $$2"; exit 1; \
	    fi; \
	done
	@echo "size-budget: all files within cap"

fmt:
	gofmt -l -w cmd internal

# The GOOS=windows pass (#259) catches Windows build breaks — a Unix-only
# syscall, a Setsid outside a _unix.go file — on Linux and macOS, tests
# included, without a Windows machine.
vet:
	go vet $(GO_PACKAGES)
	GOOS=windows go vet $(GO_PACKAGES)

lint-go:
	golangci-lint run ./cmd/... ./internal/...

lint: lint-go

# -tags sshmatrix runs the slow SSH login-shell matrix in internal/agent
# (CORE-172), which a plain `go test ./...` skips to stay under go test's
# default 10-minute package timeout. CI passes the same tag.
GO_TEST_TAGS ?= sshmatrix
test:
	go test -race -timeout $(GO_TEST_TIMEOUT) -tags $(GO_TEST_TAGS) $(GO_PACKAGES) -count=1

# chaos runs the orchestrator and tracker tests over and over while busy
# loops saturate every CPU (#126); the ordering races this catches only show
# up under load. Settings: CHAOS_PACKAGES, CHAOS_RUN, CHAOS_COUNT, CHAOS_CPU,
# CHAOS_HOGS, CHAOS_TIMEOUT, CHAOS_OUT (see scripts/chaos.sh). Not part of
# verify: it takes tens of minutes. CI runs it nightly (.github/workflows/chaos.yml).
chaos:
	@bash scripts/chaos.sh

# Run tests with coverage and generate an HTML report (coverage.html).
coverage:
	go test -timeout $(GO_TEST_TIMEOUT) -coverprofile=coverage.out $(GO_PACKAGES)
	go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report: coverage.html"
	@go tool cover -func=coverage.out | tail -1

# Remove build artifacts and generated coverage files.
clean:
	rm -f itervox bin/referee coverage.out coverage.html
	go clean $(GO_PACKAGES)

# Regenerate the published settings JSON Schema (#158) from the config
# registry (internal/config/settings_fields.go). TestSettingsSchemaPublishedFileIsCurrent
# fails when the published file is stale.
settings-schema:
	go generate ./cmd/itervox/

# fuzz runs every native Go fuzz target for FUZZTIME each (go test runs one
# target per invocation). Not part of verify: the seed corpora (f.Add and
# testdata/fuzz/) already run as ordinary tests under `make test`. A new
# crasher lands in the package's testdata/fuzz/<target>/; commit it once
# the bug is fixed.
FUZZTIME ?= 30s
# Minimising a new input is not counted in the exec rate and defaults to
# 60s per input, which would eat a short FUZZTIME.
FUZZMINIMIZETIME ?= 5s
FUZZ_TARGETS := internal/guardrails:FuzzDecide internal/guardrails:FuzzMatchApproval internal/guardrails:FuzzLanes \
	internal/attest:FuzzRecordVerify internal/attest:FuzzRecordByteFlip
fuzz:
	@set -e; for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		echo "fuzz: $$name ($$pkg, $(FUZZTIME))"; \
		go test -run '^$$' -fuzz "^$$name\$$" -fuzztime $(FUZZTIME) -fuzzminimizetime $(FUZZMINIMIZETIME) ./$$pkg; \
	done

# Run benchmarks with memory allocation stats.
benchmark:
	go test -bench=. -benchmem $(GO_PACKAGES)

# Web dependency install — idempotent and fast when the lockfile matches.
# Standalone leaf web targets (web-lint, web-typecheck, web-format) skip
# this on purpose so lefthook's parallel pre-commit doesn't race on pnpm
# installs; aggregate targets (verify, build) depend on web-deps so a
# clean checkout still works without a manual `pnpm install`.
web-deps:
	cd web && pnpm install --frozen-lockfile

web-typecheck:
	cd web && pnpm exec tsc --noEmit -p tsconfig.app.json

web-lint:
	cd web && pnpm lint

web-format:
	cd web && pnpm format:check

web-build:
	cd web && pnpm build

# #211 — caps on total / initial / per-chunk JS and forbidden dependencies in
# the embedded dashboard build. Reads internal/server/web/dist, so it runs
# after web-build (verify orders it that way).
web-bundle-budget:
	cd web && pnpm bundle:budget

web-test:
	cd web && pnpm test

web-coverage:
	cd web && pnpm test:coverage

# Guard against old "Symphony" name in user-visible strings (skip internal identifiers).
web-spelling:
	@if grep -rni '".*Symphony' web/src/ --include="*.ts" --include="*.tsx" 2>/dev/null | grep -q .; then \
		echo "ERROR: 'Symphony' found in user-visible strings — should be 'Itervox'."; \
		grep -rni '".*Symphony' web/src/ --include="*.ts" --include="*.tsx"; \
		exit 1; \
	fi

# Guard against documentation drift on the Track B file-backed-profile
# surfaces (schema 2, SOUL.md / INSTRUCTIONS.md, HEARTBEAT.md, init --update).
# Each user-facing doc must reference every surface so an operator reading
# any single doc gets the full picture.
.PHONY: verify-track-b-docs
TRACK_B_DOCS := CHANGELOG.md README.md CLAUDE.md AGENTS.md docs/architecture.md
TRACK_B_TERMS := "itervox_schema_version" "SOUL.md" "INSTRUCTIONS.md" "HEARTBEAT.md" "init --update"
verify-track-b-docs:
	@fail=0; \
	for doc in $(TRACK_B_DOCS); do \
		for term in $(TRACK_B_TERMS); do \
			if ! grep -q -F "$$term" "$$doc"; then \
				echo "ERROR: $$doc is missing required Track B reference: $$term"; \
				fail=1; \
			fi; \
		done; \
	done; \
	if [ $$fail -ne 0 ]; then \
		echo "Fix by adding the missing term to the listed doc. Every Track B surface must appear in every TRACK_B_DOCS file."; \
		exit 1; \
	fi

# The per-release CHANGELOG split (#246) must keep every entry of the old
# [Unreleased] section (testdata/changelog/unreleased-pre-split.txt) exactly
# once in the 0.2.2-0.3.0 sections, and no release section may be empty.
check-changelog-split:
	@bash scripts/check-changelog-split.sh

dev:
	cd web && pnpm dev

# Shell tests for the deploy/ scripts (CORE-061 fetch-secrets, CORE-062
# bootstrap data disk + HOME relocation, CORE-107 upgrade rollback + cleanup
# retention, CORE-113 heartbeat exporter, watchdog and alert-rule family
# names), the CHANGELOG split check (#246) and the GitHub Action's trust
# check and run script (#252). Cloud CLIs, gh, curl,
# blkid/mount/mkfs and systemctl are stubbed on
# PATH; needs only bash, jq and python3 (the systemd EnvironmentFile parser port).
.PHONY: deploy-test
deploy-test:
	bash scripts/chaos_test.sh
	bash scripts/check-changelog-split_test.sh
	bash deploy/lib/fetch-secrets_test.sh
	bash deploy/bootstrap_test.sh
	bash deploy/aws/provision_test.sh
	bash deploy/gcp/provision_test.sh
	bash deploy/docker/healthcheck_test.sh
	bash deploy/upgrade_test.sh
	bash deploy/cleanup_test.sh
	bash deploy/monitoring/heartbeat-metrics_test.sh
	bash deploy/monitoring/itervox-watchdog_test.sh
	bash deploy/monitoring/rules_names_test.sh
	bash deploy/acceptance/self-hosted-run_test.sh
	bash deploy/acceptance/gcp-deploy-smoke_test.sh
	bash action/trust-check_test.sh
	bash action/pipeline-check_test.sh
	bash action/run_test.sh
	bash action/review_test.sh

# Deploy lint (CORE-105). Same targets as .github/workflows/deploy-lint.yml;
# each tool runs from a pinned image, so only docker is needed.
SHELLCHECK_IMAGE ?= koalaman/shellcheck:v0.10.0
HADOLINT_IMAGE   ?= hadolint/hadolint:v2.12.0
ACTIONLINT_IMAGE ?= rhysd/actionlint:1.7.7
PROMETHEUS_IMAGE ?= prom/prometheus:v3.1.0
SMOKE_IMAGE      ?= itervox:deploy-smoke

.PHONY: deploy-lint deploy-shellcheck deploy-hadolint deploy-actionlint deploy-promtool deploy-tofu deploy-smoke
deploy-lint: deploy-shellcheck deploy-hadolint deploy-actionlint deploy-promtool deploy-tofu

deploy-shellcheck:
	@files=$$(find deploy action -name '*.sh' -type f | sort); printf 'shellcheck %s\n' $$files; \
	docker run --rm -v "$(CURDIR):/mnt:ro" -w /mnt $(SHELLCHECK_IMAGE) -x $$files

deploy-hadolint:
	@echo "hadolint deploy/docker/Dockerfile"
	docker run --rm -i $(HADOLINT_IMAGE) < deploy/docker/Dockerfile

deploy-actionlint:
	docker run --rm -v "$(CURDIR):/repo:ro" -w /repo $(ACTIONLINT_IMAGE) -color=false .github/workflows/deploy-lint.yml .github/workflows/action.yml

deploy-promtool:
	docker run --rm -v "$(CURDIR)/deploy/monitoring:/w:ro" -w /w --entrypoint promtool $(PROMETHEUS_IMAGE) check rules prometheus-rules.yml
	docker run --rm -v "$(CURDIR)/deploy/monitoring:/w:ro" -w /w --entrypoint promtool $(PROMETHEUS_IMAGE) test rules prometheus-rules.test.yml

deploy-tofu:
	bash deploy/terraform/validate.sh

# Builds the image, requires /api/v1/health and /api/v1/ready to answer 200,
# then removes the image again (the container is removed by the script).
deploy-smoke:
	docker build -f deploy/docker/Dockerfile -t $(SMOKE_IMAGE) .
	bash deploy/docker/smoke_test.sh $(SMOKE_IMAGE); rc=$$?; docker rmi $(SMOKE_IMAGE) >/dev/null; exit $$rc

# Run end-to-end Playwright flows. Builds the binary first since e2e specs
# spawn `./itervox` and rely on the embedded web/dist. Not part of `make
# verify` because Playwright pulls a chromium binary the contributor must
# install once with `pnpm exec playwright install chromium`. T-31 / F-NEW-E.
.PHONY: e2e
e2e: build
	cd web && pnpm test:e2e

# Run the route-mocked Lane-2 browser specs (T-61..T-71). These do NOT need a
# real itervox daemon — Vite's dev server is started by Playwright's webServer
# config and every /api/v1/* call is intercepted by `e2e/fixtures/mockApi.ts`.
# Like `make e2e`, not part of `make verify` because the chromium binary is a
# one-time install (`pnpm exec playwright install chromium`).
.PHONY: qa-current-ui
qa-current-ui:
	cd web && pnpm test:ui-current

# Regenerate the docs guides' screenshots (dark + light WebP) into
# site/public/screenshots/guides/<guide>/ from web/e2e/guide-shots/*.spec.ts,
# route-mocked like qa-current-ui. Needs `pnpm install` in web/ and site/
# (sharp comes with the site's Astro). GUIDE=<name> captures one guide;
# PW_CHROMIUM_PATH picks a Chromium other than Playwright's own.
# See web/e2e/guide-shots/README.md. Not part of verify.
.PHONY: guide-shots
guide-shots:
	cd web && pnpm guide-shots $(GUIDE)

# Guide videos (docs + README): records the route-mocked dashboard flows in
# web/e2e/guide-videos/*.spec.ts to site/public/videos/<guide>/<slug>.{mp4,webp,gif}
# and updates site/public/videos/web.manifest.json. Needs ffmpeg (libx264) and
# `pnpm install` in web/ and site/. VIDEO=<name> records one spec file.
# See web/e2e/guide-videos/README.md. Not part of verify.
.PHONY: guide-videos
guide-videos:
	cd web && pnpm guide-videos $(VIDEO)

# Alias for the real-daemon Lane-3 specs. Same prerequisites as `make e2e`.
.PHONY: qa-daemon
qa-daemon: e2e

# Full existing-functionality regression baseline (T-75). Combines:
#   1. `make verify`         — Go race tests + lint + size-budget + vitest
#   2. `make qa-current-ui`  — route-mocked browser smoke (Lane 2)
#   3. `make qa-daemon`      — real-daemon e2e (Lane 3)
#
# NOT part of `make verify` because Playwright requires a one-time
# `pnpm exec playwright install chromium` per contributor; `make verify` must
# stay zero-extra-deps for new contributors.
.PHONY: qa-current
qa-current: verify qa-current-ui qa-daemon
	@echo "qa-current: full existing-functionality baseline passed"

# ── Desktop app (#128, #260) ─────────────────────────────────────────────
# A Tauri v2 tray app in desktop/ that bundles the daemon as a sidecar (see
# site/src/content/docs/guides/desktop-app.mdx). Needs a Rust toolchain;
# `make desktop` additionally needs the Tauri CLI, installed on first use at
# TAURI_CLI_VERSION, and the platform's build tools: Xcode Command Line Tools
# on macOS, the GTK/WebKitGTK/AppIndicator development packages on Linux.
# Not part of `make verify`, which stays Rust-free; CI runs `desktop-test`
# and the unsigned bundles on macOS, Linux and Windows runners
# (.github/workflows/desktop.yml).
DESKTOP_DIR := desktop/src-tauri
TAURI_CLI_VERSION := 2.12.2
HOST_TRIPLE = $(shell rustc -vV | sed -n 's/^host: //p')

.PHONY: desktop desktop-sidecar desktop-sidecar-host desktop-test desktop-tauri-cli desktop-ui

# Both macOS sidecars (arm64 + x86_64, plus a lipo'd universal one) on a Mac;
# the host's sidecar elsewhere.
desktop-sidecar: web-deps web-build
	bash desktop/scripts/build-sidecar.sh

# The sidecar for this machine only (tests, Linux development).
desktop-sidecar-host: web-deps web-build
	bash desktop/scripts/build-sidecar.sh --host

# The app's own pages (desktop/dist) read the @itervox/ui tokens from
# desktop/dist/ui/, a committed copy of web/packages/ui/tokens.css that this
# refreshes (`make ui-drift` fails when it is stale). Committed, so a build
# that calls `cargo tauri build` directly (the Windows CI job, the release
# workflow, `cargo tauri dev`) still has it.
desktop-ui:
	@bash desktop/scripts/copy-ui.sh

# Rust gates plus the end-to-end tests against the real daemon.
desktop-test: desktop-ui desktop-sidecar-host
	cd $(DESKTOP_DIR) && cargo fmt --check
	cd $(DESKTOP_DIR) && cargo clippy --all-targets -- -D warnings
	cd $(DESKTOP_DIR) && ITERVOX_E2E_REQUIRE=1 \
	  ITERVOX_E2E_DAEMON=$(CURDIR)/$(DESKTOP_DIR)/binaries/itervox-$(HOST_TRIPLE) cargo test

desktop-tauri-cli:
	@cargo tauri --version 2>/dev/null | grep -qx 'tauri-cli $(TAURI_CLI_VERSION)' \
	  || cargo install tauri-cli --version $(TAURI_CLI_VERSION) --locked

# The unsigned bundles for this machine: on a Mac
# desktop/src-tauri/target/release/bundle/macos/Itervox.app (+ a .dmg), on
# Linux bundle/appimage/*.AppImage and bundle/deb/*.deb. Releases are built
# by .github/workflows/desktop-release.yml (#130, docs/release-mac.md; Linux
# and Windows #260).
# Signed ad hoc ("-") unless APPLE_SIGNING_IDENTITY names a real identity, so
# the bundle's resources are sealed (`codesign --verify --deep --strict`
# passes), as the release workflow does for unsigned builds. Ignored off macOS.
desktop: desktop-ui desktop-sidecar desktop-tauri-cli
	cd $(DESKTOP_DIR) && APPLE_SIGNING_IDENTITY="$${APPLE_SIGNING_IDENTITY:--}" cargo tauri build
