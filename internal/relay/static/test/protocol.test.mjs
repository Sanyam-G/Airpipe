// The scripts every relay page loads, checked against what the Go code
// produces for the same inputs (testdata/vectors.json).
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { hex, pageScripts, unhex, vectors } from './load.mjs';

const page = pageScripts();

test('deriveSecrets gives the key and both tokens the Go client derives', async () => {
  assert.ok(vectors.derive.length >= 4);
  for (const v of vectors.derive) {
    const s = await page.deriveSecrets(v.phrase);
    assert.equal(hex(s.key), v.key, v.phrase);
    assert.equal(s.token, v.token, v.phrase);
    assert.equal(s.receiveToken, v.receive_token, v.phrase);
  }
});

test('the word list is the Go word list', () => {
  assert.equal(vectors.words.length, 1024);
  assert.deepEqual(Array.from(page.AIRPIPE_WORDS), vectors.words);
});

test('the protocol version is the Go protocol version', () => {
  assert.equal(page.PROTOCOL_VERSION, vectors.protocol_version);
});

test('encode and decode use the Go frame layout', () => {
  for (const v of vectors.frames) {
    assert.equal(hex(page.encode(v.type, unhex(v.payload))), v.frame);
    const back = page.decode(unhex(v.frame));
    assert.equal(back.type, v.type);
    assert.equal(hex(back.payload), v.payload);
  }
  assert.equal(page.decode(unhex('0100')), null, 'a short frame');
  assert.equal(page.decode(unhex('0100000005aa')), null, 'a frame shorter than its length field');
});

test('decrypt opens what the Go client seals, and rejects a changed byte', () => {
  for (const v of vectors.secretbox) {
    const key = unhex(v.key);
    const sealed = unhex(v.sealed);
    const plain = page.decrypt(sealed, key);
    assert.ok(plain, 'opens');
    assert.equal(hex(plain), v.plain);

    sealed[sealed.length - 1] ^= 1;
    assert.equal(page.decrypt(sealed, key), null, 'a changed byte');
    assert.equal(page.decrypt(unhex(v.sealed).slice(0, 23), key), null, 'shorter than a nonce');
  }
});

test('encrypt writes nonce | secretbox with a new nonce each time', () => {
  const key = unhex(vectors.secretbox[0].key);
  const plain = unhex(vectors.secretbox[2].plain);
  const a = page.encrypt(plain, key);
  const b = page.encrypt(plain, key);
  assert.equal(a.length, plain.length + 24 + 16);
  assert.notEqual(hex(a.slice(0, 24)), hex(b.slice(0, 24)));
  assert.equal(hex(page.decrypt(a, key)), hex(plain));
});
