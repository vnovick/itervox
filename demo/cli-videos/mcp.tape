# itervox mcp: add it to Claude Code in a project whose daemon runs (the
# scripted demo board), then Claude Code's health check connects to it.
Output out/mcp.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo"
Enter
Type "itervox demo --no-open --dir ~/acme-demo > demo.log 2>&1 &"
Enter
Sleep 4s
Type "cd ~/acme-demo && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox status"
Sleep 400ms
Enter
Sleep 3s
Type "claude mcp add itervox -- itervox mcp"
Sleep 400ms
Enter
Sleep 4s
Type "claude mcp list"
Sleep 400ms
Enter
Wait+Screen@40s /Connected/
Sleep 5s
