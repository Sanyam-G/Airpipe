// download.html, driven without a browser (pagesim.mjs): what it shows for
// each answer of the relay, and that it saves a file only when every
// announced byte arrived.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { openPage } from './pagesim.mjs';

const token = '5ab45cb3f703e3cc2c83266f26f7d7a9';
const keyBytes = Uint8Array.from({ length: 32 }, (_, i) => i * 3 + 1);
const keyText = Buffer.from(keyBytes).toString('base64url');
const link = '/d/' + token + '#' + keyText;
const health = { 'GET /health': () => ({ status: 200, json: { expiry_seconds: 1800 } }) };

function relay(raw, waiting) {
  return {
    ...health,
    ['HEAD /raw/' + token]: () => ({ status: raw }),
    ['GET /room/' + token]: () => (waiting === undefined ? { status: 404 } : { status: 200, json: { waiting } }),
  };
}

test('a link without a usable key says the link does not work', () => {
  for (const url of ['/d/' + token, '/d/' + token + '#short', '/d/0123456789abcdef#' + keyText]) {
    const page = openPage('download.html', url, health);
    assert.deepEqual(page.visible(), ['error'], url);
    assert.equal(page.text('err-title'), 'This link does not work', url);
    assert.deepEqual(page.sockets, []);
  }
});

test('nothing stored and an empty room: "No transfer found", with the relay\'s own expiry', async () => {
  const page = openPage('download.html', link, relay(404, false));
  await page.settle();
  assert.deepEqual(page.visible(), ['notfound']);
  assert.match(page.text('nf-expiry'), /Stored files last 30 minutes\./);
  assert.deepEqual(page.sockets, [], 'no room is joined');
  assert.equal(page.get('transferGuard.isActive()'), false);
});

test('"No transfer found" looks again and joins a sender that starts late', async () => {
  let waiting = false;
  const routes = relay(404, false);
  routes['GET /room/' + token] = () => ({ status: 200, json: { waiting } });
  const page = openPage('download.html', link, routes);
  await page.settle();
  assert.deepEqual(page.visible(), ['notfound']);

  await page.intervals[0]();
  assert.deepEqual(page.visible(), ['notfound'], 'still nothing');
  waiting = true;
  await page.intervals[0]();
  await page.settle();
  assert.deepEqual(page.visible(), ['waiting']);
  assert.equal(page.sockets.length, 1);
  assert.equal(page.intervals[0], null, 'the timer is stopped');
});

test('a waiting sender, or a relay that cannot say, is joined as before', async () => {
  for (const waiting of [true, undefined]) {
    const page = openPage('download.html', link, relay(404, waiting));
    await page.settle();
    assert.deepEqual(page.visible(), ['waiting']);
    assert.equal(page.sockets[0].address, 'ws://relay.test/ws/' + token);
  }
});

test('a relay that answers with an error is named as the problem', async () => {
  const page = openPage('download.html', link, relay(503));
  await page.settle();
  assert.deepEqual(page.visible(), ['error']);
  assert.equal(page.text('err-title'), "Can't reach the relay");
  assert.match(page.text('errmsg'), /HTTP 503/);
});

test('a full room is reported as someone else receiving', async () => {
  const page = openPage('download.html', link, relay(404, true));
  await page.settle();
  page.sockets[0].onclose({ reason: 'room full' });
  assert.deepEqual(page.visible(), ['error']);
  assert.equal(page.text('errmsg'), 'Someone else is already receiving this transfer.');
});

test('a room the relay reports as full is joined, so "room full" is shown, not "No transfer found"', async () => {
  const routes = relay(404, false);
  routes['GET /room/' + token] = () => ({ status: 200, json: { waiting: false, full: true } });
  const page = openPage('download.html', link, routes);
  await page.settle();
  assert.notDeepEqual(page.visible(), ['notfound']);
  assert.equal(page.sockets.length, 1);
  page.sockets[0].onclose({ reason: 'room full' });
  assert.deepEqual(page.visible(), ['error']);
  assert.equal(page.text('errmsg'), 'Someone else is already receiving this transfer.');
});

// stored builds what the relay holds for a mailbox transfer of entries.
function stored(page, entries) {
  const plain = entries.length === 1
    ? page.scope.encodeMailboxV1(entries[0].name, entries[0].content)
    : page.scope.encodeMailboxAMB2(entries);
  return page.scope.encrypt(plain, keyBytes);
}

