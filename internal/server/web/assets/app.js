'use strict';
// Monitoring dashboard. No framework, no build step. All DOM is created with
// h() and textContent, never innerHTML, so data cannot inject markup.

const $app = document.getElementById('app');
const $topbar = document.getElementById('topbar');
const $live = document.getElementById('live');
const $liveText = document.getElementById('live-text');
// While the server is unreachable the page keeps its last numbers. The bar
// says so: without it a dead server looks like a healthy one.
const $stale = document.getElementById('stale');
let lastData = 0, staleTimer = null;
function setLive(on) {
  $live.classList.toggle('on', on);
  $liveText.textContent = on ? t('실시간') : t('연결 끊김');
  if (on) hideStale();
  else staleTimer ||= setTimeout(showStale, 5000); // a short hiccup says nothing
}
function showStale() {
  $stale.textContent = lastData
    ? t('서버와 연결이 끊겼습니다. 화면의 값은 {time}에 멈춰 있습니다. 다시 연결하는 중…', { time: legendTime(lastData / 1000) }) // with the date: it may be yesterday's
    : t('서버에 연결하지 못하고 있습니다. 다시 연결하는 중…');
  $stale.hidden = false;
  document.body.classList.toggle('is-stale', lastData > 0);
}
function hideStale() {
  clearTimeout(staleTimer); staleTimer = null;
  $stale.hidden = true;
  document.body.classList.remove('is-stale');
}

