#!/usr/bin/env python3
"""postprocess.py: turn a raw agent-device recording into the docs files.

  postprocess.py RAW.mp4 SLUG --out site/public/videos/desktop \
      [--crop W:H:X:Y] [--trim START:END] [--caption START:END:TEXT ...] [--poster-at SEC]

Writes SLUG.mp4 (H.264, yuv420p, faststart, even dimensions), SLUG.webp
(poster frame) and SLUG.gif (<= 900 px wide, 10 fps). Captions are drawn
with Pillow into PNG strips and overlaid at the bottom (this ffmpeg build
has no drawtext). Prints the duration and sizes.
"""
import argparse, json, os, subprocess, sys, tempfile
from PIL import Image, ImageDraw, ImageFont

FFMPEG = os.environ.get("FFMPEG", "/opt/homebrew/bin/ffmpeg")
FFPROBE = os.environ.get("FFPROBE", "/opt/homebrew/bin/ffprobe")
FONT = "/System/Library/Fonts/SFNS.ttf"


def run(cmd):
    subprocess.run(cmd, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)


def probe(path):
    out = subprocess.run([FFPROBE, "-v", "error", "-select_streams", "v:0", "-show_entries",
                          "stream=width,height:format=duration", "-of", "json", path],
                         check=True, capture_output=True, text=True).stdout
    j = json.loads(out)
    s = j["streams"][0]
    return s["width"], s["height"], float(j["format"]["duration"])


def caption_png(text, width, path):
    size = max(18, width // 48)
    font = ImageFont.truetype(FONT, size)
    pad = size // 2
    h = size + 2 * pad
    img = Image.new("RGBA", (width, h), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    tw = d.textlength(text, font=font)
    x0 = int((width - tw) / 2) - pad
    d.rounded_rectangle([x0, 0, x0 + int(tw) + 2 * pad, h - 1], radius=pad, fill=(20, 20, 24, 215))
    d.text((x0 + pad, pad - size // 10), text, font=font, fill=(255, 255, 255, 255))
    img.save(path)
    return h


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("raw")
    ap.add_argument("slug")
    ap.add_argument("--out", required=True)
    ap.add_argument("--crop")
    ap.add_argument("--trim")
    ap.add_argument("--caption", action="append", default=[])
    ap.add_argument("--poster-at", type=float)
    ap.add_argument("--max-width", type=int, default=1600)
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    tmp = tempfile.mkdtemp(prefix="pp-")

    pre = []
    if a.trim:
        s, e = a.trim.split(":")
        pre += ["-ss", s] + (["-to", e] if e else [])
    vf = []
    if a.crop:
        vf.append("crop=" + a.crop)
    vf.append(f"scale='min({a.max_width},iw)':-2:flags=lanczos")
    vf.append("pad=ceil(iw/2)*2:ceil(ih/2)*2")
    base = os.path.join(tmp, "base.mp4")
    run([FFMPEG, "-y", *pre, "-i", a.raw, "-vf", ",".join(vf), "-an", "-r", "30",
         "-c:v", "libx264", "-crf", "18", "-preset", "slow", "-pix_fmt", "yuv420p", base])
    w, h, dur = probe(base)

    final = os.path.join(a.out, a.slug + ".mp4")
    if a.caption:
        inputs, chain, last = ["-i", base], [], "0:v"
        for i, c in enumerate(a.caption):
            s, e, text = c.split(":", 2)
            png = os.path.join(tmp, f"c{i}.png")
            ch = caption_png(text, w, png)
            inputs += ["-i", png]
            y = h - ch - max(12, h // 40)
            enable = f"between(t,{s or 0},{e or dur})"
            chain.append(f"[{last}][{i+1}:v]overlay=0:{y}:enable='{enable}'[v{i}]")
            last = f"v{i}"
        run([FFMPEG, "-y", *inputs, "-filter_complex", ";".join(chain), "-map", f"[{last}]",
             "-c:v", "libx264", "-crf", "20", "-preset", "slow", "-pix_fmt", "yuv420p",
             "-movflags", "+faststart", final])
    else:
        run([FFMPEG, "-y", "-i", base, "-c:v", "libx264", "-crf", "20", "-preset", "slow",
             "-pix_fmt", "yuv420p", "-movflags", "+faststart", final])
    w, h, dur = probe(final)

    at = a.poster_at if a.poster_at is not None else min(dur - 0.1, dur * 0.6)
    png = os.path.join(tmp, "poster.png")
    run([FFMPEG, "-y", "-ss", f"{at:.2f}", "-i", final, "-frames:v", "1", png])
    Image.open(png).convert("RGB").save(os.path.join(a.out, a.slug + ".webp"), "WEBP", quality=82, method=6)

    pal = os.path.join(tmp, "pal.png")
    gw = min(900, w)
    gvf = f"fps=10,scale={gw}:-2:flags=lanczos"
    run([FFMPEG, "-y", "-i", final, "-vf", gvf + ",palettegen=max_colors=160:stats_mode=diff", pal])
    run([FFMPEG, "-y", "-i", final, "-i", pal, "-lavfi",
         gvf + "[x];[x][1:v]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle",
         os.path.join(a.out, a.slug + ".gif")])
    sizes = {ext: os.path.getsize(os.path.join(a.out, a.slug + ext)) for ext in (".mp4", ".webp", ".gif")}
    print(json.dumps({"slug": a.slug, "width": w, "height": h, "durationSec": round(dur, 1), "bytes": sizes}))


if __name__ == "__main__":
    main()
