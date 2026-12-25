// Router and frame. Addresses are hash based (#/apps/app_x/logs), so the server only serves one page.
import { ApiError, configure, get, post } from './api.js';
import { t, setLang, lang } from './i18n.js';
import { h, fill, btn, dialog, form, field, note, head, skeleton, toast, themeToggle, keepFocus } from './ui.js';
import { icon as glyph } from './icons.js';
import * as gate from './pages/gate.js';

export const state = { me: null, info: null };
export const can = (cap) => !!state.me && (state.me.caps.includes('*') || state.me.caps.includes(cap));
export const go = (path) => { if (location.hash === '#' + path) route(); else location.hash = '#' + path; };

// Pages load when they are first opened. [pattern, module, needed capability, menu id]
const routes = [
  ['', 'home', null, 'home'],
  ['apps', 'apps', null, 'apps'], ['apps/new', 'newapp', 'apps.create', 'apps'], ['apps/movein', 'movein', 'settings.manage', 'apps'], ['takeover', 'takeover', 'host.run', 'apps'], ['apps/:id', 'app', null, 'apps'], ['apps/:id/:tab', 'app', null, 'apps'], ['apps/:id/:tab/:sub', 'app', null, 'apps'],
  ['projects', 'projects', null, 'apps'],
  ['repos', 'repos', null, 'repos'], ['repos/:id', 'repos', null, 'repos'],
  ['monitoring', 'monitoring', 'monitoring.view', 'monitoring'],
  ['sites', 'sites', null, 'sites'], ['sites/:tab', 'sites', null, 'sites'], ['sites/:tab/:id', 'sites', null, 'sites'],
  ['servers', 'servers', 'servers.manage', 'servers'], ['servers/:id', 'servers', 'servers.manage', 'servers'], ['servers/:id/:tab', 'servers', 'servers.manage', 'servers'],
  ['servers/rent', 'rent', 'servers.manage', 'servers'], ['servers/rent/:id', 'rent', 'servers.manage', 'servers'],
  ['terminal', 'terminal', '*', 'terminal'], ['files', 'disks', '*', 'files'],
  ['security', 'security', 'security.view', 'security'],
  ['firewall', 'firewall', 'network.manage', 'firewall'], ['firewall/:tab', 'firewall', 'network.manage', 'firewall'],
  ['access', 'access', 'network.manage', 'access'], ['access/:tab', 'access', 'network.manage', 'access'],
  ['people', 'people', null, 'people'], ['people/:tab', 'people', null, 'people'],
  ['notifications', 'notifications', null, 'notifications'], ['notifications/:tab', 'notifications', null, 'notifications'],
  ['backups', 'backups', 'backups.manage', 'backups'],
  ['settings', 'settings', null, 'settings'], ['settings/:tab', 'settings', null, 'settings'],
];

const menu = () => [
  ['home', 'home', t('Overview', 'Genel bakış'), true], ['apps', 'apps', t('Apps', 'Uygulamalar'), true], ['repos', 'github', t('Code', 'Kodlar'), true],
  t('Machine', 'Makine'),
  ['monitoring', 'pulse', t('Resources', 'Kaynaklar'), can('monitoring.view')], ['servers', 'laptop', t('Servers', 'Sunucular'), can('servers.manage')], ['sites', 'globe', t('Sites', 'Siteler'), can('alerts.manage') || can('settings.manage')], ['security', 'shield', t('Security check', 'Güvenlik kontrolü'), can('security.view')], ['firewall', 'wall', t('Firewall', 'Güvenlik duvarı'), can('network.manage')], ['backups', 'archive', t('Backups', 'Yedekler'), can('backups.manage')], ['terminal', 'code', t('Terminal', 'Terminal'), can('*')], ['files', 'folder', t('Files', 'Dosyalar'), can('*')],
  t('Panel', 'Panel'),
  ['access', 'tunnel', t('Private access', 'Özel erişim'), can('network.manage')], ['people', 'people', t('People and roles', 'Kişiler ve roller'), can('users.manage') || can('audit.view')], ['notifications', 'mail', t('Mail and alerts', 'E-posta ve bildirimler'), can('mail.manage') || can('alerts.manage')], ['settings', 'gear', t('Settings', 'Ayarlar'), true],
];

const root = document.getElementById('app');
let main, page = null, seq = 0, shown = null;

