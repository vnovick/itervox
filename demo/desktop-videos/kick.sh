#!/usr/bin/env bash
# kick.sh: start the scripted runs so that work is waiting on the operator.
#   kick.sh shop   SHOP-1 to Todo (fixer profile): its CI push is held -> Needs you: pipeline change
#   kick.sh api    API-4 and API-7 to Todo: each agent asks a question -> Needs you: question
#   kick.sh session  a "New session" in tmux on acme-shop (runs the scripted CLI)
set -euo pipefail
root=${DEMO_ROOT:-/tmp/itervox-desktop-demo}
api() { # api PROJECT METHOD PATH [JSON]
  local p=$1 url tok; url=$(tr -d '\r\n' <"$root/$p/.itervox/dashboard_url"); url=${url%/}
  tok=$(cat "$root/logs/$p/api-token")
  local args=(-fsS --max-time 10 -X "$2" -H "Authorization: Bearer $tok" "$url/api/v1$3")
  [[ $# -ge 4 ]] && args+=(-H 'Content-Type: application/json' -d "$4")
  curl "${args[@]}"
}
case "${1:?shop|api|session}" in
shop)
  api acme-shop POST /issues/SHOP-1/profile '{"profile":"fixer"}' >/dev/null
  api acme-shop PATCH /issues/SHOP-1/state '{"state":"Todo"}' >/dev/null ;;
api)
  api acme-api PATCH /issues/API-4/state '{"state":"Todo"}' >/dev/null
  api acme-api PATCH /issues/API-7/state '{"state":"Todo"}' >/dev/null ;;
session)
  api acme-shop POST /sessions "{\"backend\":\"claude\",\"prompt\":\"Fix the failing cart test\"}" ;;
*) echo "kick: shop, api or session" >&2; exit 2 ;;
esac
