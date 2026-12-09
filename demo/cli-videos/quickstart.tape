# itervox quickstart in a fresh repository: what it found, what it will
# write, one confirmation, then the first-run command.
Output out/quickstart.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "git log --oneline && ls"
Sleep 400ms
Enter
Sleep 2s
Type "itervox quickstart --tracker local"
Sleep 500ms
Enter
Wait+Screen /Write this setup\?/
Sleep 6s
Type "y"
Sleep 400ms
Enter
Wait+Screen@60s /for a .local. profile/
Sleep 2s
Type "n"
Sleep 400ms
Enter
Wait+Screen@60s /itervox open/
Sleep 7s