function frame() {
  const opener = () => root.querySelector('.topbar [aria-expanded]');
  const toggle = (open) => { root.classList.toggle('menu-open', open); opener()?.setAttribute('aria-expanded', String(open)); if (open) requestAnimationFrame(() => root.querySelector('.side .nav a')?.focus()); };
  root.onkeydown = (e) => { if (e.key === 'Escape' && root.classList.contains('menu-open')) { toggle(false); opener()?.focus(); } };
  const brand = () => h('a', { class: 'brand', href: '#/' }, h('img', { src: '/assets/img/mark.svg', alt: '' }), 'Gocker');
  const items = menu(), nav = h('nav', { class: 'nav', 'aria-label': t('Main menu', 'Ana menü') });
  items.forEach((m, i) => {
    if (typeof m === 'string') { const next = items.slice(i + 1).findIndex((x) => typeof x === 'string'); if (items.slice(i + 1, next < 0 ? undefined : i + 1 + next).some((x) => x[3])) nav.append(h('div', { class: 'nav-group' }, m)); }
    else if (m[3]) nav.append(h('a', { href: '#/' + (m[0] === 'home' ? '' : m[0]), 'data-id': m[0] }, glyph(m[1]), m[2]));
  });
  main = h('main', { class: 'main', id: 'main', tabindex: '-1' });
  const me = state.me, initials = (me.name || me.email).split(/\s+/).map((w) => [...w][0]).slice(0, 2).join('').toLocaleUpperCase(lang());
  const skip = h('button', { type: 'button', class: 'skip', onclick: () => (main.querySelector('h1') || main).focus() }, t('Skip the menu', 'Menüyü atla')); // for the keyboard
  fill(root, skip, h('header', { class: 'topbar' }, brand(), h('div', { class: 'row', style: 'gap:.2rem' }, themeToggle(), btn('', () => toggle(true), { icon: 'menu', kind: 'quiet icon', aria: t('Open menu', 'Menüyü aç'), expanded: 'false' }))), h('div', { class: 'scrim', onclick: () => toggle(false) }),
    h('div', { class: 'shell' }, h('aside', { class: 'side', onclick: (e) => e.target.closest('a') && toggle(false) }, h('div', { class: 'brand-row' }, brand(), themeToggle()), nav, h('div', { class: 'me' }, h('a', { href: '#/settings/profile' }, h('span', { class: 'avatar' }, initials), h('span', { class: 'grow' }, h('strong', { class: 'break' }, me.name), h('span', { class: 'small muted', style: 'display:block' }, roleName(me))))) ), main));
}
export const roleName = (x) => ({ owner: t('Owner', 'Sahip'), admin: t('Administrator', 'Yönetici'), developer: t('Developer', 'Geliştirici'), viewer: t('Viewer', 'İzleyici') })[x.roleId || x.id] || x.roleName || x.name;

// IDs and tab names. Pages put them into request addresses, where a "?" or ".." from a prepared link would change the request.
const WORD = /^[\w-]+$/;
function match(path) {
  const parts = path.split('/').filter(Boolean);
  // Fixed words win over :params, so apps/new is not an app called "new".
  let best = null;
  for (const [pattern, mod, cap, id] of routes) {
    const want = pattern.split('/').filter(Boolean), params = {};
    if (want.length !== parts.length || !want.every((w, i) => (w[0] === ':' ? WORD.test(parts[i]) && (params[w.slice(1)] = parts[i]) : w === parts[i]))) continue;
    const score = want.filter((w) => w[0] !== ':').length;
    if (!best || score > best.score) best = { mod, cap, id, params, score };
  }
  return best;
}

// load brings the file of a page. The first time it also asks for the version: after an update a new page must not run
// with the old files this tab still has in memory, so the whole panel is loaded again.
const loaded = new Set();
let started; // the version this tab began with; state.info may already be newer
async function load(name) {
  const file = import(`./pages/${name}.js`).catch(() => null);
  if (!loaded.has(name)) {
    const { version } = await get('/me').catch((e) => { throw Object.assign(e, { reload: true }); }); // a browser may not ask again for a file that failed once
    if (version !== started) { location.reload(); return new Promise(() => {}); }
  }
  const mod = await file;
  if (!mod) throw Object.assign(new Error(t('A part of the panel could not be loaded. Please try again.', 'Panelin bir parçası yüklenemedi. Lütfen tekrar deneyin.')), { reload: true });
  loaded.add(name);
  return mod;
}