// ---------------------------------------------------------------- helpers --

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k === 'text') el.textContent = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) {
    if (kid == null || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

// labelFor is a <label> tied to its input: a click on it focuses the input,
// and screen readers can name the input.
let fieldSeq = 0;
function labelFor(input, text) {
  input.id ||= `field-${++fieldSeq}`;
  return h('label', { for: input.id, text });
}

const setText = (el, t) => { if (el.textContent !== t) el.textContent = t; };
// showEl touches the hidden attribute only when it changes (no per-second DOM writes).
const showEl = (el, on) => { if (el.hidden === !!on) el.hidden = !on; };
// press marks a toggle button as the chosen one, for eyes and screen readers.
const press = (b, on) => { b.classList.toggle('active', on); b.setAttribute('aria-pressed', String(on)); };

// syncRows updates a tbody in place. Each row is [key, ...cells], a cell is
// a string or [text, class, title]. Rows are kept by key and only changed
// text is rewritten, so the live updates neither rebuild the table nor clear
// a text selection (an IP or mount being copied).
const tableRows = new WeakMap();
function syncRows(tbody, rows) {
  const old = tableRows.get(tbody) || new Map();
  const next = new Map();
  rows.forEach(([key, ...cells], i) => {
    if (next.has(key)) key = `${key}\u0000${i}`; // same label twice (two identical GPUs)
    let tr = old.get(key);
    if (!tr || tr.cells.length !== cells.length) tr = h('tr', {}, cells.map(() => h('td')));
    cells.forEach((c, j) => {
      const [text, cls = '', title] = Array.isArray(c) ? c : [c];
      const td = tr.cells[j];
      setText(td, text ?? '');
      if (td.className !== cls) td.className = cls;
      if (title != null && td.title !== title) td.title = title;
    });
    next.set(key, tr);
    if (tbody.children[i] !== tr) tbody.insertBefore(tr, tbody.children[i] || null);
  });
  for (const [k, tr] of old) if (next.get(k) !== tr) tr.remove();
  tableRows.set(tbody, next);
}

async function api(method, path, body, signal) {
  const opt = { method, headers: {}, signal };
  if (body !== undefined) {
    opt.headers['Content-Type'] = 'application/json';
    opt.body = JSON.stringify(body);
  }
  let res;
  try { res = await fetch(path, opt); }
  catch (e) { throw Object.assign(new Error(t('서버에 연결할 수 없습니다: {e}', { e: e.message })), { cause: e }); } // the browser's words are English
  let data = null;
  try { data = await res.json(); } catch (_) { /* empty body */ }
  if (res.status === 401 && !path.startsWith('/api/auth/')) {
    go('/login');
    throw new Error(t('로그인이 필요합니다'));
  }
  if (!res.ok) throw Object.assign(new Error(tServer(data && data.error) || t('요청 실패 ({n})', { n: res.status })), { status: res.status, data });
  return data;
}

const fmt = {
  // One decimal below 10; 9.96 is "10", not "10.0" (see room).
  pct: v => v == null ? '–' : `${v.toFixed(v < 9.95 ? 1 : 0)}%`,
  bytes(b) {
    if (b == null) return '–';
    const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    let i = 0;
    while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
    return `${b.toFixed(b < 9.95 && i > 0 ? 1 : 0)} ${u[i]}`;
  },
  rate: b => b == null ? '–' : `${fmt.bytes(b)}/s`,
  num: v => v.toFixed(v < 9.995 ? 2 : 1), // "0.12", "9.99", "12.3": the same width
  // ℃ (one character): the coding font draws ° full width, so "40°C" read "40 ° C".
  temp: c => c == null ? '–' : `${c.toFixed(0)}℃`,
  watts: w => w == null ? '–' : `${w.toFixed(1)} W`,
  dur(s) {
    if (s == null || s < 0) return '–';
    if (s < 60) return t('{n}초', { n: Math.floor(s) });
    const d = Math.floor(s / 86400), hh = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
    if (d) return t('{d}일 {h}시간', { d, h: hh });
    if (hh) return t('{h}시간 {m}분', { h: hh, m });
    return t('{m}분', { m });
  },
  ago: ts => ts ? t('{d} 전', { d: fmt.dur(Date.now() / 1000 - ts) }) : t('수신 기록 없음'),
  osLabel: os => ({ linux: 'Linux', darwin: 'macOS', windows: 'Windows', synology: 'Synology' }[os] || os || ''),
};

// room pads a number to the longest text of its format. Numbers that change
// every second always take that room, so that nothing beside them moves: in a
// line of text by these spaces (white-space: pre), in a table by the least
// width of the column (td.w4 … in app.css).
const LONGEST = new Map([[fmt.pct, '100%'], [fmt.bytes, '1023 KB'], [fmt.rate, '1023 KB/s'], [fmt.temp, '100℃'], [fmt.watts, '999.9 W']]);
const room = (f, v) => f(v).padStart(LONGEST.get(f)?.length ?? 0);

// Container CPU arrives like `docker stats` (one core = 100 %); it is shown as
// a share of the whole host (all cores = 100 %).
const cpuShare = (v, threads) => v == null ? null : threads ? v / threads : v;
const tbl = (...kids) => h('div', { class: 'table-wrap' }, h('table', {}, ...kids));
const pctAxis = v => v == null ? '–' : `${v.toFixed(0)}%`;
const memPct = (used, total) => total && used != null ? used / total * 100 : null; // no reading yet: a server that has just started
const level = p => p == null ? '' : p >= 90 ? 'crit' : p >= 75 ? 'warn' : '';

function meter(label) {
  const fill = h('i');
  const bar = h('div', { class: 'bar' }, fill);
  const val = h('span', { class: 'val num' });
  const el = h('div', { class: 'meter' }, h('span', { class: 'lbl', text: label }), bar, val);
  let lastW = '';
  return {
    el,
    set(p, text) {
      // Compared with the last value written: style.width reads back normalised.
      const w = `${Math.max(0, Math.min(100, p || 0))}%`, cls = `bar ${level(p)}`;
      if (w !== lastW) { fill.style.width = w; lastW = w; }
      if (bar.className !== cls) bar.className = cls;
      setText(val, text ?? fmt.pct(p));
    },
  };
}

// ------------------------------------------------------ language & theme --

const SVGNS = 'http://www.w3.org/2000/svg';
const ICONS = {
  light: ['M12 3v2M12 19v2M3 12h2M19 12h2M5.6 5.6l1.4 1.4M17 17l1.4 1.4M5.6 18.4 7 17M17 7l1.4-1.4', 'circle:12,12,4'],
  dark: ['M20 14.5A8 8 0 0 1 9.5 4 8 8 0 1 0 20 14.5Z'],
  auto: ['fill:M12 4a8 8 0 0 1 0 16Z', 'circle:12,12,8'],
};
function icon(name) {
  const svg = document.createElementNS(SVGNS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('class', 'icon');
  for (const d of ICONS[name]) {
    let el;
    if (d.startsWith('circle:')) {
      const [cx, cy, r] = d.slice(7).split(',');
      el = document.createElementNS(SVGNS, 'circle');
      el.setAttribute('cx', cx); el.setAttribute('cy', cy); el.setAttribute('r', r);
    } else {
      el = document.createElementNS(SVGNS, 'path');
      el.setAttribute('d', d.replace(/^fill:/, ''));
      if (d.startsWith('fill:')) el.setAttribute('class', 'fill');
    }
    svg.append(el);
  }
  return svg;
}
const THEME_LABEL = { auto: t('자동'), light: t('라이트'), dark: t('다크') };

function langSelect() {
  const sel = h('select', { class: 'lang-select', 'aria-label': t('언어'), onchange: () => setLang(sel.value) },
    LANGS.map(([k, label]) => h('option', { value: k, text: label, selected: k === LANG })));
  return sel;
}

// themeButton cycles auto → light → dark; the icon shows the current choice.
function themeButton() {
  const btn = h('button', { class: 'icon-btn', type: 'button' });
  const draw = () => {
    btn.replaceChildren(icon(themePref));
    btn.title = t('테마: {t}', { t: themePref === 'auto' ? t('자동 (시스템 설정을 따름)') : THEME_LABEL[themePref] });
    btn.setAttribute('aria-label', btn.title);
  };
  btn.addEventListener('click', () => { setTheme(THEMES[(THEMES.indexOf(themePref) + 1) % THEMES.length]); syncPrefs(); });
  prefWidgets.push(draw);
  draw();
  return btn;
}

// segmented is a named row of toggle buttons. items: [[key, label, disabled]].
// The buttons stay while the choice changes, so the keyboard focus does too.
function segmented(name, items, current, onPick) {
  const btns = items.map(([k, label, off]) => h('button', { type: 'button', text: label, disabled: off, onclick: () => { onPick(k); draw(); } }));
  const draw = () => btns.forEach((b, i) => press(b, items[i][0] === current()));
  draw();
  const title = h('div', { class: 'label', id: `field-${++fieldSeq}`, text: name });
  return { el: h('div', { class: 'field', role: 'group', 'aria-labelledby': title.id }, title, h('div', { class: 'ranges' }, btns)), draw };
}

// Every widget showing a preference redraws when one of them changes it.
let prefWidgets = [];
function syncPrefs() { prefWidgets.forEach(fn => fn()); }

const prefsCompact = () => h('div', { class: 'prefs' }, langSelect(), themeButton());

// Charts take their colours when they are built. A page that has some builds
// them again (recolor): its range, an edit or an open dialog survives that.
let recolor = null;
themeListeners.push(() => {
  colorCache.clear(); // sparklines pick up the new palette on their next draw
  syncPrefs();
  if (recolor) recolor();
  else if (me && (location.pathname.startsWith('/hosts/') || location.pathname.startsWith('/dashboards/'))) render();
});

for (const el of document.querySelectorAll('[data-i18n]')) el.textContent = t(el.dataset.i18n);
for (const el of document.querySelectorAll('[data-i18n-title]')) el.title = t(el.dataset.i18nTitle);
document.getElementById('prefs').replaceWith(prefsCompact());
const TOPBAR_WIDGETS = prefWidgets.length;

// ----------------------------------------------------------------- router --

let teardown = null;
// renderGen changes on every navigation. A page that awaits checks it
// afterwards: if the user has moved on, it must not draw or open a stream.
let renderGen = 0;
const stale = gen => gen !== renderGen;
let me = null;
let lastPage = ''; // path + query of the last render

function go(path, replace) {
  if (location.pathname + location.search !== path) history[replace ? 'replaceState' : 'pushState'](null, '', path);
  render();
}

window.addEventListener('popstate', render);
document.addEventListener('click', e => {
  const a = e.target.closest('a[data-link]');
  if (!a || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault();
  go(a.getAttribute('href'));
});

async function render() {
  const gen = ++renderGen;
  if (teardown) { teardown(); teardown = null; }
  recolor = null;
  $live.hidden = true; // shown again by openStream
  hideStale(); lastData = 0;
  closeModal();
  $app.replaceChildren();
  prefWidgets.length = TOPBAR_WIDGETS;
  const path = location.pathname;

  // A page opened while the server is away waits for it.
  let st = null;
  while (!st) {
    try { st = await api('GET', '/api/auth/state', undefined, AbortSignal.timeout?.(10000)); }
    catch (e) {
      if (stale(gen)) return;
      $app.replaceChildren(h('div', { class: 'empty', text: t('서버에 연결할 수 없습니다: {e}', { e: (e.cause || e).message }) }));
      await new Promise(r => setTimeout(r, 3000));
    }
    if (stale(gen)) return;
  }
  $app.replaceChildren();
  me = st.username || null;

  if (st.setup_required && path !== '/setup') return go('/setup', true);
  if (!st.setup_required && !me && path !== '/login') return go('/login', true);
  if (me && (path === '/login' || path === '/setup')) return go('/', true);

  $topbar.hidden = !me;
  const ctrPath = path.match(/^\/hosts\/([0-9a-f-]{36})\/containers\/([^/]+)$/);
  const cur = path + location.search;
  const inHosts = path === '/' || path.startsWith('/hosts/') || path.startsWith('/docker');
  for (const a of $topbar.querySelectorAll('nav a')) {
    const href = a.getAttribute('href');
    let on;
    if (a.classList.contains('nav-top')) on = inHosts;
    else if (a.closest('.menu')) on = href === '/docker' ? path.startsWith('/docker') || !!ctrPath : href === cur;
    else on = path.startsWith(href);
    a.classList.toggle('active', on);
  }
  if (!modalEl) document.activeElement?.blur?.(); // close the dropdown after a click

  const moved = lastPage !== '' && cur !== lastPage;
  lastPage = cur;
  await routePage(path, ctrPath);
  // After navigating, keyboard and screen-reader users start on the new
  // page's heading instead of <body> (pages that focus an input keep that;
  // a re-render of the same page, such as a theme change, moves nothing).
  if (!moved || stale(gen) || (document.activeElement && document.activeElement !== document.body)) return;
  const h1 = $app.querySelector('h1');
  if (h1) { h1.tabIndex = -1; h1.focus({ preventScroll: true }); }
}

function routePage(path, ctrPath) {
  if (path === '/setup') return pageAuth(true);
  if (path === '/login') return pageAuth(false);
  if (path === '/settings') return pageSettings();
  if (path === '/alerts') return pageAlerts();
  if (path === '/dashboards') return pageDashboards();
  const dm = path.match(/^\/dashboards\/([0-9a-f-]{36})$/);
  if (dm) return pageDashboard(dm[1]);
  if (path === '/docker') return pageDocker(new URLSearchParams(location.search).get('host'));
  if (ctrPath) {
    let name;
    try { name = decodeURIComponent(ctrPath[2]); } catch (_) { name = ctrPath[2]; }
    return pageContainer(ctrPath[1], name);
  }
  const m = path.match(/^\/hosts\/([0-9a-f-]{36})$/);
  if (m) return pageHost(m[1]);
  return pageOverview(new URLSearchParams(location.search).get('type'));
}

// ------------------------------------------------------------ live stream --

const HIDDEN_GRACE = 30000; // ms a tab may stay hidden before its stream is closed
const RETRY_MIN = 2000, RETRY_MAX = 30000;
// The server sends something at least every 15 s (liveResend). A stream that
// stays silent for longer, or an attempt to open one, has lost its server
// without a goodbye (power or network gone), which the browser itself notices
// only minutes later.
const SILENCE_MAX = 25000;

// openStream keeps the page's live stream and returns a function that closes
// it for good. While any stream is open every agent and NAS samples at 1 s,
// so a tab hidden for HIDDEN_GRACE closes its stream; when the tab is shown
// again, reseed() refills the page from /recent before the stream reopens.
// The browser retries a dropped connection by itself, but gives up on a
// non-200 answer (a proxy's 502/503 while the server restarts, a 404 for a
// deleted host); such a stream is reopened here with backoff.
function openStream(hostId, handlers, reseed) {
  const q = new URLSearchParams();
  if (hostId) q.set('host', hostId);
  if (handlers.docker) q.set('docker', '1');
  // Pages that only show the alert badge ask for a small "badge" event
  // instead of the whole overview (an older server ignores ov=0).
  if (!handlers.overview) q.set('ov', '0');
  const url = '/api/events' + (q.size ? `?${q}` : '');
  const onOverview = handlers.overview;
  handlers = {
    ...handlers,
    overview: hosts => { updateAlertBadge(hosts); onOverview?.(hosts); },
    badge: x => setAlertBadge(x.alerts),
  };
  let es = null, closed = false, paused = false, retry = null, hideTimer = null, delay = RETRY_MIN;
  let heard = 0; // last sign of life: data, a new connection, or a refused one
  const watchdog = setInterval(() => {
    if (!es || Date.now() - heard < SILENCE_MAX) return;
    es.close(); es = null;
    setLive(false); showStale(); // waited long enough already
    schedule();
  }, 5000);

  function connect() {
    if (closed || paused || es) return;
    const src = es = new EventSource(url);
    heard = Date.now();
    $live.hidden = false;
    setLive(false);
    $liveText.textContent = t('연결 중');
    for (const [ev, fn] of Object.entries(handlers)) {
      src.addEventListener(ev, e => { heard = lastData = Date.now(); fn(JSON.parse(e.data)); });
    }
    src.addEventListener('logout', () => { stop(); go('/login'); });
    // After the browser reconnected by itself (e.g. a server restart), refill
    // what was missed, as resume() does before a reopened stream.
    let dropped = false;
    src.onopen = () => {
      heard = Date.now();
      delay = RETRY_MIN; setLive(true);
      if (dropped) { dropped = false; Promise.resolve(reseed?.()).catch(() => {}); }
    };
    src.onerror = async () => {
      if (es !== src) return;
      heard = Date.now();
      dropped = true;
      setLive(false);
      if (src.readyState === EventSource.CLOSED) { es = null; schedule(); return; }
      // The browser is retrying; stop if the session is gone.
      try {
        const st = await api('GET', '/api/auth/state');
        if (!st.username && !closed) { stop(); go('/login'); }
      } catch (_) { /* server down: the browser keeps retrying */ }
    };
  }

  // schedule tries again after delay, doubling it up to RETRY_MAX.
  function schedule() {
    clearTimeout(retry);
    retry = setTimeout(attempt, delay);
    delay = Math.min(delay * 2, RETRY_MAX);
  }
  async function attempt() {
    retry = null;
    if (closed || paused) return;
    let ok;
    try { ok = await probe(); } catch (_) { ok = null; }
    if (closed || paused || ok === false) return;
    if (ok === null) { schedule(); return; } // still unreachable
    resume();
  }
  // probe: false = navigated away (signed out, host deleted), true = go on.
  async function probe() {
    // A machine without power refuses nothing, it just never answers.
    const signal = AbortSignal.timeout?.(10000);
    const st = await api('GET', '/api/auth/state', undefined, signal); // throws while unreachable
    if (closed) return false;
    if (!st.username) { stop(); go('/login'); return false; }
    if (hostId) {
      const res = await fetch(`/api/hosts/${hostId}`, { signal });
      if (closed) return false;
      if (res.status === 404) { handlers.gone?.({ id: hostId }); return false; }
      if (!res.ok) throw new Error(String(res.status));
    }
    return true;
  }
  async function resume() {
    if (closed || paused || es) return;
    $live.hidden = false;
    setLive(false); // starts the bar's clock: a silent server answers nothing below
    $liveText.textContent = t('연결 중');
    // Live data fills in anyway, so this is not worth a long wait.
    await Promise.race([Promise.resolve(reseed?.()).catch(() => {}), new Promise(r => setTimeout(r, 10000))]);
    connect();
  }

  function pause() {
    hideTimer = null;
    paused = true;
    clearTimeout(retry); retry = null;
    if (es) { es.close(); es = null; }
    setLive(false);
    hideStale();
  }
  function onVisibility() {
    if (document.hidden) {
      if (!paused && !hideTimer) hideTimer = setTimeout(pause, HIDDEN_GRACE);
      return;
    }
    clearTimeout(hideTimer); hideTimer = null;
    if (paused) { paused = false; delay = RETRY_MIN; resume(); }
  }
  function stop() {
    closed = true;
    clearTimeout(retry); clearTimeout(hideTimer); clearInterval(watchdog);
    document.removeEventListener('visibilitychange', onVisibility);
    if (es) { es.close(); es = null; }
  }

  document.addEventListener('visibilitychange', onVisibility);
  connect();
  onVisibility(); // a page opened in a background tab starts its grace period now
  return stop;
}

const $navAlerts = document.getElementById('nav-alerts');
function setAlertBadge(n) {
  n = n || 0;
  showEl($navAlerts, n > 0);
  setText($navAlerts, String(n));
}
function updateAlertBadge(hosts) {
  setAlertBadge(hosts.reduce((sum, x) => sum + (x.alerts?.length || 0), 0));
}

// ------------------------------------------------------------------- auth --

function pageAuth(setup) {
  const user = h('input', { type: 'text', autocomplete: 'username', required: true, maxlength: 64 });
  const pass = h('input', { type: 'password', autocomplete: setup ? 'new-password' : 'current-password', required: true });
  const pass2 = setup ? h('input', { type: 'password', autocomplete: 'new-password', required: true }) : null;
  const err = h('div', { class: 'error' });
  const btn = h('button', { class: 'btn primary', type: 'submit', text: setup ? t('계정 만들기') : t('로그인') });

  const form = h('form', {
    class: 'auth-box',
    async onsubmit(e) {
      e.preventDefault();
      err.textContent = '';
      if (setup && pass.value !== pass2.value) { err.textContent = t('비밀번호가 서로 다릅니다'); return; }
      btn.disabled = true;
      try {
        await api('POST', setup ? '/api/auth/setup' : '/api/auth/login', { username: user.value.trim(), password: pass.value });
        go('/');
      } catch (ex) { err.textContent = ex.message; }
      finally { btn.disabled = false; }
    },
  },
    h('h1', { text: setup ? t('관리자 계정 만들기') : t('로그인') }),
    setup ? h('p', { class: 'muted', text: t('처음 실행했습니다. 대시보드에 로그인할 계정을 만드세요.') }) : null,
    labelFor(user, t('아이디')), user,
    labelFor(pass, setup ? t('비밀번호 (10자 이상)') : t('비밀번호')), pass,
    setup ? [labelFor(pass2, t('비밀번호 확인')), pass2] : null,
    btn, err,
  );
  $app.append(form, h('div', { class: 'auth-prefs' }, prefsCompact()));
  user.focus();
}

// --------------------------------------------------------------- overview --

const HOST_TYPES = {
  physical: { title: 'Physical', match: x => x.source !== 'synology', empty: t('에이전트를 설치한 서버가 없습니다. "호스트 추가"로 연결하세요.') },
  synology: { title: 'Synology', match: x => x.source === 'synology', empty: t('등록된 Synology NAS가 없습니다. "Synology NAS 추가"로 연결하세요.') },
};

function pageOverview(type) {
  const kind = HOST_TYPES[type] || null;
  const grid = h('div', { class: 'grid' });
  const empty = h('div', { class: 'empty', hidden: true },
    h('b', { text: t('표시할 호스트가 없습니다') }), kind ? kind.empty : t('오른쪽 위 "호스트 추가"로 에이전트를 연결하거나 Synology NAS를 추가하세요.'));
  const tiles = {};
  const tile = (k, label) => {
    const main = document.createTextNode(''), small = h('small', { hidden: true });
    tiles[k] = { main, small, el: h('div', { class: 'tile' }, h('div', { class: 'k', text: label }), h('div', { class: 'v' }, main, small)) };
    return tiles[k].el;
  };
  const summary = h('div', { class: 'summary' },
    tile('hosts', t('온라인 호스트')), tile('alerts', t('발생 중인 알림')), tile('ctr', t('실행 중인 컨테이너')));
  $app.append(
    h('div', { class: 'page-head' },
      h('h1', { text: kind ? kind.title : t('전체 호스트') }), h('span', { class: 'spacer' }),
      type !== 'physical' ? h('button', { class: type === 'synology' ? 'btn primary' : 'btn', text: t('Synology NAS 추가'), onclick: () => openNASModal() }) : null,
      !kind ? h('button', { class: 'btn', text: t('Docker 추가'), onclick: openDockerModal }) : null,
      type !== 'synology' ? h('button', { class: 'btn primary', text: t('호스트 추가'), onclick: openEnrollModal }) : null),
    summary, empty, grid,
  );

  const setTile = (k, main, small, bad) => {
    const x = tiles[k];
    if (x.main.nodeValue !== main) x.main.nodeValue = main;
    showEl(x.small, !!small);
    if (small) setText(x.small, small);
    x.el.classList.toggle('crit', !!bad);
  };
  const cards = new Map();
  const update = all => {
    const hosts = kind ? all.filter(kind.match) : all;
    showEl(empty, hosts.length === 0);
    showEl(summary, hosts.length > 0);
    const seen = new Set();
    hosts.forEach((host, i) => {
      seen.add(host.id);
      let c = cards.get(host.id);
      if (!c) { c = hostCard(host.id); cards.set(host.id, c); }
      if (grid.children[i] !== c.el) grid.insertBefore(c.el, grid.children[i] || null);
      c.update(host);
    });
    for (const [id, c] of cards) if (!seen.has(id)) { c.el.remove(); cards.delete(id); }

    const online = hosts.filter(x => x.online);
    const nAlerts = hosts.reduce((a, x) => a + (x.alerts?.length || 0), 0);
    const docker = hosts.filter(x => x.docker_on && x.online);
    setTile('hosts', String(online.length), `/ ${hosts.length}`, online.length < hosts.length);
    setTile('alerts', String(nAlerts), '', nAlerts > 0);
    setTile('ctr', String(docker.reduce((a, x) => a + x.ctr_running, 0)), `/ ${docker.reduce((a, x) => a + x.ctr_total, 0)}`);
    onOverviewUpdate(all);
  };
  api('GET', '/api/hosts').then(update).catch(() => {});
  // After the stream was closed (hidden tab, lost connection) the cards
  // refill their sparklines from the server's recent window.
  const reseed = () => Promise.all([...cards.values()].map(c => c.seed(true)));
  teardown = openStream(null, { overview: update }, reseed);
}

// clockSkewText explains a host clock that is off from the server's (skew_sec:
// server time minus the agent's sample time, so positive = agent behind).
const clockSkewText = sec => {
  const d = fmt.dur(Math.abs(sec));
  return sec > 0
    ? t('이 호스트의 시계가 서버보다 {d} 늦습니다. 2분 넘게 차이 나면 전송이 거부되니 에이전트 머신의 시간 동기화(NTP)를 확인하세요.', { d })
    : t('이 호스트의 시계가 서버보다 {d} 빠릅니다. 2분 넘게 차이 나면 전송이 거부되니 에이전트 머신의 시간 동기화(NTP)를 확인하세요.', { d });
};

function hostCard(id) {
  const dot = h('span', { class: 'status' });
  const name = h('span', { class: 'name' });
  const skew = h('span', { class: 'skew-tag', hidden: true, text: t('시계 차이') });
  const os = h('span', { class: 'os-tag' });
  const sub = h('div', { class: 'sub' });
  const alerts = h('div', { class: 'alerts' });
  const spark = label => {
    const v = h('b'), sl = sparkline('--c1', 'card');
    return { v, sl, el: h('div', {}, h('div', { class: 'k' }, h('span', { text: label }), v), sl.el) };
  };
  const cpuS = spark('CPU'), memS = spark(t('메모리'));
  const disk = meter(t('디스크'));
  // Footer rows are built once and only their text changes each second.
  const foot = h('dl', { class: 'card-foot' });
  const footRow = (label, two) => {
    const r = { dt: h('dt', { text: label }), a: h('dd', two ? {} : { class: 'span' }), b: two ? h('dd') : null };
    foot.append(r.dt, r.a, ...(two ? [r.b] : []));
    return r;
  };
  const fNet = footRow(t('네트워크'), true), fIO = footRow(t('디스크 I/O'), true);
  const fTemp = footRow(t('온도')), fPower = footRow(t('전력')), fCtr = footRow(t('컨테이너'));
  const fNote = h('div', { class: 'note', hidden: true });
  foot.append(fNote);
  const setRow = (r, on, a, b) => {
    for (const e of [r.dt, r.a, r.b]) if (e) showEl(e, on);
    if (!on) return;
    setText(r.a, a);
    if (r.b) setText(r.b, b);
  };
  const el = h('a', { class: 'card', href: `/hosts/${id}`, 'data-link': true },
    h('div', { class: 'card-head' }, dot, name, skew, os), sub, alerts,
    h('div', { class: 'card-spark' }, cpuS.el, memS.el), disk.el, foot);

  let hist = { cpu: [], mem: [] };
  let memTotal = 0;
  const keep = a => { if (a.length > SPARK_POINTS) a.splice(0, a.length - SPARK_POINTS); };
  // Seeded memory is in bytes; it is converted once the total is known.
  const memToPct = () => {
    if (!hist.memRaw || !memTotal) return;
    hist.mem = hist.mem.map(v => v == null ? null : memPct(v, memTotal));
    hist.memRaw = false;
  };
  // seed fills the sparklines from the server's recent window (lite: only
  // ts, cpu and mem of the newest points). force replaces what the card
  // already has, after the stream was closed for a while.
  const seed = force => api('GET', `/api/hosts/${id}/recent?lite=1`).then(r => {
    if (!r?.ts?.length || (!force && hist.cpu.length > 5)) return;
    hist = { cpu: sparkSlots(r.ts, r.cpu), mem: sparkSlots(r.ts, r.mem), memRaw: true };
    memToPct();
  }).catch(() => {});
  seed(false);

  return {
    el,
    seed,
    update(x) {
      el.classList.toggle('offline', !x.online);
      el.classList.toggle('alerting', !!x.alerts?.length);
      renderAlertList(alerts, [...(x.alerts || []), ...(x.source_err ? [x.source_err] : [])]);
      dot.classList.toggle('on', x.online);
      setText(name, x.name);
      setText(os, fmt.osLabel(x.os) || '?');
      setText(sub, [x.os_version, x.cpu_model].filter(Boolean).join(' · ') || t('정보 수신 전'));
      showEl(skew, !!x.skew_sec);
      const skewTip = x.skew_sec ? clockSkewText(x.skew_sec) : '';
      if (skew.title !== skewTip) skew.title = skewTip;

      if (x.mem_total) memTotal = x.mem_total;
      memToPct();
      const mp = memPct(x.mem_used, x.mem_total);
      if (!hist.memRaw) {
        // Offline ticks are holes, so an outage shows as a gap and the
        // points from before it scroll away instead of joining new ones.
        hist.cpu.push(x.online ? x.cpu ?? null : null); hist.mem.push(x.online ? mp ?? null : null);
        keep(hist.cpu); keep(hist.mem);
      }
      setText(cpuS.v, x.online ? fmt.pct(x.cpu) : '–');
      setText(memS.v, x.online ? fmt.pct(mp) : '–');
      cpuS.sl.draw(x.online ? hist.cpu : [], 100, level(x.cpu));
      memS.sl.draw(x.online ? hist.mem : [], 100, level(mp), '--c2');
      disk.set(x.disk_pct, fmt.pct(x.disk_pct));

      const on = x.online;
      setRow(fNet, on, `↓ ${room(fmt.rate, x.net_rx)}`, `↑ ${room(fmt.rate, x.net_tx)}`);
      setRow(fIO, on, `R ${room(fmt.rate, x.disk_r)}`, `W ${room(fmt.rate, x.disk_w)}`);
      setRow(fTemp, on && x.temp != null, fmt.temp(x.temp));
      setRow(fPower, on && x.power != null, fmt.watts(x.power));
      setRow(fCtr, on && !!x.docker_on, t('{a} / {b} 실행', { a: x.ctr_running, b: x.ctr_total }));
      const note = on ? (x.uptime ? t('가동 {d}', { d: fmt.dur(x.uptime) }) : '') : t('오프라인 · {ago}', { ago: fmt.ago(x.last_seen) });
      showEl(fNote, !!note);
      setText(fNote, note);
    },
  };
}

// ------------------------------------------------------------ enroll modal --

let modalEl = null;
let modalReturn = null; // element focused before the dialog opened
let onOverviewUpdate = () => {};

function closeModal() {
  if (modalEl) {
    const el = modalEl;
    el.remove(); modalEl = null;
    document.removeEventListener('keydown', modalKeys);
    const back = modalReturn;
    modalReturn = null;
    if (back?.isConnected) back.focus({ preventScroll: true });
    el.dispatchEvent(new Event('closed'));
  }
  onOverviewUpdate = () => {};
}

// showModal opens box as a modal dialog: Escape closes it, Tab stays inside,
// and focus goes back where it was on close.
function showModal(box) {
  closeModal();
  modalReturn = document.activeElement;
  if (!box.hasAttribute('role')) box.setAttribute('role', 'dialog');
  box.setAttribute('aria-modal', 'true');
  const title = box.querySelector('h1');
  if (title) { title.id = 'modal-title'; box.setAttribute('aria-labelledby', 'modal-title'); }
  // A click beside the dialog closes it, but not the end of a text selection
  // that was dragged out of an input. A press right after the dialog opened is
  // the second half of a double click on the button behind it: it must neither
  // close the dialog nor answer it. (detail is 0 for the keyboard.)
  const opened = performance.now();
  let pressed = null, tooSoon = false;
  modalEl = h('div', { class: 'modal-bg',
    onpointerdown: e => { pressed = e.target; tooSoon = performance.now() - opened < 400; },
    onclick: e => { if (e.target === modalEl && pressed === modalEl) closeModal(); } }, box);
  for (const type of ['mousedown', 'click']) {
    modalEl.addEventListener(type, e => { if (tooSoon && e.detail) { e.preventDefault(); e.stopPropagation(); } }, true);
  }
  document.body.append(modalEl);
  document.addEventListener('keydown', modalKeys);
  modalFocusables()[0]?.focus();
}

const modalFocusables = () => modalEl ? [...modalEl.querySelectorAll(
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea, [tabindex]:not([tabindex="-1"])')]
  .filter(el => el.offsetParent !== null) : [];

function modalKeys(e) {
  if (!modalEl) return;
  if (e.key === 'Escape' && !e.isComposing) { e.preventDefault(); closeModal(); return; }
  if (e.key !== 'Tab') return;
  const f = modalFocusables();
  if (!f.length) return;
  const first = f[0], last = f[f.length - 1], cur = document.activeElement;
  if (!modalEl.contains(cur) || (e.shiftKey && cur === first) || (!e.shiftKey && cur === last)) {
    e.preventDefault();
    (e.shiftKey ? last : first).focus();
  }
}

// Of a held-down Enter only the first press counts. The repeats would answer
// the dialog that it opened, or open again the one that it has just closed.
document.addEventListener('keydown', e => {
  if (e.key === 'Enter' && e.repeat && (modalEl || e.target.closest?.('button'))) e.preventDefault();
});

// dialogActions is the bottom row of a dialog that has something to do: room
// for an error, "cancel" and OK.
const dialogActions = (ok, cls = 'btn primary') => h('div', { class: 'actions' }, h('div', { class: 'error', role: 'alert' }),
  h('button', { class: 'btn', type: 'button', text: t('취소'), onclick: closeModal }), h('button', { class: cls, type: 'submit', text: ok }));

// submitDialog does the work of such a dialog. The dialog closes when run is
// done; if run throws, it stays and shows the reason. A request that is out
// cannot be taken back, so meanwhile "cancel" reads "close".
async function submitDialog(box, run, field) {
  const [err, back, ok] = box.querySelector('.actions').children;
  if (ok.disabled) return; // running already
  ok.disabled = true; back.textContent = t('닫기'); err.textContent = '';
  try {
    await run();
    if (box.isConnected) closeModal();
  } catch (e) {
    if (!box.isConnected) { notice(e.message); return; } // closed before the answer came
    ok.disabled = false; back.textContent = t('취소'); err.textContent = e.message;
    (field || ok).focus();
  }
}

// smallDialog asks a question, or for one line of text (field), in the app's
// own style: the browser's confirm() and prompt() look foreign, stop the live
// data, and cannot say why a request failed. run does the work.
function smallDialog({ title, lines = [], label, field, ok, danger, run }) {
  const box = h('form', {
    class: 'modal small', role: field ? 'dialog' : 'alertdialog', 'aria-describedby': lines.length ? 'modal-text' : null,
    onsubmit(e) { e.preventDefault(); submitDialog(box, () => run(field?.value.trim()), field); },
  },
    h('h1', { text: title }),
    lines.length ? h('div', { id: 'modal-text' }, lines.map(s => h('p', { class: 'muted', text: s }))) : null,
    field ? [labelFor(field, label), field] : null,
    dialogActions(ok, danger ? 'btn danger solid' : undefined));
  showModal(box); // focus: the field, or "cancel" ...
  if (field) field.select();
  else if (!danger) box.querySelector('[type=submit]').focus(); // ... unless a quick Enter does no harm
}
// ask: the first line of text is the question, the others explain it.
function ask(text, ok, run, danger) {
  const [title, ...lines] = text.split('\n').filter(Boolean);
  smallDialog({ title, lines, ok, run, danger });
}
function askText(title, label, value, ok, run) {
  smallDialog({ title, label, field: h('input', { type: 'text', maxlength: 64, value, autocomplete: 'off' }), ok, run });
}
// notice says that something failed which no dialog can show. An open dialog
// may be half filled in: the notice waits until it is closed.
function notice(message) {
  if (location.pathname === '/login') return; // the session has ended, the page says enough
  if (modalEl) { modalEl.addEventListener('closed', () => setTimeout(notice, 0, message)); return; }
  showModal(h('div', { class: 'modal small', role: 'alertdialog', 'aria-describedby': 'modal-text' },
    h('h1', { text: t('처리하지 못했습니다') }), h('p', { class: 'muted', id: 'modal-text', text: message }),
    h('div', { class: 'actions' }, h('button', { class: 'btn primary', type: 'button', text: t('닫기'), onclick: closeModal }))));
}

// copyText puts text on the clipboard. The dashboard is plain http by design
// and browsers offer navigator.clipboard only on https and localhost, so
// elsewhere the text is copied from a temporary field.
async function copyText(text) {
  if (navigator.clipboard) {
    try { await navigator.clipboard.writeText(text); return true; } catch (_) { /* denied: try the field */ }
  }
  const back = document.activeElement;
  const field = h('textarea', { class: 'copy-field', readonly: true, 'aria-hidden': 'true' });
  field.value = text;
  (modalEl || document.body).append(field);
  field.select();
  field.setSelectionRange(0, text.length); // iOS
  let ok = false;
  try { ok = document.execCommand('copy'); } catch (_) { /* not supported */ }
  field.remove();
  back?.focus?.({ preventScroll: true });
  return ok;
}

async function openEnrollModal() {
  const gen = renderGen;
  let tok, before;
  try { [tok, before] = await Promise.all([api('POST', '/api/enroll-tokens'), api('GET', '/api/hosts')]); }
  catch (e) { notice(e.message); return; }
  if (stale(gen) || modalEl) return; // the user has gone on meanwhile

  const status = h('p', { class: 'muted', text: t('에이전트 연결을 기다리는 중…') });
  // The new machine runs Docker: its containers can be added right here.
  const dockerText = h('span', { role: 'status' }), dockerBtn = h('button', { class: 'btn small', type: 'button' });
  const dockerRow = h('p', { class: 'offer', hidden: true }, dockerText, dockerBtn);
  function offerDocker(x) {
    if (!dockerRow.hidden || !x.docker || x.docker_on) return;
    dockerRow.hidden = false;
    dockerText.textContent = t('이 기기에 Docker가 있습니다.');
    dockerBtn.textContent = t('컨테이너도 보기');
    dockerBtn.onclick = async () => {
      dockerBtn.disabled = true;
      try {
        await api('PUT', `/api/hosts/${x.id}/docker`, { enabled: true });
        dockerText.textContent = t('✓ 컨테이너도 수집합니다.');
        dockerBtn.textContent = t('Docker 화면으로');
        dockerBtn.onclick = e => { if (e.detail < 2) go('/docker'); }; // not the second half of a double click
      } catch (e) { dockerText.textContent = e.message; }
      dockerBtn.disabled = false;
      if (document.activeElement === document.body) dockerBtn.focus(); // a disabled button loses it
    };
  }
  const knownIds = new Set(before.map(x => x.id));
  let newId = null; // the first one that comes: this window is about one machine
  const watchNewHost = hosts => {
    const added = hosts.find(x => newId ? x.id === newId : !knownIds.has(x.id));
    if (added) {
      newId = added.id;
      status.className = '';
      status.textContent = t(added.online ? '✓ "{name}" 등록됨 · 수신 중' : '✓ "{name}" 등록됨 · 이제 run을 실행하세요', { name: added.name });
      offerDocker(added);
    }
  };
  // The agent files, by system and processor.
  const systems = {
    Linux: [['linux-amd64', 'x86_64'], ['linux-arm64', 'ARM64'], ['linux-armv7', t('ARM 32비트')]],
    macOS: [['darwin-arm64', 'Apple Silicon'], ['darwin-amd64', 'Intel']],
    Windows: [['windows-amd64.exe', 'x86_64']],
  };
  const available = new Set(tok.downloads || []);
  const cmd = h('div', { class: 'code' });
  const note = h('p', { class: 'faint' });
  const copyMsg = h('span', { class: 'copy-msg', role: 'status' });
  let copyTimer = null;
  const copyBtn = h('button', {
    class: 'btn primary', type: 'button', text: t('명령 복사'),
    async onclick() {
      const ok = await copyText(cmd.textContent);
      copyMsg.className = `copy-msg ${ok ? 'ok' : 'crit'}`;
      copyMsg.textContent = ok ? t('✓ 복사했습니다') : t('복사하지 못했습니다. 위 명령을 직접 선택해 복사하세요.');
      if (!ok) getSelection()?.selectAllChildren(cmd);
      clearTimeout(copyTimer);
      if (ok) copyTimer = setTimeout(() => { copyMsg.textContent = ''; }, 3000);
    },
  });
  let os = 'Linux';
  const chosen = Object.fromEntries(Object.entries(systems).map(([k, items]) => [k, items[0][0]]));
  const osRow = segmented(t('운영체제'), Object.keys(systems).map(k => [k, k]), () => os, k => { os = k; draw(); }).el;
  const cpuRows = Object.entries(systems).filter(([, items]) => items.length > 1)
    .map(([k, items]) => [k, segmented('CPU', items, () => chosen[k], f => { chosen[k] = f; draw(); }).el]);
  const cpuHint = h('p', { class: 'faint', text: t('CPU를 모르면 대상 머신에서 uname -m을 실행하세요. aarch64는 ARM64(라즈베리파이), armv7l은 ARM 32비트(32비트 라즈베리파이 OS)입니다.') });
  // Shell-safe: server, pin and token are URL/base64 characters only.
  const args = `install --server ${tok.server} --pin '${tok.pin}' --token ${tok.token}`;
  function draw() {
    for (const [k, row] of cpuRows) showEl(row, k === os);
    showEl(cpuHint, os === 'Linux');
    const file = `monitoring-agent-${chosen[os]}`, win = os === 'Windows';
    const sum = (tok.sha256 || {})[file];
    const url = `${tok.server}/downloads/${file}`;
    let text;
    if (!available.has(file) || !sum) {
      text = win ? `.\\${file} ${args}` : `sudo ./${file} ${args}`;
    } else if (win) {
      // curl.exe (Windows 10 1803+) fetches over the self-signed port; the
      // SHA-256 check is what makes the file trustworthy.
      text = `$f="$env:TEMP\\monitoring-agent.exe"; curl.exe -fsSk -o $f ${url}; ` +
        `if ((Get-FileHash $f -Algorithm SHA256).Hash -ne '${sum}') { Remove-Item $f -ErrorAction SilentlyContinue; throw '${t('내려받은 파일의 SHA-256이 다릅니다').replace(/'/g, '')}' }; ` +
        `& $f ${args}`;
    } else {
      const check = file.includes('darwin') ? 'shasum -a 256 -c' : 'sha256sum -c';
      text = `f=$(mktemp) && curl -fsSk --pinnedpubkey '${tok.pin}' -o "$f" ${url} && ` +
        `echo "${sum}  $f" | ${check} && chmod +x "$f" && sudo "$f" ${args}; rm -f "$f"`;
    }
    cmd.textContent = text;
    note.textContent = win
      ? (available.has(file)
        ? t('PowerShell을 "관리자 권한으로 실행"한 뒤 붙여넣으세요. 내려받은 파일의 SHA-256을 확인하고, Program Files에 설치해 Windows 서비스로 시작합니다.')
        : t('이 서버에는 {file} 파일이 없습니다. 실행 파일을 대상 머신에 직접 복사한 뒤 관리자 PowerShell에서 위 명령을 실행하세요.', { file }))
      : available.has(file)
      ? t('서버 인증서 지문과 파일의 SHA-256을 확인한 뒤 등록하고 서비스(systemd/launchd)로 시작합니다.')
      : t('이 서버에는 {file} 파일이 없습니다. 실행 파일을 대상 머신에 직접 복사한 뒤 위 명령을 실행하세요.', { file });
  }
  draw();
  showModal(
    h('div', { class: 'modal' },
      h('h1', { text: t('호스트 추가') }),
      h('p', { class: 'muted' }, t('대상 머신에서 아래 명령을 실행하세요. 토큰은 1회용이며 '),
        h('b', { text: new Date(tok.expires_at * 1000).toLocaleTimeString(LOCALE) }), t('까지 유효합니다.')),
      h('div', { class: 'choices' }, osRow, cpuRows.map(([, row]) => row)), cpuHint,
      cmd, note,
      h('p', { class: 'faint' }, t('에이전트는 수집 포트 '), h('b', { text: tok.server }),
        t('로 접속합니다. 이 포트는 대상 머신에서 열려 있어야 합니다.')),
      status, dockerRow,
      h('div', { class: 'actions' },
        copyMsg,
        h('button', { class: 'btn', type: 'button', text: t('닫기'), onclick: closeModal }),
        copyBtn),
    ));
  onOverviewUpdate = watchNewHost; // after showModal, which resets it
}

// ------------------------------------------------------------- NAS modal --

// openNASModal adds a Synology NAS (hostId empty) or edits its connection.
async function openNASModal(hostId) {
  const gen = renderGen;
  const url = h('input', { type: 'text', placeholder: 'https://nas.lan:5001', autocomplete: 'off' });
  // http:// sends the DSM admin password in clear text over the network.
  const httpWarn = h('div', { class: 'field-hint crit', hidden: true,
    text: t('http:// 주소는 DSM 관리자 비밀번호가 암호화 없이 전송됩니다. 가능하면 https://(기본 5001 포트)를 쓰세요.') });
  url.addEventListener('input', () => { httpWarn.hidden = !/^\s*http:\/\//i.test(url.value); });
  const user = h('input', { type: 'text', autocomplete: 'off' });
  const pass = h('input', { type: 'password', autocomplete: 'new-password' });
  const err = h('div', { class: 'error' });
  const pinBox = h('div', { class: 'pin', hidden: true });
  const btn = h('button', { class: 'btn primary', type: 'submit', text: hostId ? t('저장') : t('추가') });
  let pin = '';
  if (hostId) {
    try { const cur = await api('GET', `/api/nas/${hostId}`); url.value = cur.url; url.dispatchEvent(new Event('input')); user.value = cur.username; pin = cur.pin; }
    catch (e) { notice(e.message); return; }
    if (stale(gen) || modalEl) return;
  }
  // The server may take 30 s to check the NAS: closing the dialog ends that.
  const check = new AbortController();
  // showPin shows a certificate that no authority vouches for, or that is not
  // the one accepted before, and lets the user accept it.
  function showPin(fingerprint) {
    pinBox.hidden = false;
    pinBox.replaceChildren(
      h('p', {}, pin ? h('b', { text: `${t('전에 확인한 인증서와 다릅니다.')} ` }) : null,
        t('이 NAS는 자체 서명 인증서를 씁니다. DSM '), h('b', { text: t('제어판 → 보안 → 인증서') }),
        t('에서 지문(SHA-256)이 같은지 확인한 뒤 신뢰하세요. 이후로는 이 인증서만 허용합니다.')),
      h('div', { class: 'code', text: fingerprint.match(/../g).join(':') }),
      h('button', { class: 'btn', type: 'button', text: t('이 인증서를 신뢰하고 계속'), onclick: () => { pin = fingerprint; form.requestSubmit(); } }));
    pinBox.scrollIntoView({ block: 'nearest' }); // in a low window it is below the visible part
  }
  const form = h('form', {
    class: 'modal',
    async onsubmit(e) {
      e.preventDefault();
      if (btn.disabled) return; // a check is running
      // The certificate stays in view meanwhile: without it the dialog gets
      // shorter, and the second half of a double click lands beside it.
      const buttons = [btn, ...pinBox.querySelectorAll('button')];
      const busy = on => {
        for (const b of buttons) b.disabled = on;
        btn.textContent = on ? t('연결 확인 중…') : hostId ? t('저장') : t('추가');
      };
      err.textContent = '';
      busy(true);
      try {
        const body = { url: url.value.trim(), username: user.value.trim(), password: pass.value, pin };
        const data = await api(hostId ? 'PUT' : 'POST', hostId ? `/api/nas/${hostId}` : '/api/nas', body, check.signal);
        closeModal();
        if (!hostId) go(`/hosts/${data.id}`);
      } catch (ex) {
        pinBox.hidden = true;
        if (ex.status === 409 && ex.data?.fingerprint) showPin(ex.data.fingerprint);
        else err.textContent = ex.message;
      } finally { busy(false); }
    },
  },
    h('h1', { text: hostId ? t('NAS 연결 수정') : t('Synology NAS 추가') }),
    h('p', { class: 'muted', text: t('NAS에는 아무것도 설치하지 않습니다. 서버가 DSM API로 10초마다(보는 중에는 1초마다) 상태를 읽습니다.') }),
    labelFor(url, t('DSM 주소')), url, httpWarn,
    labelFor(user, t('DSM 계정 (administrators 그룹, 2단계 인증 끔 — 모니터링 전용 계정 권장)')), user,
    labelFor(pass, hostId ? t('비밀번호 (다시 입력)') : t('비밀번호')), pass,
    pinBox,
    h('div', { class: 'actions' }, err,
      h('button', { class: 'btn', type: 'button', text: t('취소'), onclick: closeModal }), btn),
  );
  showModal(form);
  modalEl.addEventListener('closed', () => check.abort());
  (hostId ? pass : url).focus();
}

// ------------------------------------------------------------------ charts --

const css = getComputedStyle(document.documentElement);
// Reading the live computed style after DOM writes forces a style recalc, and
// sparklines ask for colours every second: cache them until the theme changes.
const colorCache = new Map();
const color = n => {
  let v = colorCache.get(n);
  if (v === undefined) { v = css.getPropertyValue(n).trim(); colorCache.set(n, v); }
  return v;
};

// histGaps inserts a null row wherever stored rows are more than two steps
// apart (host off, agent or server down), so charts show the hole instead of
// a straight line across it. One missing step can be a late sample; one
// missing day cannot (1.5: a day has 25 hours when the clocks change). The row
// stands in the middle of the hole, so that the pointer finds the values at
// its edges, and on a step, where other hosts have their rows. keys are the
// columns that are plotted.
function histGaps(d, keys) {
  const step = d?.step;
  if (!step || !d.ts?.length) return d;
  const out = { ...d, ts: [] }, max = (step >= DAY ? 1.5 : 2) * step;
  for (const k of keys) out[k] = [];
  const hole = ts => { out.ts.push(ts); for (const k of keys) out[k].push(null); };
  if (d.ts.length === 1) hole(d.ts[0] - step); // uPlot gives a single time an axis of 1000 days
  d.ts.forEach((ts, i) => {
    const gap = i ? ts - d.ts[i - 1] : 0;
    if (gap > max) hole(d.ts[i - 1] + Math.round(gap / step / 2) * step);
    out.ts.push(ts);
    for (const k of keys) out[k].push(d[k]?.[i] ?? null);
  });
  return out;
}

// liveGap does the same for a live buffer before a point at t (seconds) is
// added: a hole longer than three intervals is an outage. The limit is at
// least 15 s, like the offline mark: when the last viewer leaves, sampling
// goes from 1 s to 10 s, and that first 10 s step is no outage. It is at
// most 30 s (agents never sample slower than every 10 s).
function liveGap(buf, t) {
  const n = buf.ts.length;
  if (!n) return;
  const last = buf.ts[n - 1], step = n > 1 ? Math.min(last - buf.ts[n - 2], 10) : 0;
  if (t - last <= Math.max(3 * step, 15)) return;
  for (const k of Object.keys(buf)) buf[k].push(k === 'ts' ? (last + t) / 2 : null);
}

// 24-hour Korean-style time labels; the first label of each day carries the date.
const pad2 = n => String(n).padStart(2, '0');
function timeAxis(u, splits, axisIdx, space, incr) {
  let lastDay = '';
  return splits.map(t => {
    const d = new Date(t * 1000);
    const day = `${d.getMonth() + 1}/${d.getDate()}`;
    const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
    let label = incr >= 86400 ? day : incr < 60 ? `${hm}:${pad2(d.getSeconds())}` : hm;
    if (incr < 86400 && day !== lastDay) {
      label = lastDay === '' && incr < 3600 ? label : `${day}\n${label}`;
      lastDay = day;
    }
    return label;
  });
}
function legendTime(v) {
  if (v == null) return '–';
  const d = new Date(v * 1000);
  return `${d.getMonth() + 1}/${d.getDate()} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}
// legendDay is the date of a point that stands for a day (the 1-year range).
// It begins at midnight where the server is, and the browser may be anywhere:
// 13 hours later UTC has the server's date, from UTC-10 to UTC+13.
function legendDay(v) {
  const d = new Date((v + 13 * HOUR) * 1000);
  return `${d.getUTCFullYear()}/${d.getUTCMonth() + 1}/${d.getUTCDate()}`;
}

// lonePoints finds the values with a gap on both sides. A line needs two
// points, so without a dot they are invisible, and a host that runs one day
// a week has an empty chart. (undefined is no gap, see joinTables.)
function lonePoints(u, si) {
  const y = u.data[si], out = [];
  let run = 0, at = 0;
  for (let i = 0; i <= y.length; i++) {
    if (i < y.length && y[i] === undefined) continue;
    if (y[i] == null) { if (run === 1) out.push(at); run = 0; } else { run++; at = i; }
  }
  return out.length ? out : null;
}

// Axis steps. Bytes are shown in units of 1024, so only steps of 1024ⁿ give
// round labels (5 MB/s, not 4.8 MB/s), and 512, not 500, leads over to the
// next unit (512 MB, 1 GB, 1.5 GB). The other scales skip uPlot's 2.5:
// labels without decimals turned 2.5 % and 7.5 % into "3%" and "8%".
const BYTE_STEPS = [0, 1, 2, 3, 4, 5].flatMap(e => [1, 2, 5, 10, 20, 50, 100, 200, 512].map(n => n * 1024 ** e));
// Time: uPlot goes from 1 to 5 minutes, which left narrow live charts with one
// or two labels, and below 1 s, which repeated them.
const MIN = 60, HOUR = 3600, DAY = 86400;
const DAY_STEPS = [1, 2, 3, 4, 5, 7, 10, 15, 30, 60, 90, 120, 180, 365].map(d => d * DAY);
const TIME_STEPS = [1, 2, 5, 10, 20, 30, MIN, 2 * MIN, 5 * MIN, 10 * MIN, 20 * MIN, 30 * MIN, HOUR, 2 * HOUR, 3 * HOUR, 4 * HOUR, 6 * HOUR, 8 * HOUR, 12 * HOUR,
  ...DAY_STEPS];
// Room for a label: "18:05", or "18:05:30" where steps get shorter than a minute.
const timeSpace = (u, i, min, max, dim) => 30 * dim / (max - min) >= 44 ? 58 : 44;
const WHOLE_STEPS = [1, 2, 5, 10, 20, 25, 50, ...[2, 3, 4, 5, 6].flatMap(e => [1, 2, 5].map(n => n * 10 ** e))];

// yRange: [min, max] fixed, or a number = smallest top of an auto scale (so a
// flat-zero series does not get 0 / 0.5 / 1 B/s ticks).
function makeChart(el, series, yFmt, yRange) {
  const floor = typeof yRange === 'number' ? yRange : 1;
  const axis = {
    stroke: color('--muted'),
    grid: { stroke: color('--line'), width: 1 },
    ticks: { stroke: color('--line'), width: 1 },
    font: '11px ' + color('--mono'),
  };
  const steps = yFmt === fmt.rate || yFmt === fmt.bytes ? BYTE_STEPS : WHOLE_STEPS;
  const yLabel = v => yFmt(v).replace(/\.0(?=\D|$)/, ''); // "5 MB/s", not "5.0 MB/s"
  // The legend's time and values appear only while the pointer is on the
  // chart (.pointing). One line needs no legend: the title names it.
  const box = el.parentElement;
  box?.classList.toggle('one-line', series.length === 1);
  let days = false; // the points are days
  const opts = {
    width: el.clientWidth || 400,
    height: 180,
    cursor: {
      drag: { x: false, y: false },
      points: { size: 6 }, // otherwise the size of the lone dots
      // A host without a point at this time (joinTables) shows its nearest one, but none from far
      // away: 20 px, or 10 s, the time between two samples while nobody is watching.
      hover: { prox: (u, i, idx) => u.data[i][idx] === undefined ? Math.max(20, u.valToPos(u.scales.x.min + 10, 'x')) : null },
    },
    legend: { live: true },
    hooks: { setCursor: [u => box?.classList.toggle('pointing', u.cursor.idx != null)] },
    scales: { x: { time: true }, y: Array.isArray(yRange) ? { range: yRange } : { range: (u, min, max) => [0, Math.max(max, floor) * 1.1] } },
    axes: [{ ...axis, values: timeAxis, incrs: () => days ? DAY_STEPS : TIME_STEPS, space: timeSpace, size: (u, vals) => vals?.some(v => v?.includes('\n')) ? 46 : 30 },
      { ...axis, size: 70, space: 26, incrs: steps, values: (u, vals) => vals.map(yLabel) }],
    series: [{ label: t('시각'), value: (u, v) => v != null && days ? legendDay(v) : legendTime(v) },
      ...series.map((s, i) => ({
        label: s.label,
        stroke: s.color || (i === 0 ? color('--c1') : color('--c2')),
        width: s.faint ? 1 : 1.5,
        dash: s.faint ? [3, 3] : undefined,
        fill: s.fill ? color(i === 0 ? '--c1-fill' : '--c2-fill') : undefined,
        spanGaps: false,
        points: { show: false, filter: lonePoints, size: 4, width: 0, fill: s.color || (i === 0 ? color('--c1') : color('--c2')) },
        value: (u, v) => yFmt(v),
      }))],
  };
  const u = new uPlot(opts, [[], ...series.map(() => [])], el);
  const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 180 }));
  ro.observe(el);
  return {
    set(data, range) { days = range === '1y'; u.setData(data); },
    destroy() { ro.disconnect(); u.destroy(); },
  };
}

// factList is the "label value" line under a detail page's title. set()
// shows a fact that has a value, hides one without, and rewrites only text
// that changed (so a selected IP can still be copied).
function factList(defs) {
  const items = {};
  const el = h('div', { class: 'facts' }, defs.map(([k, label]) => {
    const b = h('b');
    items[k] = { span: h('span', { hidden: true }, `${label} `, b), b };
    return items[k].span;
  }));
  return {
    el,
    set(k, v) { const x = items[k]; showEl(x.span, !!v); if (v) setText(x.b, v); },
  };
}

// statTiles are the big numbers of a detail page: a value and an optional
// small line under it, patched in place every second.
function statTiles(defs) {
  const tiles = {};
  const el = h('div', { class: 'stats' }, defs.map(([k, label]) => {
    const main = document.createTextNode(''), small = h('small', { hidden: true });
    const box = h('div', { class: 'stat' }, h('div', { class: 'k', text: label }), h('div', { class: 'v' }, main, small));
    tiles[k] = { box, main, small };
    return box;
  }));
  return {
    el,
    tiles,
    set(k, main, small) {
      const x = tiles[k];
      if (x.main.nodeValue !== main) x.main.nodeValue = main;
      // A line that has been there keeps its height while there is nothing to
      // say, or everything below would jump.
      if (small) showEl(x.small, true);
      setText(x.small, small || '\u00a0');
    },
  };
}

// ------------------------------------------------------------ host detail --

const RANGES = [['live', t('실시간')], ['1h', t('1시간')], ['6h', t('6시간')], ['24h', t('24시간')], ['7d', t('7일')], ['30d', t('30일')], ['1y', t('1년')]];
const LIVE_WINDOW = 600; // seconds

async function pageHost(id) {
  const gen = renderGen;
  let detail;
  try { detail = await api('GET', `/api/hosts/${id}`); }
  catch (e) { if (!stale(gen)) $app.append(h('div', { class: 'empty', text: e.message })); return; }
  if (stale(gen)) return;

  let range = 'live';
  let memTotal = detail.static?.mem_total || detail.mem_total || 0;
  const cleanups = [];

  // ---- header
  const dot = h('span', { class: 'status' });
  const title = h('h1');
  const osTag = h('span', { class: 'os-tag', text: fmt.osLabel(detail.os) || '?' });
  const rangeBtns = RANGES.map(([k, label]) => h('button', { type: 'button', text: label, onclick: () => setRange(k) }));
  const keyBtn = h('button', { class: 'btn', onclick: rotateKey });
  const showKey = pending => {
    keyBtn.textContent = pending ? t('키 교체 대기 중') : t('비밀키 재발급');
    keyBtn.disabled = !!pending;
    keyBtn.title = pending ? t('에이전트가 다음 전송 때 새 키로 바꿉니다') : '';
  };
  showKey(detail.key_pending);
  $app.append(h('div', { class: 'crumbs' }, h('a', { href: '/', 'data-link': true, text: t('← 호스트') })));
  $app.append(h('div', { class: 'page-head' },
    h('div', { class: 'title' }, dot, title, osTag),
    h('span', { class: 'spacer' }),
    h('div', { class: 'ranges' }, rangeBtns),
    detail.source === 'synology' ? h('button', { class: 'btn', text: t('NAS 연결 수정'), onclick: () => openNASModal(id) }) : null,
    detail.source ? null : keyBtn,
    h('button', { class: 'btn', text: t('이름 변경'), onclick: rename }),
    h('button', { class: 'btn danger', text: t('삭제'), onclick: remove }),
  ));
  const alertBox = h('div', { class: 'alert-box', hidden: true });
  const skewBox = h('div', { class: 'warn-box', hidden: true });
  $app.append(alertBox, skewBox);

  function rename() {
    askText(t('이름 변경'), t('새 이름'), title.textContent, t('저장'),
      async name => { await api('PATCH', `/api/hosts/${id}`, { name }); setText(title, name); });
  }
  function rotateKey() {
    ask(t('"{name}"의 비밀키를 새로 발급할까요?\n에이전트가 다음 전송 때 새 키를 받아 저장하고, 그 순간부터 이전 키는 쓸 수 없습니다. 재설치는 필요 없습니다.\n유출된 키의 사본은 이것으로 막히지만, 누군가 그 키로 이미 전송하고 있다면 새 키를 먼저 받아 갈 수 있습니다. 침해가 의심되면 호스트를 삭제하고 다시 등록하세요.', { name: title.textContent }),
      t('비밀키 재발급'), async () => { await api('POST', `/api/hosts/${id}/rotate-key`); showKey(true); });
  }
  function remove() {
    ask(t('"{name}"를 삭제할까요?\n기록도 모두 지워지고, 이 호스트의 에이전트는 다시 등록해야 합니다.', { name: title.textContent }),
      t('삭제'), async () => { await api('DELETE', `/api/hosts/${id}`); if (!stale(gen)) go('/'); }, true);
  }

  // ---- facts & stats (built once; renderDetail only changes their text)
  const facts = factList([['os', 'OS'], ['cpu', 'CPU'], ['mem', t('메모리')], ['up', t('가동')], ['ip', 'IP'],
    ['agent', t('에이전트')], ['state', t('상태')]]);
  const stats = statTiles([['cpu', 'CPU'], ['mem', t('메모리')], ['load', t('부하 (1분)')], ['temp', t('CPU 온도')],
    ['net', t('네트워크 ↓/↑')], ['disk', t('디스크 읽기/쓰기')], ['power', t('전력')]]);
  $app.append(facts.el, stats.el);

  // ---- charts
  const chartDefs = [
    { key: 'cpu', title: 'CPU', yFmt: pctAxis, yRange: [0, 100], series: [{ label: 'CPU', fill: true }] },
    { key: 'mem', title: t('메모리'), yFmt: pctAxis, yRange: [0, 100], series: [{ label: t('사용률'), fill: true }] },
    { key: 'net', title: t('네트워크'), yFmt: fmt.rate, yRange: 10240, series: [{ label: t('수신'), fill: true }, { label: t('송신') }] },
    { key: 'disk', title: t('디스크 I/O'), yFmt: fmt.rate, yRange: 10240, series: [{ label: t('읽기'), fill: true }, { label: t('쓰기') }] },
    { key: 'temp', title: t('CPU 온도'), yFmt: fmt.temp, series: [{ label: t('온도') }] },
    { key: 'power', title: t('전력'), yFmt: fmt.watts, yRange: 5, series: [{ label: t('전력'), fill: true }] },
  ];
  const charts = {};
  const chartGrid = h('div', { class: 'charts' });
  $app.append(chartGrid);
  for (const d of chartDefs) {
    const box = h('div', { class: 'chart' });
    const now = h('span', { class: 'now' });
    const wrap = h('div', { class: 'chart-box' }, h('h3', {}, d.title, now), box);
    chartGrid.append(wrap);
    charts[d.key] = { ...d, wrap, now, c: makeChart(box, d.series, d.yFmt, d.yRange) };
    cleanups.push(() => charts[d.key].c.destroy());
  }
  // Not every machine has these sensors: refreshCharts decides when the recent
  // values are here, until then the last sample does.
  showEl(charts.temp.wrap, detail.sample?.temp_cpu != null);
  showEl(charts.power.wrap, detail.sample?.power_w != null);

  // ---- cores, disks, nics, sensors
  const coresEl = h('div');
  const coresAvg = h('span', { class: 'muted num' });
  const coresPanel = h('div', { class: 'panel' },
    h('div', { class: 'panel-head' }, h('h2', { text: t('코어별 사용률') }), h('span', { class: 'spacer' }), coresAvg), coresEl);
  let coresKey = '', coreTiles = [], groupAvg = [];
  // Hybrid CPUs (Apple Silicon, Intel 12th gen+) are shown per core type.
  // lp_cores: the low-power ones among the E-cores, in the same colour.
  function renderCores(cores, st) {
    const kinds = st?.core_kinds, lp = st?.lp_cores || [];
    const smt = st?.cpu_cores > 0 && st.cpu_threads > st.cpu_cores; // then a tile is a thread
    const key = `${cores.length}:${kinds || ''}:${lp}:${smt}`;
    if (key !== coresKey) {
      coresKey = key;
      coreTiles = []; groupAvg = [];
      const kind = i => (kinds[i] === 'E' && lp.includes(i) ? 'LP' : kinds[i]);
      const groups = kinds && kinds.length === cores.length
        ? [['P', t('성능 코어')], ['E', t('효율 코어')], ['LP', t('저전력 효율 코어')]].filter(([k]) => cores.some((_, i) => kind(i) === k))
        : [[null, '']];
      coresEl.replaceChildren(...groups.map(([k, label]) => {
        const cls = k && `kind-${k === 'P' ? 'P' : 'E'}`;
        const idx = cores.map((_, i) => i).filter(i => !k || kind(i) === k);
        const avg = h('b', { class: 'num' });
        groupAvg.push({ idx, avg });
        const grid = h('div', { class: 'cores' }, idx.map(i => {
          const val = h('span', { class: 'num' });
          const fill = h('i');
          const bar = h('div', { class: 'bar' }, fill);
          coreTiles[i] = { val, fill, bar };
          return h('div', { class: `core ${cls || ''}` },
            h('div', { class: 'core-top' }, h('span', { class: 'core-id', text: k ? `${k}${i}` : `#${i}` }), val), bar);
        }));
        return h('div', { class: 'core-group' },
          label ? h('div', { class: 'core-group-head' }, h('span', { class: `core-kind ${cls}`, text: k }),
            h('span', { text: t(smt ? '{label} {n}스레드' : '{label} {n}개', { label, n: idx.length }) }), h('span', { class: 'muted' }, t('평균 '), avg)) : null,
          grid);
      }));
    }
    cores.forEach((v, i) => {
      const t = coreTiles[i];
      setText(t.val, `${v.toFixed(0)}%`);
      const w = `${Math.max(0, Math.min(100, v)).toFixed(1)}%`, cls = `bar ${level(v)}`;
      if (t.w !== w) { t.fill.style.width = w; t.w = w; }
      if (t.bar.className !== cls) t.bar.className = cls;
    });
    for (const g of groupAvg) setText(g.avg, room(fmt.pct, g.idx.reduce((a, i) => a + cores[i], 0) / g.idx.length));
    setText(coresAvg, cores.length ? t('{n}스레드 평균 {p}', { n: cores.length, p: room(fmt.pct, cores.reduce((a, b) => a + b, 0) / cores.length) }) : '');
  }
  const diskBody = h('tbody');
  const nicBody = h('tbody');
  const sensorBody = h('tbody');
  const sensorPanel = h('div', { class: 'panel sensors' }, h('h2', { text: t('센서') }),
    tbl(h('thead', {}, h('tr', {}, h('th', { text: t('이름') }), h('th', { class: 'r', text: t('값') }))), sensorBody));
  // tbl(): long mounts and addresses scroll inside the panel on phones
  // instead of widening the page.
  $app.append(coresPanel, h('div', { class: 'two-col' },
    h('div', { class: 'panel' }, h('h2', { text: t('디스크') }), tbl(
      h('thead', {}, h('tr', {}, [[t('마운트')], [t('장치'), 'hide-sm'], [t('파일시스템'), 'hide-sm']].map(([t, cls]) => h('th', { class: cls, text: t })),
        h('th', { class: 'r', text: t('사용') }), h('th', { class: 'r', text: t('전체#size') }), h('th', { class: 'r', text: '%' }))), diskBody)),
    h('div', { class: 'panel' }, h('h2', { text: t('네트워크 인터페이스') }), tbl(
      h('thead', {}, h('tr', {}, [t('이름'), t('주소')].map(t => h('th', { text: t })),
        h('th', { class: 'r', text: '↓' }), h('th', { class: 'r', text: '↑' }))), nicBody)),
  ), sensorPanel);

  const thr = (...cols) => h('thead', {}, h('tr', {}, cols.map(([t, r, cls]) => h('th', { class: [r && 'r', cls].filter(Boolean).join(' ') || null, text: t }))));
  const gpuBody = h('tbody');
  const gpuPanel = h('div', { class: 'panel', hidden: true }, h('h2', { text: 'GPU' }),
    tbl(thr([t('이름')], [t('사용률'), 1], [t('메모리'), 1], [t('온도'), 1], [t('전력'), 1]), gpuBody));
  const smartBody = h('tbody');
  const smartPanel = h('div', { class: 'panel', hidden: true }, h('h2', { text: t('디스크 상태 (S.M.A.R.T.)') }),
    tbl(thr([t('장치')], [t('모델')], [t('상태')], [t('온도'), 1], [t('사용 시간'), 1, 'hide-sm'], [t('수명 사용'), 1, 'hide-sm'], [t('불량/재할당'), 1]), smartBody));
  $app.append(gpuPanel, smartPanel);


  // ---- live buffers
  const live = { ts: [], cpu: [], mem: [], temp: [], power: [], rx: [], tx: [], dr: [], dw: [] };
  let lastTS = 0;

  function pushLive(s) {
    const t = s.ts / 1000;
    if (s.ts <= lastTS) return;
    lastTS = s.ts;
    liveGap(live, t);
    live.ts.push(t); live.cpu.push(s.cpu); live.mem.push(memPct(s.mem_used, memTotal));
    live.temp.push(s.temp_cpu ?? null); live.power.push(s.power_w ?? null);
    live.rx.push(s.net_rx); live.tx.push(s.net_tx);
    live.dr.push(s.disk_r); live.dw.push(s.disk_w);
    trimWindow(live, t);
  }

  // seedLive adds the server's recent window (only points newer than the
  // buffer's last one), at page load and after the stream was closed.
  async function seedLive() {
    let r;
    try { r = await api('GET', `/api/hosts/${id}/recent`); } catch (_) { return; } // charts start empty
    if (!r?.ts) return;
    r.ts.forEach((ts, i) => pushLive({ ts, cpu: r.cpu[i], mem_used: r.mem[i], temp_cpu: r.temp?.[i], power_w: r.power?.[i],
      net_rx: r.net_rx?.[i], net_tx: r.net_tx?.[i], disk_r: r.disk_r?.[i], disk_w: r.disk_w?.[i] }));
  }
  await seedLive();
  if (stale(gen)) { cleanups.forEach(fn => fn()); return; }

  // ---- history
  const HIST_KEYS = ['cpu', 'mem', 'net_rx', 'net_tx', 'disk_r', 'disk_w', 'temp', 'power'];
  let hist = null, histSeq = 0;
  async function loadHistory() {
    // A slow answer for a range the user has already left must not be drawn.
    const want = range, seq = ++histSeq;
    let data = null;
    try { data = histGaps(await api('GET', `/api/hosts/${id}/history?range=${want}`), HIST_KEYS); }
    catch (_) { data = null; }
    if (stale(gen) || seq !== histSeq || range !== want) return;
    hist = data;
    refreshCharts();
  }

  function refreshCharts() {
    const set = (key, data) => charts[key].c.set(data, range);
    if (range === 'live') {
      set('cpu', [live.ts, live.cpu]);
      set('mem', [live.ts, live.mem]);
      set('net', [live.ts, live.rx, live.tx]);
      set('disk', [live.ts, live.dr, live.dw]);
      set('temp', [live.ts, live.temp]);
      set('power', [live.ts, live.power]);
    } else {
      // Nothing yet (loading) or a failed load: empty charts, never another range's data.
      const c = k => hist?.[k] || [];
      set('cpu', [c('ts'), c('cpu')]);
      set('mem', [c('ts'), c('mem')]);
      set('net', [c('ts'), c('net_rx'), c('net_tx')]);
      set('disk', [c('ts'), c('disk_r'), c('disk_w')]);
      set('temp', [c('ts'), c('temp')]);
      set('power', [c('ts'), c('power')]);
      if (!hist) return; // loading: the charts below stay shown or hidden as they are
    }
    for (const k of ['temp', 'power']) showEl(charts[k].wrap, (range === 'live' ? live[k] : hist[k] || []).some(v => v != null));
  }

  function setRange(k) {
    range = k;
    rangeBtns.forEach((b, i) => press(b, RANGES[i][0] === k));
    if (k !== 'live') { hist = null; loadHistory(); }
    refreshCharts();
  }

  // ---- render detail
  function renderDetail(d) {
    const st = d.static;
    if (st?.mem_total) memTotal = st.mem_total;
    dot.classList.toggle('on', d.online);
    if (keyBtn.disabled !== !!d.key_pending) showKey(d.key_pending);
    renderAlertList(alertBox, [...(d.alerts || []), ...(d.source_err ? [d.source_err] : [])]);
    showEl(skewBox, !!d.skew_sec);
    if (d.skew_sec) setText(skewBox, clockSkewText(d.skew_sec));
    setText(title, d.name);
    document.title = `${d.name} · Monitoring`;

    const addrs = (st?.nics || []).filter(n => !n.virtual).flatMap(n => n.addrs.filter(a => !a.startsWith('fe80')).map(a => a.split('/')[0]));
    facts.set('os', st?.os_version || fmt.osLabel(st?.os));
    facts.set('cpu', st ? t('{model} · {c}코어 {th}스레드', { model: st.cpu_model, c: st.cpu_cores || '?', th: st.cpu_threads }) : '');
    facts.set('mem', st ? fmt.bytes(st.mem_total) : '');
    facts.set('up', fmt.dur(d.uptime));
    facts.set('ip', addrs.join(', '));
    facts.set('agent', st?.agent_version);
    facts.set('state', d.online ? t('수신 중') : t('오프라인 · {ago}', { ago: fmt.ago(d.last_seen) }));

    const s = d.sample;
    const sv = stats.set;
    sv('cpu', s ? fmt.pct(s.cpu) : '–', s?.mhz ? `${(s.mhz / 1000).toFixed(2)} GHz` : '');
    sv('mem', s ? fmt.pct(memPct(s.mem_used, memTotal)) : '–', s ? `${fmt.bytes(s.mem_used).padEnd(6)} / ${fmt.bytes(memTotal)}` : '');
    sv('load', s?.load ? fmt.num(s.load[0]) : '–', s?.load ? `${fmt.num(s.load[1])} · ${fmt.num(s.load[2])}` : '');
    sv('temp', fmt.temp(s?.temp_cpu));
    sv('net', s ? `↓ ${fmt.rate(s.net_rx)}` : '–', s ? `↑ ${fmt.rate(s.net_tx)}` : '');
    sv('disk', s ? `R ${fmt.rate(s.disk_r)}` : '–', s ? `W ${fmt.rate(s.disk_w)}` : '');
    sv('power', fmt.watts(s?.power_w));
    const box = k => stats.tiles[k].box;
    const lv = (k, v, warn, crit) => {
      box(k).classList.toggle('warn', v != null && v >= warn && v < crit);
      box(k).classList.toggle('crit', v != null && v >= crit);
    };
    lv('cpu', s?.cpu, 75, 90); lv('mem', s && memPct(s.mem_used, memTotal), 75, 90); lv('temp', s?.temp_cpu, 75, 85);
    showEl(box('temp'), s?.temp_cpu != null);
    showEl(box('power'), s?.power_w != null);
    showEl(box('load'), !!s?.load);
    for (const c of Object.values(charts)) {
      const last = { cpu: s && fmt.pct(s.cpu), mem: s && fmt.pct(memPct(s.mem_used, memTotal)),
        net: s && `↓${room(fmt.rate, s.net_rx)} ↑${room(fmt.rate, s.net_tx)}`, disk: s && `R ${room(fmt.rate, s.disk_r)} W ${room(fmt.rate, s.disk_w)}`,
        temp: s && fmt.temp(s.temp_cpu), power: s && fmt.watts(s.power_w) }[c.key];
      setText(c.now, range === 'live' && last ? last : '');
    }

    // cores
    const cores = s?.cores || [];
    showEl(coresPanel, cores.length > 0);
    if (cores.length) renderCores(cores, st);

    // Disks at 75 % or more are coloured like the meters (warn, crit).
    syncRows(diskBody, (d.disks || []).map(x => {
      const p = x.total ? x.used / x.total * 100 : 0;
      // A NAS also reports the state of the volume itself.
      const state = x.problem || x.note;
      return [x.mount, state ? [`${tServer(x.mount)} · ${tServer(state)}`, `mount ${x.problem ? 'crit' : 'warn'}`] : [x.mount, 'mount'], [x.device, 'muted fit hide-sm', x.device], [x.fs, 'muted hide-sm'],
        [x.total ? fmt.bytes(x.used) : '–', 'r num w7'], [x.total ? fmt.bytes(x.total) : '–', 'r num w7'], [x.total ? fmt.pct(p) : '–', `r num w4 ${level(p)}`.trim()]];
    }));

    const rates = new Map((s?.nics || []).map(n => [n.name, n]));
    const routable = n => n.addrs.some(a => !a.startsWith('fe80') && !a.startsWith('169.254'));
    // Container veths are shown per container below; keep this table to real links and bridges.
    const nics = (st?.nics || []).filter(n => !n.name.startsWith('veth') && (rates.has(n.name) || (!n.virtual && routable(n))));
    syncRows(nicBody, nics.map(n => {
      const r = rates.get(n.name);
      const addr = n.addrs.filter(a => !a.startsWith('fe80')).join(', ') || (n.mac || '');
      return [n.name, n.name + (n.speed_mbps ? ` (${n.speed_mbps >= 1000 ? n.speed_mbps / 1000 + 'G' : n.speed_mbps + 'M'})` : ''),
        [addr, 'muted fit', addr], [r ? fmt.rate(r.rx) : '', 'r num w9'], [r ? fmt.rate(r.tx) : '', 'r num w9']];
    }));

    const sensors = [...(s?.temps || []).map(x => [tServer(x.label), fmt.temp(x.c)]), ...(s?.fans || []).map(f => [tServer(f.label), `${f.rpm} RPM`])];
    showEl(sensorPanel, sensors.length > 0);
    syncRows(sensorBody, sensors.map(([k, v]) => [k, k, [v, 'r num']]));

    const gpus = s?.gpus || [];
    showEl(gpuPanel, gpus.length > 0);
    syncRows(gpuBody, gpus.map(g => [g.name, g.name, [fmt.pct(g.util), 'r num w4'],
      [g.mem_total ? `${room(fmt.bytes, g.mem_used)} / ${fmt.bytes(g.mem_total)}` : '–', 'r num'],
      [fmt.temp(g.temp), 'r num w5'], [fmt.watts(g.power_w), 'r num w7']]));

    const smart = d.smart || [];
    showEl(smartPanel, smart.length > 0);
    const opt = (v, f) => v == null ? '–' : f(v);
    syncRows(smartBody, smart.map(x => {
      const bad = [x.media_errors, x.reallocated, x.pending].filter(v => v != null);
      const state = x.standby ? [t('대기 중 (깨우지 않음)'), 'faint']
        : x.problem ? [tServer(x.problem), 'crit']
        : x.healthy == null ? (x.note ? [tServer(x.note), 'warn'] : '–')
        : x.healthy ? [[t('정상'), x.note && tServer(x.note)].filter(Boolean).join(' · '), 'ok'] : [t('검사 실패'), 'crit'];
      const model = [x.model, x.protocol].filter(Boolean).join(' · ');
      return [x.device, x.device, [model, 'fit model', model], state,
        [opt(x.temp, fmt.temp), 'r num'],
        [opt(x.power_on_hours, v => t('{n}시간', { n: v.toLocaleString(LOCALE) })), 'r num hide-sm'],
        [opt(x.percent_used, v => `${v}%`), 'r num hide-sm'],
        [bad.length ? bad.reduce((a, b) => a + b, 0).toLocaleString(LOCALE) : '–', bad.some(v => v > 0) ? 'r num crit' : 'r num']];
    }));

    // The live buffer keeps filling while a history range is shown, so going
    // back to Live shows the whole window without a jump.
    if (s) { pushLive(s); if (range === 'live') refreshCharts(); }
  }

  renderDetail(detail);
  setRange('live');
  recolor = () => { rebuildCharts(charts); refreshCharts(); };
  const close = openStream(id, {
    host: renderDetail,
    gone: () => go('/'),
  }, async () => { await seedLive(); if (range === 'live') refreshCharts(); });
  teardown = () => { close(); cleanups.forEach(fn => fn()); document.title = 'Monitoring'; };
}

