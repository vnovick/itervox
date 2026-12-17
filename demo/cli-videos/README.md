# CLI videos

Short terminal recordings of the Itervox CLI for the README and the guides.
Each `.tape` is a [vhs](https://github.com/charmbracelet/vhs) script; every
command in it runs for real against a throwaway repository that
`fixtures.sh` builds under `/tmp/demo` (used as `HOME`, so paths read
`/tmp/demo/...`). Nothing calls a model or a tracker: the `demo-watch` video
uses `itervox demo`'s scripted agent, and `evidence` replays the
pipeline-guard story (`scripts/pipeline-guard-demo.sh`, scripted agent).

## Regenerate

```bash
brew install vhs webp          # vhs, and cwebp for the posters; ffmpeg, go, git, jq too
make cli-videos                # every video
make cli-videos VIDEO=packs    # one video
```

`make cli-videos` builds `./itervox` and `bin/referee` first;
`demo/cli-videos/record.sh [name...]` uses the binaries already built.
`quickstart` and `init` look for an agent CLI on `PATH`: the recorder links
`$AGENT_CLI` (default: `command -v claude`) into the demo `PATH` so that
detection is real. No video runs it.

Outputs, per video, in `site/public/videos/cli/`:

| File | What |
|---|---|
| `<name>.mp4` | H.264, yuv420p, faststart, no audio |
| `<name>.webp` | poster (1.5 s before the end) |
| `<name>.gif` | 900 px wide, 8 fps, for the README |

`site/public/videos/cli.manifest.json` lists each video's title, caption,
target guide and length; update `durationSec` there if a tape changes.

## Videos

| Tape | Shows |
|---|---|
| `quickstart` | `itervox quickstart --tracker local`: what it found, the plan, one confirmation, the first-run command |
| `demo-watch` | `itervox demo` in the background, `itervox watch`, then `itervox reply` to the agent that asked |
| `automations` | `init --template daily-qa` writes a cron automation; `config show`; `doctor` refuses an unknown profile |
| `referee-lanes` | `referee lanes`: lockfile → second opinion (exit 10), CI file → human (exit 20); `referee audit` |
| `referee-tools` | `referee envcheck` (exit 20) and `referee diff` (exit 10) on a deploy CLI bump |
| `packs` | `itervox pack validate`, `install` (the envelope, then yes), `enable`, `list`, the lock file |
| `from-omp` | `itervox init --from-omp` on a repository with `.omp/` agents, commands and model roles |
| `evidence` | `itervox evidence DEMO-1` after the guarded pipeline-guard run |
| `doctor` | `itervox doctor`: the Permissions, Lanes and Packs sections |
| `isolation` | `itervox run` under `isolation: process` and `egress: allowlist` (scripted agent): the upload refused by the proxy, the push refused; the run log |
| `ci-safe-mode` | The GitHub Action's pipeline check (`action/pipeline-check.sh`) refusing a branch that changes `WORKFLOW.md`, a workflow-scoped token (`gh` stubbed) and a deploy credential (exit 5); passing on main |
| `mcp` | `itervox status`, `claude mcp add itervox -- itervox mcp`, then `claude mcp list` connects (the demo daemon runs) |
| `claude-code-plugin` | `claude plugin marketplace add vnovick/itervox` and `claude plugin install itervox@itervox` (needs network: it clones the repository) |
| `install` | `brew install vnovick/tap/itervox` (a stand-in brew on the demo PATH: nothing is downloaded), `itervox --version`, `itervox --help` |
| `manual-setup` | `itervox init --tracker linear`, a placeholder key in `.itervox/.env`, then `itervox` and Ctrl-C (Linear is `linear-stub.py` on loopback) |
| `workspace-setup` | `workspace.copy_files` and the workspace settings in `itervox config show` |

`settings.tape` holds the shared look (theme, font, size, typing speed).
