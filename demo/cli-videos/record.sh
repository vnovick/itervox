#!/usr/bin/env bash
# Records the Itervox CLI videos with vhs and writes, per video,
# site/public/videos/cli/<name>.mp4 (H.264, yuv420p, faststart),
# <name>.webp (poster) and <name>.gif (900 px wide, for the README).
#
#   demo/cli-videos/record.sh            # every video
#   demo/cli-videos/record.sh packs      # one video (the tape's name)
#
# Needs vhs (brew install vhs), ffmpeg, cwebp (brew install webp), go, git
# and jq. Builds ./itervox
# (make build) and bin/referee (make referee) when they are missing.
# Set AGENT_CLI to an agent CLI's path (default: `command -v claude`) so
# quickstart and init detect one; no video runs it.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
out=$repo/site/public/videos/cli
mkdir -p "$out" "$here/out"

[ -x "$repo/itervox" ] || make -C "$repo" build
[ -x "$repo/bin/referee" ] || make -C "$repo" referee
export AGENT_CLI=${AGENT_CLI:-$(command -v claude || true)}

# name → poster time (seconds from the start; default: 1.5 s before the end)
poster_at() {
  case "$1" in
    automations) echo 15 ;;
    demo-watch) echo 20 ;;
    evidence) echo 9 ;;
    from-omp) echo 14 ;;
    *) echo "" ;;
  esac
}

all=(install manual-setup workspace-setup quickstart demo-watch automations referee-lanes referee-tools packs from-omp evidence doctor isolation ci-safe-mode mcp claude-code-plugin)
videos=("$@")
[ ${#videos[@]} -gt 0 ] || videos=("${all[@]}")

cleanup() {
  touch /tmp/demo/.release 2>/dev/null || true
  pkill -f /tmp/demo/.local/bin/itervox 2>/dev/null || true
  pkill -f "itervox demo --no-open" 2>/dev/null || true
  pkill -f linear-stub.py 2>/dev/null || true
}
trap cleanup EXIT

for v in "${videos[@]}"; do
  echo "== $v"
  "$here/fixtures.sh" "$v" "$repo/itervox" "$repo/bin/referee"
  (cd "$here" && vhs -q "$v.tape")
  cleanup
  raw=$here/out/$v.mp4
  ffmpeg -loglevel error -y -i "$raw" -c:v libx264 -pix_fmt yuv420p -crf 22 -preset slow \
    -movflags +faststart -an "$out/$v.mp4"
  dur=$(ffprobe -v error -show_entries format=duration -of csv=p=0 "$out/$v.mp4")
  at=$(poster_at "$v")
  [ -n "$at" ] || at=$(awk -v d="$dur" 'BEGIN { printf "%.2f", d - 1.5 }')
  ffmpeg -loglevel error -y -ss "$at" -i "$out/$v.mp4" -frames:v 1 "$here/out/$v.png"
  cwebp -quiet -q 88 "$here/out/$v.png" -o "$out/$v.webp"
  ffmpeg -loglevel error -y -i "$out/$v.mp4" -vf \
    "fps=8,scale=900:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=96:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle" \
    "$out/$v.gif"
  printf '   %s  %.1fs  mp4 %s  gif %s\n' "$v" "$dur" \
    "$(du -h "$out/$v.mp4" | cut -f1)" "$(du -h "$out/$v.gif" | cut -f1)"
done
