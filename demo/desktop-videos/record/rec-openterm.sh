#!/bin/bash
# rec-openterm.sh OUT: set terminal_command in the Sessions window, then Open in iTerm
out=$1
PY=${PYTHON:-python3}
M="$PY $(cd "$(dirname "$0")/.." && pwd)/mouse.py"
P=$(cat ${DEMO_ROOT:-/tmp/itervox-desktop-demo}/app.pid)
S="--platform macos --session itv"
key() { osascript -e "tell application \"System Events\" to $1"; }
key "tell (first process whose unix id is $P) to set frontmost to true"
key "tell (first process whose unix id is $P) to perform action \"AXRaise\" of (first window whose name starts with \"Sessions\")"
$M click 1800 773; sleep 1.5   # Reset to default
$M move 2000 900
agent-device record start "$out" $S --quality high --max-size 2560 2>&1 | tail -1
t0=$(date +%s.%N)
sleep 2.5
$M click 1955 736; sleep 0.6
key 'keystroke "[\"open\", \"-a\", \"iTerm\", \"{script}\"]"'; sleep 1.2
$M click 1707 773; sleep 2.5
$M move 2176 540; sleep 0.8
$M click 2176 562; tclick=$(date +%s.%N)
for i in $(seq 1 30); do b=$($PY $(cd "$(dirname "$0")/.." && pwd)/winbounds.py iTerm | awk '/layer=8/ {split($NF,a,":"); if (a[1]>=200 && a[1]<600 && a[2]>=200) print $NF}'); [ -n "$b" ] && break; sleep 0.2; done
IFS=: read w h x y <<<"$b"
sleep 0.5; $M click $((x + w*3/4)) $((y + h - 30)); tok=$(date +%s.%N)
attached=""
for i in $(seq 1 40); do [ -n "$(tmux list-clients 2>/dev/null)" ] && { attached=1; break; }; sleep 0.2; done
sleep 2
if [ -n "$attached" ] && [ -z "$($PY $(cd "$(dirname "$0")/.." && pwd)/winbounds.py iTerm | grep layer=8 | awk '{split($NF,a,":"); if (a[1]>=200) print}')" ]; then
  $M click 500 600; sleep 0.8
  key 'keystroke "run the tests again"'; sleep 0.6
  key "key code 36"
else
  echo "NOT ATTACHED: skipped typing"
fi
sleep 4.5
agent-device record stop $S 2>&1 | tail -1
echo "click $(echo "$tclick - $t0" | bc) ok $(echo "$tok - $t0" | bc) dlg=$b"
