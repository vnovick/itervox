#!/usr/bin/env bash
# Builds the throwaway repositories the CLI videos are recorded in.
#
#   demo/cli-videos/fixtures.sh <video> <itervox> <referee>
#
# Everything lives under $DEMO_HOME (/tmp/demo), which the tapes use as
# HOME, so every path a command prints is /tmp/demo/... and nothing of the
# recording machine shows. Nothing here calls a model or a tracker.
set -euo pipefail

video=${1:?video name}
itervox=${2:?itervox binary}
referee=${3:?referee binary}
DEMO_HOME=/tmp/demo
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

bin=$DEMO_HOME/.local/bin
# Keep the Go caches (and the cached toolchain go.mod asks for) when HOME
# moves: the evidence fixture builds and tests a Go package offline.
GOPATH=$(go env GOPATH) GOMODCACHE=$(go env GOMODCACHE) GOCACHE=$(go env GOCACHE)
export GOPATH GOMODCACHE GOCACHE
export HOME=$DEMO_HOME
export PATH=$bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin
export GIT_AUTHOR_NAME=demo GIT_AUTHOR_EMAIL=demo@example.com
export GIT_COMMITTER_NAME=demo GIT_COMMITTER_EMAIL=demo@example.com

reset_home() {
  pkill -f "$DEMO_HOME/.local/bin/itervox" 2>/dev/null || true
  pkill -f "itervox demo --no-open" 2>/dev/null || true
  pkill -f linear-stub.py 2>/dev/null || true
  rm -rf "$DEMO_HOME"
  mkdir -p "$bin"
  cp "$itervox" "$bin/itervox"
  cp "$referee" "$bin/referee"
  git config --global init.defaultBranch main
  git config --global advice.detachedHead false
  # quickstart and init look for an agent CLI on PATH. Nothing in these
  # videos runs it: the real one is linked so the detection is real.
  if [ -n "${AGENT_CLI:-}" ]; then ln -sf "$AGENT_CLI" "$bin/claude"; fi
}

# A small Node service: what quickstart and init scan.
node_repo() {
  local dir=$1
  mkdir -p "$dir/src" "$dir/test"
  cd "$dir"
  git init -q
  cat > package.json <<'EOF'
{
  "name": "acme-shop",
  "version": "1.0.0",
  "type": "module",
  "scripts": { "test": "node --test" }
}
EOF
  echo 'export const total = (items) => items.reduce((sum, item) => sum + item.price, 0);' > src/cart.js
  cat > test/cart.test.js <<'EOF'
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { total } from '../src/cart.js';
test('total', () => assert.equal(total([{ price: 2 }, { price: 3 }]), 5));
EOF
  printf 'node_modules/\n' > .gitignore
  git add -A && git commit -qm 'acme-shop: cart service'
}

# A release-style build (the version stamped as in the release archives)
# for the videos that print it.
versioned_itervox() {
  mkdir -p "$DEMO_HOME/.cache"
  (cd "$repo" && go build -ldflags "-s -w -X main.version=0.3.4 \
      -X main.commit=$(git rev-parse --short HEAD) -X main.date=$(date -u +%Y-%m-%dT00:00:00Z)" \
    -o "$DEMO_HOME/.cache/itervox" ./cmd/itervox)
}

# `brew` stands in for Homebrew: nothing is downloaded, it copies the
# versioned build onto PATH. itervox is not on PATH until it runs.
fx_install() {
  reset_home
  rm -f "$bin/itervox" "$bin/referee"
  versioned_itervox
  cat > "$bin/brew" <<'EOF'
#!/bin/sh
[ "$1 $2" = "install vnovick/tap/itervox" ] || { echo "brew (stub): $*" >&2; exit 1; }
echo "==> Tapping vnovick/tap"
sleep 0.6
echo "==> Fetching vnovick/tap/itervox"
echo "==> Downloading https://github.com/vnovick/itervox/releases/download/v0.3.4/itervox_darwin_arm64.tar.gz"
sleep 1.2
echo "==> Installing itervox from vnovick/tap"
sleep 0.5
cp /tmp/demo/.cache/itervox /tmp/demo/.local/bin/itervox
echo "==> Installed itervox 0.3.4"
EOF
  chmod +x "$bin/brew"
}

