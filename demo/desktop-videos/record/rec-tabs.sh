#!/bin/bash
# rec-tabs.sh OUT: tabs + embedded dashboard + add project
out=$1
M="${PYTHON:-python3} $(cd "$(dirname "$0")/.." && pwd)/mouse.py"
G="$(dirname "$0")/go.sh"
P=$(cat ${DEMO_ROOT:-/tmp/itervox-desktop-demo}/app.pid)
S="--platform macos --session itv"
key() { osascript -e "tell application \"System Events\" to $1"; }
key "tell (first process whose unix id is $P) to set frontmost to true"
$M move 1500 600
agent-device record start "$out" $S --quality high --max-size 2560 2>&1 | tail -1
t0=$(date +%s.%N)
sleep 3
$M click 982 81; sleep 4
$G Go 'Issue View' >/dev/null; sleep 4
$M click 852 81; sleep 3.5
$M click 982 81 right; sleep 2.5
key "key code 53"; sleep 1.5
$M click 1102 81; tdlg=$(date +%s.%N); sleep 1.5
key 'keystroke "g" using {command down, shift down}'; sleep 1
key 'keystroke "/tmp/itervox-desktop-demo/acme-docs/WORKFLOW.md"'; sleep 0.8
key "key code 36"; sleep 1.2
key "key code 36"; sleep 0.3
tdone=$(date +%s.%N); sleep 5
agent-device record stop $S 2>&1 | tail -1
echo "dlg $(echo "$tdlg - $t0" | bc) done $(echo "$tdone - $t0" | bc)"
