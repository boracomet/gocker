// A command line in the browser: of the machine, or inside the container of one app.
import { get, post, put } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, head, note, confirm, dialog, run, status, toast } from '../ui.js';

// The terminal itself is a library of 280 KB, so it is only loaded where it is needed.
let library;
const load = () => library ??= new Promise((resolve, reject) => {
  document.head.append(h('link', { rel: 'stylesheet', href: '/assets/vendor/xterm/xterm.css' }));
  const add = (name, then) => { const s = h('script', { src: '/assets/vendor/xterm/' + name }); s.onload = then; s.onerror = () => { library = null; reject(new Error(t('A part of the panel could not be loaded. Please try again.', 'Panelin bir parçası yüklenemedi. Lütfen tekrar deneyin.'))); }; document.head.append(s); };
  add('xterm.js', () => add('addon-fit.js', resolve));
});

const colors = { background: '#0b111d', foreground: '#d7e0ee', cursor: '#7fb2ff', selectionBackground: '#33507d' }; // dark in both themes, as people know it

// connect makes one terminal. o: appId (empty for a machine: this one, or the server with that id), service, focus,
// typed (gets what is typed instead of the machine), program (called when one takes the whole screen, and when it ends).
// It gives back the line about its state, the screen, the keys for a phone, type, live, focus, last (its last few lines) and program.
function connect(signal, o) {
  const inner = h('div'), box = h('div', { class: 'term', translate: 'no' }, inner), line = h('div', { class: 'between small grow' });
  let term, fit, ws, seen, ctrl = false;
  // The keyboard of a phone has no keys to stop a program or to walk through earlier commands.
  const key = (label, aria, text) => btn(label, () => { hold(false); (o.typed || type)(text()); term?.focus(); }, { kind: 's quiet', aria });
  const arrow = (c) => () => (term?.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[') + c;
  const hold = (on) => { ctrl = on; ctrlKey.setAttribute('aria-pressed', String(on)); };
  const ctrlKey = btn('Ctrl', () => { hold(!ctrl); term?.focus(); }, { kind: 's quiet' });
  const keys = h('div', { class: 'term-keys', role: 'group', 'aria-label': t('Keys', 'Tuşlar'), onmousedown: (e) => e.preventDefault() }, // the keyboard stays open
    key('Ctrl+C', t('Stop the program: Ctrl and C', 'Programı durdur: Ctrl ve C'), () => '\x03'), ctrlKey, key('Esc', 'Escape', () => '\x1b'), key('Tab', 'Tab', () => '\t'),
    key('↑', t('Up', 'Yukarı'), arrow('A')), key('↓', t('Down', 'Aşağı'), arrow('B')), key('←', t('Left', 'Sola'), arrow('D')), key('→', t('Right', 'Sağa'), arrow('C')));
  hold(false);
  const state = (kind, text, again) => fill(line, status(kind, text), again && btn(t('Open again', 'Yeniden aç'), open, { kind: 's', icon: 'restart' }));
  const send = (v) => ws?.readyState === WebSocket.OPEN && ws.send(v);
  const encode = new TextEncoder();
  const type = (text) => { const all = encode.encode(text); for (let i = 0; i < all.length; i += 16384) send(all.slice(i, i + 16384)); };

  async function open() {
    state('', t('Connecting', 'Bağlanıyor'));
    let ticket;
    try {
      await load();
      ({ ticket } = await post('/terminal/tickets', { appId: o.appId || '', server: o.server || '', service: o.service || '' }));
    } catch (e) { state('bad', e.message, true); return; }
    if (signal.aborted) return;
    if (!term) {
      term = new Terminal({ fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 13, cursorBlink: true, scrollback: 5000, theme: colors });
      fit = new FitAddon.FitAddon();
      term.loadAddon(fit);
      term.open(inner); // without a margin of its own: the last line would be cut off by as much
      term.onData((text) => {
        if (ctrl && !ownAnswer.test(text)) { hold(false); if (/^[a-z@[\\\]^_]$/i.test(text)) text = String.fromCharCode(text.toUpperCase().charCodeAt(0) & 31); }
        return (o.typed && !ownAnswer.test(text) ? o.typed(text) : type(text));
      });
      term.onBinary((s) => send(Uint8Array.from(s, (c) => c.charCodeAt(0))));
      term.buffer.onBufferChange(() => o.program?.());
      term.onResize(({ rows, cols }) => send(JSON.stringify({ rows, cols })));
      seen = new ResizeObserver(() => fit.fit());
      seen.observe(inner);
    } else term.reset();
    fit.fit();
    let ended = false;
    ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/v1/terminal/ws`);
    ws.binaryType = 'arraybuffer';
    ws.onopen = () => { send(JSON.stringify({ ticket, rows: term.rows, cols: term.cols })); state('ok', t('Connected', 'Bağlı')); if (o.focus !== false) term.focus(); };
    ws.onmessage = (e) => {
      if (typeof e.data !== 'string') return term.write(new Uint8Array(e.data));
      const m = JSON.parse(e.data);
      if (m.code === undefined) return; // only a sign of life
      ended = true;
      state(m.end ? 'bad' : '', m.end || t('Closed', 'Kapandı'), true);
    };
    ws.onclose = () => { if (!ended && !signal.aborted) state('bad', t('The connection was lost', 'Bağlantı koptu'), true); };
  }
  signal.addEventListener('abort', () => { ws?.close(); seen?.disconnect(); term?.dispose(); });
  open();
  const last = () => {
    const b = term?.buffer.active;
    const lines = [];
    for (let y = b ? b.baseY + term.rows - 1 : -1; y >= 0 && lines.length < 3; y--) { const text = b.getLine(y)?.translateToString(true).trim(); if (text) lines.unshift(text); }
    return lines.join('\n');
  };
  // A program such as an editor has the whole screen of the terminal for itself, and needs the Escape key.
  return { line, box, keys, type, live: () => ws?.readyState === WebSocket.OPEN, focus: () => term?.focus(), last, program: () => term?.buffer.active.type === 'alternate' };
}
// What a terminal says by itself (where its cursor is, what it can do, the mouse) belongs only to the program that asked.
const ownAnswer = /^\x1b(\[[?>]?[\d;]*[cRnIO]|\[<|[\]P])/;

// screen draws one terminal. appId is empty for a machine: this one, or the server with that id.
export function screen(appId, signal, server = '', service = '') {
  const c = connect(signal, { appId, server, service });
  return h('div', { class: 'stack' }, c.line, c.box, c.keys);
}

// How the page was left: how many terminals, and the machine of each.
const KEY = 'gocker.terminal';
const remembered = () => { try { const v = JSON.parse(localStorage.getItem(KEY)); return { split: [1, 2, 4].includes(v.split) ? v.split : 1, places: v.places.map(String) }; } catch { return { split: 1, places: [] }; } };

export default async function terminal({ signal }) {
  const [s, { items: servers }] = await Promise.all([get('/terminal', { signal }), get('/places', { signal })]);
  const about = s.everything ? t('Commands run as {0}, who may change and delete everything on this machine.', 'Komutlar {0} olarak çalışır; bu hesap makinedeki her şeyi değiştirebilir ve silebilir.', s.user) : t('Commands run as {0}, the account Gocker runs under.', "Komutlar {0} olarak çalışır; Gocker da bu hesapla çalışıyor.", s.user);
  const kept = remembered(), panes = [], grid = h('div', { class: 'terms' }), tools = h('div', { class: 'between full' }), warning = h('div', { hidden: true });
  let split = kept.split, all = false;
  const known = (id) => id === '' || servers.some((x) => x.id === id);
  // The first terminal is of a machine that can be opened, the others go on through the servers.
  const usual = (i) => { const list = [...(s.machine || !servers.length ? [''] : []), ...servers.map((x) => x.id)]; return list[i % list.length]; };
  const keep = () => { try { localStorage.setItem(KEY, JSON.stringify({ split, places: panes.map((p) => p.place) })); } catch { /* not kept */ } };

  let used = 0; // counts up, so that the terminal somebody used last has the highest number
  function pane(place) {
    const p = { place, used: 0, el: h('section', { class: 'pane', onfocusin: () => { p.used = ++used; } }), end: () => { leave(); stop?.abort(); }, live: () => !!c?.live(), type: (text) => c?.type(text), last: () => c?.last() || '', open };
    let stop, c, whole = false;
    const corner = h('span', { class: 'corner' });

    // One terminal on the whole screen. Where a browser does not allow that, it fills the window.
    const escapes = (e) => {
      if (e.key !== 'Escape' || e.isComposing || document.querySelector('dialog[open]') || c?.program() && c.box.contains(e.target)) return;
      e.preventDefault(); e.stopPropagation();
      leave();
    };
    const left = () => { if (document.fullscreenElement !== p.el) leave(); };
    function enter() {
      whole = true;
      p.el.classList.add('whole');
      document.addEventListener('keydown', escapes, true);
      mark();
      c?.focus();
      // Not waited for: some browsers take their time, or never answer.
      p.el.requestFullscreen?.({ navigationUI: 'hide' }).then(() => { if (whole) document.addEventListener('fullscreenchange', left); else document.exitFullscreen().catch(() => {}); mark(); }, () => {});
    }
    function leave() {
      if (!whole) return;
      whole = false;
      document.removeEventListener('keydown', escapes, true);
      document.removeEventListener('fullscreenchange', left);
      if (document.fullscreenElement === p.el) document.exitFullscreen().catch(() => {});
      p.el.classList.remove('whole');
      mark();
      c?.focus();
    }
    function mark() {
      const own = whole && !!c?.program();
      // The browser itself takes Escape on the whole screen; some let a page have it for the program that needs it.
      if (own) navigator.keyboard?.lock?.(['Escape']).catch(() => {}); else navigator.keyboard?.unlock?.();
      fill(corner, whole ? btn(t('Leave full screen', 'Tam ekrandan çık') + (own ? '' : ' (Esc)'), leave, { kind: 's', icon: 'shrink', aria: own ? t('Leave full screen. Esc goes to the program that is running.', 'Tam ekrandan çık. Esc, çalışan programa gider.') : undefined })
        : btn('', enter, { kind: 'quiet icon s', icon: 'expand', aria: t('Full screen', 'Tam ekran') }));
    }
    const pick = h('select', { class: 'input', 'aria-label': t('Machine', 'Makine'), onchange: async () => {
      if (p.live() && !await confirm(t('Change the machine?', 'Makine değiştirilsin mi?'), t('What is running in this terminal ends.', 'Bu terminalde çalışan her şey sonlanır.'), t('Change', 'Değiştir'))) { pick.value = p.place; return; }
      p.place = pick.value; keep(); open(true);
    } }, [['', t('This machine', 'Bu makine')], ...servers.map((x) => [x.id, x.name])].map(([v, l]) => h('option', { value: v, selected: v === place }, l)));
    function open(focus) {
      stop?.abort();
      stop = new AbortController();
      c = null;
      if (p.place === '' && !s.machine) {
        leave();
        fill(p.el, h('div', { class: 'pane-head' }, pick), h('div', { class: 'term-off' }, h('h2', null, t('The terminal is off', 'Terminal kapalı')),
          h('p', { class: 'muted' }, t('It is a strong tool: whoever gets into the panel as an administrator would also have the whole machine. Turn it on only when you need it.', 'Güçlü bir araçtır: panele yönetici olarak giren biri makinenin tamamına da sahip olur. Yalnızca gerektiğinde açın.')), note('warn', about),
          h('p', { class: 'small muted' }, t('To look into a single app you do not need this: every app has its own terminal on its page.', 'Tek bir uygulamanın içine bakmak için bu gerekmez: her uygulamanın sayfasında kendi terminali vardır.')),
          h('div', null, btn(t('Turn on', 'Aç'), () => allow(true), { kind: 'primary', icon: 'code' }))));
        return;
      }
      c = connect(stop.signal, { server: p.place, focus, program: () => whole && mark(), typed: (text) => (all && !whole ? panes : [p]).forEach((x) => x.type(text)) }); // on the whole screen nobody sees the others
      mark();
      fill(p.el, h('div', { class: 'pane-head' }, pick, c.line, corner), c.box, c.keys);
    }
    open(!panes.length);
    return p;
  }
  signal.addEventListener('abort', () => panes.forEach((p) => p.end()));

  async function allow(on) {
    await put('/terminal', { machine: on });
    s.machine = on;
    if (on) panes.filter((p) => p.place === '' && !p.live()).forEach((p, i) => p.open(i === 0));
    draw();
  }
  const off = async () => { if (await confirm(t('Turn the terminal off?', 'Terminal kapatılsın mı?'), t('Terminals that are open stay until they are closed.', 'Açık terminaller kapatılana kadar kalır.'), t('Turn off', 'Kapat'))) { await allow(false); toast(t('The terminal is off', 'Terminal kapalı')); } };

  // staying asks which n terminals stay when more than n are in use. Without a choice it answers nothing.
  function staying(n) {
    const live = panes.filter((p) => p.live());
    if (live.length <= n) return [...live, ...panes.filter((p) => !live.includes(p))].slice(0, n);
    const chosen = new Set([...live].sort((a, b) => b.used - a.used).slice(0, n));
    return dialog(n === 1 ? t('Which terminal should stay open?', 'Hangi terminal açık kalsın?') : t('Which two terminals should stay open?', 'Hangi iki terminal açık kalsın?'), (close) => {
      const tiles = live.map((p) => { const tag = h('span', { class: 'tag' }); return { p, tag, el: h('button', { type: 'button', class: 'choice', onclick: () => { if (n === 1) chosen.clear(); if (!chosen.delete(p)) chosen.add(p); paint(); } }, h('span', { class: 'between' }, h('strong', null, p.place === '' ? t('This machine', 'Bu makine') : servers.find((x) => x.id === p.place)?.name), tag), h('code', { class: 'last', translate: 'no' }, h('span', null, p.last()))) }; });
      const go = btn(live.length - n === 1 ? t('Close the other one', 'Diğerini kapat') : t('Close the others', 'Diğerlerini kapat'), () => close(live.filter((p) => chosen.has(p))), { kind: 'primary' });
      const paint = () => { for (const { p, tag, el } of tiles) { const on = chosen.has(p); el.setAttribute('aria-pressed', String(on)); tag.className = 'tag ' + (on ? 'ok' : ''); fill(tag, on ? t('Stays', 'Kalır') : t('Closes', 'Kapanır')); } go.disabled = chosen.size !== n; };
      paint();
      return [h('p', { class: 'muted' }, t('What you do not choose closes, and what is running in it ends.', 'Seçmedikleriniz kapanır ve içlerinde çalışan her şey sonlanır.')), h('div', { class: 'choices pair' }, tiles.map((x) => x.el)), h('div', { class: 'dlg-foot' }, btn(t('Cancel', 'Vazgeç'), () => close()), go)];
    });
  }

  async function show(n) {
    const stay = panes.length > n ? await staying(n) : panes;
    if (!stay) return;
    split = n;
    for (const p of panes.filter((x) => !stay.includes(x))) { p.end(); p.el.remove(); panes.splice(panes.indexOf(p), 1); }
    grid.dataset.split = n;
    while (panes.length < n) { const i = panes.length, was = kept.places[i], p = pane(was !== undefined && known(was) ? was : usual(i)); panes.push(p); grid.append(p.el); }
    panes.forEach((p, i) => p.el.setAttribute('aria-label', t('Terminal {0}', 'Terminal {0}', i + 1)));
    if (n === 1) all = false;
    keep();
    draw();
  }
  function draw() {
    grid.classList.toggle('all', all);
    warning.hidden = !all;
    fill(warning, note('warn', t('What you type goes to all {0} terminals at once. Look twice before you press Enter.', 'Yazdıklarınız aynı anda {0} terminale birden gider. Enter tuşuna basmadan önce iki kez bakın.', split)));
    fill(tools, h('div', { class: 'segs', role: 'group', 'aria-label': t('How many terminals', 'Kaç terminal') }, [[1, t('One', 'Tek')], [2, t('Two', 'İkili')], [4, t('Four', 'Dörtlü')]].map(([n, label]) => h('button', { type: 'button', 'aria-pressed': String(split === n), onclick: (e) => split !== n && run(e.currentTarget, () => show(n)) }, h('i', { class: 'split s' + n }), label))),
      h('div', { class: 'row' }, split > 1 && h('label', { class: 'check' }, h('input', { type: 'checkbox', name: 'all', checked: all, onchange: (e) => { all = e.currentTarget.checked; draw(); } }), h('span', null, t('Type into all at once', 'Hepsine birden yaz'))), s.machine && btn(t('Turn off', 'Kapat'), off, { kind: 'quiet s', aria: t('Turn the terminal of this machine off', 'Bu makinenin terminalini kapat') })));
  }
  await show(split);
  return [head(t('Terminal', 'Terminal'), s.machine ? about : t('The command line of this machine and of your servers, without a separate program.', 'Bu makinenin ve sunucularınızın komut satırı; ayrı bir programa gerek yok.')), tools, warning, grid];
}
