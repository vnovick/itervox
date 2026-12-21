// Each shared docs page (getting started and the guides) previews with its
// own video when someone shares it: the share image (a frame of the video
// with a play button, src/pages/share) in place of the site's picture, and
// og:video for the apps that play one in a preview. X shows the image: it
// plays video in a card only for sites it has approved.
import { defineRouteMiddleware } from '@astrojs/starlight/route-data';
import { isShared, shareVideo } from './lib/shareVideo';

const SITE = 'https://itervox.dev';
/** The site-wide picture's tags (astro.config.mjs), replaced on these pages. */
const SITE_PICTURE = new Set(['og:image', 'og:image:width', 'og:image:height', 'twitter:image']);

export const onRequest = defineRouteMiddleware((context) => {
  const route = context.locals.starlightRoute;
  if (!isShared(route.entry.id)) return;
  const v = shareVideo(route.entry.id);
  const abs = (path: string) => new URL(path, SITE).href;
  const meta = (attr: 'property' | 'name', key: string, content: string) => ({
    tag: 'meta' as const,
    attrs: { [attr]: key, content },
  });
  route.head = route.head.filter(
    (h) => !(h.tag === 'meta' && SITE_PICTURE.has(String(h.attrs?.property ?? h.attrs?.name ?? ''))),
  );
  route.head.push(
    meta('property', 'og:image', abs(v.image)),
    meta('property', 'og:image:width', '1200'),
    meta('property', 'og:image:height', '630'),
    meta('property', 'og:video', abs(v.mp4)),
    meta('property', 'og:video:secure_url', abs(v.mp4)),
    meta('property', 'og:video:type', 'video/mp4'),
    meta('property', 'og:video:width', String(v.width)),
    meta('property', 'og:video:height', String(v.height)),
    meta('name', 'twitter:image', abs(v.image)),
  );
});
