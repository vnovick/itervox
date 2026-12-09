# itervox init --from-omp: omp agents become profiles, modelRoles set their
# models, commands become playbooks, the approval mode carries over.
Output out/from-omp.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "ls .omp/agents .omp/commands && cat .omp/config.yml"
Sleep 400ms
Enter
Sleep 4s
Type "clear && itervox init --from-omp --dry-run | head -20"
Sleep 400ms
Enter
Sleep 10s
Type "clear && itervox init --from-omp | grep '^itervox init'"
Sleep 400ms
Enter
Wait+Screen@30s /done/
Sleep 8s
