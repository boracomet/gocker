// A command line in the browser: of the machine, or inside the container of one app.
import { get, post, put } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, card, head, note, confirm, status, toast } from '../ui.js';

// The terminal itself is a library of 280 KB, so it is only loaded where it is needed.
let library;
const load = () => library ??= new Promise((resolve, reject) => {
  document.head.append(h('link', { rel: 'stylesheet', href: '/assets/vendor/xterm/xterm.css' }));
  const add = (name, then) => { const s = h('script', { src: '/assets/vendor/xterm/' + name }); s.onload = then; s.onerror = () => { library = null; reject(new Error(t('A part of the panel could not be loaded. Please try again.', 'Panelin bir parçası yüklenemedi. Lütfen tekrar deneyin.'))); }; document.head.append(s); };
  add('xterm.js', () => add('addon-fit.js', resolve));
});

const colors = { background: '#0b111d', foreground: '#d7e0ee', cursor: '#7fb2ff', selectionBackground: '#33507d' }; // dark in both themes, as people know it

// screen draws one terminal. appId is empty for a machine: this one, or the server with that id.
export function screen(appId, signal, server = '', service = '') {
  const box = h('div', { class: 'term' }), line = h('div', { class: 'between small' }), wrap = h('div', { class: 'stack' }, line, box);
  let term, fit, ws, seen;
  const state = (kind, text, again) => fill(line, status(kind, text), again && btn(t('Open again', 'Yeniden aç'), open, { kind: 's', icon: 'restart' }));
  const send = (v) => ws?.readyState === WebSocket.OPEN && ws.send(v);
  const encode = new TextEncoder();
  const type = (text) => { const all = encode.encode(text); for (let i = 0; i < all.length; i += 16384) send(all.slice(i, i + 16384)); };

  async function open() {
    state('', t('Connecting', 'Bağlanıyor'));
    let ticket;
    try {
      await load();
      ({ ticket } = await post('/terminal/tickets', { appId, server, service }));
    } catch (e) { state('bad', e.message, true); return; }
    if (signal.aborted) return;
    if (!term) {
      term = new Terminal({ fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace', fontSize: 13, cursorBlink: true, scrollback: 5000, theme: colors });
      fit = new FitAddon.FitAddon();
      term.loadAddon(fit);
      term.open(box);
      term.onData(type);
      term.onBinary((s) => send(Uint8Array.from(s, (c) => c.charCodeAt(0))));
      term.onResize(({ rows, cols }) => send(JSON.stringify({ rows, cols })));
      seen = new ResizeObserver(() => fit.fit());
      seen.observe(box);
    } else term.reset();
    fit.fit();
    let ended = false;
    ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/v1/terminal/ws`);
    ws.binaryType = 'arraybuffer';
    ws.onopen = () => { send(JSON.stringify({ ticket, rows: term.rows, cols: term.cols })); state('ok', t('Connected', 'Bağlı')); term.focus(); };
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
  return wrap;
}

export default async function terminal({ signal, refresh }) {
  const s = await get('/terminal', { signal });
  const allow = async (machine) => { await put('/terminal', { machine }); refresh(); };
  const about = s.everything ? t('Commands run as {0}, who may change and delete everything on this machine.', 'Komutlar {0} olarak çalışır; bu hesap makinedeki her şeyi değiştirebilir ve silebilir.', s.user) : t('Commands run as {0}, the account Gocker runs under.', "Komutlar {0} olarak çalışır; Gocker da bu hesapla çalışıyor.", s.user);
  const text = t('The command line of this machine, without a separate program.', 'Bu makinenin komut satırı; ayrı bir programa gerek yok.');
  if (!s.machine) return [head(t('Terminal', 'Terminal'), text), card(t('The terminal is off', 'Terminal kapalı'), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('It is a strong tool: whoever gets into the panel as an administrator would also have the whole machine. Turn it on only when you need it.', 'Güçlü bir araçtır: panele yönetici olarak giren biri makinenin tamamına da sahip olur. Yalnızca gerektiğinde açın.')), note('warn', about),
    h('p', { class: 'small muted' }, t('To look into a single app you do not need this: every app has its own terminal on its page.', 'Tek bir uygulamanın içine bakmak için bu gerekmez: her uygulamanın sayfasında kendi terminali vardır.')),
    h('div', null, btn(t('Turn on', 'Aç'), () => allow(true), { kind: 'primary', icon: 'code' }))))];
  const off = async () => { if (await confirm(t('Turn the terminal off?', 'Terminal kapatılsın mı?'), t('Terminals that are open stay until they are closed.', 'Açık terminaller kapatılana kadar kalır.'), t('Turn off', 'Kapat'))) { await allow(false); toast(t('The terminal is off', 'Terminal kapalı')); } };
  return [head(t('Terminal', 'Terminal'), about, btn(t('Turn off', 'Kapat'), off, { kind: 'quiet' })), screen('', signal)];
}
