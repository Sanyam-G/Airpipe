(function () {
  const starsEl = document.getElementById('gh-stars');
  if (starsEl) {
    const cached = JSON.parse(localStorage.getItem('gh-stars') || 'null');
    const now = Date.now();
    if (cached && now - cached.t < 3600000) {
      starsEl.textContent = fmtStars(cached.n);
    } else {
      fetch('https://api.github.com/repos/Sanyam-G/Airpipe')
        .then(function (r) { return r.ok ? r.json() : Promise.reject(r.status); })
        .then(function (repo) {
          const n = repo.stargazers_count;
          starsEl.textContent = fmtStars(n);
          localStorage.setItem('gh-stars', JSON.stringify({ t: now, n: n }));
        })
        .catch(function () { starsEl.textContent = ''; });
    }
  }
  function fmtStars(n) {
    return n >= 1000 ? (n / 1000).toFixed(1).replace(/\.0$/, '') + 'k' : String(n);
  }
})();

(function () {
  const list = document.getElementById('cl-list');
  if (!list) return;

  const limit = parseInt(list.dataset.limit || '0', 10) || 30;
  const isCompact = list.classList.contains('cl-line');

  // Release notes and names come from api.github.com and are placed in the
  // page as HTML: every character that can end a text node or an attribute
  // value is escaped first.
  function esc(s) {
    return String(s || '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  // A link target is used only when it is an https address without spaces,
  // quotes or angle brackets.
  function httpsURL(s) {
    return /^https:\/\/[^\s<>"']+$/.test(s || '') ? s : '';
  }
  function md(s) {
    s = esc(s);
    s = s.replace(/`([^`]+)`/g, '<code>$1</code>');
    s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/\[([^\]]+)\]\(([^)]+)\)/g, function (all, text, target) {
      // target is already escaped; any other scheme leaves the text only.
      return httpsURL(target) ? '<a href="' + target + '" target="_blank" rel="noopener">' + text + '</a>' : text;
    });
    const lines = s.split('\n');
    const out = [];
    let inUl = false;
    for (const raw of lines) {
      const line = raw.trim();
      if (/^[-*]\s+/.test(line)) {
        if (!inUl) { out.push('<ul>'); inUl = true; }
        out.push('<li>' + line.replace(/^[-*]\s+/, '') + '</li>');
      } else {
        if (inUl) { out.push('</ul>'); inUl = false; }
        if (line === '') continue;
        if (/^###\s+/.test(line)) out.push('<h4>' + line.replace(/^###\s+/, '') + '</h4>');
        else if (/^##\s+/.test(line)) out.push('<h3>' + line.replace(/^##\s+/, '') + '</h3>');
        else out.push('<p>' + line + '</p>');
      }
    }
    if (inUl) out.push('</ul>');
    return out.join('\n');
  }
  function firstLine(s) {
    const line = (s || '').split('\n').map(l => l.trim()).find(l => l && !/^#/.test(l));
    return line ? line.replace(/^[-*]\s+/, '').replace(/[*`]/g, '') : '';
  }
  function fmtDate(iso) {
    return new Date(iso).toLocaleDateString('en-US', { year: 'numeric', month: 'short', day: 'numeric' });
  }
  const releasesPage = 'https://github.com/Sanyam-G/Airpipe/releases';
  function renderCompact(rels) {
    return rels.map(function (r) {
      const tag = r.tag_name || r.name || '';
      const date = fmtDate(r.published_at);
      const summary = firstLine(r.body) || 'No notes';
      return ''
        + '<a class="cl-row" href="' + esc(httpsURL(r.html_url) || releasesPage) + '" target="_blank" rel="noopener">'
        +   '<span class="cl-row-tag">' + esc(tag) + '</span>'
        +   '<span class="cl-row-date">' + esc(date) + '</span>'
        +   '<span class="cl-row-summary">' + esc(summary) + '</span>'
        + '</a>';
    }).join('');
  }
  function renderFull(rels) {
    return rels.map(function (r, i) {
      const tag = r.tag_name || r.name || '';
      const title = r.name || tag;
      const date = fmtDate(r.published_at);
      const latest = i === 0 ? '<span class="cl-latest">latest</span>' : '';
      const body = r.body && r.body.trim() ? md(r.body) : '<p class="empty">Release notes pending.</p>';
      return ''
        + '<article class="release">'
        +   '<aside class="release-tag">'
        +     '<span class="cl-version">' + esc(title) + '</span>'
        +     '<time class="cl-date">' + esc(date) + '</time>'
        +     latest
        +   '</aside>'
        +   '<div class="release-body">' + body + '</div>'
        + '</article>';
    }).join('');
  }

  const cacheKey = 'airpipe-releases';
  const cached = JSON.parse(localStorage.getItem(cacheKey) || 'null');
  const now = Date.now();

  function render(rels) {
    if (!rels.length) { list.textContent = 'No releases yet.'; return; }
    const shown = rels.slice(0, limit);
    list.innerHTML = isCompact ? renderCompact(shown) : renderFull(shown);
  }

  if (cached && now - cached.t < 3600000) {
    render(cached.r);
    return;
  }

  fetch('https://api.github.com/repos/Sanyam-G/Airpipe/releases?per_page=' + Math.max(limit, 20))
    .then(function (r) { return r.ok ? r.json() : Promise.reject(r.status); })
    .then(function (rels) {
      render(rels);
      localStorage.setItem(cacheKey, JSON.stringify({ t: now, r: rels }));
    })
    .catch(function () {
      if (cached) { render(cached.r); return; }
      list.innerHTML = 'Couldn’t load releases. <a href="https://github.com/Sanyam-G/Airpipe/releases" target="_blank" rel="noopener">View on GitHub</a>.';
    });
})();

