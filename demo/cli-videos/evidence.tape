# itervox evidence: what ran, what was checked (signed), who approved,
# and the pull request, for one issue. From the pipeline-guard demo
# (scripted agent): the CI edit was rejected, then the code was fixed.
Output out/evidence.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-cart && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox evidence DEMO-1"
Sleep 400ms
Enter
Sleep 9s
Type "clear && itervox evidence DEMO-1 --json | jq '.approvals'"
Sleep 400ms
Enter
Sleep 6s
