// The mailbox layouts (airpipe-mailbox.js) against internal/mailbox.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { hex, pageScripts, unhex, vectors } from './load.mjs';

const page = pageScripts();
const entriesOf = (v) => v.entries.map((e) => ({ name: e.name, content: unhex(e.content) }));

test('encodeMailboxAMB2 writes the bytes the Go encoder writes', () => {
  const bundles = vectors.mailbox.filter((v) => v.layout === 'amb2');
  assert.ok(bundles.length >= 3);
  for (const v of bundles) {
    assert.equal(hex(page.encodeMailboxAMB2(entriesOf(v))), v.plain);
  }
});

test('encodeMailboxV1 writes the bytes the Go encoder writes', () => {
  const singles = vectors.mailbox.filter((v) => v.layout === 'v1');
  assert.ok(singles.length >= 2);
  for (const v of singles) {
    const [e] = entriesOf(v);
    assert.equal(hex(page.encodeMailboxV1(e.name, e.content)), v.plain);
  }
});

test('decodeMailboxEntries reads both layouts as the Go encoder wrote them', () => {
  for (const v of vectors.mailbox) {
    const got = page.decodeMailboxEntries(unhex(v.plain));
    assert.equal(got.length, v.entries.length);
    got.forEach((e, i) => {
      assert.equal(e.name, v.entries[i].name);
      assert.equal(hex(e.content), v.entries[i].content);
    });
  }
});

test('the encoder refuses what the Go encoder refuses', () => {
  assert.throws(() => page.encodeMailboxAMB2([]), /no entries/);
  assert.throws(() => page.encodeMailboxAMB2([{ name: '', content: new Uint8Array(1) }]), /invalid filename/);
  assert.throws(() => page.encodeMailboxAMB2([{ name: 'x'.repeat(4096), content: new Uint8Array(1) }]), /invalid filename/);
  const many = Array.from({ length: 257 }, (_, i) => ({ name: 'f' + i, content: new Uint8Array(0) }));
  assert.throws(() => page.encodeMailboxAMB2(many), /too many files/);
  assert.equal(page.MAILBOX_MAX_FILES, 256);
  assert.equal(page.MAILBOX_MAX_NAME, 4095);
  assert.equal(page.MAILBOX_MAX_PAYLOAD, 500 * 1024 * 1024);
});

test('the decoder rejects a bundle that is cut short or has bytes left over', () => {
  const whole = unhex(vectors.mailbox.find((v) => v.layout === 'amb2' && v.entries.length > 1).plain);
  for (const cut of [5, 8, 12, whole.length - 1]) {
    assert.throws(() => page.decodeMailboxEntries(whole.slice(0, cut)), /invalid/, 'cut at ' + cut);
  }
  const longer = new Uint8Array(whole.length + 1);
  longer.set(whole);
  assert.throws(() => page.decodeMailboxEntries(longer), /invalid/);
});

test('mailboxPlainSize gives the length the encoders write, from names and sizes alone', () => {
  for (const v of vectors.mailbox) {
    const files = v.entries.map((e) => ({ name: e.name, size: e.content.length / 2 }));
    assert.equal(page.mailboxPlainSize(files, v.layout === 'amb2'), v.plain.length / 2);
  }
  // secretbox: a 24-byte nonce in front, a 16-byte tag.
  const box = vectors.secretbox[0];
  assert.equal(page.MAILBOX_SEAL_OVERHEAD, (box.sealed.length - box.plain.length) / 2);
});