async function route() {
  const my = ++seq, here = location.hash;
  page?.abort(); // ends live streams and timers of the page we leave
  page = new AbortController();
  const [path, query = ''] = location.hash.replace(/^#\/?/, '').split('?');
  const first = path.split('/')[0];
  if (['invite', 'reset', 'setup', 'login', 'forgot'].includes(first)) {
    // Links from mails end here; somebody who is signed in only sees them for invitations and resets.
    if (!state.me || first === 'invite' || first === 'reset') return gate.show(root, first, path.split('/')[1], new URLSearchParams(query), start);
    return go('/');
  }
  if (!state.me) return start();
  if (state.me.mustEnableTwoFactor && path !== 'settings/profile') return go('/settings/profile');
  if (!main?.isConnected) frame();
  const m = match(path);
  for (const a of root.querySelectorAll('.nav a')) { if (a.dataset.id === m?.id) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current'); }
  // The page that is already open stays visible while it loads again.
  const same = shown === location.hash && !!main.firstChild;
  const view = h('div', { class: 'page' }, !same && skeleton());
  if (!same) fill(main, view);
  try {
    if (!m) throw Object.assign(new Error(t('This page does not exist.', 'Böyle bir sayfa yok.')), { status: 404 });
    if (m.cap && !can(m.cap)) throw Object.assign(new Error(t('Your role does not include this page. Ask an administrator if you need it.', 'Rolünüz bu sayfayı içermiyor. Gerekiyorsa bir yöneticiye sorun.')), { status: 403 });
    const mod = await load(m.mod);
    if (my !== seq) return;
    const content = await mod.default({ params: m.params, query: new URLSearchParams(query), signal: page.signal, refresh: () => location.hash === here && route() });
    if (my !== seq) return;
    fill(view, content);
    if (same) { const refocus = keepFocus(main); fill(main, view); refocus(); }
    shown = location.hash;
    // Brings the current tab into view by moving only the strip, never the page.
    const strip = view.querySelector('.tabs'), cur = strip?.querySelector('[aria-current]');
    if (cur) { const a = strip.getBoundingClientRect(), b = cur.getBoundingClientRect(); strip.scrollLeft += b.left - a.left - (a.width - b.width) / 2; }
    const h1 = view.querySelector('h1');
    document.title = (h1?.textContent || 'Gocker') + ' · Gocker';
    if (my > 1 && !same) h1?.focus({ preventScroll: true });
  } catch (e) {
    if (my !== seq || e.name === 'AbortError' || e.status === 401) return;
    shown = null;
    fill(main, view);
    fill(view, head(e.status === 404 ? t('Not found', 'Bulunamadı') : t('This page could not be opened', 'Bu sayfa açılamadı')), note('bad', e.message), h('div', { class: 'row' }, btn(t('Try again', 'Tekrar dene'), () => (e.reload ? location.reload() : route()), { icon: 'restart' }), btn(t('Go to overview', 'Genel bakışa git'), null, { href: '#/', kind: 'quiet' })));
    document.title = view.querySelector('h1').textContent + ' · Gocker';
  }
}

export async function reloadMe() {
  state.info = await get('/me', { quiet: true });
  state.me = state.info.user;
  started ??= state.info.version;
}

async function start() {
  main = shown = null;
  try { await reloadMe(); } catch (e) {
    state.me = null;
    let err = e, needed;
    if (e.status === 401) { try { ({ needed } = await get('/setup', { quiet: true })); err = null; } catch (x) { err = x; } }
    if (err) return fill(root, h('div', { class: 'gate-form', style: 'min-height:100dvh' }, h('div', null, h('img', { src: '/assets/img/gocker.svg', alt: '', width: 220 }), h('h1', null, t('We cannot reach the panel', 'Panele ulaşamıyoruz')), note('bad', err.message), btn(t('Try again', 'Tekrar dene'), start, { icon: 'restart' }))));
    return gate.show(root, needed ? 'setup' : 'login', '', new URLSearchParams(location.hash.split('?')[1] || ''), start);
  }
  if (state.me.locale !== lang()) await setLang(state.me.locale);
  const connect = link, proof = sure;
  link = sure = null;
  if (/^#\/(login|setup|invite|reset|forgot)/.test(location.hash)) history.replaceState(null, '', '#/');
  frame();
  if (connect) {
    history.replaceState(null, '', '#/settings/profile');
    try { await post('/me/oidc', connect); toast(t('Connected. You can now sign in this way.', 'Bağlandı. Artık bu yolla da girebilirsiniz.')); } catch (e) { toast(e.message, 'bad'); }
  }
  if (proof) {
    const before = sessionStorage.getItem('gocker.sure');
    sessionStorage.removeItem('gocker.sure');
    if (before?.startsWith('#/')) history.replaceState(null, '', before);
    try { await post('/me/oidc/confirm', proof); toast(t('Thank you. Please press the button once more; we will not ask again for 10 minutes.', 'Teşekkürler. Lütfen düğmeye bir kez daha basın; 10 dakika boyunca tekrar sormayacağız.')); } catch (e) { toast(e.message, 'bad'); }
  }
  route();
}

function onSignedOut() {
  if (!state.me) return;
  state.me = null;
  page?.abort();
  document.querySelectorAll('dialog[open]').forEach((d) => d.close());
  toast(t('You were signed out. Please sign in again.', 'Oturumunuz kapandı. Lütfen tekrar giriş yapın.'));
  start();
}
// Signing out in one tab also clears what the other tabs of this browser still show.
const otherTabs = new BroadcastChannel('gocker.signout');
otherTabs.onmessage = onSignedOut;
export async function signOut() {
  await post('/auth/logout');
  otherTabs.postMessage('');
  location.hash = '';
  location.reload();
}

// Whoever has no password here signs in at the provider once more. That leaves this page, which opens again afterwards.
const proveThere = () => dialog(t('Is it really you?', 'Gerçekten siz misiniz?'), (close) => [
  h('p', { class: 'muted' }, t('This is a sensitive step. Sign in with your company account once more. You come back to this page then, but what you typed here is lost.', 'Bu hassas bir adım. Şirket hesabınızla bir kez daha giriş yapın. Ardından bu sayfaya dönersiniz, ama buraya yazdıklarınız kaybolur.')),
  h('div', { class: 'dlg-foot' }, btn(t('Cancel', 'Vazgeç'), () => close()), btn(t('Sign in again', 'Yeniden giriş yap'), async () => {
    const { url } = await post('/me/oidc/confirm/start');
    sessionStorage.setItem('gocker.sure', location.hash);
    location.assign(url);
  }, { kind: 'primary', icon: 'key' }))]);

let asking = null, looking = false, stale = null;
// A button that breaks must not look as if nothing happened. Messages without an error (such as those of a
// ResizeObserver) are harmless.
const broke = (err) => { if (err && err.name !== 'AbortError' && err.status !== 401) toast(err instanceof ApiError ? err.message : t('Something went wrong on this page. Please load it again.', 'Bu sayfada bir sorun oldu. Lütfen sayfayı yenileyin.'), 'bad'); };
addEventListener('error', (e) => broke(e.error));
addEventListener('unhandledrejection', (e) => broke(e.reason));

configure({
  onSignedOut,
  // The rule was switched on while this tab was open: read our own account again, then route() leads to the right page.
  async onTwoFactor() {
    if (looking || !state.me || state.me.mustEnableTwoFactor) return;
    looking = true;
    try { await reloadMe(); if (state.me.mustEnableTwoFactor) route(); } catch { /* the page already says what went wrong */ } finally { looking = false; }
  },
  onStale(on) {
    stale?.remove();
    stale = on ? h('div', { class: 'page', role: 'status', style: 'margin-bottom:1.5rem' }, note('warn', t('Live updates have stopped, so this page may be out of date. We keep trying.', 'Canlı güncelleme durdu, bu yüzden sayfa güncel olmayabilir. Denemeye devam ediyoruz.'))) : null;
    if (stale) main.prepend(stale);
  },
  askPassword() {
    if (state.me && !state.me.hasPassword) return asking ||= proveThere().then(() => { asking = null; return false; });
    asking ||= dialog(t('Is it really you?', 'Gerçekten siz misiniz?'), (close) => form({ label: t('Continue', 'Devam'), cancel: () => close(false), footClass: 'dlg-foot', onsubmit: async (v) => { await post('/auth/confirm', v); close(true); } },
      h('p', { class: 'muted' }, t('This is a sensitive step. Type your password once more; we will not ask again for 10 minutes.', 'Bu hassas bir adım. Parolanızı bir kez daha yazın, 10 dakika boyunca tekrar sormayacağız.')), field('password', t('Password', 'Parola'), { type: 'password', autocomplete: 'current-password' }))).then((ok) => { asking = null; return !!ok; });
    return asking;
  },
});

window.addEventListener('hashchange', () => { document.querySelectorAll('dialog[open]:not([data-sticky])').forEach((d) => d.close()); route(); });
// GitHub sends people back to the plain address of the panel. What it brings along goes to the page for repositories.
const query = new URLSearchParams(location.search);
if (['code', 'installation_id', 'setup_action'].some((k) => query.has(k))) history.replaceState(null, '', location.pathname + '#/repos?' + query);
// So does a sign-in provider, behind the #. What it brings along works once and must not stay in the address.
const back = /^#\/oidc\?/.test(location.hash) ? Object.fromEntries(new URLSearchParams(location.hash.split('?')[1])) : null;
if (back) history.replaceState(null, '', '#/');
let link = back?.state?.startsWith('link.') ? back : null; // somebody signed in connects their account
let sure = back?.state?.startsWith('sure.') ? back : null; // or shows that it is really them
// Links from mails must reach their own page; everything else first asks who is signed in.
if (/^#\/(invite|reset)(\/|$)/.test(location.hash)) route(); else if (back && !link && !sure) gate.show(root, 'oidc', back, new URLSearchParams(), start);
else start();