// ----------------------------------------------------------------- docker --

// trimWindow drops points older than the live window from column buffers.
function trimWindow(buf, now) {
  let cut = 0;
  while (cut < buf.ts.length && buf.ts[cut] < now - LIVE_WINDOW) cut++;
  if (cut) for (const k of Object.keys(buf)) buf[k].splice(0, cut);
}

const SPARK_POINTS = 120; // one-second slots: two minutes

// sparkSlots turns recent points (ts in ms) into SPARK_POINTS one-second
// slots ending at the newest point. A sample covers the time since the one
// before it, so a 10 s sample (nobody was watching) fills its ten slots,
// and two minutes stay two minutes wide. After a hole longer than that a sample
// covers only its own second, and the hole stays empty (null).
function sparkSlots(ts, vals) {
  const out = [];
  if (!ts?.length || !vals) return out;
  const end = ts[ts.length - 1];
  let k = 0;
  for (let i = 0; i < SPARK_POINTS; i++) {
    const slot = end - (SPARK_POINTS - 1 - i) * 1000;
    while (k < ts.length && ts[k] < slot - 500) k++;
    if (k >= ts.length) { out.push(null); continue; }
    const step = k ? ts[k] - ts[k - 1] : 0;
    const covers = step > 0 && step <= 10500 ? step : 1000;
    out.push(ts[k] - slot <= covers - 500 ? vals[k] ?? null : null);
  }
  return out;
}