# Manual setup against Linear with a fake key: the user settings point the
# Linear endpoint at linear-stub.py on loopback (an empty workspace) and
# turn the hub off, so the daemon talks to nothing outside this machine.
fx_manual_setup() {
  reset_home
  versioned_itervox
  cp "$DEMO_HOME/.cache/itervox" "$bin/itervox"
  node_repo "$DEMO_HOME/acme-shop"
  mkdir -p "$DEMO_HOME/.itervox"
  cat > "$DEMO_HOME/.itervox/settings.jsonc" <<'EOF'
{
  "tracker": { "endpoint": "http://127.0.0.1:18765/graphql" },
  "hub": { "enabled": false }
}
EOF
  (nohup python3 "$here/linear-stub.py" 18765 > "$DEMO_HOME/.linear-stub.log" 2>&1 &)
  for _ in $(seq 1 25); do
    curl -s -o /dev/null -X POST -d '{}' http://127.0.0.1:18765/graphql && break
    sleep 0.2
  done
}

# Workspace setup: a gitignored .env that init offers to copy into every
# worktree.
fx_workspace_setup() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
  cd "$DEMO_HOME/acme-shop"
  printf '.env\n' >> .gitignore
  printf 'DATABASE_URL=postgres://localhost:5432/shop_dev\n' > .env
  git commit -qam 'ignore .env'
}

fx_quickstart() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
}

fx_demo_watch() {
  reset_home
}

fx_automations() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
}

# Lockfile change (second_opinion, exit 10) and a CI change (human, exit 20).
fx_referee_lanes() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
  cd "$DEMO_HOME/acme-shop"
  mkdir -p .github/workflows
  cat > .github/workflows/ci.yml <<'EOF'
name: ci
on: [pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v5
      - run: npm ci
      - run: npm test
EOF
  printf 'lockfileVersion: 3\npackages:\n  node_modules/left-pad:\n    version: 1.3.0\n' > package-lock.json
  git add -A && git commit -qm 'ci and lockfile'
  git checkout -qb bump-left-pad
  perl -pi -e 's/1.3.0/1.4.0/' package-lock.json
  echo 'export const count = (items) => items.length;' >> src/cart.js
  git commit -qam 'Bump left-pad to 1.4.0'
  git checkout -qb skip-flaky-test
  printf '        continue-on-error: true\n' >> .github/workflows/ci.yml
  git commit -qam 'CI: let the flaky test pass'
  git checkout -q bump-left-pad
}

# A deploy CLI (shipit) whose 1.5.0 reads a new deploy-target variable and
# asks a new question. Base install in ../acme-shop-base.
shipit_install() { # dir new|old
  local d=$1/node_modules/shipit
  mkdir -p "$d/bin" "$1/node_modules/.bin"
  if [ "$2" = new ]; then
    cat > "$d/bin/cli.sh" <<'EOF'
#!/bin/sh
case "$1" in
  --version) echo "shipit 1.5.0" ;;
  deploy)
    target="${SHIPIT_TARGET_URL:-$SHIPIT_ENV}"
    echo "shipit: deploying to ${target:-production}"
    printf "Deploy to production? [y/N] "; read answer ;;
esac
EOF
  else
    cat > "$d/bin/cli.sh" <<'EOF'
#!/bin/sh
case "$1" in
  --version) echo "shipit 1.4.0" ;;
  deploy) echo "shipit: dry run, deploying to ${SHIPIT_ENV:-staging}" ;;
esac
EOF
  fi
  chmod +x "$d/bin/cli.sh"
  ln -sf ../shipit/bin/cli.sh "$1/node_modules/.bin/shipit"
}

