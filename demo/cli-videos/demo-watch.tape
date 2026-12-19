# itervox demo (fake issues, a scripted agent, no tracker or model) and
# itervox watch: the live terminal panel, then answering the agent that asks.
Output out/demo-watch.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox demo --no-open --dir ~/acme-demo > demo.log 2>&1 &"
Sleep 400ms
Enter
Sleep 2.5s
Type "cd ~/acme-demo && itervox watch"
Sleep 400ms
Enter
Wait+Screen@40s /NEEDS YOU/
Sleep 9s
Ctrl+C
Sleep 1s
Type "itervox reply DEMO-7 'Once, at the end: round the invoice total, not each line.'"
Sleep 600ms
Enter
Sleep 2.5s
Type "itervox watch --once"
Sleep 400ms
Enter
Sleep 7s
