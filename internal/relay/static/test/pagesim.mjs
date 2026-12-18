// A page without a browser: the HTML's ids and classes, the shared scripts
// and the page's inline script in one scope, with the network, the timers
// and the downloads replaced by records the tests read.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import vm from 'node:vm';
import { newScope, run, staticDir } from './load.mjs';

function element(id, classes) {
  const set = new Set(classes);
  return {
    id,
    textContent: '',
    value: '',
    disabled: false,
    style: {},
    listeners: {},
    setAttribute(name, value) { this[name] = value; },
    classList: {
      add: (c) => set.add(c),
      remove: (c) => set.delete(c),
      contains: (c) => set.has(c),
      toggle: (c, on) => (on ? set.add(c) : set.delete(c)),
    },
    addEventListener(kind, fn) { this.listeners[kind] = fn; },
  };
}

// openPage loads a relay page as if the browser had opened url on it.
// routes maps "METHOD /path" to a function returning {status, json, bytes}.
export function openPage(file, url, routes = {}) {
  const html = readFileSync(join(staticDir, file), 'utf8');
  const elements = {};
  for (const tag of html.matchAll(/<[a-z0-9]+\s[^>]*>/g)) {
    const id = /\sid="([^"]+)"/.exec(tag[0]);
    if (!id) continue;
    const cls = /\sclass="([^"]+)"/.exec(tag[0]);
    elements[id[1]] = element(id[1], cls ? cls[1].split(/\s+/) : []);
  }
  const sections = [...html.matchAll(/<section id="([^"]+)"/g)].map((m) => m[1]);

  const page = {
    elements,
    downloads: [],   // {name, blob} for every file handed to the browser
    requests: [],    // "METHOD /path" in the order they were made
    sockets: [],     // every WebSocket the page opened
    intervals: [],   // callbacks given to setInterval
    wentTo: null,
    reloaded: false,
    visible: () => sections.filter((id) => !elements[id].classList.contains('hidden')),
    text: (id) => elements[id].textContent,
    // get reads a top-level let or const of the page's script.
    get: (expr) => vm.runInContext(expr, scope),
    settle: async () => { for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r)); },
  };

  const [pathAndQuery, hash = ''] = url.split('#');
  const [pathname, query = ''] = pathAndQuery.split('?');
  const location = {
    pathname, search: query ? '?' + query : '', hash: hash ? '#' + hash : '', protocol: 'http:', host: 'relay.test', origin: 'http://relay.test',
    reload() { page.reloaded = true; },
    set href(v) { page.wentTo = v; },
    get href() { return url; },
  };

  class FakeSocket {
    constructor(address) {
      this.address = address;
      this.sent = [];
      this.closed = false;
      page.sockets.push(this);
    }
    send(data) { this.sent.push(new Uint8Array(data)); }
    close() { this.closed = true; }
  }

  let nextURL = 0;
  const scope = newScope({
    location,
    document: {
      visibilityState: 'visible',
      getElementById: (id) => {
        if (!elements[id]) throw new Error(file + ' has no element with id ' + id);
        return elements[id];
      },
      createElement: () => {
        const a = { href: '', download: '' };
        a.click = () => page.downloads.push({ name: a.download, blob: a.blob });
        Object.defineProperty(a, 'href', { set(v) { a.blob = blobs.get(v); }, get() { return ''; } });
        return a;
      },
      addEventListener() {},
      body: { prepend() {} },
    },
    navigator: {},
    isSecureContext: true,
    addEventListener() {},
    performance: { now: () => Date.now() },
    requestAnimationFrame: (fn) => fn(),
    setTimeout: (fn, ms) => (ms > 1000 ? 0 : setTimeout(fn, 0)),
    clearTimeout() {},
    setInterval: (fn) => page.intervals.push(fn),
    clearInterval: (id) => { page.intervals[id - 1] = null; },
    WebSocket: FakeSocket,
    Blob,
    URL: {
      createObjectURL: (blob) => { const u = 'blob:' + (++nextURL); blobs.set(u, blob); return u; },
      revokeObjectURL() {},
    },
    fetch: async (path, opts = {}) => {
      const key = (opts.method || 'GET') + ' ' + path;
      page.requests.push(key);
      const route = routes[key];
      if (!route) throw new Error('network: nothing answers ' + key);
      const r = route();
      const bytes = r.bytes || new Uint8Array(0);
      return {
        status: r.status,
        ok: r.status >= 200 && r.status < 300,
        headers: { get: (h) => (h === 'content-length' ? null : null) },
        json: async () => r.json,
        arrayBuffer: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength),
      };
    },
  });
  const blobs = new Map();

  run(scope, join(staticDir, 'nacl-fast.min.js'));
  for (const src of html.matchAll(/<script src="\/static\/([^"]+)"><\/script>/g)) {
    if (src[1] !== 'nacl-fast.min.js' && src[1] !== 'qrcode.min.js') run(scope, join(staticDir, src[1]));
  }
  page.scope = scope;
  const inline = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map((m) => m[1]).join('\n;\n');
  try {
    vm.runInContext(inline, scope, { filename: file });
  } catch (e) {
    // The pages stop their script with a bare throw after showing an error.
    page.stopped = e;
  }
  return page;
}