// Card sparklines stretch with the card. Their size comes from one shared
// ResizeObserver instead of reading clientWidth on every draw, which forced a
// layout per card every second; table sparklines are fixed (canvas.spark).
const sparkSizes = new WeakMap(); // canvas -> { w, h, redraw }
const sparkRO = new ResizeObserver(entries => {
  for (const e of entries) {
    const s = sparkSizes.get(e.target);
    if (!s) continue;
    if (!e.target.isConnected) { sparkRO.unobserve(e.target); continue; } // card removed
    s.w = e.contentRect.width; s.h = e.contentRect.height;
    s.redraw();
  }
});

// sparkline draws a tiny area chart on a canvas (cheaper than a uPlot per row).
// floor is the smallest top of the scale (100 for percentages).
function sparkline(cssVar, cls) {
  const card = cls === 'card';
  const el = h('canvas', { class: card ? '' : 'spark' });
  let last = null; // arguments of the last draw, for redrawing after a resize
  const size = card ? { w: 0, h: 0, redraw: () => last && draw(...last) } : { w: 90, h: 22 };
  if (card) { sparkSizes.set(el, size); sparkRO.observe(el); }
  function draw(values, floor, lvl, cssOverride) {
    last = [values, floor, lvl, cssOverride];
    const w = size.w, hh = size.h;
    if (!w || !hh) return; // not laid out yet: the observer draws it
    const dpr = window.devicePixelRatio || 1;
    if (el.width !== Math.round(w * dpr) || el.height !== Math.round(hh * dpr)) { el.width = Math.round(w * dpr); el.height = Math.round(hh * dpr); }
    const g = el.getContext('2d');
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, w, hh);
    const nums = values.filter(v => v != null);
    if (!nums.length) return;
    const max = floor >= 100 ? 100 : Math.max(floor, ...nums) * 1.1;
    const x = i => (i + SPARK_POINTS - values.length) / (SPARK_POINTS - 1) * w;
    const y = v => hh - 1 - Math.min(v, max) / max * (hh - 2);
    const stroke = color(lvl === 'crit' ? '--crit' : lvl === 'warn' ? '--warn' : cssOverride || cssVar);
    // Contiguous runs, so gaps (offline, stopped) stay gaps.
    const runs = [];
    let cur = null;
    values.forEach((v, i) => {
      if (v == null) { cur = null; return; }
      if (!cur) { cur = []; runs.push(cur); }
      cur.push([x(i), y(v)]);
    });
    for (const run of runs) {
      g.beginPath();
      run.forEach(([px, py], i) => i ? g.lineTo(px, py) : g.moveTo(px, py));
      g.strokeStyle = stroke; g.lineWidth = 1.3; g.stroke();
      if (!card) continue; // table rows: line only
      g.lineTo(run[run.length - 1][0], hh); g.lineTo(run[0][0], hh); g.closePath();
      g.globalAlpha = 0.14; g.fillStyle = stroke; g.fill(); g.globalAlpha = 1;
    }
  }
  return { el, draw };
}

