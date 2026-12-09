#!/bin/sh
# go.sh MENU ITEM: click an item of the app's menu bar
osascript -e "tell application \"System Events\" to tell (first process whose unix id is $(cat ${DEMO_ROOT:-/tmp/itervox-desktop-demo}/app.pid)) to click menu item \"$2\" of menu \"$1\" of menu bar 1"