test('stored messages are previewed without downloading, invalid UTF-8 is saved', async () => {
  for (const [bytes, valid] of [[new TextEncoder().encode('<b>hello</b>\n'), true], [new Uint8Array([255]), false]]) {
    const routes = relay(200);
    const helper = openPage('download.html', link, relay(404, false));
    const body = stored(helper, [{ name: 'airpipe-message.txt', content: bytes }]);
    routes['GET /raw/' + token] = () => ({ status: 200, bytes: body });
    const page = openPage('download.html', link, routes);
    await page.settle();
    await new Promise((r) => setTimeout(r, 30));
    if (valid) {
      assert.equal(page.text('message-text'), '<b>hello</b>\n');
      assert.equal(page.elements['text-preview'].classList.contains('hidden'), false);
      assert.equal(page.downloads.length, 0);
      page.elements['save-text-btn'].listeners.click();
      assert.equal(await page.downloads[0].blob.text(), '<b>hello</b>\n');
    } else assert.equal(page.downloads.length, 1);
  }
});

test('stored files are decrypted, saved, and kept for "Save files again"', async () => {
  const entries = [
    { name: 'a.txt', content: new TextEncoder().encode('first') },
    { name: 'b.bin', content: Uint8Array.from({ length: 5000 }, (_, i) => i) },
  ];
  const routes = relay(200);
  let body;
  routes['GET /raw/' + token] = () => ({ status: 200, bytes: body });
  const helper = openPage('download.html', link, relay(404, false));
  body = stored(helper, entries);

  const page = openPage('download.html', link, routes);
  await page.settle();
  await new Promise((r) => setTimeout(r, 400)); // the saves are spaced 150 ms apart
  assert.deepEqual(page.visible(), ['complete']);
  assert.deepEqual(page.downloads.map((d) => d.name), ['a.txt', 'b.bin']);
  assert.equal(await page.downloads[0].blob.text(), 'first');
  assert.equal(page.downloads[1].blob.size, 5000);
  assert.equal(page.elements['save-again-wrap'].classList.contains('hidden'), false);

  page.elements['save-again-btn'].listeners.click();
  await new Promise((r) => setTimeout(r, 400));
  assert.equal(page.downloads.length, 4);
});

test('stored data that does not open with the key is not saved', async () => {
  const routes = relay(200);
  const helper = openPage('download.html', link, relay(404, false));
  const body = stored(helper, [{ name: 'a.txt', content: new Uint8Array(100) }]);
  body[body.length - 1] ^= 1;
  routes['GET /raw/' + token] = () => ({ status: 200, bytes: body });
  const page = openPage('download.html', link, routes);
  await page.settle();
  assert.deepEqual(page.visible(), ['error']);
  assert.equal(page.text('err-title'), 'Could not decrypt');
  assert.deepEqual(page.downloads, []);
});

// live opens the page on a waiting sender and returns a function that
// delivers one frame from the sender through the relay.
async function live() {
  const page = openPage('download.html', link, relay(404, true));
  await page.settle();
  const ws = page.sockets[0];
  ws.onopen();
  const s = page.scope;
  const deliver = (type, payload = new Uint8Array(0)) => ws.onmessage({ data: s.encrypt(s.encode(type, payload), keyBytes).buffer });
  const meta = (name, size) => new TextEncoder().encode(JSON.stringify({ filename: name, size, chunks: 1 }));
  await deliver(0x34, new TextEncoder().encode('no direct path')); // P2P_FAIL: the relay path
  return { page, deliver, meta, ws };
}

const MSG = { METADATA: 0x01, COMPLETE: 0x03, ERROR: 0x04, CHUNK: 0x10, SESSION_END: 0x36 };

test('live messages are previewed instead of downloaded', async () => {
  const { page, deliver, meta } = await live();
  const bytes = new TextEncoder().encode('hello\nworld');
  await deliver(MSG.METADATA, meta('airpipe-message.txt', bytes.length));
  await deliver(MSG.CHUNK, bytes);
  await deliver(MSG.COMPLETE);
  assert.equal(page.text('message-text'), 'hello\nworld');
  assert.equal(page.downloads.length, 0);
  await deliver(MSG.SESSION_END);
  assert.equal(page.elements['text-preview'].classList.contains('hidden'), false);
});

