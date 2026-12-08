// sender.html (the page behind /u/<token>, opened from `airpipe receive`),
// driven without a browser: a link it cannot use ends on the error screen
// and opens no connection.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { openPage } from './pagesim.mjs';

const token = '5ab45cb3f703e3cc2c83266f26f7d7a9';
const keyText = Buffer.from(Uint8Array.from({ length: 32 }, (_, i) => i * 3 + 1)).toString('base64url');

test('a link without a usable key shows the error screen', () => {
  const cases = {
    ['/u/' + token]: 'Invalid link',
    ['/u/' + token + '#short']: 'Invalid encryption key',
    ['/u/0123456789abcdef#' + keyText]: 'This link was made with an older AirPipe',
  };
  for (const [url, message] of Object.entries(cases)) {
    const page = openPage('sender.html', url);
    assert.deepEqual(page.visible(), ['error'], url);
    assert.ok(page.text('errmsg').startsWith(message), url + ': ' + page.text('errmsg'));
    assert.deepEqual(page.sockets, [], url);
    // The script stopped at its own bare throw, not at an error in showError.
    assert.ok(!(page.stopped instanceof Error) || page.stopped.name !== 'ReferenceError', url + ': ' + page.stopped);
  }
});

test('a usable link opens the room of its token', () => {
  const page = openPage('sender.html', '/u/' + token + '#' + keyText);
  assert.deepEqual(page.visible(), ['connecting']);
  assert.equal(page.sockets.length, 1);
  assert.ok(page.sockets[0].address.endsWith('/ws/' + token), page.sockets[0].address);
});
