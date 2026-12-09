#!/bin/bash
out=$1
PY=${PYTHON:-python3}
M="$PY $(cd "$(dirname "$0")/.." && pwd)/mouse.py"
S="--platform macos --session itv"
agent-device open dev.itervox.desktop --surface menubar $S >/dev/null 2>&1
agent-device snapshot -i $S >/dev/null 2>&1
$M move 1900 600
agent-device record start "$out" $S --quality high --max-size 2560 2>&1 | tail -1
sleep 2.5
$M move 2470 81; sleep 5
$M move 1900 500; sleep 1
agent-device click @e3 $S 2>&1 | tail -1; sleep 6
osascript -e 'tell application "System Events" to key code 53'; sleep 1
agent-device record stop $S 2>&1 | tail -1
