#!/bin/sh
# scripted-cli.sh: installed as `claude` on the demo daemons' PATH so that a
# dashboard "New session" (an interactive CLI in tmux) runs this instead of a
# real agent. No model is called. It prints a few lines of work and then
# echoes whatever is typed into the session.
case "${1:-}" in --version | -v) echo "0.0.0 (scripted demo CLI)"; exit 0 ;; esac
prompt=""
for a in "$@"; do case "$a" in -*) ;; acceptEdits | default | plan | bypassPermissions) ;; *) prompt=$a ;; esac; done
p() { printf '%b\n' "$1"; sleep "${DEMO_CLI_PACE:-0.6}"; }
clear
p "\033[1;35m* scripted demo agent\033[0m  (no model; for the itervox docs)"
p "  cwd: $(basename "$PWD")"
p ""
[ -n "$prompt" ] && p "\033[1m> $prompt\033[0m"
p "\033[2m  reading cart.go, cart_test.go\033[0m"
p "\033[33m  running: go test ./...\033[0m"
p "  --- FAIL: TestTotal (0.00s)"
p "      cart_test.go:14: Total = 900, want 1200"
p "\033[2m  the discount is applied twice in Total()\033[0m"
p "\033[32m  edit cart.go: apply the discount once\033[0m"
p "\033[33m  running: go test ./...\033[0m"
p "\033[32m  ok   example.com/cart  0.01s\033[0m"
p ""
p "Done. Waiting for your next message."
while :; do
	printf '\033[1m> \033[0m'
	IFS= read -r line || { sleep 3600; continue; }
	[ -n "$line" ] && p "\033[2m  (scripted) noted: $line\033[0m"
done