test('a file sent through the relay is saved when every announced byte arrived', async () => {
  const { page, deliver, meta, ws } = await live();
  assert.deepEqual(page.visible(), ['receiving']);
  assert.equal(page.get('transferGuard.isActive()'), true, 'the screen is kept on while receiving');

  await deliver(MSG.METADATA, meta('photo.jpg', 300));
  await deliver(MSG.CHUNK, new Uint8Array(200).fill(7));
  await deliver(MSG.CHUNK, new Uint8Array(100).fill(9));
  await deliver(MSG.COMPLETE);
  assert.deepEqual(page.downloads.map((d) => d.name + ':' + d.blob.size), ['photo.jpg:300']);

  await deliver(MSG.SESSION_END);
  assert.deepEqual(page.visible(), ['ready-more']);
  assert.equal(page.get('transferGuard.isActive()'), false);
  ws.onclose({});
  assert.deepEqual(page.visible(), ['complete']);
  assert.equal(page.elements['save-again-wrap'].classList.contains('hidden'), false);
  page.elements['save-again-btn'].listeners.click();
  await new Promise((r) => setTimeout(r, 50));
  assert.equal(page.downloads.length, 2);
});

test('a file with a missing chunk is not saved', async () => {
  const { page, deliver, meta, ws } = await live();
  await deliver(MSG.METADATA, meta('photo.jpg', 300));
  await deliver(MSG.CHUNK, new Uint8Array(200));
  await deliver(MSG.COMPLETE);
  assert.deepEqual(page.visible(), ['error']);
  assert.equal(page.text('err-title'), 'Transfer interrupted');
  assert.match(page.text('errmsg'), /photo\.jpg arrived incomplete: 200 B of 300 B\. It was not saved\./);
  assert.deepEqual(page.downloads, []);
  assert.equal(ws.closed, true);
  assert.equal(page.get('savedFiles.length'), 0);
});

test('more data than announced stops the transfer and nothing is kept', async () => {
  const { page, deliver, meta } = await live();
  await deliver(MSG.METADATA, meta('photo.jpg', 300));
  await deliver(MSG.CHUNK, new Uint8Array(200));
  await deliver(MSG.CHUNK, new Uint8Array(200));
  assert.deepEqual(page.visible(), ['error']);
  assert.match(page.text('errmsg'), /More data arrived for photo\.jpg than the sender announced/);
  assert.equal(page.get('receivedChunks.length'), 0);
  assert.deepEqual(page.downloads, []);
});

test('a file announced without a size is refused', async () => {
  for (const bad of ['{"filename":"x"}', '{"filename":"x","size":-1}', '{"filename":"x","size":"12"}', 'not json']) {
    const { page, deliver } = await live();
    await deliver(MSG.METADATA, new TextEncoder().encode(bad));
    assert.deepEqual(page.visible(), ['error'], bad);
    assert.deepEqual(page.downloads, []);
  }
});

test('an empty file is saved', async () => {
  const { page, deliver, meta } = await live();
  await deliver(MSG.METADATA, meta('empty.txt', 0));
  await deliver(MSG.COMPLETE);
  assert.deepEqual(page.downloads.map((d) => d.name + ':' + d.blob.size), ['empty.txt:0']);
});

test('the relay closing mid-file is an interrupted transfer', async () => {
  const { page, deliver, meta, ws } = await live();
  await deliver(MSG.METADATA, meta('photo.jpg', 300));
  await deliver(MSG.CHUNK, new Uint8Array(100));
  ws.onclose({});
  assert.deepEqual(page.visible(), ['error']);
  assert.equal(page.text('err-title'), 'Transfer interrupted');
  assert.deepEqual(page.downloads, []);
});

test('a retyped passphrase with dashes goes to the page for the generated form', async () => {
  const page = openPage('download.html', link, { ...relay(404, false), ['GET /room/x']: () => ({ status: 200, json: { waiting: false } }) });
  await page.settle();
  const want = await page.scope.deriveSecrets('RIVER FALCON MARBLE PINE 42');
  page.scope.fetch = async () => ({ ok: true, json: async () => ({ waiting: false }) });
  page.elements['pp-input'].value = ' river-falcon_marble,pine 42 ';
  await page.elements['pp-go'].listeners.click();
  assert.equal(page.wentTo, '/d/' + want.token + '#' + Buffer.from(want.key).toString('base64url'));

  // A passphrase that is not in the generated form is used as typed.
  const own = await page.scope.deriveSecrets('MY-OWN-SECRET');
  page.elements['pp-input'].value = 'my-own-secret';
  await page.elements['pp-go'].listeners.click();
  assert.equal(page.wentTo.split('#')[0], '/d/' + own.token);
});