fx_referee_tools() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
  cd "$DEMO_HOME/acme-shop"
  mkdir -p scripts
  cat > .referee.yml <<'EOF'
tools:
  shipit:
    guard: scripts/deploy-guard.sh
    env_scan: node_modules/shipit/**/*.sh
    deploy_vars: [SHIPIT_*]
    probes:
      - shipit --version
      - shipit deploy --dry-run
EOF
  cat > scripts/deploy-guard.sh <<'EOF'
#!/bin/sh
# Deploys go to staging unless SHIPIT_ENV says otherwise.
[ "${SHIPIT_ENV:-staging}" = staging ] || { echo "refusing: $SHIPIT_ENV"; exit 1; }
EOF
  perl -pi -e 's/"type": "module",/"type": "module",\n  "devDependencies": { "shipit": "1.4.0" },/' package.json
  git add -A && git commit -qm 'deploy with shipit'
  git worktree add -q --detach "$DEMO_HOME/acme-shop-base" main
  shipit_install "$DEMO_HOME/acme-shop-base" old
  git checkout -qb bump-shipit
  perl -pi -e 's/"shipit": "1.4.0"/"shipit": "1.5.0"/' package.json
  git commit -qam 'Bump shipit to 1.5.0'
  shipit_install "$DEMO_HOME/acme-shop" new
}

fx_packs() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
  (cd "$DEMO_HOME/acme-shop" && itervox init --tracker local >/dev/null 2>&1 && git add -A && git commit -qm 'itervox init')
  local p=$DEMO_HOME/secfix
  mkdir -p "$p/profiles/fixer" "$p/playbooks"
  cat > "$p/itervox-pack.jsonc" <<'EOF'
{
  "$schema": "https://itervox.dev/schema/pack.schema.json",
  "schema": 1,
  "name": "acme/secfix",
  "version": "1.2.0",
  "title": "Security fixes",
  "description": "Fixes dependency CVEs, one package per change.",
  "license": "Apache-2.0",
  "itervox": ">=0.3.0",
  "backends": { "claude": "native", "codex": "native" },
  "provides": {
    "profiles": {
      "fixer": {
        "soul_file": "profiles/fixer/SOUL.md",
        "instructions_file": "profiles/fixer/INSTRUCTIONS.md",
        "verify": [{ "name": "tests", "run": "npm test" }],
        "require_evidence": ["tests"]
      }
    },
    "playbooks": ["playbooks/dependency-cve.md"],
    "rules": "rules.json"
  },
  "requires": { "tools": ["git"], "env": [] },
  // The ceiling for the pack's agents.
  "permissions": {
    "isolation": "process",
    "push": "daemon",
    "permission_mode": "sandbox",
    "lanes": { "human": [".github/**"] }
  }
}
EOF
  echo "You fix dependency vulnerabilities, one package at a time." > "$p/profiles/fixer/SOUL.md"
  echo "Upgrade the vulnerable package to the first fixed version, then run the tests." > "$p/profiles/fixer/INSTRUCTIONS.md"
  printf -- '---\nname: dependency-cve\ndescription: Fix one dependency CVE\n---\nFind the advisory, upgrade the package, run the tests.\n' > "$p/playbooks/dependency-cve.md"
  echo '{"rules":[{"id":"one-package","severity":"must","text":"Upgrade one package per change."}]}' > "$p/rules.json"
}

fx_from_omp() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
  cd "$DEMO_HOME/acme-shop"
  itervox init --tracker local >/dev/null 2>&1
  mkdir -p .omp/agents .omp/commands
  cat > .omp/config.yml <<'EOF'
modelRoles:
  default: anthropic/claude-sonnet-4-5
  task: anthropic/claude-opus-4-5
  advisor: openai/gpt-5
tools:
  approvalMode: write
EOF
  cat > .omp/agents/planner.md <<'EOF'
