# An automation is a rule in the settings: a trigger, a profile and the
# instructions. init --template daily-qa writes one; doctor checks them.
Output out/automations.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox init --tracker local --template daily-qa | grep wrote"
Sleep 400ms
Enter
Wait+Screen@60s /playbook/
Sleep 2.5s
Type `clear && sed -n '/"automations"/,$p' .itervox/settings.jsonc`
Sleep 400ms
Enter
Sleep 7s
Type "itervox config show | grep -E '^automations'"
Sleep 400ms
Enter
Sleep 3.5s
Type `clear && sed -i '' 's/"profile": "qa"/"profile": "qa-bot"/' .itervox/settings.jsonc`
Sleep 400ms
Enter
Sleep 1s
Type "itervox doctor | grep -E '^schema'"
Sleep 400ms
Enter
Sleep 4.5s
Type "sed -i '' 's/qa-bot/qa/' .itervox/settings.jsonc && itervox doctor | grep -E '^schema'"
Sleep 400ms
Enter
Sleep 5s
