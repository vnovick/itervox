/** How long a download's blob URL stays valid after the click. */
export const DOWNLOAD_URL_TTL_MS = 60_000;

/**
 * Saves `text` as the file `name` through an `<a download>` click. The
 * blob URL is revoked a while later, not right after the click: Chrome
 * copies the blob during the click, but WebKit (Safari and the desktop
 * app's webview) fetches it afterwards and fails the download when the
 * URL is already gone.
 */
export function downloadText(name: string, text: string, doc: Document = document): void {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }));
  const a = doc.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => {
    URL.revokeObjectURL(url);
  }, DOWNLOAD_URL_TTL_MS);
}
