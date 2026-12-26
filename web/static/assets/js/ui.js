// Small building blocks. Text always goes in as text nodes, so data from the server can never become markup.
import { t, tx } from './i18n.js';
import { icon } from './icons.js';

export function h(tag, props, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'class') e.className = v;
    else if (k === 'value' || k === 'checked' || k === 'disabled' || k === 'selected') e[k] = v;
    else if (k === 'style') e.style.cssText = v;
    else if (k === 'href') { if (/^(https?:|mailto:|#|\/|blob:)/i.test(v)) e.setAttribute(k, v); }
    else e.setAttribute(k, v === true ? '' : v);
  }
  add(e, children);
  return e;
}
function add(e, children) {
  for (const c of children.flat(Infinity)) if (c !== null && c !== undefined && c !== false && c !== '') e.append(c.nodeType ? c : String(c));
}
export function fill(e, ...children) { e.replaceChildren(); add(e, children); return e; }

export const btn = (label, onclick, o = {}) => h(o.href ? 'a' : 'button', { class: 'btn ' + (o.kind || ''), type: o.href ? undefined : o.submit ? 'submit' : 'button', href: o.href, target: o.target, rel: o.target ? 'noopener' : undefined, 'aria-label': o.aria, title: o.aria, 'aria-expanded': o.expanded, disabled: o.disabled, onclick: onclick && ((e) => run(e.currentTarget, onclick)) }, o.icon && icon(o.icon), label);

// run shows a button as busy while its work is going on, and says so when it fails.
const working = new WeakSet(); // a double click must not do things twice
export async function run(el, fn) {
  if (el && working.has(el)) return;
  if (el) working.add(el);
  const slow = setTimeout(() => document.querySelector('dialog[open]') && !el?.closest('dialog') || el?.setAttribute('aria-busy', 'true'), 120); // not while a dialog waits for the person
  try { return await fn(); } catch (e) { if (e.name !== 'AbortError') toast(e.message, 'bad'); } finally { clearTimeout(slow); if (el) { working.delete(el); el.removeAttribute('aria-busy'); } }
}

export const note = (kind, ...c) => h('div', { class: 'note ' + kind, role: kind === 'bad' ? 'alert' : undefined }, icon({ ok: 'check', warn: 'alert', bad: 'alert' }[kind] || 'info'), h('div', { class: 'grow' }, c));
export const empty = (title, text, action, art) => h('div', { class: 'empty' }, art && h('img', { src: '/assets/img/gocker.svg', alt: '' }), h('h2', null, title), h('p', null, text), action);
export const status = (kind, label) => h('span', { class: 'status ' + kind }, label);
export const skeleton = () => h('div', { class: 'skeleton', role: 'status', 'aria-label': t('Loading', 'Yükleniyor') });
export const head = (title, text, actions, back) => h('header', { class: 'page-head' }, h('div', null, back && h('a', { class: 'back', href: back[0] }, icon('back'), back[1]), h('h1', { tabindex: '-1' }, title), text && h('p', null, text)), actions && h('div', { class: 'row' }, actions));
export const card = (title, ...c) => h('section', { class: 'card' }, title && h('h2', null, title), c);

let ids = 0;
// field wraps one input with its label, help and error text. o: help, type, value, placeholder, required, mono, options, rows, autocomplete …
export function field(name, label, o = {}) {
  const id = 'f' + ++ids;
  const { help, options, rows, mono, after, ...attrs } = o;
  const common = { id, name, class: 'input' + (mono ? ' mono' : ''), 'aria-describedby': id + 'h', ...attrs };
  if (mono) Object.assign(common, { spellcheck: 'false', autocapitalize: 'off', autocorrect: 'off' });
  const input = options ? h('select', common, options.map(([v, l]) => h('option', { value: v, selected: String(v) === String(o.value ?? '') }, l))) : rows ? h('textarea', { ...common, rows }) : h('input', { type: 'text', ...common });
  return h('div', { class: 'field' }, h('label', { for: id }, label), after ? h('div', { class: 'with-btn' }, input, after) : input, h('div', { id: id + 'h' }, help && h('span', { class: 'help' }, help)));
}
export const check = (name, label, checked, help) => h('label', { class: 'check' }, h('input', { type: 'checkbox', name, checked: !!checked }), h('span', null, label, help && h('span', { class: 'help' }, help)));

// choices is a radio group of cards: items [{value, title, text, icon, disabled}].
export function choices(name, label, items, value, onchange) {
  const hidden = h('input', { type: 'hidden', name, value: value ?? '' });
  const buttons = items.map((i) => h('button', { type: 'button', class: 'choice', role: 'radio', 'aria-checked': String(i.value === value), disabled: i.disabled, onclick: (e) => { hidden.value = i.value; for (const b of buttons) b.setAttribute('aria-checked', String(b === e.currentTarget)); onchange?.(i.value); } }, i.icon && icon(i.icon), h('span', null, h('strong', null, i.title), i.text && h('span', null, i.text))));
  // Like real radio buttons: one stop for the Tab key, arrows move between the cards.
  const live = () => buttons.filter((b) => !b.disabled);
  const stop = (cur) => { for (const b of buttons) b.tabIndex = b === cur ? 0 : -1; };
  stop(live().find((b) => b.getAttribute('aria-checked') === 'true') || live()[0]);
  return h('div', { class: 'choices', role: 'radiogroup', 'aria-label': label, onclick: (e) => { const b = e.target.closest('.choice'); if (b) stop(b); }, onkeydown: (e) => {
    const step = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[e.key], all = live();
    if (!step || !all.length) return;
    e.preventDefault();
    const b = all[(all.indexOf(e.target.closest('.choice')) + step + all.length) % all.length];
    stop(b);
    b.focus();
    if (value !== null) b.click(); // null: choosing opens the next step, so arrows only move
  } }, buttons, hidden);
}

// form: values() of all named inputs go to onsubmit; an error is shown at its field, or on top.
// o.names is for fields the server calls differently than their input: {server: input}.
export function form(o, ...children) {
  const top = h('div', { hidden: true });
  const submit = h('button', { class: 'btn primary ' + (o.danger ? 'danger' : ''), type: 'submit' }, o.label || t('Save', 'Kaydet'));
  const f = h('form', { class: 'form ' + (o.class || ''), novalidate: true, onsubmit: async (e) => {
    e.preventDefault();
    clear();
    const slow = setTimeout(() => submit.setAttribute('aria-busy', 'true'), 120);
    submit.disabled = true;
    try { checkNumbers(f); await o.onsubmit(values(f), f); } catch (err) { if (err.name !== 'AbortError') show(err); } finally { clearTimeout(slow); submit.disabled = false; submit.removeAttribute('aria-busy'); }
  } }, top, children, h('div', { class: o.footClass || 'row' }, o.cancel && btn(t('Cancel', 'Vazgeç'), o.cancel), submit, o.extra));
  function clear() { top.hidden = true; f.querySelectorAll('.error').forEach((x) => x.remove()); f.querySelectorAll('[aria-invalid]').forEach((x) => x.removeAttribute('aria-invalid')); }
  function show(err) {
    const input = err.field && f.querySelector(`[name="${CSS.escape(o.names?.[err.field] || err.field)}"]:not([type=hidden]):not(:disabled)`);
    if (!input) { top.hidden = false; fill(top, note('bad', err.message)); top.scrollIntoView({ block: 'nearest' }); return; }
    for (let d = input.closest('details'); d; d = d.parentElement.closest('details')) d.open = true;
    input.setAttribute('aria-invalid', 'true');
    document.getElementById(input.id + 'h')?.append(h('div', { class: 'error', role: 'alert' }, err.message));
    input.focus();
  }
  return f;
}
// checkNumbers stops what the server could not read (0.5 where it wants a whole number), and text in a number field:
// the browser gives that out as "", which would pass as 0, "no limit".
function checkNumbers(f) {
  for (const e of f.elements) {
    if (e.type !== 'number' || e.matches(':disabled')) continue;
    const any = e.step === 'any';
    if (e.validity.badInput || (!any && !Number.isSafeInteger(Number(e.value)))) throw Object.assign(new Error(any ? t('Please type a number.', 'Lütfen bir sayı yazın.') : t('Please type a whole number, without a unit.', 'Lütfen birim yazmadan bir tam sayı girin.')), { field: e.name });
  }
}
export function values(f) {
  const out = {};
  for (const e of f.elements) if (e.name && !e.matches(':disabled')) out[e.name] = e.type === 'checkbox' ? e.checked : e.type === 'number' ? Number(e.value || 0) : e.value;
  return out;
}

// dialog resolves with what close(value) was given, or undefined when dismissed.
export function dialog(title, build, o = {}) {
  return new Promise((resolve) => {
    let result;
    const d = h('dialog', { class: o.wide ? 'wide' : '', 'aria-label': title, closedby: o.sticky ? 'none' : undefined, 'data-sticky': o.sticky });
    const close = (v) => { result = v; d.close(); };
    d.addEventListener('close', () => { d.remove(); resolve(result); });
    if (o.sticky) d.addEventListener('cancel', (e) => e.preventDefault());
    d.append(h('div', { class: 'dlg' }, h('div', { class: 'between' }, h('h2', null, title), !o.sticky && btn('', () => close(), { icon: 'x', kind: 'quiet icon s', aria: t('Close', 'Kapat') })), build(close)));
    document.body.append(d);
    d.showModal();
    // Not in a dialog that scrolls: focus would jump over the first steps.
    if (d.scrollHeight <= d.clientHeight) d.querySelector('[autofocus], input:not([type=hidden]), select, textarea')?.focus();
  });
}
// confirm resolves with {extra} when the person agreed, else undefined.
export const confirm = (title, text, label, o = {}) => dialog(title, (close) => {
  const extra = o.check && check('extra', o.check, false, o.checkHelp);
  return [h('p', { class: 'muted' }, text), extra, h('div', { class: 'dlg-foot' }, btn(t('Cancel', 'Vazgeç'), () => close()), btn(label, () => close({ extra: !!extra && extra.querySelector('input').checked }), { kind: 'primary ' + (o.danger ? 'danger' : '') }))];
});

// keepFocus remembers which element inside box has the keyboard focus. The function it returns gives the focus to
// the same element after box was drawn again, or to the title when it is gone.
export function keepFocus(box) {
  const had = document.activeElement;
  if (had === box || !box.contains(had)) return () => {};
  const sign = (e) => [e.href, e.name, e.href || e.name ? '' : e.textContent + e.getAttribute('aria-label')].join('\n');
  const mark = sign(had), all = () => [...box.querySelectorAll(had.tagName)].filter((e) => sign(e) === mark), nth = all().indexOf(had);
  return () => (all()[nth] || box.querySelector('h1'))?.focus({ preventScroll: true });
}

// themeToggle switches between light and dark. Every copy on the page stays in step.
export function themeToggle() {
  const b = h('button', { type: 'button', class: 'btn quiet icon theme-toggle', onclick: () => { window.gockerTheme.set(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark'); document.querySelectorAll('.theme-toggle').forEach((x) => x.draw()); } });
  b.draw = () => { const dark = document.documentElement.dataset.theme === 'dark', label = dark ? t('Switch to light', 'Açık görünüme geç') : t('Switch to dark', 'Koyu görünüme geç'); b.setAttribute('aria-label', label); b.title = label; fill(b, icon(dark ? 'sun' : 'moon')); };
  b.draw();
  return b;
}

const toasts = h('div', { class: 'toasts', popover: 'manual', role: 'status', 'aria-live': 'polite' });
document.body.append(toasts);
export function toast(text, kind = '') {
  // Shown again each time, so it lies above a dialog that opened in the meantime.
  if (toasts.showPopover) { if (toasts.matches(':popover-open')) toasts.hidePopover(); toasts.showPopover(); }
  const e = h('div', { class: 'toast ' + kind }, text);
  toasts.append(e);
  setTimeout(() => e.remove(), Math.max(kind === 'bad' ? 8000 : 4000, text.length * 70)); // long ones need time to read
}

export async function copy(text) {
  try { await navigator.clipboard.writeText(text); } catch {
    const a = h('textarea', { value: text, style: 'position:fixed;opacity:0' });
    (document.querySelector('dialog[open]') || document.body).append(a); a.select(); document.execCommand('copy'); a.remove();
  }
  toast(t('Copied', 'Kopyalandı'));
}
export const command = (c, label) => h('div', { class: 'stack-s' }, label && h('span', { class: 'small muted' }, label), h('div', { class: 'cmd' }, h('code', null, c), btn('', () => copy(c), { icon: 'copy', kind: 'quiet icon s', aria: t('Copy', 'Kopyala') })));
// steps draws the numbered instructions the server sends: [{title, body, commands, link}].
export const steps = (list) => h('ol', { class: 'steps' }, (list || []).map((s) => h('li', null, h('div', { class: 'stack-s' }, h('h3', null, tx(s.title)), tx(s.body).split('\n').filter(Boolean).map((p) => h('p', { class: 'muted' }, p)), (s.commands || []).map((c) => command(c.command, tx(c.label))), s.link && h('a', { href: s.link, target: s.link.startsWith('http') ? '_blank' : undefined, rel: 'noopener' }, s.link)))));

export const tabs = (items, current, label) => h('nav', { class: 'tabs', 'aria-label': label }, items.filter(Boolean).map(([id, text, href]) => h('a', { href, 'aria-current': id === current ? 'page' : undefined }, text)));
export const meter = (value, label) => h('div', { class: 'meter ' + (value >= 90 ? 'bad' : value >= 75 ? 'warn' : ''), role: 'meter', 'aria-valuenow': Math.round(value), 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-label': label }, h('i', { style: `width:${Math.min(100, Math.max(0, value))}%` }));

// logView keeps the newest lines in view until the reader scrolls up, and at most 2000 lines.
export function logView(label) {
  const pre = h('pre', { class: 'log', tabindex: '0', 'aria-label': label });
  let lines = [], pending = [], queued = false, want = ''; // lines are kept, so that a search also finds what came before
  const wanted = (l) => !want || l.toLowerCase().includes(want), node = (l) => document.createTextNode(l + '\n');
  return { el: pre, clear() { lines = []; pending = []; fill(pre); }, filter(q) {
    want = q.trim().toLowerCase(); pending = [];
    pre.dataset.none = want ? t('No line contains this yet.', 'Bunu içeren bir satır henüz yok.') : '';
    fill(pre, lines.slice(-2000).filter(wanted).map(node));
    pre.scrollTop = pre.scrollHeight;
  }, add(line) {
    lines.push(line);
    if (lines.length > 4000) lines = lines.slice(-2000);
    if (!wanted(line)) return;
    pending.push(line);
    if (pending.length > 4000) pending = pending.slice(-2000); // nothing is drawn while the tab is hidden
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => {
      const atEnd = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
      pre.append(...pending.map(node));
      pending = []; queued = false;
      while (pre.childNodes.length > 2000) pre.firstChild.remove();
      if (atEnd) pre.scrollTop = pre.scrollHeight;
    });
  } };
}

// chart draws one to three lines over time. series: [{label, color: 1-3, get: point => number|null}]
export function chart(points, series, o) {
  const W = 640, H = 170, L = 46, B = 22, svg = (n, a, ...c) => { const e = document.createElementNS('http://www.w3.org/2000/svg', n); for (const [k, v] of Object.entries(a)) e.setAttribute(k, v); e.append(...c); return e; };
  const box = h('div', { class: 'chart' });
  if (points.length < 2) return fill(box, h('p', { class: 'muted small' }, t('Not enough data yet. Come back in a few minutes.', 'Henüz yeterli veri yok. Birkaç dakika sonra tekrar bakın.')));
  const t0 = points[0].at, t1 = points.at(-1).at, gap = (o.stepSeconds || 60) * 2500;
  const max = o.max || Math.max(...points.flatMap((p) => series.map((s) => s.get(p) || 0)), o.min || 1) * 1.15;
  const x = (at) => L + ((at - t0) / (t1 - t0)) * (W - L - 4), y = (v) => 8 + (1 - Math.min(v, max) / max) * (H - B - 8);
  const s = svg('svg', { viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: 'none', role: 'img', 'aria-label': `${o.label}. ` + series.map((q) => { // the picture in words
    const all = points.map(q.get).filter((v) => v !== null && v !== undefined);
    return all.length ? t('{0}: now {1}, at most {2}', '{0}: şu an {1}, en çok {2}', q.label, o.format(all.at(-1)), o.format(Math.max(...all))) : '';
  }).filter(Boolean).join('. ') });
  for (const f of [0, 0.5, 1]) { s.append(svg('line', { class: 'grid-line', x1: L, x2: W, y1: y(max * f), y2: y(max * f), 'vector-effect': 'non-scaling-stroke' })); }
  for (const [i, line] of series.entries()) {
    let d = '', prev = 0;
    for (const p of points) { const v = line.get(p); if (v === null || v === undefined) { prev = 0; continue; } const at = x(p.at).toFixed(1) + ' ' + y(v).toFixed(1); d += prev && p.at - prev <= gap ? 'L' + at : 'M' + at + 'h0'; prev = p.at; }
    s.append(svg('path', { d, fill: 'none', stroke: `var(--chart-${line.color || i + 1})`, 'stroke-width': 2, 'stroke-linejoin': 'round', 'stroke-linecap': 'round', 'vector-effect': 'non-scaling-stroke' }));
  }
  const tip = h('div', { class: 'tip', hidden: true });
  const cursor = svg('line', { y1: 8, y2: H - B, stroke: 'var(--ink-3)', 'vector-effect': 'non-scaling-stroke', visibility: 'hidden' });
  s.append(cursor);
  s.addEventListener('pointermove', (e) => {
    const r = s.getBoundingClientRect(), at = t0 + Math.max(0, ((e.clientX - r.left) / r.width * W - L) / (W - L - 4)) * (t1 - t0);
    const p = points.reduce((a, b) => (Math.abs(b.at - at) < Math.abs(a.at - at) ? b : a));
    const px = x(p.at); cursor.setAttribute('x1', px); cursor.setAttribute('x2', px); cursor.setAttribute('visibility', 'visible');
    tip.hidden = false; tip.style.left = Math.min(88, Math.max(14, px / W * 100)) + '%';
    fill(tip, o.time(p.at) + ' · ' + series.map((q) => (series.length > 1 ? q.label + ' ' : '') + (o.none && (q.get(p) ?? null) === null ? o.none(p) : o.format(q.get(p) || 0))).join(' · '));
  });
  s.addEventListener('pointerleave', () => { tip.hidden = true; cursor.setAttribute('visibility', 'hidden'); });
  // Labels are HTML so the stretched drawing does not distort them.
  const lab = (text, css) => h('span', { class: 'small faint num', style: 'position:absolute;' + css }, text);
  return fill(box, s, lab(o.format(max), 'left:0;top:0'), lab(o.format(0), `left:0;top:${H - B - 14}px`), lab(o.time(t0), `left:${L / W * 100}%;top:${H - 18}px`), lab(o.time(t1), `right:0;top:${H - 18}px`), tip,
    series.length > 1 && h('div', { class: 'row small muted', style: 'margin-top:.5rem' }, series.map((q, i) => h('span', { class: 'row', style: 'gap:.4rem' }, h('i', { style: `width:14px;height:3px;border-radius:3px;background:var(--chart-${q.color || i + 1})` }), q.label))));
}
