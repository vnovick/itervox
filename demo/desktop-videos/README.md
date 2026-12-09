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

Then drive the app with `agent-device` (macOS) and record each clip:

```bash
agent-device open Itervox --platform macos --session itervox
agent-device record start raw/<slug>.mp4 --session itervox
# ... snapshot -i / press / click steps for the clip ...
agent-device record stop --session itervox
demo/desktop-videos/postprocess.py raw/<slug>.mp4 <slug> --out site/public/videos/desktop \
  --crop W:H:X:Y --caption 0:6:"Projects as tabs"
demo/desktop-videos/stop.sh
```

The screen must be unlocked: the agent-device macOS runner, `screencapture` and
the app windows all need a live console session.

## Notes

- **tmux.** The tmux sessions use the default tmux server, because the
  terminal that **Open in Terminal** starts attaches there.
- **Keychain.** The daemons are started from a terminal, so the app reads
  their auto-generated token files. It does not store supervisor tokens in
  the login Keychain. The hub is off (`hub.enabled: false`), so the app makes
  no hub tokens either.
- **Adding a project.** `acme-docs` is never started. Add it in the app with
  **+** → **Add Project…**, which shows it as a stopped tab.