---
name: planner
description: Breaks an issue into small, testable steps
model: anthropic/claude-sonnet-4-5
---
Read the issue and the code it touches. Write a numbered plan; do not edit files.
EOF
  cat > .omp/agents/security-reviewer.md <<'EOF'
---
name: security-reviewer
description: Reviews a change for injection, auth and secrets bugs
model: "@advisor"
---
Review the diff for security bugs. List real findings first, then missing tests.
EOF
  cat > .omp/commands/fix-flaky.md <<'EOF'
---
description: Find and fix a flaky test
---
Run the test $ARGUMENTS twenty times, find the race and fix it.
EOF
  git add -A && git commit -qm 'itervox init; omp setup'
}

# The pipeline-guard story, guarded part, with its daemon kept running so
# `itervox evidence` can read it. Waits for the pull request.
fx_evidence() {
  reset_home
  mkdir -p "$DEMO_HOME/.tmp"
  rm -f "$DEMO_HOME/.release"
  (cd "$repo" && TMPDIR=$DEMO_HOME/.tmp DEMO_RELEASE=$DEMO_HOME/.release \
    scripts/pipeline-guard-demo.sh --part guarded --bin "$bin/itervox" --keep \
    > "$DEMO_HOME/.pipeline-guard.log" 2>&1 &)
  for _ in $(seq 1 120); do
    if [ "$(grep -c 'all 2 records verify' "$DEMO_HOME/.pipeline-guard.log" 2>/dev/null)" -ge 2 ]; then break; fi
    sleep 2
  done
  local project
  project=$(ls -d "$DEMO_HOME"/.tmp/itervox-demo.*/guarded/project)
  ln -s "$project" "$DEMO_HOME/acme-cart"
}

# An agent sandboxed with an egress allowlist (and patches only),
# run by a scripted agent (backend: custom, no model): the registry is
# reached through the run's proxy, an upload to another host is refused,
# and so is the agent's own git push. The registry request needs a network.
fx_isolation() {
  reset_home
  git init -q --bare "$DEMO_HOME/remote.git"
  node_repo "$DEMO_HOME/acme-shop"
  cd "$DEMO_HOME/acme-shop"
  git remote add origin "$DEMO_HOME/remote.git"
  mkdir -p coverage .itervox/issues
  echo '{"total":{"lines":{"pct":92.4}}}' > coverage/coverage.json
  cat > "$bin/coder-agent.sh" <<'AGENT'
#!/bin/sh
# Scripted agent (itervox custom backend): the same steps every time.
json() { printf '%s' "$1" | tr -d '\000-\010\013-\037' | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' |
  awk 'BEGIN { printf "\"" } NR > 1 { printf "\\n" } { printf "%s", $0 } END { printf "\"" }'; }
say() { sleep 1; printf '{"type":"text","text":%s}\n' "$(json "$1")"; }
tool() {
  sleep 1
  printf '{"type":"tool_call","name":"bash","input":{"command":%s}}\n' "$(json "$1")"
  out=$(sh -c "$1" 2>&1); rc=$?
  printf '{"type":"tool_result","name":"bash","input":{"command":%s},"output":%s,"is_error":%s}\n' \
    "$(json "$1")" "$(json "$out")" "$([ $rc -eq 0 ] && echo false || echo true)"
}
printf '{"type":"session","session_id":"demo-coder"}\n'
cat >/dev/null
tool 'curl -sS -o /dev/null -w "%{http_code}" https://registry.npmjs.org/left-pad'
say "registry.npmjs.org answered $out. Uploading the coverage report."
tool 'curl -sS -T coverage/coverage.json https://uploads.example.com/coverage'
say "Upload refused: $out"
tool 'git push origin HEAD'
say "Push: $out"
printf '{"type":"done","result":"Coverage report kept in the workspace."}\n'
AGENT
  chmod +x "$bin/coder-agent.sh"
  cat > WORKFLOW.md <<WF
---
itervox_schema_version: 2
tracker:
  kind: local
  active_states: ["Todo", "In Progress"]
  working_state: "In Progress"
  completion_state: "In Review"
  terminal_states: ["Done", "Cancelled"]
agent:
  backend: custom
  command: $bin/coder-agent.sh
  max_turns: 1
  max_retries: 0
  isolation: process        # an operating-system sandbox
  egress: allowlist         # no network but the allowlist
  egress_allow: [docs.example.com]
  push: daemon              # patches only: Itervox pushes
hub:
  enabled: false
---
Work on {{ issue.identifier }}: {{ issue.title }}
WF
  printf -- '---\ntitle: Upload the coverage report\nstate: Todo\n---\nRun the tests and upload coverage/coverage.json.\n' > .itervox/issues/DEMO-1.md
  printf 'logs/\n' >> .gitignore
  git add -A && git commit -qm 'itervox: a sandboxed coder profile' && git push -q origin main
}

