// The composer's pure rules: when a paste becomes an attached text file,
// and the names pasted content gets. Testable without a DOM.

/** A paste longer than this (characters) is attached as a text file. */
export const LARGE_PASTE_CHARS = 4000;
/** A paste with more lines than this is attached as a text file. */
export const LARGE_PASTE_LINES = 60;

/** Whether pasted text is long enough to attach rather than inline. */
export function isLargePaste(text: string): boolean {
  if (text.length > LARGE_PASTE_CHARS) return true;
  let lines = 1;
  for (const ch of text) {
    if (ch === '\n' && ++lines > LARGE_PASTE_LINES) return true;
  }
  return false;
}

/** "pasted-text-2.txt": the name of the n-th pasted text. */
export function pastedTextName(n: number): string {
  return `pasted-text-${String(n)}.txt`;
}

/**
 * A pasted image's name: browsers call every clipboard image "image.png",
 * so it gets a time-stamped one; a dropped or picked file keeps its own.
 */
export function attachmentName(name: string, type: string, now: Date = new Date()): string {
  const generic = name === '' || /^image\.(png|jpe?g|gif|webp)$/i.test(name);
  if (!generic) return name;
  const ext = type.startsWith('image/')
    ? type.slice('image/'.length).replace('jpeg', 'jpg')
    : 'png';
  const stamp = now.toISOString().slice(0, 19).replace(/[-:]/g, '').replace('T', '-');
  return `pasted-image-${stamp}.${ext}`;
}

/** A line count for a chip: "230 lines". */
export function lineCount(text: string): string {
  const n = text.split('\n').length;
  return n === 1 ? '1 line' : `${String(n)} lines`;
}