const ctrHref = (hostId, name) => `/hosts/${hostId}/containers/${encodeURIComponent(name)}`;

// containerTable lists one host's containers with live sparklines. Rows are
// kept by name so the canvases survive the per-second updates.
function containerTable(hostId) {
  const cols = [
    ['name', t('이름')], ['image', t('이미지')], ['state', t('상태')], ['cpu', 'CPU', true], ['cpu_t', '', true, true],
    ['mem_used', t('메모리'), true], ['mem_t', '', true, true], ['net', t('네트워크 ↓/↑'), true], ['blk', t('디스크 R/W'), true], ['pids', 'PID', true]];
  // Default: PID count ascending (then name). The order is computed only when
  // the sort column or the set of containers changes, never on the live
  // updates, so rows stay where they are.
  let sortKey = 'pids', sortAsc = true, list = [], memTotal = 0, lastTS = 0, prevTS = 0, threads = 0;
  let order = [], orderKey = '';
  const hist = new Map(); // name -> {cpu: [], mem: []}
  const rows = new Map();
  // Sortable headers hold a button, so they work from the keyboard too.
  // Narrower windows give up the least useful columns first.
  const hide = { image: 'hide-md', cpu_t: 'hide-sp', mem_t: 'hide-lg', net: 'hide-sm', blk: 'blk hide-sm', pids: 'hide-sm' };
  // Live columns are as wide as their longest text (a pair: "a / b"), so the
  // table holds still while the numbers change.
  const wide = { cpu: 'w4', net: 'w21', blk: 'w21', pids: 'w4' }; // memory: span.used
  const pair = (a, b) => `${room(fmt.rate, a)} / ${room(fmt.rate, b)}`;
  const head = h('tr', {}, cols.map(([k, label, num, noSort]) => h('th', { class: `${num ? 'r' : ''} ${hide[k] || ''}`.trim(), 'data-k': k },
    noSort ? label : h('button', {
      type: 'button', class: 'sort', text: label,
      onclick: () => { if (sortKey === k) sortAsc = !sortAsc; else { sortKey = k; sortAsc = !num; } orderKey = ''; draw(); },
    }))));
  const body = h('tbody');
  const el = h('div', { class: 'table-wrap' }, h('table', { class: 'ctr-table' }, h('thead', {}, head), body));

  function series(name) {
    let x = hist.get(name);
    if (!x) { x = { cpu: [], mem: [] }; hist.set(name, x); }
    return x;
  }
  function record(containers, ts) {
    if (!ts || ts <= lastTS) return;
    // The stream was closed or the host silent: leave a gap, not a joined
    // line. Like liveGap: more than three steps (step capped at 10 s, so the
    // limit is 15 to 30 s), so 10 s cadences (idle, DB busy) are no outage.
    const step = prevTS ? Math.min(lastTS - prevTS, 10000) : 0;
    const gap = lastTS && ts - lastTS > Math.max(3 * step, 15000);
    prevTS = lastTS;
    lastTS = ts;
    const running = new Map(containers.filter(c => c.state === 'running').map(c => [c.name, c]));
    for (const name of running.keys()) series(name);
    for (const [name, x] of hist) {
      if (gap) { x.cpu.push(null); x.mem.push(null); }
      // partial: this tick's numbers are unknown, not zero.
      const c = running.get(name), ok = c && !c.partial;
      x.cpu.push(ok ? c.cpu : null); x.mem.push(ok ? c.mem_used : null);
      while (x.cpu.length > SPARK_POINTS) { x.cpu.shift(); x.mem.shift(); }
    }
  }

  function row(name) {
    let r = rows.get(name);
    if (r) return r;
    const cells = cols.map(([k, , num]) => h('td', { class: [num && 'r num', wide[k], hide[k]].filter(Boolean).join(' ') }));
    const link = h('a', { href: ctrHref(hostId, name), 'data-link': true, text: name });
    cells[0].append(link);
    cells[1].className = 'fit muted hide-md';
    const memUsed = h('span', { class: 'used' }), memLimit = h('span', { class: 'hide-sm' }); // phones: no room for the limit
    cells[5].append(memUsed, memLimit);
    const cpuSpark = sparkline('--c1'), memSpark = sparkline('--c2');
    cells[4].append(cpuSpark.el); cells[6].append(memSpark.el);
    cells[4].className = 'spark-cell hide-sp'; cells[6].className = 'spark-cell hide-lg';
    const tr = h('tr', { class: 'clickable', onclick: e => { if (!e.target.closest('a')) go(ctrHref(hostId, name)); } }, cells);
    r = { tr, cells, cpuSpark, memSpark, memUsed, memLimit };
    rows.set(name, r);
    return r;
  }

  function draw() {
    const byName = new Map(list.map(c => [c.name, c]));
    const key = `${sortKey}:${sortAsc}:${list.map(c => `${c.name}/${c.state}`).sort().join(',')}`;
    if (key !== orderKey) {
      // A partial reading has null numbers: sort it as 0, not as text.
      const val = c => ({ net: c.net_rx + c.net_tx, blk: c.blk_r + c.blk_w }[sortKey] ?? c[sortKey] ?? (c.partial ? 0 : ''));
      order = list.slice().sort((a, b) => {
        const run = (b.state === 'running') - (a.state === 'running');
        if (run) return run; // stopped containers last
        const x = val(a), y = val(b);
        const r = typeof x === 'string' ? String(x).localeCompare(String(y)) : (x || 0) - (y || 0);
        return (sortAsc ? r : -r) || a.name.localeCompare(b.name);
      }).map(c => c.name);
      orderKey = key;
    }
    const sorted = order.map(n => byName.get(n)).filter(Boolean);
    for (const th of head.children) {
      const on = th.dataset.k === sortKey;
      th.classList.toggle('sorted', on);
      th.classList.toggle('asc', on && sortAsc);
      if (on) th.setAttribute('aria-sort', sortAsc ? 'ascending' : 'descending');
      else th.removeAttribute('aria-sort');
    }
    const seen = new Set();
    sorted.forEach((c, i) => {
      seen.add(c.name);
      const r = row(c.name), run = c.state === 'running', t = r.cells;
      // A partial reading (stats read failed, no previous value for a rate)
      // shows "–" instead of zeros.
      const val = f => !run ? '' : c.partial ? '–' : f();
      setText(t[1], c.image);
      if (t[1].title !== c.image) t[1].title = c.image;
      setText(t[2], c.state);
      const stCls = run ? 'state-running' : 'state-other';
      if (t[2].className !== stCls) t[2].className = stCls;
      setText(t[3], val(() => fmt.pct(cpuShare(c.cpu, threads))));
      setText(r.memUsed, val(() => fmt.bytes(c.mem_used)));
      if (!run || !c.partial) setText(r.memLimit, run && c.mem_limit && c.mem_limit < memTotal ? ` / ${fmt.bytes(c.mem_limit)}` : '');
      setText(t[7], val(() => pair(c.net_rx, c.net_tx)));
      setText(t[8], val(() => pair(c.blk_r, c.blk_w)));
      setText(t[9], val(() => String(c.pids || '')));
      const x = hist.get(c.name) || { cpu: [], mem: [] };
      r.cpuSpark.draw(run ? x.cpu.map(v => cpuShare(v, threads)) : [], 5);
      r.memSpark.draw(run ? x.mem : [], 1 << 20);
      if (body.children[i] !== r.tr) body.insertBefore(r.tr, body.children[i] || null);
    });
    for (const [name, r] of rows) if (!seen.has(name)) { r.tr.remove(); rows.delete(name); }
    for (const name of hist.keys()) if (!seen.has(name)) hist.delete(name);
  }

  return {
    el,
    // seed fills the sparklines from /api/hosts/{id}/recent (at page load and
    // after the stream was closed), one slot per second like live points.
    seed(r) {
      if (!r?.ts?.length) return;
      for (const [name, v] of Object.entries(r.containers || {})) {
        const x = series(name);
        x.cpu = sparkSlots(r.ts, v.cpu); x.mem = sparkSlots(r.ts, v.mem);
      }
      lastTS = Math.max(lastTS, r.ts[r.ts.length - 1]);
      prevTS = 0;
    },
    update(containers, ts, total, thr) {
      list = containers || [];
      memTotal = total || 0;
      threads = thr || 0;
      record(list, ts);
      draw();
    },
  };
}

function pageDocker(only) {
  const tiles = {};
  const tile = (k, label) => {
    tiles[k] = h('div', { class: 'v' });
    return h('div', { class: 'tile' }, h('div', { class: 'k', text: label }), tiles[k]);
  };
  const summary = h('div', { class: 'summary' },
    tile('hosts', t('호스트')), tile('run', t('실행 중')), tile('cpu', t('CPU (전체 코어 기준)')), tile('mem', t('메모리 합계')));
  const empty = h('div', { class: 'empty', hidden: true },
    h('b', { text: t('추가된 Docker가 없습니다') }), t('오른쪽 위 "Docker 추가"에서 Docker가 감지된 호스트를 골라 추가하세요.'));
  const list = h('div');
  const title = h('h1', { text: 'Docker' });
  if (only) $app.append(h('div', { class: 'crumbs' }, h('a', { href: '/docker', 'data-link': true, text: t('← Docker 전체') })));
  $app.append(h('div', { class: 'page-head' }, title, h('span', { class: 'spacer' }),
    h('button', { class: 'btn primary', text: t('Docker 추가'), onclick: openDockerModal })), summary, empty, list);

  const panels = new Map();
  function panel(x) {
    let p = panels.get(x.id);
    if (p) return p;
    const dot = h('span', { class: 'status' });
    const name = h('a', { href: `/hosts/${x.id}`, 'data-link': true });
    const count = h('span', { class: 'muted num' });
    const use = h('span', { class: 'muted num' });
    const err = h('div', { class: 'error' });
    const table = containerTable(x.id);
    const removeBtn = h('button', {
      class: 'btn danger small', text: t('제거'),
      onclick: () => ask(t('"{name}"의 Docker 수집을 멈추고 목록에서 뺄까요?\n지금까지의 컨테이너 기록은 남습니다.', { name: name.textContent }),
        t('제거'), () => api('PUT', `/api/hosts/${x.id}/docker`, { enabled: false }), true),
    });
    const el = h('div', { class: 'panel' },
      h('div', { class: 'panel-head' }, dot, h('h2', { class: 'host' }, name), count, h('span', { class: 'spacer' }), use, removeBtn), err, table.el);
    const seed = () => api('GET', `/api/hosts/${x.id}/recent`).then(r => table.seed(r)).catch(() => {});
    p = { el, dot, name, count, use, err, table, seed };
    panels.set(x.id, p);
    seed();
    return p;
  }

  function update(hosts) {
    if (only) {
      hosts = hosts.filter(x => x.id === only);
      if (hosts[0]) { setText(title, `Docker · ${hosts[0].name}`); document.title = `${hosts[0].name} Docker · Monitoring`; }
    }
    showEl(empty, hosts.length === 0);
    showEl(summary, hosts.length > 0);
    let run = 0, total = 0, cpu = 0, mem = 0, cores = 0;
    const seen = new Set();
    hosts.forEach((x, i) => {
      seen.add(x.id);
      x.containers ||= [];
      const p = panel(x);
      const running = x.containers.filter(c => c.state === 'running');
      // Partial containers count as running but their zeros are not added up.
      const known = running.filter(c => !c.partial);
      const hc = known.reduce((a, c) => a + c.cpu, 0), hm = known.reduce((a, c) => a + c.mem_used, 0);
      run += running.length; total += x.containers.length; cpu += hc; mem += hm; cores += x.threads || 0;
      p.dot.classList.toggle('on', x.online);
      setText(p.name, x.name);
      setText(p.count, x.online ? t('실행 {a} / 전체 {b}', { a: running.length, b: x.containers.length }) : t('오프라인'));
      setText(p.use, x.online && running.length ? t('CPU {cpu} · 메모리 {mem}', { cpu: room(fmt.pct, cpuShare(hc, x.threads)), mem: room(fmt.bytes, hm) })
        + (x.mem_total ? ` (${fmt.pct(memPct(hm, x.mem_total))})`.padStart(7) : '') : '');
      setText(p.err, tServer(x.docker_err) || '');
      p.table.update(x.containers, x.ts, x.mem_total, x.threads);
      if (list.children[i] !== p.el) list.insertBefore(p.el, list.children[i] || null);
    });
    for (const [id, p] of panels) if (!seen.has(id)) { p.el.remove(); panels.delete(id); }
    setText(tiles.hosts, String(hosts.length));
    setText(tiles.run, `${run} / ${total}`);
    setText(tiles.cpu, fmt.pct(cpuShare(cpu, cores)));
    setText(tiles.mem, fmt.bytes(mem));
  }
  const reseed = () => Promise.all([...panels.values()].map(p => p.seed()));
  const close = openStream(null, { docker: update }, reseed);
  teardown = () => { close(); document.title = 'Monitoring'; };
}

