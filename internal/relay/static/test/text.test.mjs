import assert from 'node:assert/strict';
import { test } from 'node:test';
import { openPage } from './pagesim.mjs';

test('text query selects text on the send pages', () => {
  for (const [file, url] of [['send.html', '/send?type=text'], ['live-send.html', '/live?type=text']]) {
    const page = openPage(file, url);
    assert.equal(page.stopped, undefined, file);
    assert.equal(page.elements['text-compose'].classList.contains('hidden'), false, file);
    assert.equal(page.elements.dropzone.classList.contains('hidden'), true, file);
    assert.equal(page.sockets.length, 0, 'selection precedes pairing');
  }
});

test('empty and oversize UTF-8 messages stay editable without pairing', () => {
  for (const [file, url] of [['send.html', '/send'], ['live-send.html', '/live']]) {
    const page = openPage(file, url);
    const input = page.elements['text-input'];
    const send = page.elements['text-send'].listeners.click;
    send();
    assert.match(page.text('text-error'), /Enter/);
    input.value = 'é'.repeat(524289);
    send();
    assert.match(page.text('text-error'), /1 MiB/);
    assert.equal(input.value.length, 524289);
    assert.equal(page.sockets.length, 0);
  }
});
