# Process isolation with an egress allowlist: the agent's config, a run by a
# scripted agent under the OS sandbox (sandbox-exec on macOS), and its run
# log: the registry is reached, the upload host is refused by the proxy, and
# the agent's own git push is refused (push: daemon).
Output out/isolation.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "sed -n '/^agent:/,/^hub:/p' WORKFLOW.md"
Sleep 400ms
Enter
Sleep 5s
Type "itervox run --issue DEMO-1 --worktree --log-dir logs 2>/dev/null | head -5"
Sleep 400ms
Enter
Sleep 11s
Type "clear && jq -r '.text // .msg' logs/issues/DEMO-1.log | grep -v '^custom:' | head -8 | cut -c1-104"
Sleep 400ms
Enter
Sleep 10s
