// The video a docs page is shared with: the first <GuideVideo> the page
// shows, in its crew-mode take when there is one (`<name>-crew.mp4`), else
// the crew Floor video. Its link preview (src/routeData.ts) uses the share
// image src/pages/share/[...name].jpg.ts makes from the video's poster, and
// the page's "Share this guide" row offers the mp4 to attach to a post.
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { join, relative } from 'node:path';
import { videoDuration, videoSize } from './videoSize';

/** Shared by pages that show no video of their own. */
export const FALLBACK_VIDEO = 'crew-mode/crew-floor';

const DOCS = () => join(process.cwd(), 'src', 'content', 'docs');
const inPublic = (p: string) => existsSync(join(process.cwd(), 'public', p));

export interface ShareVideo {
  /** Path under /videos/ without the extension. */
  name: string;
  mp4: string;
  poster: string;
  /** The page's share image, 1200×630 (src/pages/share). */
  image: string;
  width: number;
  height: number;
  seconds: number;
  /** The page shows this video itself (else it is the fallback). */
  own: boolean;
}

/** The first GuideVideo the page with this entry id shows, or null. */
export function pageVideo(entryId: string): string | null {
  for (const ext of ['mdx', 'md']) {
    const file = join(DOCS(), `${entryId}.${ext}`);
    if (!existsSync(file)) continue;
    const m = /<GuideVideo\b[^>]*?\bname="([^"]+)"/s.exec(readFileSync(file, 'utf8'));
    return m ? m[1] : null;
  }
  return null;
}

/** The crew-mode take of `name` when it was recorded, else `name`. */
function preferCrew(name: string): string {
  return inPublic(`/videos/${name}-crew.mp4`) ? `${name}-crew` : name;
}

export function shareVideo(entryId: string): ShareVideo {
  const own = pageVideo(entryId);
  const name = preferCrew(own ?? FALLBACK_VIDEO);
  const mp4 = `/videos/${name}.mp4`;
  const [width, height] = videoSize(mp4);
  return {
    name,
    mp4,
    poster: `/videos/${name}.webp`,
    image: `/share/${name}.jpg`,
    width,
    height,
    seconds: videoDuration(mp4),
    own: own !== null,
  };
}

/** Every docs page's entry id: the getting-started page and the guides. */
export function sharedPages(): string[] {
  const out: string[] = [];
  const walk = (dir: string) => {
    for (const e of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, e.name);
      if (e.isDirectory()) walk(path);
      else if (/\.mdx?$/.test(e.name)) out.push(relative(DOCS(), path).replace(/\.mdx?$/, ''));
    }
  };
  walk(DOCS());
  return out.filter(isShared).sort();
}

/** The pages with a "Share this guide" row (DocsFooter) and a video preview. */
export function isShared(entryId: string): boolean {
  return entryId === 'getting-started' || entryId.startsWith('guides/');
}
