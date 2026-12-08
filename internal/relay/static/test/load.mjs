// Loads the page scripts the way a browser does: as classic scripts that
// share one global scope. Nothing here needs a browser; node's Web Crypto,
// TextEncoder and DataView are the same interfaces.
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const here = dirname(fileURLToPath(import.meta.url));
export const staticDir = join(here, '..');
export const repoRoot = join(here, '..', '..', '..', '..');

export const vectors = JSON.parse(readFileSync(join(here, 'testdata', 'vectors.json'), 'utf8'));

export function unhex(s) {
  const out = new Uint8Array(s.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(s.substr(i * 2, 2), 16);
  return out;
}

export function hex(bytes) {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

// newScope returns a global scope with what the scripts expect from a page.
export function newScope(extra = {}) {
  const scope = {
    crypto: globalThis.crypto,
    TextEncoder,
    TextDecoder,
    Uint8Array,
    DataView,
    BigInt,
    console,
    btoa,
    atob,
    ...extra,
  };
  scope.self = scope;
  scope.window = scope;
  return vm.createContext(scope);
}

// run evaluates one file in the scope. Top-level function declarations
// become properties of the scope; expose lists the top-level const and let
// names to copy onto it as well.
export function run(scope, file, expose = []) {
  let code = readFileSync(file, 'utf8');
  for (const name of expose) code += `\n;globalThis.${name} = ${name};`;
  vm.runInContext(code, scope, { filename: file });
  return scope;
}

// pageScripts loads the shared scripts of the relay's pages.
export function pageScripts(extra = {}) {
  const scope = newScope(extra);
  run(scope, join(staticDir, 'nacl-fast.min.js'));
  run(scope, join(staticDir, 'words.js'), ['AIRPIPE_WORDS']);
  run(scope, join(staticDir, 'airpipe-protocol.js'), ['PROTOCOL_VERSION', 'transferGuard']);
  run(scope, join(staticDir, 'airpipe-mailbox.js'), ['MAILBOX_MAX_FILES', 'MAILBOX_MAX_NAME', 'MAILBOX_MAX_PAYLOAD', 'MAILBOX_SEAL_OVERHEAD']);
  return scope;
}
