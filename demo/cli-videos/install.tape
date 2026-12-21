# Install from the Homebrew tap (a stand-in brew on the demo PATH copies a
# release-style build: nothing is downloaded), then check the install.
Output out/install.mp4
Source settings.tape

Hide
Type "export HOME=/tmp/demo PATH=/tmp/demo/.local/bin:/usr/bin:/bin PS1='$ ' && cd /tmp/demo && clear"
Enter
Sleep 500ms
Show

Sleep 800ms
Type "brew install vnovick/tap/itervox"
Sleep 400ms
Enter
Wait+Screen@30s /Installed itervox/
Sleep 1.5s
Type "itervox --version"
Sleep 400ms
Enter
Sleep 2.5s
Type "itervox --help | head -14"
Sleep 400ms
Enter
Sleep 7s
