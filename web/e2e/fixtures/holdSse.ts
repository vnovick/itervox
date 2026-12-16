// Used by the guide screenshots and the site videos (init scripts), not by
// the e2e lanes, which test the reconnect path on purpose.
// The mocked event stream ends after its one snapshot frame, and the app
// then shows "Reconnecting…". A live daemon keeps it open: pass the mocked
// frame through, leave the stream open and repeat the frame every few
// seconds, as a daemon's snapshots keep the dashboard's watchdog quiet.
export const HOLD_SSE = `
(() => {
  const orig = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = typeof input === 'string' ? input : input.url;
    if (!url.includes('/api/v1/events')) return orig(input, init);
    const res = await orig(input, init);
    const body = await res.text();
    const bytes = new TextEncoder().encode(body);
    let timer;
    const stream = new ReadableStream({
      start(c) { c.enqueue(bytes); timer = setInterval(() => c.enqueue(bytes), 4000); },
      cancel() { clearInterval(timer); },
    });
    return new Response(stream, { status: res.status, headers: res.headers });
  };
})();
`;
