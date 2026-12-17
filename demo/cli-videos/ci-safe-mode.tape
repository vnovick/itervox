# Safer CI mode: the GitHub Action's pipeline check (action/pipeline-check.sh)
# on a branch that relaxes WORKFLOW.md, in a job with a deploy credential and
# a token with the workflow scope (gh is a stub that reports the scopes):
# three refusals and exit 5. On main, with neither, it passes.
Output out/ci-safe-mode.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "git diff main --stat && git diff main -- WORKFLOW.md | tail -n +5"
Sleep 400ms
Enter
Sleep 5s
Type "GH_TOKEN=demo AWS_SECRET_ACCESS_KEY=example sh ~/itervox/action/pipeline-check.sh; echo exit $?"
Sleep 400ms
Enter
Sleep 11s
Type "git switch -q main && sh ~/itervox/action/pipeline-check.sh; echo exit $?"
Sleep 400ms
Enter
Sleep 6s
