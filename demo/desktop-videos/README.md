# Desktop-app videos

Scripts that rebuild the throwaway world behind the desktop-app clips in
`site/public/videos/desktop/` (listed in `site/public/videos/desktop.manifest.json`).
Nothing here calls a real model, tracker or GitHub. Every agent is scripted:

| File | What it is |
|---|---|
| `setup.sh` | Creates `$DEMO_ROOT` (default `/tmp/itervox-desktop-demo`). It holds three projects (`acme-shop`, `acme-api`, `acme-docs`), each with local issues and a local bare remote, plus a private `home/`. |
| `start.sh` | Starts the `acme-shop` and `acme-api` daemons, a stand-in model server (`python3 -m http.server` on `DEMO_MODEL_PORT`, default 18434) and the app. All of them run with `HOME=$DEMO_ROOT/home`, so the real `~/.itervox` and `~/Library/Application Support/dev.itervox.desktop` are never touched. |
| `kick.sh shop` | Moves SHOP-1 to Todo with the `fixer` profile. This is the pipeline-guard scripted agent: its CI push is held, which puts a **pipeline change** under Needs you. |
| `kick.sh api` | Moves API-4 and API-7 to Todo. `asker-agent.sh` asks a question in each, which puts two **questions** under Needs you. |
| `kick.sh session` | Starts a dashboard **New session** in tmux on acme-shop. It runs `scripted-cli.sh`, which is installed as `claude` on the daemons' PATH. |
| `postprocess.py` | Turns a raw recording into the docs files: crop, H.264 yuv420p faststart `.mp4`, `.webp` poster and a `.gif` at most 900 px wide. Captions are drawn with Pillow, because this ffmpeg has no `drawtext`. |
| `stop.sh` | Quits the app and stops the daemons and the model stand-in. It kills only the tmux sessions whose `@itervox-project` is under `$DEMO_ROOT`. |

## Regenerate

```bash
make desktop                       # builds desktop/src-tauri/target/release/bundle/macos/Itervox.app
demo/desktop-videos/setup.sh
demo/desktop-videos/start.sh       # daemons + app (HOME=$DEMO_ROOT/home)
demo/desktop-videos/kick.sh shop
demo/desktop-videos/kick.sh api
demo/desktop-videos/kick.sh session
```

Then record each clip with `record/rec-*.sh` and cut it with `postprocess.py`.
Before recording:

- Attach agent-device to the running app by its bundle id:
  `agent-device open dev.itervox.desktop --platform macos --session itv`.
  The local build is not registered with LaunchServices, so the name "Itervox" is not found.
- Place the dashboard window with System Events. `winbounds.py` prints the
  window rectangles to use as crops.

`agent-device record` captures the whole display (`--scope app` included), so
every clip is cropped to the app's windows. The coordinates in the scripts
assume a 2560x1080 display at 1x:

- dashboard window at {800, 25}, 1460x1055
- the Sessions window at {1655, 70}
- for the model-servers clip, the window at {1100, 25}

`mouse.py` and `winbounds.py` need pyobjc's Quartz. Set `PYTHON` to an
interpreter that has it.

| Clip | Script | Post-processing |
|---|---|---|
| desktop-needs-you | `rec-needs-you.sh` | `--crop 1460:1050:800:30 --trim 0.8:` |
| desktop-project-tabs | `rec-tabs.sh` | Cut out the file dialog first. It shows the Mac's own folders. Use `trim` and `concat` (the recording is VFR, so use timestamps, not `setpts=N/…`). Then `--crop 1460:1050:800:30`. |
| desktop-live-terminal | `kick.sh session`, then `rec-live.sh` | `--crop 1460:1050:800:30 --trim 0.5:` |
| desktop-open-in-terminal | `rec-openterm.sh` | Two scenes on a 1000x984 canvas: the Sessions window (`crop=600:980:1655:70`, padded) until iTerm's confirmation, then the iTerm content below its tab bar (`crop=1000:984:0:96`). Start the second scene at the first tmux frame: the frames before it show the login line and shell banner. iTerm opens the session as a tab of an existing window, whose tab bar names your other tabs. |
| desktop-model-servers | `rec-model.sh` | `--crop 1460:1050:1100:30 --trim 1.5:` |

The screen must be unlocked: the agent-device macOS runner, `screencapture` and
the app windows all need a live console session. Check every clip's frames
(for example `ffmpeg -vf fps=1,tile=6x5`) for other apps, notifications, the
host name and home paths before committing. `setup.sh` writes a `.tmux.conf`
that empties tmux's `status-right`, which would otherwise show the host name.

## Notes

- **tmux.** The tmux sessions use the default tmux server, because the
  terminal that **Open in Terminal** starts attaches there.
- **Keychain.** The daemons are started from a terminal, so the app reads
  their auto-generated token files. It does not store supervisor tokens in
  the login Keychain. The hub is off (`hub.enabled: false`), so the app makes
  no hub tokens either.
- **Adding a project.** `acme-docs` is never started. Add it in the app with
  **+** → **Add Project…**, which shows it as a stopped tab.
