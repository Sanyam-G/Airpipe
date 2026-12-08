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
