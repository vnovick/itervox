import '@testing-library/jest-dom';

// jsdom has no layout, so Range lacks getClientRects/getBoundingClientRect.
// CodeMirror measures text with them from a requestAnimationFrame callback;
// when that frame fires during a later test (PromptCodeEditor) the throw is
// an unhandled error that fails the whole run, though every test passed.
// Empty rects are what a layout-less document would report.
if (typeof Range !== 'undefined') {
  const empty = (): DOMRect =>
    ({
      x: 0,
      y: 0,
      width: 0,
      height: 0,
      top: 0,
      right: 0,
      bottom: 0,
      left: 0,
      toJSON: () => ({}),
    }) as DOMRect;
  if (!(Range.prototype as Partial<Range>).getClientRects) {
    Range.prototype.getClientRects = () =>
      Object.assign([], { item: () => null }) as unknown as DOMRectList;
  }
  if (!(Range.prototype as Partial<Range>).getBoundingClientRect) {
    Range.prototype.getBoundingClientRect = empty;
  }
}