// openDockerModal lists agent hosts: ones with a Docker socket can be added.
async function openDockerModal() {
  const gen = renderGen;
  let hosts;
  try { hosts = await api('GET', '/api/hosts'); }
  catch (e) { notice(e.message); return; }
  if (stale(gen) || modalEl) return;
  const agents = hosts.filter(x => x.source !== 'synology');
  const rank = x => x.docker_on ? 2 : x.docker ? 0 : 1;
  agents.sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const body = h('tbody');
  const err = h('div', { class: 'error' });
  function draw() {
    body.replaceChildren(...agents.map(x => {
      let action;
      if (x.docker_on) action = h('span', { class: 'ok', text: t('추가됨') });
      else if (x.docker) action = h('button', {
        class: 'btn primary small', text: t('추가'),
        async onclick() {
          this.disabled = true;
          try { await api('PUT', `/api/hosts/${x.id}/docker`, { enabled: true }); x.docker_on = true; draw(); }
          catch (e) { err.textContent = e.message; this.disabled = false; }
        },
      });
      else action = h('span', { class: 'faint', text: t('Docker 없음') });
      return h('tr', {},
        h('td', {}, h('span', { class: `status ${x.online ? 'on' : ''}` })),
        h('td', { text: x.name }),
        h('td', { class: 'muted', text: fmt.osLabel(x.os) }),
        h('td', { class: 'r' }, action));
    }));
  }
  draw();
  showModal(
    h('div', { class: 'modal' },
      h('h1', { text: t('Docker 추가') }),
      h('p', { class: 'muted', text: t('컨테이너를 볼 호스트를 고르세요. 에이전트가 Docker를 감지한 호스트만 추가할 수 있습니다. 추가하면 몇 초 안에 수집을 시작하고, 따로 설치하거나 포트를 열 필요는 없습니다.') }),
      agents.length ? tbl(h('tbody'), body) : h('div', { class: 'empty' }, t('에이전트를 설치한 호스트가 없습니다. 먼저 "호스트 추가"로 연결하세요.')),
      h('div', { class: 'actions' }, err,
        location.pathname !== '/docker' ? h('button', { class: 'btn', text: t('Docker 화면으로'), onclick: () => go('/docker') }) : null,
        h('button', { class: 'btn', text: t('닫기'), onclick: closeModal }))));
}

// rebuildCharts replaces a page's charts by empty ones in the current colours.
function rebuildCharts(charts) {
  for (const x of Object.values(charts)) { x.c.destroy(); x.c = makeChart(x.wrap.querySelector('.chart'), x.series, x.yFmt, x.yRange); }
}

// chartGroup adds titled uPlot charts to parent.
function chartGroup(parent, defs, cleanups) {
  const grid = h('div', { class: 'charts' });
  parent.append(grid);
  const charts = {};
  for (const d of defs) {
    const box = h('div', { class: 'chart' });
    const now = h('span', { class: 'now' });
    const wrap = h('div', { class: 'chart-box' }, h('h3', {}, d.title, now), box);
    grid.append(wrap);
    charts[d.key] = { ...d, wrap, now, c: makeChart(box, d.series, d.yFmt, d.yRange) };
    cleanups.push(() => charts[d.key].c.destroy());
  }
  return charts;
}

async function pageContainer(id, name) {
  const gen = renderGen;
  let detail;
  try { detail = await api('GET', `/api/hosts/${id}`); }
  catch (e) { if (!stale(gen)) $app.append(h('div', { class: 'empty', text: e.message })); return; }
  if (stale(gen)) return;
  const cleanups = [];
  let range = 'live';
  let memTotal = detail.static?.mem_total || 0;
  const threads = detail.static?.cpu_threads || 0;
  const find = d => (d.sample?.containers || []).find(c => c.name === name);

  // ---- header
  const dot = h('span', { class: 'status' });
  const hostLink = h('a', { href: `/docker?host=${id}`, 'data-link': true, text: detail.name });
  const rangeBtns = RANGES.map(([k, label]) => h('button', { type: 'button', text: label, onclick: () => setRange(k) }));
  $app.append(h('div', { class: 'crumbs' },
    h('a', { href: '/docker', 'data-link': true, text: '← Docker' }), h('span', { class: 'sep', text: '/' }), hostLink));
  $app.append(h('div', { class: 'page-head' },
    h('div', { class: 'title' }, dot, h('h1', { text: name }), h('span', { class: 'os-tag', text: t('컨테이너') })),
    h('span', { class: 'spacer' }), h('div', { class: 'ranges' }, rangeBtns)));
  document.title = `${name} · Monitoring`;

  const facts = factList([['state', t('상태')], ['image', t('이미지')], ['id', 'ID'], ['host', t('호스트')], ['limit', t('메모리 제한')]]);
  const missing = h('div', { class: 'empty', hidden: true }, t('이 호스트에서 지금 이 컨테이너를 찾을 수 없습니다. 기록은 기간을 골라서 볼 수 있습니다.'));
  const stats = statTiles([['cpu', 'CPU'], ['mem', t('메모리')], ['net', t('네트워크 ↓/↑')], ['blk', t('디스크 읽기/쓰기')], ['pids', t('프로세스')]]);
  $app.append(facts.el, missing, stats.el);

  const intFmt = v => v == null ? '–' : String(Math.round(v));
  const charts = chartGroup($app, [
    { key: 'cpu', title: t('CPU (호스트 전체 {n}코어 기준)', { n: threads || '?' }), yFmt: pctAxis, yRange: 5, series: [{ label: 'CPU', fill: true }] },
    { key: 'mem', title: t('메모리'), yFmt: fmt.bytes, yRange: 1 << 20, series: [{ label: t('사용'), fill: true }] },
    { key: 'net', title: t('네트워크'), yFmt: fmt.rate, yRange: 10240, series: [{ label: t('수신'), fill: true }, { label: t('송신') }] },
    { key: 'blk', title: t('디스크 I/O'), yFmt: fmt.rate, yRange: 10240, series: [{ label: t('읽기'), fill: true }, { label: t('쓰기') }] },
    { key: 'pids', title: t('프로세스 수'), yFmt: intFmt, yRange: 4, series: [{ label: 'PID' }] },
  ], cleanups);

  // ---- live buffers
  const live = { ts: [], cpu: [], mem: [], rx: [], tx: [], br: [], bw: [], pids: [] };
  let lastTS = 0;
  function pushLive(ts, c) {
    if (ts <= lastTS) return;
    lastTS = ts;
    const t = ts / 1000;
    // Not running, or a partial reading: a gap in the charts, not zeros.
    const ok = c && c.state === 'running' && !c.partial;
    liveGap(live, t);
    live.ts.push(t);
    live.cpu.push(ok ? cpuShare(c.cpu, threads) : null); live.mem.push(ok ? c.mem_used : null);
    live.rx.push(ok ? c.net_rx : null); live.tx.push(ok ? c.net_tx : null);
    live.br.push(ok ? c.blk_r : null); live.bw.push(ok ? c.blk_w : null);
    live.pids.push(ok ? c.pids ?? null : null);
    trimWindow(live, t);
  }
  // seedLive adds the server's recent window (only points newer than the
  // buffer's last one), at page load and after the stream was closed.
  async function seedLive() {
    let r;
    try { r = await api('GET', `/api/hosts/${id}/recent?container=${encodeURIComponent(name)}`); } catch (_) { return; } // charts start empty
    const v = r?.containers?.[name];
    if (!v || !r.ts) return;
    r.ts.forEach((ts, i) => pushLive(ts, v.cpu[i] == null ? null : {
      state: 'running', cpu: v.cpu[i], mem_used: v.mem?.[i], net_rx: v.net_rx?.[i], net_tx: v.net_tx?.[i],
      blk_r: v.blk_r?.[i], blk_w: v.blk_w?.[i], pids: v.pids?.[i],
    }));
  }
  await seedLive();
  if (stale(gen)) { cleanups.forEach(fn => fn()); return; }

  const HIST_KEYS = ['cpu', 'mem', 'net_rx', 'net_tx', 'blk_r', 'blk_w'];
  let hist = null, histSeq = 0;
  async function loadHistory() {
    // A slow answer for a range the user has already left must not be drawn.
    const want = range, seq = ++histSeq;
    let data = null;
    try { data = histGaps(await api('GET', `/api/hosts/${id}/history?range=${want}&container=${encodeURIComponent(name)}`), HIST_KEYS); }
    catch (_) { data = null; }
    if (stale(gen) || seq !== histSeq || range !== want) return;
    hist = data;
    refreshCharts();
  }
  function refreshCharts() {
    const set = (k, data) => charts[k].c.set(data, range);
    if (range === 'live') {
      set('cpu', [live.ts, live.cpu]); set('mem', [live.ts, live.mem]);
      set('net', [live.ts, live.rx, live.tx]); set('blk', [live.ts, live.br, live.bw]);
      set('pids', [live.ts, live.pids]);
    } else {
      // Nothing yet (loading) or a failed load: empty charts, never another range's data.
      const c = k => hist?.[k] || [];
      set('cpu', [c('ts'), c('cpu').map(v => cpuShare(v, threads))]); set('mem', [c('ts'), c('mem')]);
      set('net', [c('ts'), c('net_rx'), c('net_tx')]); set('blk', [c('ts'), c('blk_r'), c('blk_w')]);
    }
    showEl(charts.pids.wrap, range === 'live'); // not kept in history
  }
  function setRange(k) {
    range = k;
    rangeBtns.forEach((b, i) => press(b, RANGES[i][0] === k));
    if (k !== 'live') { hist = null; loadHistory(); }
    refreshCharts();
  }

  function render(d) {
    if (d.static?.mem_total) memTotal = d.static.mem_total;
    setText(hostLink, d.name);
    const c = d.online ? find(d) : null;
    const run = c?.state === 'running';
    const known = run && !c.partial; // partial: numbers unknown this second
    dot.classList.toggle('on', run);
    showEl(missing, !c && d.online);
    facts.set('state', c ? c.state : d.online ? t('없음') : t('호스트 오프라인 · {ago}', { ago: fmt.ago(d.last_seen) }));
    facts.set('image', c?.image);
    facts.set('id', c?.id);
    facts.set('host', d.name);
    facts.set('limit', c?.mem_limit && c.mem_limit < memTotal ? fmt.bytes(c.mem_limit) : c ? t('없음 (호스트 전체)') : '');

    const sv = stats.set;
    const limit = c?.mem_limit && c.mem_limit < memTotal ? c.mem_limit : memTotal;
    sv('cpu', known ? fmt.pct(cpuShare(c.cpu, threads)) : '–', known && threads ? t('{n}코어 중 {u}코어 사용', { n: threads, u: fmt.num(c.cpu / 100) }) : '');
    sv('mem', known ? fmt.bytes(c.mem_used) : '–', known && limit ? `${fmt.pct(memPct(c.mem_used, limit)).padEnd(4)} / ${fmt.bytes(limit)}` : '');
    sv('net', known ? `↓ ${fmt.rate(c.net_rx)}` : '–', known ? `↑ ${fmt.rate(c.net_tx)}` : '');
    sv('blk', known ? `R ${fmt.rate(c.blk_r)}` : '–', known ? `W ${fmt.rate(c.blk_w)}` : '');
    sv('pids', known && c.pids ? String(c.pids) : '–');
    const now = { cpu: known && fmt.pct(cpuShare(c.cpu, threads)), mem: known && fmt.bytes(c.mem_used),
      net: known && `↓${room(fmt.rate, c.net_rx)} ↑${room(fmt.rate, c.net_tx)}`, blk: known && `R ${room(fmt.rate, c.blk_r)} W ${room(fmt.rate, c.blk_w)}`,
      pids: known && c.pids ? String(c.pids) : '' };
    for (const [k, ch] of Object.entries(charts)) setText(ch.now, range === 'live' && now[k] ? now[k] : '');

    // Keeps filling while a history range is shown (no jump back on Live).
    if (d.sample) { pushLive(d.sample.ts, c); if (range === 'live') refreshCharts(); }
  }

  render(detail);
  setRange('live');
  recolor = () => { rebuildCharts(charts); refreshCharts(); };
  const close = openStream(id, { host: render, gone: () => go('/docker') },
    async () => { await seedLive(); if (range === 'live') refreshCharts(); });
  teardown = () => { close(); cleanups.forEach(fn => fn()); document.title = 'Monitoring'; };
}

// ------------------------------------------------------------- dashboards --
// Custom dashboards: pages of widgets the user lays out. A widget is a big
// current value (tile) or a chart (line) of one metric for one or more hosts
// or containers. The server only stores the layout; the data comes from the
// usual live stream, /recent and /history.

const DASH_SIZES = [[2, t('작게 (1/3)')], [3, t('중간 (1/2)')], [4, t('크게 (2/3)')], [6, t('전체 너비')]];
const DASH_MAX_TARGETS = 8; // the overlay palette has 8 colours (--s1 … --s8)
// Each metric: label, value format, chart floor ([min, max] or the smallest
// top of an auto scale), and for containers the format of its own unit.
const DASH_METRICS = {
  cpu: { label: 'CPU', fmt: fmt.pct, axis: pctAxis, range: [0, 100], ctrRange: 5 },
  mem: { label: t('메모리'), fmt: fmt.pct, axis: pctAxis, range: [0, 100], ctrFmt: fmt.bytes, ctrRange: 1 << 20 },
  temp: { label: t('CPU 온도'), fmt: fmt.temp, axis: fmt.temp, range: 50 },
  power: { label: t('전력'), fmt: fmt.watts, axis: fmt.watts, range: 5 },
  net_rx: { label: t('네트워크 수신'), fmt: fmt.rate, axis: fmt.rate, range: 10240 },
  net_tx: { label: t('네트워크 송신'), fmt: fmt.rate, axis: fmt.rate, range: 10240 },
  disk_r: { label: t('디스크 읽기'), fmt: fmt.rate, axis: fmt.rate, range: 10240 },
  disk_w: { label: t('디스크 쓰기'), fmt: fmt.rate, axis: fmt.rate, range: 10240 },
  blk_r: { label: t('디스크 읽기'), fmt: fmt.rate, axis: fmt.rate, range: 10240 },
  blk_w: { label: t('디스크 쓰기'), fmt: fmt.rate, axis: fmt.rate, range: 10240 },
};
const HOST_METRICS = ['cpu', 'mem', 'temp', 'power', 'net_rx', 'net_tx', 'disk_r', 'disk_w'];
const CTR_METRICS = ['cpu', 'mem', 'net_rx', 'net_tx', 'blk_r', 'blk_w'];
const DASH_COLS = ['cpu', 'mem', 'temp', 'power', 'net_rx', 'net_tx', 'disk_r', 'disk_w', 'blk_r', 'blk_w'];

// Columns of the six-column grid a widget takes: fewer fit side by side in a
// narrow window.
const dashPhone = matchMedia('(max-width: 720px)'), dashTablet = matchMedia('(max-width: 1000px)');
const dashCols = size => dashPhone.matches ? 6 : dashTablet.matches ? (size > 3 ? 6 : 3) : size;

// placeWidgets puts widgets, in their order, into rows of six columns. A
// chart is about twice as tall as a number, so beside a chart the numbers go
// on in a second line, from the left, before the next row begins. Two numbers
// ahead of a chart stack as well if the three then fill the row exactly. Rows
// of "number, its chart" stay such rows: a number that fills a row with the
// chart after it begins that row instead of going under the number above.
// items: [{ chart, cols }]. Returns the grid lines: [{ row, rows, col, cols }].
function placeWidgets(items) {
  const out = [];
  let first = 1; // grid row of the current row's upper line
  let row = [], end = 0, low = -1; // its widgets; the next free column of the upper line, and of the lower one (-1: not used)
  const put = (it, col, line) => { const p = { ...it, row: first + line, rows: 1, col: col + 1 }; row.push(p); out.push(p); };
  const close = () => {
    if (low >= 0) for (const p of row) if (p.chart) p.rows = 2;
    first += low >= 0 ? 2 : 1;
    row = []; end = 0; low = -1;
  };
  // The first gap of the lower line that is wide enough, or -1. Charts reach down into it.
  const gap = cols => {
    if (!row.some(p => p.chart)) return -1;
    for (let c = Math.max(low, 0); c + cols <= 6; c++) if (!row.some(p => p.chart && p.col - 1 < c + cols && c < p.col - 1 + p.cols)) return c;
    return -1;
  };
  for (const [i, it] of items.entries()) {
    if (it.chart && end < 6 && end + it.cols > 6 && row.length === 2 && !row.some(p => p.chart) && Math.max(row[0].cols, row[1].cols) + it.cols === 6) {
      row[1].col = 1; row[1].row = first + 1;
      low = row[1].cols; end = 6 - it.cols;
    }
    const next = items[i + 1], pair = next?.chart && row.length && !row[0].chart && it.cols + next.cols === 6;
    const under = it.chart || pair || end + it.cols <= 6 ? -1 : gap(it.cols);
    if (under >= 0) { put(it, under, 1); low = under + it.cols; end = 6; continue; } // the upper line is closed: reading order
    if (end + it.cols > 6) close();
    put(it, end, 0);
    end += it.cols;
  }
  close();
  return out;
}

const tKey = x => x.ctr ? `${x.host}\u0000${x.ctr}` : x.host;
const metricFmt = (m, ctr) => (ctr && DASH_METRICS[m].ctrFmt) || DASH_METRICS[m].fmt;
const newWidgetID = () => Math.random().toString(36).slice(2, 10) || 'w';

async function pageDashboards() {
  const gen = renderGen;
  let list;
  try { list = await api('GET', '/api/dashboards'); }
  catch (e) { if (!stale(gen)) $app.append(h('div', { class: 'empty', text: e.message })); return; }
  if (stale(gen)) return;
  const create = () => askText(t('새 대시보드'), t('이름'), t('새 대시보드'), t('만들기'),
    async name => { const d = await api('POST', '/api/dashboards', { name }); if (!stale(gen)) go(`/dashboards/${d.id}?edit=1`); });
  $app.append(h('div', { class: 'page-head' }, h('h1', { text: t('대시보드') }), h('span', { class: 'spacer' }),
    h('button', { class: 'btn primary', text: t('새 대시보드'), onclick: create })));
  if (!list.length) {
    $app.append(h('div', { class: 'empty' }, h('b', { text: t('대시보드가 없습니다') }),
      t('"새 대시보드"를 만들고, 보고 싶은 호스트·컨테이너의 지표를 숫자나 그래프로 골라 배치하세요.')));
    return;
  }
  $app.append(h('div', { class: 'grid' }, list.map(d => h('a', { class: 'card dash-link', href: `/dashboards/${d.id}`, 'data-link': true },
    h('div', { class: 'card-head' }, h('span', { class: 'name', text: d.name })),
    h('div', { class: 'sub', text: t('위젯 {n}개', { n: d.widgets.length }) })))));
}

