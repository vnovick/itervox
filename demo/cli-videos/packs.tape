# Packs: validate, install (the envelope and the commands it runs are shown
# before you say yes), enable, and the lock file that pins every byte.
Output out/packs.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox pack validate ../secfix"
Sleep 400ms
Enter
Sleep 2.5s
Type "itervox pack install ../secfix"
Sleep 400ms
Enter
Wait+Screen@20s /Install acme/
Sleep 6s
Type "y"
Sleep 400ms
Enter
Sleep 2.5s
Type "clear && itervox pack enable 'acme/secfix@^1.2' && itervox pack list"
Sleep 400ms
Enter
Sleep 3.5s
Type "jq '.packs[] | {name, version, hash, files: (.files | keys)}' .itervox/packs.lock.json"
Sleep 400ms
Enter
Sleep 7s