(function () {
  const wrap = document.getElementById('relay-status');
  if (!wrap) return;
  const text = wrap.querySelector('.status-text');
  const expiry = document.getElementById('expiry');
  function setOnline() {
    wrap.classList.remove('err');
    if (text) text.textContent = 'RELAY ONLINE';
  }
  function setOffline() {
    wrap.classList.add('err');
    if (text) text.textContent = 'RELAY OFFLINE';
  }
  function check() {
    fetch('/health', { cache: 'no-store' })
      .then(function (r) {
        if (!r.ok) { setOffline(); return null; }
        setOnline();
        return r.json();
      })
      .then(function (h) {
        if (h && expiry && h.expiry_seconds >= 60) {
          expiry.textContent = 'for ' + Math.floor(h.expiry_seconds / 60) + ' min ';
        }
      })
      .catch(function () { setOffline(); });
  }
  check();
  setInterval(check, 30000);
})();

(function () {
  if (!window.isSecureContext) {
    const w = document.createElement('div');
    w.className = 'https-warn';
    w.textContent = 'This page needs HTTPS (or localhost) to encrypt files. Put the relay behind a reverse proxy with TLS, or access it locally.';
    document.body.prepend(w);
  }
})();

(function () {
  document.querySelectorAll('.code-block').forEach(function (el) {
    el.addEventListener('click', function () {
      const code = el.querySelector('code') || el;
      const text = (code.textContent || '').trim();
      navigator.clipboard.writeText(text);
      const tag = el.querySelector('.copy-pill');
      if (!tag) return;
      const orig = tag.textContent;
      tag.textContent = 'OK';
      setTimeout(function () { tag.textContent = orig; }, 1100);
    });
  });
})();

(function () {
  const input = document.getElementById('pp-input');
  const go = document.getElementById('pp-go');
  const err = document.getElementById('pp-err');
  if (!input || !go) return;

  function norm(p) { return p.toUpperCase().trim().replace(/\s+/g, ' '); }
  // Copy of deriveSecrets in internal/relay/static/airpipe-protocol.js; keep in sync.
  async function deriveSecrets(phrase) {
    const s = crypto.subtle, te = new TextEncoder();
    const pw = await s.importKey('raw', te.encode(norm(phrase)), 'PBKDF2', false, ['deriveBits']);
    const master = await s.deriveBits({ name: 'PBKDF2', hash: 'SHA-256', salt: te.encode('airpipe/v5/kdf'), iterations: 600000 }, pw, 256);
    const mk = await s.importKey('raw', master, 'HKDF', false, ['deriveBits']);
    const expand = async (label, n) => new Uint8Array(await s.deriveBits({ name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(), info: te.encode(label) }, mk, n * 8));
    return {
      key: await expand('airpipe/v5/key', 32),
      token: hex(await expand('airpipe/v5/token', 16)),
      receiveToken: hex(await expand('airpipe/v5/receive-token', 16)),
    };
  }
  function hex(b) { return Array.from(b).map(x => x.toString(16).padStart(2, '0')).join(''); }
  function b64url(b) {
    let s = ''; for (let i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  async function submit() {
    err.textContent = '';
    let p = norm(input.value);
    const shape = /^([A-Z]+ ){4,}[0-9]{2}$/;
    const repaired = p.replace(/[\s,_-]+/g, ' ').trim();
    if (!shape.test(p) && shape.test(repaired)) p = repaired;
    if (!p || p.length < 5) { err.textContent = 'enter the passphrase'; return; }
    if (!crypto || !crypto.subtle) {
      err.textContent = 'browser missing crypto.subtle (needs HTTPS or localhost)';
      return;
    }
    if (go.disabled) return;
    go.disabled = true;
    go.textContent = 'Connecting…';
    let s;
    try {
      s = await deriveSecrets(p);
    } catch {
      go.disabled = false;
      go.textContent = 'Connect';
      err.textContent = 'Could not open this passphrase. Try again in a secure browser tab.';
      return;
    }
    try {
      const room = await fetch('/room/' + s.receiveToken);
      if (room.ok && (await room.json()).waiting) {
        location.href = '/u/' + s.receiveToken + '#' + b64url(s.key);
        return;
      }
    } catch (e) {}
    location.href = '/d/' + s.token + '#' + b64url(s.key);
  }
  go.addEventListener('click', submit);
  input.addEventListener('keydown', e => { if (e.key === 'Enter') submit(); });
})();