async function pageDashboard(id) {
  const gen = renderGen;
  let list, hosts;
  try { [list, hosts] = await Promise.all([api('GET', '/api/dashboards'), api('GET', '/api/hosts')]); }
  catch (e) { if (!stale(gen)) $app.append(h('div', { class: 'empty', text: e.message })); return; }
  if (stale(gen)) return;
  let dash = list.find(d => d.id === id);
  if (!dash) { $app.append(h('div', { class: 'empty', text: t('대시보드가 없습니다') })); return; }
  let editing = new URLSearchParams(location.search).get('edit') === '1';
  if (editing) history.replaceState(null, '', `/dashboards/${id}`);

  const hostsById = new Map(hosts.map(x => [x.id, x]));
  let dockerById = new Map();
  const cleanups = []; // charts of the current layout
  const widgetsUI = []; // { w, update(), live: bool }

  // ---- header
  const title = h('h1', { text: dash.name });
  const editBtn = h('button', { class: 'btn', onclick: () => { editing = !editing; build(); } });
  const addBtn = h('button', { class: 'btn primary', text: t('위젯 추가'), onclick: () => openWidgetModal(null) });
  const renameBtn = h('button', { class: 'btn', text: t('이름 변경'), onclick: rename });
  const delBtn = h('button', { class: 'btn danger', text: t('삭제'), onclick: remove });
  $app.append(h('div', { class: 'crumbs' }, h('a', { href: '/dashboards', 'data-link': true, text: t('← 대시보드') })),
    h('div', { class: 'page-head' }, title, h('span', { class: 'spacer' }), addBtn, renameBtn, delBtn, editBtn));
  const empty = h('div', { class: 'empty', hidden: true });
  const grid = h('div', { class: 'dash-grid' });
  $app.append(empty, grid);
  document.title = `${dash.name} · Monitoring`;

  async function save(next) { dash = await api('PUT', `/api/dashboards/${id}`, next); }
  function rename() {
    askText(t('이름 변경'), t('새 이름'), dash.name, t('저장'), async name => {
      await save({ name, widgets: dash.widgets });
      if (stale(gen)) return;
      setText(title, dash.name);
      document.title = `${dash.name} · Monitoring`;
    });
  }
  function remove() {
    ask(t('대시보드 "{name}"를 삭제할까요?', { name: dash.name }), t('삭제'),
      async () => { await api('DELETE', `/api/dashboards/${id}`); if (!stale(gen)) go('/dashboards'); }, true);
  }
  async function setWidgets(ws) {
    await save({ name: dash.name, widgets: ws });
    if (!stale(gen)) build(); // on another page it would start charts that nobody stops
  }
  async function move(i, by) {
    const ws = [...dash.widgets], j = i + by;
    if (j < 0 || j >= ws.length) return;
    [ws[i], ws[j]] = [ws[j], ws[i]];
    try { await setWidgets(ws); } catch (e) { notice(e.message); return; }
    // The cells are new: the focus goes to the same arrow of the moved widget.
    if (stale(gen) || !editing || document.activeElement !== document.body) return;
    const [prev, next] = grid.children[j].querySelectorAll('.dash-tools button');
    (by < 0 && !prev.disabled || next.disabled ? prev : next).focus({ preventScroll: true });
  }

  // ---- data: live buffers per target, filled from /recent and the stream
  const bufs = new Map(); // tKey -> { ts: [...], cpu: [...], ... }
  const newBuf = () => Object.fromEntries([['ts', []], ...DASH_COLS.map(k => [k, []])]);
  const lastTS = new Map();
  // While a target's history is loading, stream rows wait in pending so
  // the (older) history is not rejected as out of order. (Not a field of
  // the buffer: liveGap and trimWindow touch every field.)
  const pending = new Map(); // tKey -> [[tsMs, row], ...]
  function pushRow(key, tsMs, row, fromStream) {
    const b = bufs.get(key);
    if (!b) return;
    if (fromStream && pending.has(key)) { pending.get(key).push([tsMs, row]); return; }
    if (tsMs <= (lastTS.get(key) || 0)) return;
    const sec = Math.round(tsMs / 1000);
    if (b.ts.length && sec <= b.ts[b.ts.length - 1]) return;
    lastTS.set(key, tsMs);
    liveGap(b, sec);
    b.ts.push(sec);
    for (const k of DASH_COLS) b[k].push(row[k] ?? null);
    trimWindow(b, sec);
  }
  const hostRow = (x, s) => ({
    cpu: s.cpu, mem: memPct(s.mem, x?.mem_total), temp: s.temp, power: s.power,
    net_rx: s.net_rx, net_tx: s.net_tx, disk_r: s.disk_r, disk_w: s.disk_w,
  });
  const ctrRow = (c, threads) => c && c.state === 'running' && !c.partial ? {
    cpu: cpuShare(c.cpu, threads), mem: c.mem_used, net_rx: c.net_rx, net_tx: c.net_tx, blk_r: c.blk_r, blk_w: c.blk_w,
  } : {};
  async function seedTarget(x) {
    const key = tKey(x);
    try {
      if (!x.ctr) {
        const r = await api('GET', `/api/hosts/${x.host}/recent`);
        const hx = hostsById.get(x.host);
        r?.ts?.forEach((ts, i) => pushRow(key, ts, hostRow(hx, { cpu: r.cpu[i], mem: r.mem[i], temp: r.temp?.[i], power: r.power?.[i],
          net_rx: r.net_rx?.[i], net_tx: r.net_tx?.[i], disk_r: r.disk_r?.[i], disk_w: r.disk_w?.[i] })));
      } else {
        const r = await api('GET', `/api/hosts/${x.host}/recent?container=${encodeURIComponent(x.ctr)}`);
        const v = r?.containers?.[x.ctr], th = hostsById.get(x.host)?.threads;
        r?.ts?.forEach((ts, i) => pushRow(key, ts, v && v.cpu[i] != null ? ctrRow({ state: 'running', cpu: v.cpu[i], mem_used: v.mem?.[i],
          net_rx: v.net_rx?.[i], net_tx: v.net_tx?.[i], blk_r: v.blk_r?.[i], blk_w: v.blk_w?.[i] }, th) : {}));
      }
    } catch (_) { /* fills from the stream */ }
  }
  function liveTargets() {
    const m = new Map();
    for (const w of dash.widgets) if (w.type === 'line' && w.range === 'live') for (const x of w.targets) m.set(tKey(x), x);
    return [...m.values()];
  }
  async function seedAll() {
    const want = liveTargets().filter(x => !bufs.has(tKey(x)));
    await Promise.all(want.map(async x => {
      const key = tKey(x), b = newBuf(), waiting = [];
      bufs.set(key, b);
      pending.set(key, waiting);
      await seedTarget(x);
      if (bufs.get(key) !== b) return; // reseeded meanwhile: that run finishes it
      pending.delete(key);
      for (const [ts, row] of waiting) pushRow(key, ts, row);
    }));
  }

  // currentValue is the newest reading of a metric for a target, or null.
  function currentValue(m, x) {
    const hx = hostsById.get(x.host);
    if (!hx?.online) return null;
    if (!x.ctr) return hostRow(hx, { ...hx, mem: hx.mem_used })[m] ?? null;
    const c = dockerById.get(x.host)?.containers?.find(c => c.name === x.ctr);
    return ctrRow(c, hx.threads)[m] ?? null;
  }
  const targetName = x => {
    const hn = hostsById.get(x.host)?.name || tServer(DELETED_HOST);
    return x.ctr ? `${x.ctr} · ${hn}` : hn;
  };
  const autoTitle = w => w.title || (w.targets.length === 1 ? `${targetName(w.targets[0])} · ${DASH_METRICS[w.metric].label}` : DASH_METRICS[w.metric].label);

  // ---- widgets
  // memoryOf is what a target uses and how much it may use: a container up to
  // its limit, or like the host all there is.
  function memoryOf(x) {
    const hx = hostsById.get(x.host);
    if (!x.ctr) return { used: hx.mem_used, total: hx.mem_total };
    const d = dockerById.get(x.host), c = d.containers.find(c => c.name === x.ctr);
    const all = d.mem_total || hx.mem_total;
    return { used: c.mem_used, total: c.mem_limit && c.mem_limit < all ? c.mem_limit : all };
  }

  function tileWidget(w) {
    const x = w.targets[0];
    const main = h('span'), of = h('small', { hidden: true });
    const k = h('div', { class: 'k' }), v = h('div', { class: 'v num' }, main, of), sub = h('div', { class: 'sub' });
    const box = h('div', { class: 'dash-tile' }, k, v, sub);
    const f = metricFmt(w.metric, !!x.ctr);
    return {
      el: box,
      update() {
        setText(k, autoTitle(w));
        const val = currentValue(w.metric, x), hx = hostsById.get(x.host);
        // Memory: how much of how much. A percentage alone does not say the size.
        const m = w.metric === 'mem' && val != null ? memoryOf(x) : null;
        setText(main, m ? fmt.bytes(m.used) : f(val));
        main.classList.toggle('used', !!m);
        showEl(of, !!m?.total);
        if (m?.total) setText(of, ` / ${fmt.bytes(m.total)}`);
        setText(sub, !hx ? tServer(DELETED_HOST) : !hx.online ? t('오프라인 · {ago}', { ago: fmt.ago(hx.last_seen) })
          : [m?.total && fmt.pct(memPct(m.used, m.total)).padEnd(4), w.title && targetName(x)].filter(Boolean).join(' · '));
        const lv = w.metric === 'cpu' || (w.metric === 'mem' && !x.ctr) ? level(val) : w.metric === 'temp' && val != null ? (val >= 85 ? 'crit' : val >= 75 ? 'warn' : '') : '';
        box.classList.toggle('warn', lv === 'warn');
        box.classList.toggle('crit', lv === 'crit');
      },
    };
  }

  function lineWidget(w) {
    const ctr = !!w.targets[0].ctr, def = DASH_METRICS[w.metric];
    const many = w.targets.length > 1;
    // Containers of one host: the host name in every legend entry says nothing.
    const oneHost = ctr && many && w.targets.every(x => x.host === w.targets[0].host);
    const series = w.targets.map((x, i) => ({ label: oneHost ? x.ctr : targetName(x), color: many ? color(`--s${i + 1}`) : undefined, fill: !many }));
    const yFmt = metricFmt(w.metric, ctr);
    const box = h('div', { class: 'chart' });
    const now = h('span', { class: 'now' });
    // A title of the user's own does not say what the line is.
    const of = !many && w.title ? targetName(w.targets[0]) : '';
    const head = h('h3', {}, h('span', { class: 'ttl', text: autoTitle(w), title: [autoTitle(w), of].filter(Boolean).join(' · ') }),
      of ? h('span', { class: 'of', text: of }) : null,
      w.range !== 'live' ? h('span', { class: 'range-tag', text: RANGES.find(r => r[0] === w.range)?.[1] || w.range }) : null, now);
    const el = h('div', { class: 'chart-box' }, head, box);
    const c = makeChart(box, series, ctr ? (def.ctrFmt ? fmt.bytes : def.axis) : def.axis, ctr ? def.ctrRange ?? def.range : def.range);
    cleanups.push(() => c.destroy());
    let timer = null, seq = 0;
    async function load() {
      const my = ++seq;
      const keys = [w.metric];
      const tables = await Promise.all(w.targets.map(async x => {
        try {
          const q = x.ctr ? `&container=${encodeURIComponent(x.ctr)}` : '';
          const d = histGaps(await api('GET', `/api/hosts/${x.host}/history?range=${w.range}${q}`), keys);
          let vals = d[w.metric] || [];
          if (x.ctr && w.metric === 'cpu') vals = vals.map(v => cpuShare(v, hostsById.get(x.host)?.threads));
          return [d.ts || [], vals];
        } catch (_) { return [[], []]; }
      }));
      if (my !== seq) return;
      c.set(joinTables(tables), w.range);
      timer = setTimeout(load, w.range === '1h' ? 30000 : 120000);
    }
    if (w.range !== 'live') { c.set([[], ...w.targets.map(() => [])]); load(); }
    cleanups.push(() => { seq++; clearTimeout(timer); });
    return {
      el,
      live: w.range === 'live',
      update() {
        if (w.range === 'live') {
          c.set(joinTables(w.targets.map(x => { const b = bufs.get(tKey(x)); return b ? [b.ts, b[w.metric]] : [[], []]; })));
        }
        setText(now, !many && w.range === 'live' ? room(yFmt, currentValue(w.metric, w.targets[0])) : '');
      },
    };
  }

  // build lays the widgets out again (after an edit); live buffers stay.
  function build() {
    cleanups.splice(0).forEach(fn => fn());
    widgetsUI.length = 0;
    editBtn.textContent = editing ? t('편집 완료') : t('편집');
    press(editBtn, editing);
    for (const b of [addBtn, renameBtn, delBtn]) showEl(b, editing);
    grid.classList.toggle('editing', editing);
    showEl(empty, !dash.widgets.length);
    empty.replaceChildren(h('b', { text: t('위젯이 없습니다') }),
      editing ? t('"위젯 추가"로 숫자나 그래프를 넣으세요.') : t('"편집"을 누른 뒤 "위젯 추가"로 숫자나 그래프를 넣으세요.'));
    grid.replaceChildren(...dash.widgets.map((w, i) => {
      const ui = w.type === 'tile' ? tileWidget(w) : lineWidget(w);
      widgetsUI.push(ui);
      const cell = h('div', { class: `dash-cell ${w.type}`, 'data-i': i }, ui.el);
      if (editing) {
        cell.draggable = true;
        cell.append(h('div', { class: 'dash-tools' },
          h('button', { class: 'btn small', type: 'button', text: '←', title: t('앞으로'), 'aria-label': t('앞으로'), disabled: i === 0, onclick: () => move(i, -1) }),
          h('button', { class: 'btn small', type: 'button', text: '→', title: t('뒤로'), 'aria-label': t('뒤로'), disabled: i === dash.widgets.length - 1, onclick: () => move(i, 1) }),
          h('button', { class: 'btn small', type: 'button', text: t('수정'), onclick: () => openWidgetModal(w) }),
          h('button', { class: 'btn small danger', type: 'button', text: t('삭제'), onclick: () =>
            ask(`${t('이 위젯을 삭제할까요?')}\n${autoTitle(w)}`, t('삭제'), () => setWidgets(dash.widgets.filter(x => x.id !== w.id)), true) })));
      }
      return cell;
    }));
    arrange();
    seedAll().then(() => { if (!stale(gen)) updateAll(); });
    reconnect();
    updateAll();
  }
  function updateAll() { for (const ui of widgetsUI) ui.update(); }
  // arrange gives every cell its place, again when the window crosses a width
  // at which widgets take more or fewer columns.
  function arrange() {
    const places = placeWidgets(dash.widgets.map(w => ({ chart: w.type === 'line', cols: dashCols(w.size) })));
    const tall = new Set(places.filter(p => p.rows === 2).map(p => p.row)); // rows with a second line
    places.forEach((p, i) => {
      const cell = grid.children[i];
      cell.style.gridArea = `${p.row} / ${p.col} / span ${p.rows} / span ${p.cols}`;
      cell.classList.toggle('stacked', !p.chart && (tall.has(p.row) || tall.has(p.row - 1)));
    });
  }
  for (const m of [dashPhone, dashTablet]) m.addEventListener?.('change', arrange);

  // Drag to reorder (edit mode); the arrow buttons do the same by keyboard.
  let dragFrom = null;
  grid.addEventListener('dragstart', e => { const c = e.target.closest?.('.dash-cell'); if (c) { dragFrom = +c.dataset.i; c.classList.add('dragging'); } });
  grid.addEventListener('dragend', e => { dragFrom = null; e.target.closest?.('.dash-cell')?.classList.remove('dragging'); });
  grid.addEventListener('dragover', e => { if (dragFrom != null) e.preventDefault(); });
  grid.addEventListener('drop', e => {
    e.preventDefault();
    const c = e.target.closest('.dash-cell');
    const from = dragFrom; dragFrom = null;
    if (!c || from == null || +c.dataset.i === from) return;
    const ws = [...dash.widgets];
    const [w] = ws.splice(from, 1);
    ws.splice(+c.dataset.i, 0, w);
    setWidgets(ws).catch(e => notice(e.message));
  });

  // ---- stream: the overview always, the Docker view only for containers
  let close = null, withDocker = null;
  function reconnect() {
    const need = dash.widgets.some(w => w.targets.some(x => x.ctr));
    if (close && need === withDocker) return;
    close?.();
    withDocker = need;
    close = openStream(null, {
      overview(list) {
        for (const x of list) {
          hostsById.set(x.id, x);
          const key = x.id;
          if (bufs.has(key) && x.online && x.ts) pushRow(key, x.ts, hostRow(x, { ...x, mem: x.mem_used }), true);
        }
        updateAll();
      },
      ...(need ? {
        docker(list) {
          dockerById = new Map(list.map(d => [d.id, d]));
          for (const d of list) {
            if (!d.online || !d.ts) continue;
            for (const c of d.containers || []) {
              const key = tKey({ host: d.id, ctr: c.name });
              if (bufs.has(key)) pushRow(key, d.ts, ctrRow(c, d.threads), true);
            }
          }
          updateAll();
        },
      } : {}),
    }, async () => { lastTS.clear(); bufs.clear(); pending.clear(); await seedAll(); updateAll(); });
  }

  // ---- widget editor
  async function openWidgetModal(old) { // null: a new widget
    const agents = [...hostsById.values()].sort((a, b) => a.name.localeCompare(b.name) || (a.id < b.id ? -1 : 1));
    // Containers: the names each Docker host reports now, plus the ones
    // this widget already uses (a stopped container stays pickable).
    const ctrs = [];
    await Promise.all(agents.filter(x => x.docker_on).map(async x => {
      try { (await api('GET', `/api/hosts/${x.id}`)).sample?.containers?.forEach(c => ctrs.push({ host: x.id, ctr: c.name, run: c.state === 'running' })); }
      catch (_) { /* host gone meanwhile */ }
    }));
    if (stale(gen) || modalEl) return;
    for (const x of old?.targets || []) if (x.ctr && !ctrs.some(y => tKey(y) === tKey(x))) ctrs.push(x);
    ctrs.sort((a, b) => a.ctr.localeCompare(b.ctr) || targetName(a).localeCompare(targetName(b)));

    let type = old?.type || 'line', kind = old?.targets[0]?.ctr ? 'ctr' : 'host';
    const picked = new Set((old?.targets || []).filter(x => x.ctr || hostsById.has(x.host)).map(tKey)); // a deleted host is not in the list
    const choices = () => kind === 'ctr' ? ctrs : agents.map(x => ({ host: x.id }));
    const titleIn = h('input', { type: 'text', maxlength: 64, value: old?.title || '', placeholder: t('비우면 자동') });
    const select = items => h('select', { class: 'field-select' }, items.map(([k, label]) => h('option', { value: k, text: label })));
    const metricSel = select([]), rangeSel = select(RANGES), sizeSel = select(DASH_SIZES);
    rangeSel.value = old?.range || 'live';
    sizeSel.value = String(old?.size || 3);
    const typeRow = segmented(t('형태'), [['line', t('그래프')], ['tile', t('숫자')]], () => type, k => { type = k; draw(); });
    const kindRow = segmented(t('대상'), [['host', t('호스트')], ['ctr', t('컨테이너'), !ctrs.length]], () => kind,
      k => { if (k !== kind) picked.clear(); kind = k; draw(); });
    const targetBox = h('div', { class: 'dash-targets', role: 'group', 'aria-label': t('대상') });
    const countHint = h('div', { class: 'field-hint' });
    const stackHint = h('div', { class: 'field-hint', text: t('그래프 옆의 숫자 위젯은 윗줄이 차면 아랫줄에 이어서 놓입니다.') });
    const actions = dialogActions(t('저장')), err = actions.firstChild;
    const field = (label, el, cls) => h('div', { class: cls }, labelFor(el, label), el);
    const rangeField = field(t('기간'), rangeSel);

    function count() {
      err.textContent = ''; // about the choice before this one
      setText(countHint, type === 'line' ? t('{n}개 선택 (최대 {max}개, 둘 이상이면 한 그래프에 겹쳐 그립니다)', { n: picked.size, max: DASH_MAX_TARGETS }) : '');
      countHint.classList.toggle('crit', type === 'line' && picked.size > DASH_MAX_TARGETS);
    }
    // draw follows the type and the kind of target. Ticking a target only
    // counts: a rebuilt list would drop the keyboard focus and the scroll position.
    function draw() {
      const keys = kind === 'ctr' ? CTR_METRICS : HOST_METRICS;
      const cur = [metricSel.value, old?.metric, keys[0]].find(k => keys.includes(k));
      metricSel.replaceChildren(...keys.map(k => h('option', { value: k, text: DASH_METRICS[k].label })));
      metricSel.value = cur;
      showEl(rangeField, type === 'line');
      showEl(countHint, type === 'line');
      showEl(stackHint, type === 'tile');
      if (type === 'tile' && picked.size > 1) { const first = [...picked][0]; picked.clear(); picked.add(first); }
      targetBox.replaceChildren(...choices().map(x => {
        const key = tKey(x);
        const input = h('input', { type: type === 'tile' ? 'radio' : 'checkbox', name: 'dash-target', checked: picked.has(key),
          onchange: () => {
            if (type === 'tile') picked.clear();
            if (input.checked) picked.add(key); else picked.delete(key);
            count();
          } });
        const st = !hostsById.get(x.host)?.online ? '' : x.ctr && !x.run ? 'idle' : 'on';
        return h('label', { class: 'dash-target' }, input, h('span', { class: `status ${st}` }), h('span', { text: targetName(x) }));
      }));
      if (!targetBox.children.length) targetBox.append(h('div', { class: 'muted', text: t('고를 수 있는 대상이 없습니다') }));
      count();
    }
    draw();

    const form = h('form', {
      class: 'modal',
      onsubmit(e) {
        e.preventDefault();
        const targets = choices().filter(x => picked.has(tKey(x))).map(x => x.ctr ? { host: x.host, ctr: x.ctr } : { host: x.host });
        if (!targets.length) { err.textContent = t('대상을 하나 이상 고르세요'); return; }
        if (type === 'line' && targets.length > DASH_MAX_TARGETS) { err.textContent = t('한 그래프의 대상은 최대 {n}개입니다', { n: DASH_MAX_TARGETS }); return; }
        const w = { id: old?.id || newWidgetID(), type, title: titleIn.value.trim(), metric: metricSel.value,
          range: type === 'line' ? rangeSel.value : '', size: +sizeSel.value, targets };
        submitDialog(form, () => setWidgets(old ? dash.widgets.map(x => x.id === old.id ? w : x) : [...dash.widgets, w]));
      },
    },
      h('h1', { text: old ? t('위젯 수정') : t('위젯 추가') }),
      typeRow.el, kindRow.el, targetBox, countHint,
      h('div', { class: 'fields' },
        field(t('지표'), metricSel), rangeField, field(t('크기'), sizeSel), field(t('제목 (선택)'), titleIn, 'title-field')),
      stackHint, actions);
    showModal(form);
  }

  build();
  recolor = build;
  teardown = () => {
    close?.(); cleanups.splice(0).forEach(fn => fn()); document.title = 'Monitoring';
    for (const m of [dashPhone, dashTablet]) m.removeEventListener?.('change', arrange);
  };
}

