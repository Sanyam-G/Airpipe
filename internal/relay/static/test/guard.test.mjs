// transferGuard (airpipe-protocol.js): the screen stays on and the page asks
// before it is closed, only while a transfer runs.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { pageScripts } from './load.mjs';

// A page with a wake lock interface that records what is asked of it.
function fakePage() {
  const log = { requested: 0, released: 0 };
  const listeners = {};
  const page = {
    log,
    document: {
      visibilityState: 'visible',
      addEventListener: (kind, fn) => { listeners['document.' + kind] = fn; },
    },
    navigator: {
      wakeLock: {
        request: async (kind) => {
          assert.equal(kind, 'screen');
          log.requested++;
          const lock = { released: false, onrelease: null };
          lock.addEventListener = (_, fn) => { lock.onrelease = fn; };
          lock.release = async () => { lock.released = true; log.released++; if (lock.onrelease) lock.onrelease(); };
          log.last = lock;
          return lock;
        },
      },
    },
    addEventListener: (kind, fn) => { listeners['window.' + kind] = fn; },
    fire: (name, arg) => listeners[name](arg),
  };
  return page;
}

const settle = () => new Promise((resolve) => setImmediate(resolve));

test('the screen lock is held while a transfer runs and released after', async () => {
  const page = fakePage();
  const { transferGuard } = pageScripts(page);
  assert.equal(page.log.requested, 0, 'nothing is asked for before a transfer');

  transferGuard.set(true);
  await settle();
  assert.equal(page.log.requested, 1);
  transferGuard.set(true);
  await settle();
  assert.equal(page.log.requested, 1, 'asked once for one transfer');

  transferGuard.set(false);
  await settle();
  assert.equal(page.log.released, 1);
  assert.equal(transferGuard.isActive(), false);
});

test('the screen lock is asked for again when the page comes back', async () => {
  const page = fakePage();
  const { transferGuard } = pageScripts(page);
  transferGuard.set(true);
  await settle();

  // The browser takes the lock away when the page is hidden.
  page.document.visibilityState = 'hidden';
  await page.log.last.release();
  page.fire('document.visibilitychange');
  await settle();
  assert.equal(page.log.requested, 1, 'not asked for while hidden');

  page.document.visibilityState = 'visible';
  page.fire('document.visibilitychange');
  await settle();
  assert.equal(page.log.requested, 2);

  transferGuard.set(false);
  page.fire('document.visibilitychange');
  await settle();
  assert.equal(page.log.requested, 2, 'not asked for once the transfer ended');
});

test('closing the page asks first only while a transfer runs', () => {
  const page = fakePage();
  const { transferGuard } = pageScripts(page);
  const closing = () => {
    const e = { prevented: false, preventDefault() { this.prevented = true; } };
    page.fire('window.beforeunload', e);
    return e.prevented;
  };
  assert.equal(closing(), false);
  transferGuard.set(true);
  assert.equal(closing(), true);
  transferGuard.set(false);
  assert.equal(closing(), false);
});

test('a browser without the wake lock interface is left alone', async () => {
  const page = fakePage();
  delete page.navigator.wakeLock;
  const { transferGuard } = pageScripts(page);
  transferGuard.set(true);
  await settle();
  assert.equal(transferGuard.isActive(), true);
  transferGuard.set(false);
});
