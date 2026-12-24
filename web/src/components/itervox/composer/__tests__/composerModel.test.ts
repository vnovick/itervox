import { describe, expect, it } from 'vitest';
import {
  attachmentName,
  isLargePaste,
  LARGE_PASTE_CHARS,
  LARGE_PASTE_LINES,
  lineCount,
  pastedTextName,
} from '../composerModel';

describe('composerModel', () => {
  it('attaches a paste that is long in characters or in lines', () => {
    expect(isLargePaste('short')).toBe(false);
    expect(isLargePaste('x'.repeat(LARGE_PASTE_CHARS))).toBe(false);
    expect(isLargePaste('x'.repeat(LARGE_PASTE_CHARS + 1))).toBe(true);
    expect(isLargePaste('a\n'.repeat(LARGE_PASTE_LINES - 1))).toBe(false);
    expect(isLargePaste('a\n'.repeat(LARGE_PASTE_LINES))).toBe(true);
    expect(isLargePaste('https://example.com/a/very/long/link')).toBe(false);
  });

  it('names pasted text and generic clipboard images, keeps real names', () => {
    expect(pastedTextName(2)).toBe('pasted-text-2.txt');
    const at = new Date('2026-12-23T10:20:30Z');
    expect(attachmentName('image.png', 'image/png', at)).toBe('pasted-image-20261223-102030.png');
    expect(attachmentName('', 'image/jpeg', at)).toBe('pasted-image-20261223-102030.jpg');
    expect(attachmentName('design.png', 'image/png', at)).toBe('design.png');
    expect(attachmentName('build.log', 'text/plain', at)).toBe('build.log');
  });

  it('counts lines for a chip', () => {
    expect(lineCount('one')).toBe('1 line');
    expect(lineCount('a\nb\nc')).toBe('3 lines');
  });
});
