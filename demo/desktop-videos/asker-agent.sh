#!/bin/sh
# asker-agent.sh: a scripted itervox custom backend for the desktop-app videos.
# No model is involved: it reports two harmless tool calls, then asks the
# operator a question (input_required) and ends the turn. A resumed turn
# (the operator answered) says thanks and finishes.
set -u
pace=${DEMO_AGENT_PACE:-2}
prompt=$(cat)
say() { sleep "$pace"; printf '{"type":"text","text":"%s"}\n' "$1"; }
tool() {
	sleep "$pace"
	printf '{"type":"tool_call","name":"bash","input":{"command":"%s"}}\n' "$1"
	sleep 1
	printf '{"type":"tool_result","name":"bash","input":{"command":"%s"},"output":"%s","is_error":false}\n' "$1" "$2"
}
printf '{"type":"session","session_id":"scripted-%s"}\n' "$$"
case "$prompt" in
*"operator replied"* | *"Operator reply"* | *"Reply:"*)
	say "Thanks. Going ahead with that choice."
	printf '{"type":"done","result":"finished"}\n'
	exit 0
	;;
esac
say "Reading the issue and the service layout."
tool "ls services" "orders  payments  catalog"
tool "grep -rn 'DATABASE_URL' services/orders" "services/orders/config.go:12: url := os.Getenv(\\\"DATABASE_URL\\\")"
q=${DEMO_QUESTION:-"Which database should the orders service use: Postgres or SQLite?"}
case "$prompt" in
*API-7*) q="Should the refund endpoint keep the v1 response shape for old clients?" ;;
esac
sleep "$pace"
printf '{"type":"input_required","question":"%s"}\n' "$q"
printf '{"type":"done","result":"waiting for the operator"}\n'