// joinTables aligns [ts, values] tables of several targets on one time
// axis for uPlot: a target without a point at a time gets undefined there
// (skipped, the line goes on). Its own nulls are gaps, and take the times of
// the other targets around them too (2): otherwise the line crosses the gap.
function joinTables(tables) {
  if (tables.length === 1) return [tables[0][0], tables[0][1]];
  return uPlot.join(tables, tables.map(() => [2, 2]));
}

// ----------------------------------------------------------------- alerts --

function renderAlertList(box, msgs) {
  msgs = (msgs || []).map(tServer);
  showEl(box, msgs.length > 0);
  const key = msgs.join('\n');
  if (box.dataset.key === key) return;
  box.dataset.key = key;
  box.replaceChildren(...msgs.map(m => h('div', { text: m })));
}

const DELETED_HOST = '(삭제된 호스트)'; // the server's name for a host that no longer exists
const ALERT_KIND = { cpu: 'CPU', mem: t('메모리'), temp: t('온도'), disk: t('디스크'), smart: t('디스크 상태'), volume: t('볼륨 상태'), offline: t('오프라인'), container: t('컨테이너') };
const dateTime = ts => legendTime(ts);

function pageAlerts() {
  const openBody = h('tbody'), recentBody = h('tbody');
  const openEmpty = h('p', { class: 'ok', text: t('✓ 현재 발생 중인 알림이 없습니다.') });
  const recentEmpty = h('p', { class: 'muted', text: t('아직 기록이 없습니다.') });
  // Open alerts' "elapsed" cells, refreshed on every stream tick.
  let elapsed = [];
  const since = a => fmt.dur(Date.now() / 1000 - a.started_at);
  const row = (a, open) => {
    const el = open ? h('td', { class: 'num', text: since(a) }) : null;
    if (el) elapsed.push([el, a]);
    // A deleted host has no page to link to.
    const gone = !a.host || a.host === DELETED_HOST;
    return h('tr', {},
      h('td', {}, gone ? tServer(a.host || DELETED_HOST) : h('a', { href: `/hosts/${a.host_id}`, 'data-link': true, text: a.host })),
      h('td', {}, h('span', { class: `kind ${a.kind}`, text: ALERT_KIND[a.kind] || a.kind })),
      h('td', { text: tServer(a.message) }),
      h('td', { class: 'num', text: dateTime(a.started_at) }),
      el || h('td', { class: 'num', text: a.ended_at ? `${fmt.dur(a.ended_at - a.started_at)}` : t('진행 중') }));
  };
  const head = (...cols) => h('thead', {}, h('tr', {}, cols.map(c => h('th', { text: c }))));

  const openTable = tbl(head(t('호스트'), t('종류'), t('내용'), t('시작'), t('경과')), openBody);
  const recentTable = tbl(head(t('호스트'), t('종류'), t('내용'), t('시작'), t('지속')), recentBody);
  openTable.classList.add('alert-table'); recentTable.classList.add('alert-table');
  async function load() {
    try {
      const d = await api('GET', '/api/alerts');
      openEmpty.hidden = d.open.length > 0;
      openTable.hidden = d.open.length === 0;
      recentEmpty.hidden = d.recent.length > 0;
      recentTable.hidden = d.recent.length === 0;
      elapsed = [];
      openBody.replaceChildren(...d.open.map(a => row(a, true)));
      recentBody.replaceChildren(...d.recent.map(a => row(a, false)));
    } catch (_) { /* keep last view */ }
  }

  // ---- rules form
  // required: an empty field would be sent as 0, which silently turns that rule off.
  const num = (min, max) => h('input', { type: 'number', min, max, step: 1, required: true });
  const f = { cpu: num(0, 100), mem: num(0, 100), disk: num(0, 100), temp: num(0, 150), for_sec: num(0, 86400), offline_sec: num(0, 86400) };
  const ctr = h('input', { type: 'checkbox' });
  const hook = h('input', { type: 'url', placeholder: t('https://discord.com/api/webhooks/… (비우면 대시보드에만 표시)'), class: 'wide' });
  const msg = h('span', { class: 'muted' });
  const fill = r => {
    f.cpu.value = r.cpu; f.mem.value = r.mem; f.disk.value = r.disk; f.temp.value = r.temp;
    f.for_sec.value = r.for_sec; f.offline_sec.value = r.offline_sec;
    ctr.checked = r.container; hook.value = r.webhook || '';
  };
  const collect = () => ({
    cpu: +f.cpu.value, mem: +f.mem.value, disk: +f.disk.value, temp: +f.temp.value,
    for_sec: +f.for_sec.value, offline_sec: +f.offline_sec.value,
    container: ctr.checked, webhook: hook.value.trim(),
  });
  const say = (text, bad) => { msg.className = bad ? 'error' : 'muted'; msg.textContent = text; };
  const field = (label, input) => h('div', {}, labelFor(input, label), input);

  $app.append(
    h('div', { class: 'page-head' }, h('h1', { text: t('알림') })),
    h('div', { class: 'panel' }, h('h2', { text: t('발생 중') }), openEmpty, openTable),
    h('form', {
      class: 'panel',
      async onsubmit(e) {
        e.preventDefault();
        try { fill(await api('PUT', '/api/alert-rules', collect())); say(t('저장했습니다.')); }
        catch (ex) { say(ex.message, true); }
      },
    },
      h('h2', { text: t('규칙') }),
      h('p', { class: 'hint', text: t('0을 넣으면 그 항목은 끕니다. CPU·메모리·온도는 지속 시간 동안 계속 넘을 때만 알립니다. 잠깐 한 번 기준 아래로 내려간 것으로는 시간을 다시 재지 않습니다.') }),
      h('div', { class: 'rules' },
        field(t('CPU 사용률 (%)'), f.cpu), field(t('메모리 사용률 (%)'), f.mem), field(t('디스크 사용률 (%)'), f.disk),
        field(t('CPU 온도 (℃)'), f.temp), field(t('지속 시간 (초)'), f.for_sec), field(t('오프라인 판정 (초)'), f.offline_sec)),
      h('label', { class: 'check' }, ctr, t('실행 중이던 컨테이너가 멈추면 알림')),
      labelFor(hook, t('웹훅 (Discord, Slack, 또는 JSON을 받는 주소)')), hook,
      h('div', { class: 'row-actions' },
        h('button', { class: 'btn primary', type: 'submit', text: t('저장') }),
        h('button', {
          class: 'btn', type: 'button', text: t('웹훅 테스트'),
          async onclick() {
            say(t('보내는 중…'));
            try { await api('POST', '/api/alert-rules/test', { webhook: hook.value.trim() }); say(t('테스트 메시지를 보냈습니다.')); }
            catch (ex) { say(ex.message, true); }
          },
        }),
        msg)),
    h('div', { class: 'panel' }, h('h2', { text: t('최근 기록') }), recentEmpty, recentTable),
  );
  api('GET', '/api/alert-rules').then(fill).catch(e => say(e.message, true));
  load();
  let lastKey = '';
  teardown = openStream(null, {
    overview(hosts) {
      const key = hosts.map(x => (x.alerts || []).join('|')).join('#');
      if (key !== lastKey) { lastKey = key; load(); }
      for (const [el, a] of elapsed) setText(el, since(a));
    },
  }, load);
}

// --------------------------------------------------------------- settings --

function pageSettings() {
  const pw = (ac, ph) => h('input', { type: 'password', autocomplete: ac, placeholder: ph, required: true });
  const cur = pw('current-password', t('지금 쓰는 비밀번호'));
  const nw = pw('new-password', t('10자 이상'));
  const nw2 = pw('new-password', t('한 번 더 입력'));
  const hint = h('div', { class: 'field-hint' });
  const msg = h('div', { class: 'form-msg' });
  const btn = h('button', { class: 'btn primary', type: 'submit', text: t('비밀번호 변경'), disabled: true });
  const say = (text, ok) => { msg.className = `form-msg ${ok ? 'ok' : 'crit'}`; msg.textContent = text; };

  // Live checks so the button only works once the input makes sense.
  function check() {
    const problems = [];
    if (nw.value && [...nw.value].length < 10) problems.push(t('새 비밀번호는 10자 이상이어야 합니다'));
    else if (nw.value && nw.value === cur.value) problems.push(t('지금 비밀번호와 같습니다'));
    if (nw2.value && nw.value !== nw2.value) problems.push(t('확인 입력이 다릅니다'));
    hint.textContent = problems.join(' · ');
    hint.classList.toggle('crit', problems.length > 0);
    btn.disabled = !cur.value || !nw.value || !nw2.value || problems.length > 0;
  }
  for (const el of [cur, nw, nw2]) el.addEventListener('input', () => { msg.textContent = ''; check(); });

  const form = h('form', {
    class: 'panel settings-form',
    async onsubmit(e) {
      e.preventDefault();
      if (btn.disabled) return;
      btn.disabled = true;
      btn.textContent = t('변경 중…');
      try {
        await api('POST', '/api/auth/password', { current: cur.value, new: nw.value });
        cur.value = nw.value = nw2.value = '';
        hint.textContent = '';
        say(t('✓ 변경했습니다. 다른 기기의 로그인은 모두 종료됐습니다.'), true);
      } catch (ex) { say(ex.message, false); }
      finally { btn.textContent = t('비밀번호 변경'); check(); }
    },
  },
    h('h2', { text: t('비밀번호 변경') }),
    h('div', { class: 'field' }, labelFor(cur, t('현재 비밀번호')), cur),
    h('div', { class: 'field' }, labelFor(nw, t('새 비밀번호')), nw),
    h('div', { class: 'field' }, labelFor(nw2, t('새 비밀번호 확인')), nw2),
    hint,
    h('div', { class: 'row-actions' }, btn),
    msg);

  $app.append(
    h('div', { class: 'page-head' }, h('h1', { text: t('설정') })),
    h('div', { class: 'settings' },
      h('div', { class: 'stack' }, h('div', { class: 'panel' },
        h('h2', { text: t('계정') }),
        h('div', { class: 'account' },
          h('div', { class: 'avatar', text: (me || '?').slice(0, 1).toUpperCase() }),
          h('div', {}, h('div', { class: 'who', text: me }), h('div', { class: 'muted', text: t('관리자') }))),
        h('button', {
          class: 'btn', text: t('로그아웃'),
          async onclick() {
            try { await api('POST', '/api/auth/logout'); } catch (_) { /* session ends anyway */ }
            go('/login');
          },
        })),
        displayPanel()),
      form,
      agentTLSPanel()));
}

// displayPanel: language and theme, kept in this browser only.
function displayPanel() {
  const theme = segmented(t('테마'), THEMES.map(k => [k, THEME_LABEL[k]]), () => themePref, k => { setTheme(k); syncPrefs(); });
  prefWidgets.push(theme.draw);
  return h('div', { class: 'panel display-panel' },
    h('h2', { text: t('화면') }),
    segmented(t('언어'), LANGS, () => LANG, setLang).el, theme.el,
    h('p', { class: 'hint', text: t('이 브라우저에만 저장됩니다.') }));
}

// agentTLSPanel: the agent port, its certificate pin, and changing it.
function agentTLSPanel() {
  const gen = renderGen;
  const box = h('div', { class: 'panel agent-tls' }, h('h2', { text: t('에이전트 통신') }),
    h('p', { class: 'muted', text: t('불러오는 중…') }));
  let timer = null, shown = '';
  const again = () => { clearTimeout(timer); timer = setTimeout(load, 5000); };
  const row = (k, ...v) => h('div', { class: 'kv' }, h('div', { class: 'k', text: k }), h('div', { class: 'v' }, ...v));

  async function load() {
    clearTimeout(timer);
    if (stale(gen)) return;
    let d;
    try { d = await api('GET', '/api/agent-tls'); }
    catch (e) {
      if (stale(gen)) return;
      shown = '';
      box.replaceChildren(h('h2', { text: t('에이전트 통신') }), h('div', { class: 'error', text: e.message }));
      again();
      return;
    }
    if (stale(gen)) return;
    if (d.next_pin) again(); // agents fetch the new pin one by one
    if (shown === JSON.stringify(d)) return; // a panel built anew drops the keyboard focus
    shown = JSON.stringify(d);
    // Whatever the answer is, the panel then shows how things stand.
    const act = (method, path, body) => api(method, path, body).finally(() => { load(); });
    // commit switches certificates. The server refuses (409) while agents
    // lack the new pin; switching anyway needs force, which is sent only
    // after the user has agreed to cut those agents off.
    const commit = force => act('POST', '/api/agent-tls/commit', { force }).catch(e => {
      if (e.status !== 409 || force || !e.data?.error || e.data.error === '준비한 새 인증서가 없습니다') throw e;
      if (!stale(gen)) ask(`${t('그래도 전환할까요?')}\n${e.message}`, t('전환'), () => commit(true), true);
    });
    const kids = [
      h('h2', { text: t('에이전트 통신') }),
      h('p', { class: 'muted', text: t('에이전트는 대시보드와 다른 수집 포트로, 이 서버가 만든 인증서로 암호화해 접속합니다. 에이전트는 설치할 때 받은 인증서 지문만 믿고, 요청마다 호스트 비밀키로 서명합니다(키 자체는 보내지 않음).') }),
      row(t('수집 주소'), h('span', { class: 'mono', text: d.url })),
      row(t('인증서 지문'), h('span', { class: 'mono wrap', text: d.pin })),
      row(t('인증서 만료'), document.createTextNode(new Date(d.not_after * 1000).toLocaleDateString(LOCALE))),
      row(t('접속 허용 대역'), document.createTextNode(d.allow.length ? d.allow.join(', ') : t('제한 없음 (.env의 MON_AGENT_ALLOW로 제한)'))),
      h('h3', { text: t('인증서 교체') }),
    ];
    if (!d.next_pin) {
      kids.push(
        h('p', { class: 'faint', text: t('인증서 키가 유출됐다고 의심될 때 씁니다. 새 인증서를 준비하면 에이전트들이 다음 전송 때 새 지문을 받아 둡니다. 모두 받은 뒤 전환하면 재설치 없이 바뀝니다. 다만 유출된 키로 지금 통신을 가로채고 있는 쪽까지 막지는 못합니다. 그런 정황이 있으면 전환한 뒤 호스트를 삭제하고 에이전트를 다시 등록하세요.') }),
        h('div', { class: 'row-actions' }, h('button', {
          class: 'btn', text: t('새 인증서 준비'),
          async onclick() {
            this.disabled = true;
            try { await act('POST', '/api/agent-tls/next'); } catch (e) { notice(e.message); }
            this.disabled = false;
          },
        })));
    } else {
      const ready = d.hosts.filter(x => x.ready);
      const waiting = d.hosts.filter(x => !x.ready);
      kids.push(
        row(t('새 지문'), h('span', { class: 'mono wrap', text: d.next_pin })),
        row(t('준비된 호스트'), document.createTextNode(`${ready.length} / ${d.hosts.length}`)),
        waiting.length ? h('div', { class: 'field-hint crit' }, t('아직 못 받은 호스트: '),
          ...waiting.flatMap((x, i) => [i ? ', ' : '', h('a', { href: `/hosts/${x.id}`, 'data-link': true, text: x.name + (x.online ? '' : t(' (꺼짐)')) })])) : null,
        h('div', { class: 'row-actions' },
          h('button', { class: 'btn', text: t('취소'), onclick: () => ask(t('준비한 새 인증서를 버릴까요?'), t('버리기'), () => act('DELETE', '/api/agent-tls/next'), true) }),
          h('button', {
            class: waiting.length ? 'btn danger' : 'btn primary', text: t('전환'),
            onclick: () => ask(waiting.length
              ? t('{n}개 호스트가 새 지문을 아직 받지 못했습니다.\n지금 전환하면 그 호스트들은 접속이 끊기고 에이전트를 다시 설치해야 합니다. 전환할까요?', { n: waiting.length })
              : t('새 인증서로 전환할까요? 이후 새로 설치하는 에이전트는 새 지문을 씁니다.'), t('전환'), () => commit(waiting.length > 0), waiting.length > 0),
          })));
    }
    box.replaceChildren(...kids.filter(Boolean));
  }
  load();
  return box;
}

render();
