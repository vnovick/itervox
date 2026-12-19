# Workspace setup: a gitignored .env that init puts in workspace.copy_files,
# and the workspace settings with the layer each comes from.
Output out/workspace-setup.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "cat .gitignore && git check-ignore -v .env"
Sleep 400ms
Enter
Sleep 2.5s
Type "itervox init --tracker local"
Sleep 500ms
Enter
Wait+Screen@60s /itervox doctor/
Sleep 4s
Ctrl+L
Sleep 300ms
Type "itervox config show | grep -E 'workspace.(worktree|copy_files|port_range) |after_create'"
Sleep 500ms
Enter
Sleep 7s
