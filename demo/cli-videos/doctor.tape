# itervox doctor: the Permissions, Lanes and Packs sections.
Output out/doctor.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/local/go/bin:/opt/homebrew/bin:/usr/bin:/bin PS1='$ ' GIT_PAGER=cat PAGER=cat && cd /tmp/demo/acme-shop && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "itervox doctor | sed -n '/^Permissions/,$p'"
Sleep 400ms
Enter
Sleep 17s
