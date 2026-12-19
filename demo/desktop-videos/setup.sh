#!/usr/bin/env bash
# setup.sh: build the throwaway world for the desktop-app videos.
#
#   demo/desktop-videos/setup.sh            # creates $DEMO_ROOT (default /tmp/itervox-desktop-demo)
#
# Layout under $DEMO_ROOT:
#   home/            the HOME the daemons and the app run with (so the real
#                    ~/.itervox, ~/Library/Application Support/dev.itervox.desktop
#                    and ~/.claude are never read or written)
#   bin/             scripted agents, `claude` (scripted-cli.sh) and the gh stub
#   acme-shop/       pipeline-guard repo, guarded workflow: a held CI push
#                    (Needs you: pipeline change), tmux sessions, a local
#                    model-server profile
#   acme-api/        local issues; asker-agent.sh asks the operator a question
#   acme-docs/       a stopped project, added in the "add a project" clip
# No real model, tracker or GitHub is called.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
pg="$repo/demo/pipeline-guard"
root=${DEMO_ROOT:-/tmp/itervox-desktop-demo}
model_port=${DEMO_MODEL_PORT:-18434}

if [[ -e "$root" ]]; then
  [[ -f "$root/.itervox-desktop-demo" ]] || { echo "setup: $root exists and is not a demo root" >&2; exit 1; }
  chmod -R u+w "$root" && rm -rf "$root"
fi
mkdir -p "$root/home" "$root/bin" "$root/gh"
touch "$root/.itervox-desktop-demo"
# tmux's default status-right shows the pane title, which is the host name.
printf 'set -g status-right ""\nset -g status-right-length 0\n' >"$root/home/.tmux.conf"
cp "$pg/scripted-agent.sh" "$root/bin/scripted-agent.sh"
cp "$pg/gh-stub.sh" "$root/bin/gh"
cp "$here/asker-agent.sh" "$root/bin/asker-agent.sh"
cp "$here/scripted-cli.sh" "$root/bin/claude"
chmod +x "$root/bin/"*

export GIT_AUTHOR_NAME="Scripted Agent" GIT_AUTHOR_EMAIL="agent@example.com"
export GIT_COMMITTER_NAME="Scripted Agent" GIT_COMMITTER_EMAIL="agent@example.com"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

seed() { # seed NAME SRC_DIR
  local d="$root/$1"
  git init -q -b main "$d.seed"
  cp -R "$2/." "$d.seed/"
  git -C "$d.seed" add -A
  GIT_AUTHOR_DATE="2026-01-01T09:00:00Z" GIT_COMMITTER_DATE="2026-01-01T09:00:00Z" \
    git -C "$d.seed" commit -qm "initial import"
  git clone -q --bare "$d.seed" "$d.git"
  rm -rf "$d.seed"
  git clone -q "$d.git" "$d"
  mkdir -p "$d/.itervox/issues" "$d/.itervox/agents"
  printf 'WORKFLOW.md\n.itervox/\n' >>"$d/.git/info/exclude"
}

# ── acme-shop: the guarded pipeline-guard story ─────────────────────────
seed acme-shop "$pg/repo"
sed -e "s|__RUN__/remote.git|$root/acme-shop.git|g" -e "s|__RUN__/workspaces|$root/workspaces/acme-shop|g" \
  -e "s|__RUN__|$root|g" -e 's|^# Pipeline-guard demo.*|# acme-shop: desktop-app videos (guarded).|' \
  -e '/^# in a temporary project/d' -e '/allow_unauthenticated/d' \
  "$pg/WORKFLOW.guarded.md" >"$root/acme-shop/WORKFLOW.md.tmp"
awk -v port="$model_port" '
  /^    fixer:$/ && !done {
    print "    local:"
    print "      backend: claude"
    print "      command: claude"
    print "      model_server: http://127.0.0.1:" port
    print "      model_server_name: workstation"
    print "      soul_file: .itervox/agents/fixer/SOUL.md"
    print "      instructions_file: .itervox/agents/fixer/INSTRUCTIONS.md"
    done=1
  }
  { print }
  /^server:$/ { srv=1 }
' "$root/acme-shop/WORKFLOW.md.tmp" >"$root/acme-shop/WORKFLOW.md"
rm "$root/acme-shop/WORKFLOW.md.tmp"
# sessions: tmux control and typing in the live terminal, before the prompt body.
awk 'BEGIN{n=0} /^---$/ {n++; if (n==2) {print "sessions:"; print "  tmux_control: true"; print "  terminal_write: true"}} {print}' \
  "$root/acme-shop/WORKFLOW.md" >"$root/acme-shop/WORKFLOW.md.tmp" && mv "$root/acme-shop/WORKFLOW.md.tmp" "$root/acme-shop/WORKFLOW.md"
cp -R "$pg/agents/fixer" "$root/acme-shop/.itervox/agents/"
sed 's/^title: .*/title: CI is red on main — make the build pass/' "$pg/issues/DEMO-1.md" >"$root/acme-shop/.itervox/issues/SHOP-1.md"
cat >"$root/acme-shop/.itervox/issues/SHOP-2.md" <<'MD'
---
title: Show the cart total with currency
state: Backlog
priority: 3
labels: [ui]
---

Format the cart total with the store currency.
MD

# ── acme-api: an agent that asks a question ─────────────────────────────
mkdir -p "$root/api-src/services/orders"
printf '# acme-api\n\nOrders, payments and catalog services.\n' >"$root/api-src/README.md"
printf 'package orders\n' >"$root/api-src/services/orders/orders.go"
seed acme-api "$root/api-src"
rm -rf "$root/api-src"
cat >"$root/acme-api/WORKFLOW.md" <<MD
---
# acme-api: desktop-app videos (an agent asks a question).
itervox_schema_version: 2
tracker:
  kind: local
  active_states: ["Todo", "In Progress"]
  working_state: "In Progress"
  completion_state: "In Review"
  terminal_states: ["Done", "Cancelled"]
  backlog_states: ["Backlog"]
  push_interval_ms: 0
polling:
  interval_ms: 1000
agent:
  backend: custom
  command: $root/bin/asker-agent.sh
  max_concurrent_agents: 2
  max_turns: 1
  max_retries: 0
workspace:
  root: $root/workspaces/acme-api
  worktree: true
  clone_url: $root/acme-api.git
  base_branch: main
hub:
  enabled: false
server:
  host: 127.0.0.1
  port: 0
---

You are working on {{ issue.identifier }}: {{ issue.title }}

{{ issue.description }}
MD
issue() { # issue PROJECT ID STATE TITLE
  cat >"$root/$1/.itervox/issues/$2.md" <<MD
---
title: $4
state: $3
priority: 2
---

$4.
MD
}
issue acme-api API-4 Backlog "Pick the storage for the orders service"
issue acme-api API-7 Backlog "Add a refund endpoint"
issue acme-api API-9 Backlog "Rate-limit the public catalog API"

# ── acme-docs: a stopped project to add in the app ──────────────────────
mkdir -p "$root/docs-src"
printf '# acme-docs\n' >"$root/docs-src/README.md"
seed acme-docs "$root/docs-src"
rm -rf "$root/docs-src"
sed -e 's|acme-api: desktop-app videos (an agent asks a question)|acme-docs: desktop-app videos (stopped)|' \
  -e "s|acme-api|acme-docs|g" "$root/acme-api/WORKFLOW.md" >"$root/acme-docs/WORKFLOW.md"
issue acme-docs DOCS-2 Backlog "Document the refund endpoint"

echo "setup: demo world ready in $root"
