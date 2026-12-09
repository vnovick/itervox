# referee lanes: a lockfile change needs a second opinion (exit 10, the
# 0.3.4 default); a CI change needs a human (exit 20); audit says why.
Output out/referee-lanes.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "git log --oneline -1 && git diff --stat main"
Sleep 400ms
Enter
Sleep 2.5s
Type `referee lanes --base main; echo "exit $?"`
Sleep 400ms
Enter
Sleep 5s
Type "git checkout -q skip-flaky-test && git diff --stat bump-left-pad"
Sleep 400ms
Enter
Sleep 2.5s
Type `clear && referee lanes --base main; echo "exit $?"`
Sleep 400ms
Enter
Sleep 4.5s
Type `referee audit --base main; echo "exit $?"`
Sleep 400ms
Enter
Sleep 6s
