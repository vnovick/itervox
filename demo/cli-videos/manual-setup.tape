# Manual setup, steps 1-3: itervox init for Linear, a fake key in
# .itervox/.env, then the daemon's first log lines and Ctrl-C. The Linear
# endpoint is linear-stub.py on loopback (fixtures.sh): nothing leaves the
# machine, and ITERVOX_PRINT_TOKEN=0 keeps the tokenised URL off the screen.
Output out/manual-setup.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/bin:/bin PS1='$ ' ITERVOX_PRINT_TOKEN=0 GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox init --tracker linear --runner claude"
Sleep 500ms
Enter
Wait+Screen@60s /Templates\)\? \[y\/N\]/
Sleep 1.5s
Enter
Wait+Screen@30s /itervox doctor/
Sleep 4s
Type "echo 'LINEAR_API_KEY=lin_api_xxxxxxxx' > .itervox/.env"
Sleep 500ms
Enter
Sleep 1.5s
Ctrl+L
Sleep 300ms
Type "itervox"
Sleep 400ms
Enter
Wait+Screen@40s /dashboard URL/
Sleep 6s
Ctrl+C
Sleep 4s