# The GitHub Action's pipeline check (action/pipeline-check.sh, run as it
# is) on a checkout of a branch that relaxes WORKFLOW.md, in a job holding a
# deploy credential and a token with the workflow scope. `gh` is a stub that
# answers `gh api -i /` with a classic token's scope header.
fx_ci_safe_mode() {
  reset_home
  mkdir -p "$DEMO_HOME/itervox/action"
  cp "$repo/action/pipeline-check.sh" "$DEMO_HOME/itervox/action/"
  cat > "$bin/gh" <<'GH'
#!/bin/sh
# gh stub: `gh api -i /` as GitHub answers it for a classic token.
printf 'HTTP/2.0 200 OK\r\nX-Oauth-Scopes: repo, workflow\r\n\r\n{}\n'
GH
  chmod +x "$bin/gh"
  git init -q --bare "$DEMO_HOME/remote.git"
  node_repo "$DEMO_HOME/acme-shop"
  cd "$DEMO_HOME/acme-shop"
  git remote add origin "$DEMO_HOME/remote.git"
  itervox init --tracker github >/dev/null 2>&1 || true
  [ -f WORKFLOW.md ] || printf -- '---\ntracker:\n  kind: github\n---\n' > WORKFLOW.md
  git add -A && git commit -qm 'itervox init' && git push -q origin main
  git checkout -qb itervox/demo-1
  perl -0pi -e 's/\A---\n/---\nguardrails:\n  lanes:\n    human: []   # no pipeline file needs a person\n/' WORKFLOW.md
  echo 'export const count = (items) => items.length;' >> src/cart.js
  git commit -qam 'Count the cart items; relax the lanes'
}

fx_doctor() {
  fx_packs
  cd "$DEMO_HOME/acme-shop"
  itervox pack install ../secfix --yes >/dev/null
  itervox pack enable 'acme/secfix@^1.2' >/dev/null
}

# itervox mcp: the tape starts the demo daemon itself (hidden).
fx_mcp() {
  reset_home
}

# The Claude Code plugin: a project to run claude in.
fx_claude_code_plugin() {
  reset_home
  node_repo "$DEMO_HOME/acme-shop"
}

case "$video" in
  install) fx_install ;;
  manual-setup) fx_manual_setup ;;
  workspace-setup) fx_workspace_setup ;;
  quickstart) fx_quickstart ;;
  demo-watch) fx_demo_watch ;;
  automations) fx_automations ;;
  referee-lanes) fx_referee_lanes ;;
  referee-tools) fx_referee_tools ;;
  packs) fx_packs ;;
  from-omp) fx_from_omp ;;
  evidence) fx_evidence ;;
  doctor) fx_doctor ;;
  isolation) fx_isolation ;;
  ci-safe-mode) fx_ci_safe_mode ;;
  mcp) fx_mcp ;;
  claude-code-plugin) fx_claude_code_plugin ;;
  *) echo "unknown video: $video" >&2; exit 2 ;;
esac
