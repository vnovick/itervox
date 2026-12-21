// The link-preview image of a shared docs page: a frame of the page's
// video (its poster) cut to 1200×630 with a play button over it, so a post
// on X, LinkedIn or Slack shows the video. Built here at build time with the
// sharp that comes with Astro (as web/e2e/guide-shots does), so nothing is
// committed; src/lib/shareVideo.ts picks each page's video.
import type { APIRoute, GetStaticPaths } from 'astro';
import { realpathSync } from 'node:fs';
import { createRequire } from 'node:module';
import { join } from 'node:path';
import { shareVideo, sharedPages } from '../../lib/shareVideo';

export const getStaticPaths: GetStaticPaths = () => {
  const names = new Set(sharedPages().map((id) => shareVideo(id).name));
  return [...names].map((name) => ({ params: { name } }));
};

type Sharp = (input: string) => {
  resize: (w: number, h: number, o: { fit: 'cover'; position: string }) => ReturnType<Sharp>;
  composite: (layers: { input: Buffer; gravity: string }[]) => ReturnType<Sharp>;
  jpeg: (o: { quality: number; mozjpeg: boolean }) => ReturnType<Sharp>;
  toBuffer: () => Promise<Buffer>;
};

function loadSharp(): Sharp {
  // pnpm links astro into node_modules; sharp sits next to its real path.
  const req = createRequire(realpathSync(join(process.cwd(), 'node_modules', 'astro', 'package.json')));
  return req('sharp') as Sharp;
}

// A play button: a dark disc with a white ring and triangle.
const PLAY = Buffer.from(
  `<svg xmlns="http://www.w3.org/2000/svg" width="152" height="152" viewBox="0 0 152 152">
    <circle cx="76" cy="76" r="70" fill="rgba(8,12,23,0.74)" stroke="rgba(255,255,255,0.92)" stroke-width="5"/>
    <path d="M62 48 L106 76 L62 104 Z" fill="#ffffff"/>
  </svg>`,
);

export const GET: APIRoute = async ({ params }) => {
  const poster = join(process.cwd(), 'public', 'videos', `${String(params.name)}.webp`);
  const jpg = await loadSharp()(poster)
    .resize(1200, 630, { fit: 'cover', position: 'centre' })
    .composite([{ input: PLAY, gravity: 'centre' }])
    .jpeg({ quality: 84, mozjpeg: true })
    .toBuffer();
  return new Response(new Uint8Array(jpg), { headers: { 'Content-Type': 'image/jpeg' } });
};
