#!/usr/bin/env bash
# start.sh: start the demo daemons, the stand-in model server and the app,
# all with HOME=$DEMO_ROOT/home. Run setup.sh first.
#
#   demo/desktop-videos/start.sh [--app PATH/Itervox.app] [--no-app]
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
root=${DEMO_ROOT:-/tmp/itervox-desktop-demo}
model_port=${DEMO_MODEL_PORT:-18434}
app="$repo/desktop/src-tauri/target/release/bundle/macos/Itervox.app"
start_app=1
while (($#)); do
  case "$1" in
  --app) app=${2:?}; shift 2 ;;
  --no-app) start_app=0; shift ;;
  *) echo "start: unknown argument $1" >&2; exit 2 ;;
  esac
done
[[ -f "$root/.itervox-desktop-demo" ]] || { echo "start: run setup.sh first" >&2; exit 1; }
bin="$app/Contents/MacOS/itervox"
[[ -x "$bin" ]] || { echo "start: no daemon in $app" >&2; exit 1; }

for k in ITERVOX_SERVER_PORT ITERVOX_SERVER_HOST PORT ITERVOX_API_TOKEN GITHUB_TOKEN GH_TOKEN \
  LINEAR_API_KEY ANTHROPIC_API_KEY OPENAI_API_KEY TMUX; do unset "$k"; done
export HOME="$root/home" PATH="$root/bin:$PATH" DEMO_GH_STATE="$root/gh"
export XDG_CONFIG_HOME="$HOME/.config" XDG_STATE_HOME="$HOME/.local/state"
export XDG_CACHE_HOME="$HOME/.cache" XDG_DATA_HOME="$HOME/.local/share" GH_CONFIG_DIR="$HOME/.config/gh"
export GIT_AUTHOR_NAME="Scripted Agent" GIT_AUTHOR_EMAIL="agent@example.com"
export GIT_COMMITTER_NAME="Scripted Agent" GIT_COMMITTER_EMAIL="agent@example.com"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GOTOOLCHAIN=local GOFLAGS=-mod=mod
# tmux: the default server, because the terminal that "Open in Terminal"
# starts attaches there; stop.sh kills only the demo's own sessions.
export DEMO_AGENT_PACE=${DEMO_AGENT_PACE:-2}

# A stand-in "model server": any HTTP answer counts as answering.
(cd "$root" && exec python3 -m http.server "$model_port" --bind 127.0.0.1) >"$root/model-server.log" 2>&1 &
echo $! >"$root/model-server.pid"

for p in acme-shop acme-api; do
  (cd "$root/$p" && exec "$bin" -workflow "$root/$p/WORKFLOW.md" -logs-dir "$root/logs/$p") \
    >"$root/$p.daemon.log" 2>&1 </dev/null &
  echo $! >"$root/$p.daemon.pid"
done
for p in acme-shop acme-api; do
  f="$root/$p/.itervox/dashboard_url"
  for _ in $(seq 1 150); do [[ -s "$f" ]] && break; sleep 0.2; done
  [[ -s "$f" ]] || { echo "start: $p did not start; see $root/$p.daemon.log" >&2; tail -20 "$root/$p.daemon.log" >&2; exit 1; }
  echo "start: $p at $(cat "$f")"
done

if ((start_app)); then
  "$app/Contents/MacOS/itervox-desktop" >"$root/app.log" 2>&1 </dev/null &
  echo $! >"$root/app.pid"
  echo "start: app pid $(cat "$root/app.pid")"
fi
