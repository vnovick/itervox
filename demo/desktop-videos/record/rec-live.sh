#!/bin/bash
# rec-live.sh OUT: Sessions window -> Live terminal window, typing into the session
out=$1
M="${PYTHON:-python3} $(cd "$(dirname "$0")/.." && pwd)/mouse.py"
P=$(cat ${DEMO_ROOT:-/tmp/itervox-desktop-demo}/app.pid)
S="--platform macos --session itv"
key() { osascript -e "tell application \"System Events\" to $1"; }
key "tell (first process whose unix id is $P) to perform action \"AXRaise\" of (first window whose name starts with \"Sessions\")"
key "tell (first process whose unix id is $P) to set frontmost to true"
$M move 1900 300
agent-device record start "$out" $S --quality high --max-size 2560 2>&1 | tail -1
sleep 3
$M move 2047 495; sleep 0.8
$M click 2047 562; sleep 4.5
$M click 1280 500; sleep 1
key 'keystroke "add a test for the discount"'; sleep 0.8
key "key code 36"; sleep 5
agent-device record stop $S 2>&1 | tail -1
