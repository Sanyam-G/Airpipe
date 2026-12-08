// The pages keep their logic in inline scripts. These checks read the HTML
// as text: every inline script compiles, every element a script looks up
// exists in its page, and every transfer page switches the transfer guard.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { test } from 'node:test';
import vm from 'node:vm';
import { staticDir } from './load.mjs';

const pages = ['download.html', 'send.html', 'sender.html', 'live-send.html'];

function inlineScripts(html) {
  return [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map((m) => m[1]);
}

for (const name of pages) {
  const html = readFileSync(join(staticDir, name), 'utf8');
  const scripts = inlineScripts(html);

  test(name + ': the inline script compiles', () => {
    assert.ok(scripts.length >= 1);
    for (const code of scripts) new vm.Script(code, { filename: name });
  });

  test(name + ': every element the script looks up is in the page', () => {
    const ids = new Set([...html.matchAll(/\sid="([^"]+)"/g)].map((m) => m[1]));
    const code = scripts.join('\n');
    const wanted = new Set();
    for (const m of code.matchAll(/(?:\$|getElementById)\('([A-Za-z0-9_-]+)'\)/g)) wanted.add(m[1]);
    // show() takes its sections from a list of ids.
    for (const m of code.matchAll(/\[((?:'[a-z-]+',\s*)+'[a-z-]+')\]\.forEach\(x\s*=>/g)) {
      for (const id of m[1].matchAll(/'([a-z-]+)'/g)) wanted.add(id[1]);
    }
    assert.ok(wanted.size > 5);
    for (const id of wanted) assert.ok(ids.has(id), 'no element with id ' + id);
  });

  test(name + ': show() switches the transfer guard', () => {
    assert.match(scripts.join('\n'), /function show\(id\)\s*\{[\s\S]*?transferGuard\.set\(/);
  });

  test(name + ': loads the shared protocol script', () => {
    assert.match(html, /<script src="\/static\/airpipe-protocol\.js"><\/script>/);
  });
}

test('download.html asks the relay for the room before it says a sender is waiting', () => {
  const code = inlineScripts(readFileSync(join(staticDir, 'download.html'), 'utf8')).join('\n');
  assert.match(code, /fetch\('\/room\/' \+ token\)/);
  assert.match(code, /bytesReceived !== metadata\.size/);
  assert.match(code, /bytesReceived \+ msg\.payload\.length > metadata\.size/);
});
