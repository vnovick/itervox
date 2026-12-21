#!/bin/bash
# rec-needs-you.sh OUT: tray menu -> Needs you -> SHOP-1 (opens its dashboard at the issue)
out=$1
S="--platform macos --session itv"
agent-device open dev.itervox.desktop --surface menubar $S >/dev/null 2>&1
agent-device snapshot -i $S >/dev/null 2>&1
agent-device record start "$out" $S --quality high --max-size 2560 2>&1 | tail -1
sleep 3
agent-device click @e3 $S; sleep 1.5            # the Itervox menu-bar item
agent-device snapshot -i $S >/dev/null 2>&1
agent-device click @e7 $S; sleep 1              # Needs you (3)
ref=$(agent-device snapshot -i $S 2>&1 | grep "SHOP-1 · pipeline change" | grep -o "@e[0-9]*" | head -1)
sleep 2.5
agent-device click "$ref" $S; sleep 0.8         # highlights the item; Return opens it
osascript -e 'tell application "System Events" to key code 36'; sleep 8
agent-device record stop $S
