// Size and length of an mp4 in public/, read at build time from its boxes
// (the movie header and the video track's header), so a page's og:video
// tags and "a 42-second video" never disagree with the file they name.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

/** Boxes that hold the headers: the movie and each track. */
const CONTAINERS = new Set(['moov', 'trak']);

function read(publicPath: string): Buffer {
  try {
    return readFileSync(join(process.cwd(), 'public', publicPath));
  } catch {
    throw new Error(`videoSize: ${publicPath} not found in site/public (run \`make guide-videos\`)`);
  }
}

/** Calls `visit` with each box's type and bounds, inside moov and trak too, until it returns a value. */
function walk<T>(
  b: Buffer,
  start: number,
  end: number,
  visit: (type: string, at: number, size: number) => T | null,
): T | null {
  let at = start;
  while (at + 8 <= end) {
    let size = b.readUInt32BE(at);
    const type = b.toString('latin1', at + 4, at + 8);
    let header = 8;
    if (size === 1) {
      size = Number(b.readBigUInt64BE(at + 8));
      header = 16;
    } else if (size === 0) {
      size = end - at;
    }
    if (size < header || at + size > end) return null;
    const found = CONTAINERS.has(type) ? walk(b, at + header, at + size, visit) : visit(type, at, size);
    if (found !== null) return found;
    at += size;
  }
  return null;
}

/** Width and height of the first track that has them (audio tracks have none). */
export function videoSize(publicPath: string): [number, number] {
  const b = read(publicPath);
  const size = walk(b, 0, b.length, (type, at, len): [number, number] | null => {
    if (type !== 'tkhd') return null;
    // Width and height are the box's last eight bytes, 16.16 fixed point.
    const w = b.readUInt32BE(at + len - 8) >>> 16;
    const h = b.readUInt32BE(at + len - 4) >>> 16;
    return w > 0 && h > 0 ? [w, h] : null;
  });
  if (!size) throw new Error(`videoSize: ${publicPath} has no video track with a size`);
  return size;
}

/** Length in seconds, from the movie header (mvhd). */
export function videoDuration(publicPath: string): number {
  const b = read(publicPath);
  const seconds = walk(b, 0, b.length, (type, at) => {
    if (type !== 'mvhd') return null;
    const version = b.readUInt8(at + 8);
    // After version and flags: creation and modification times (4 or 8
    // bytes each), then the timescale and the duration (4 or 8 bytes).
    const scaleAt = at + 12 + (version === 1 ? 16 : 8);
    const timescale = b.readUInt32BE(scaleAt);
    const duration =
      version === 1 ? Number(b.readBigUInt64BE(scaleAt + 4)) : b.readUInt32BE(scaleAt + 4);
    return timescale > 0 ? duration / timescale : null;
  });
  if (seconds === null) throw new Error(`videoSize: ${publicPath} has no movie header`);
  return seconds;
}
