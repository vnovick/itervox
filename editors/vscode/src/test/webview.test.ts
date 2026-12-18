import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { issueLink, readPageMessage } from '../messages';
import { newNonce, pageCsp, renderHtml } from '../webview';

const assets = {
  cspSource: 'https://file+.vscode-resource.vscode-cdn.net',
  nonce: 'bm9uY2Utbm9uY2Utbm9uY2U=',
  floorScript: 'https://file+.vscode-resource.vscode-cdn.net/ext/media/itervox-floor.js',
  mainScript: 'https://file+.vscode-resource.vscode-cdn.net/ext/media/main.js',
  styles: 'https://file+.vscode-resource.vscode-cdn.net/ext/media/main.css',
};

describe('renderHtml', () => {
  const html = renderHtml(assets);

  it('allows nothing by default, scripts only with the nonce and no inline styles', () => {
    assert.equal(
      pageCsp(assets),
      "default-src 'none'; script-src 'nonce-bm9uY2Utbm9uY2Utbm9uY2U='; style-src https://file+.vscode-resource.vscode-cdn.net",
    );
    assert.ok(!pageCsp(assets).includes('unsafe'));
    assert.ok(
      html.includes(`<meta http-equiv="Content-Security-Policy" content="${pageCsp(assets)}">`),
    );
    const scripts = [...html.matchAll(/<script\b[^>]*>/g)].map((m) => m[0]);
    assert.deepEqual(scripts, [
      `<script type="module" nonce="${assets.nonce}" src="${assets.floorScript}">`,
      `<script type="module" nonce="${assets.nonce}" src="${assets.mainScript}">`,
    ]);
  });

  it('loads only the extension’s own files', () => {
    const urls = [...html.matchAll(/(?:src|href)="([^"]*)"/g)].map((m) => m[1]);
    assert.deepEqual(urls, [assets.styles, assets.floorScript, assets.mainScript]);
    assert.ok(!/<(img|iframe|object|embed|base)\b/.test(html));
  });

  it('escapes what it puts in attributes', () => {
    const odd = renderHtml({ ...assets, styles: 'x"><script>alert(1)</script>' });
    assert.ok(odd.includes('href="x&quot;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"'));
  });

  it('makes a fresh nonce each time', () => {
    const a = newNonce();
    assert.match(a, /^[A-Za-z0-9+/]{24}$/);
    assert.notEqual(a, newNonce());
  });
});

describe('page messages', () => {
  it('accepts the page’s messages and nothing else', () => {
    assert.deepEqual(readPageMessage({ type: 'ready' }), { type: 'ready' });
    assert.deepEqual(readPageMessage({ type: 'select', identifier: 'DEMO-1', extra: 1 }), {
      type: 'select',
      identifier: 'DEMO-1',
    });
    for (const raw of [
      null,
      'ready',
      { type: 'select' },
      { type: 'select', identifier: 7 },
      { type: 'run', command: 'x' },
    ])
      assert.equal(readPageMessage(raw), null);
  });

  it('links an issue to the dashboard’s issue panel (?issue=)', () => {
    const base = 'http://127.0.0.1:8090';
    for (const id of ['DEMO-1', 'local:7', '#12', 'owner/repo#12', 'a.b_c-d']) {
      const link = issueLink(base, id);
      assert.equal(new URL(link).searchParams.get('issue'), id, link);
    }
    assert.equal(issueLink(base, 'DEMO-1'), 'http://127.0.0.1:8090/?issue=DEMO-1');
    assert.equal(issueLink(base, 'local:7'), 'http://127.0.0.1:8090/?issue=local:7');
    assert.equal(issueLink(base, 'owner/repo#12'), 'http://127.0.0.1:8090/?issue=owner/repo%2312');
    // Not an identifier the dashboard takes: the dashboard itself.
    assert.equal(issueLink(base, 'DEMO 1'), 'http://127.0.0.1:8090/');
    assert.equal(issueLink(base, ''), 'http://127.0.0.1:8090/');
  });
});
