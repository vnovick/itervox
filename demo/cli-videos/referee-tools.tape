# referee envcheck and referee diff on a dependency bump of a deploy CLI:
# a new deploy-target variable the guard does not know (exit 20), and a new
# confirmation prompt (exit 10).
Output out/referee-tools.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "git log --oneline -1 && cat .referee.yml"
Sleep 400ms
Enter
Sleep 4s
Type `referee envcheck --base main; echo "exit $?"`
Sleep 400ms
Enter
Sleep 6s
Type `clear && referee diff --base main --base-dir ../acme-shop-base; echo "exit $?"`
Sleep 400ms
Enter
Wait+Screen@30s /exit 10/
Sleep 7s
