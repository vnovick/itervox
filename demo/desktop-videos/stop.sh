#!/usr/bin/env bash
# stop.sh: quit the app, stop the demo daemons, the model stand-in and the
# demo tmux server. Leaves $DEMO_ROOT in place (setup.sh replaces it).
root=${DEMO_ROOT:-/tmp/itervox-desktop-demo}
for f in app model-server acme-shop.daemon acme-api.daemon acme-docs.daemon; do
  [[ -f "$root/$f.pid" ]] && kill "$(cat "$root/$f.pid")" 2>/dev/null
  rm -f "$root/$f.pid"
done
# Only the tmux sessions a demo daemon started (tagged with its project dir).
tmux list-sessions -F '#{session_name}' 2>/dev/null | while read -r s; do
  proj=$(tmux show-options -t "$s" -v @itervox-project 2>/dev/null)
  case "$proj" in "$root"/* | /private"$root"/*) tmux kill-session -t "$s" ;; esac
done
sleep 1
pgrep -f "$root/" >/dev/null && pkill -f "$root/" 2>/dev/null
echo "stop: done"
