// Things people carry and things left on desks, a few pixels each: the
// page of the baton, the striped page of a partial handoff, an envelope, an
// approval ticket, and the steering envelope waiting on a desk.

import type { CarryItem } from './motion';
import type { Painter } from './paint';

const PAGE = '#e2e8f0';
const INK = '#94a3b8';
const MAIL = '#60a5fa';

/** `item` with its top-left at (x, y); about 5 × 6 logical pixels. */
export function drawCarry(P: Painter, item: CarryItem, x: number, y: number): void {
  const { R } = P;
  switch (item) {
    case 'page':
      R(x, y, 4, 5, PAGE);
      R(x + 1, y + 1, 2, 1, INK);
      R(x + 1, y + 3, 2, 1, INK);
      break;
    case 'partial':
      // Work left part-done for the next run: amber stripes.
      R(x, y, 4, 5, PAGE);
      R(x, y + 1, 4, 1, '#f59e0b');
      R(x, y + 3, 4, 1, '#f59e0b');
      break;
    case 'envelope':
      R(x, y, 6, 4, PAGE);
      R(x + 1, y + 1, 1, 1, MAIL);
      R(x + 2, y + 2, 2, 1, MAIL);
      R(x + 4, y + 1, 1, 1, MAIL);
      break;
    case 'ticket':
      R(x, y, 6, 3, '#fbbf24');
      R(x + 2, y + 1, 1, 1, '#1e293b');
      break;
  }
}

/**
 * A steering message on a desk at (x, y): waiting for the agent (gently
 * blinking), or dropped before it got there (grey).
 */
export function drawMail(
  P: Painter,
  mail: 'queued' | 'dropped',
  x: number,
  y: number,
  t: number,
): void {
  const { ctx, R } = P;
  const prev = ctx.globalAlpha;
  const dropped = mail === 'dropped';
  ctx.globalAlpha = prev * (dropped ? 0.55 : 0.8 + 0.2 * Math.sin(t / 260));
  const body = dropped ? '#64748b' : PAGE;
  const flap = dropped ? '#334155' : MAIL;
  R(x, y, 6, 4, body);
  R(x + 1, y + 1, 1, 1, flap);
  R(x + 2, y + 2, 2, 1, flap);
  R(x + 4, y + 1, 1, 1, flap);
  ctx.globalAlpha = prev;
}
