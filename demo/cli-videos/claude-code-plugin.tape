# The Itervox Claude Code plugin: add the repository's marketplace and
# install the plugin from the shell.
Output out/claude-code-plugin.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "claude plugin marketplace add vnovick/itervox"
Sleep 400ms
Enter
Wait+Screen@90s /Added marketplace/
Sleep 2s
Type "claude plugin install itervox@itervox"
Sleep 400ms
Enter
Wait+Screen@60s /nstalled plugin/
Sleep 6s
