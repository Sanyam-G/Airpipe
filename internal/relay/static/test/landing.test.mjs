// web/assets/app.js carries a copy of deriveSecrets for the passphrase box
// on the landing page. The box is driven here the way a click drives it,
// with a document that holds only the three elements it uses.
import assert from 'node:assert/strict';
import { join } from 'node:path';
import { test } from 'node:test';
import { newScope, repoRoot, run, unhex, vectors } from './load.mjs';

function b64url(bytes) {
  return Buffer.from(bytes).toString('base64').replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

// landing loads app.js and returns a function that types a passphrase,
// clicks the button and resolves with the address the page went to.
function landing(roomWaiting) {
  const element = () => ({
    value: '', textContent: '', handlers: {},
    addEventListener(kind, fn) { this.handlers[kind] = fn; },
  });
  const els = { 'pp-input': element(), 'pp-go': element(), 'pp-err': element() };
  const asked = [];
  let went;
  const arrived = new Promise((resolve) => { went = resolve; });
  const scope = newScope({
    document: {
      getElementById: (id) => els[id] || null,
      querySelectorAll: () => [],
      createElement: element,
      body: { prepend() {} },
    },
    isSecureContext: true,
    localStorage: { getItem: () => null, setItem() {} },
    navigator: {},
    location: { set href(v) { went(v); }, get href() { return ''; } },
    fetch: async (url) => {
      asked.push(url);
      return { ok: true, json: async () => ({ waiting: roomWaiting }) };
    },
  });
  run(scope, join(repoRoot, 'web', 'assets', 'app.js'));
  return {
    asked,
    els,
    async submit(phrase) {
      els['pp-input'].value = phrase;
      els['pp-go'].handlers.click();
      return arrived;
    },
  };
}

test('the landing page sends a passphrase to the download page with the Go token and key', async () => {
  for (const v of vectors.derive) {
    const page = landing(false);
    const href = await page.submit(v.phrase);
    assert.equal(href, '/d/' + v.token + '#' + b64url(unhex(v.key)), v.phrase);
    assert.deepEqual(page.asked, ['/room/' + v.receive_token]);
  }
});

test('the landing page sends a passphrase from airpipe receive to the upload page', async () => {
  const v = vectors.derive[0];
  const href = await landing(true).submit(v.phrase.toLowerCase());
  assert.equal(href, '/u/' + v.receive_token + '#' + b64url(unhex(v.key)));
});

test('the landing page asks for a passphrase when the box is empty', async () => {
  const page = landing(false);
  page.els['pp-input'].value = '   ';
  await page.els['pp-go'].handlers.click();
  assert.equal(page.els['pp-err'].textContent, 'enter the passphrase');
  assert.deepEqual(page.asked, []);
});

// releases loads app.js on a page with a release list and returns the HTML
// the list was given for the releases the fake api.github.com answers with.
async function releases(rels, compact) {
  const list = {
    dataset: { limit: '10' }, innerHTML: '', textContent: '',
    classList: { contains: (c) => c === 'cl-line' && compact },
  };
  const scope = newScope({
    document: {
      getElementById: (id) => (id === 'cl-list' ? list : null),
      querySelectorAll: () => [],
      createElement: () => ({}),
      body: { prepend() {} },
    },
    isSecureContext: true,
    localStorage: { getItem: () => null, setItem() {} },
    navigator: {},
    location: { href: '' },
    fetch: async () => ({ ok: true, json: async () => rels }),
  });
  run(scope, join(repoRoot, 'web', 'assets', 'app.js'));
  for (let i = 0; i < 20 && list.innerHTML === ''; i++) await new Promise((r) => setImmediate(r));
  return list.innerHTML;
}

// attributes lists the attribute names of every tag in a piece of HTML.
function attributes(html) {
  const names = [];
  for (const tag of html.match(/<[a-z][^>]*>/g) || []) {
    for (const m of tag.matchAll(/\s([a-z-]+)=/g)) names.push(m[1]);
  }
  return names;
}

const release = (body, extra) => Object.assign({
  tag_name: 'v9.9.9', name: 'v9.9.9', published_at: '2026-01-02T03:04:05Z',
  html_url: 'https://github.com/Sanyam-G/Airpipe/releases/tag/v9.9.9', body,
}, extra);

test('release notes cannot add an attribute or a script to the page', async () => {
  const html = await releases([release('see [notes](" onmouseover="alert(1))\n\n<img src=x onerror=alert(1)>\n\n- `a"b` and **c\'d**')], false);
  // The text is shown as text: the only attributes are the ones app.js writes.
  assert.deepEqual([...new Set(attributes(html))].sort(), ['class']);
  assert.ok(!html.includes('<img'), html);
  assert.ok(html.includes('&lt;img src=x onerror=alert(1)&gt;'), html);
  assert.ok(html.includes('<code>a&quot;b</code>') && html.includes('<strong>c&#39;d</strong>'), html);
});

test('a link in release notes is kept only when it is https', async () => {
  const html = await releases([release([
    '[bad](javascript:alert`1`)',
    '[data](data:text/html,x)',
    '[plain](http://example.com/a)',
    '[good](https://example.com/a?b=1&c=2)',
  ].join('\n\n'))], false);
  assert.ok(!html.includes('javascript:') && !html.includes('data:'), html);
  assert.equal((html.match(/<a /g) || []).length, 1, html);
  assert.ok(html.includes('<a href="https://example.com/a?b=1&amp;c=2" target="_blank" rel="noopener">good</a>'), html);
  assert.ok(html.includes('<p>bad</p>') && html.includes('<p>plain</p>'), html);
});

test('a release name, tag or address from the API is escaped in both layouts', async () => {
  const hostile = release('first line "quoted" <b>', {
    tag_name: 'v1"><script>alert(1)</script>', name: 'n" onclick="x',
    html_url: 'javascript:alert(1)',
  });
  for (const compact of [true, false]) {
    const html = await releases([hostile], compact);
    assert.ok(!html.includes('<script') && !html.includes('<b>'), html);
    assert.ok(!attributes(html).includes('onclick'), html);
    assert.ok(!/href="javascript:/.test(html), html);
  }
  const compact = await releases([hostile], true);
  assert.ok(compact.includes('href="https://github.com/Sanyam-G/Airpipe/releases"'), compact);
});

test('pasted dashed codes work just like the same four words and digits', async () => {
  const normalized = await landing(false).submit('MAPLE RIVER COMET PILOT 42');
  assert.equal(await landing(false).submit('maple-river-comet-pilot-42'), normalized);
});
