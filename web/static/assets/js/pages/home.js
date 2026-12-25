import { get, live } from '../api.js';
import { t, tx, bytes, percent } from '../i18n.js';
import { h, fill, btn, card, meter, skeleton } from '../ui.js';
import { icon } from '../icons.js';
import { state, can } from '../main.js';
import { arrivalHint } from './move.js';
import { withoutPreviews } from './previews.js';
import { appState, appIcon, deployState, deployTitle, deployMeta, lookTakeover, takeoverCard } from '../parts.js';

export default async function home({ signal, refresh }) {
  watchApps(signal, refresh, 1200);
  watchUsage(signal);
  const quiet = (p) => p.catch((e) => { if (e.name === 'AbortError' || e.status === 401) throw e; return null; });
  // The check can take many seconds when it has to look again. The page waits for it only a moment and fills it in later.
  const safety = can('security.view') && quiet(get('/security', { signal }));
  const panel = can('settings.manage') && can('host.run') && lookTakeover(signal), soon = () => new Promise((done) => setTimeout(done, 300));
  const [apps, deployments, system, , access, backups, repos, move, , channels, alerts] = await Promise.all([
    get('/apps', { signal }), get('/deployments?limit=6', { signal }),
    can('monitoring.view') ? quiet(get('/system', { signal })) : null, safety && Promise.race([safety, soon()]),
    can('network.manage') ? quiet(get('/access', { signal })) : null, can('backups.manage') ? quiet(get('/backups', { signal })) : null, quiet(get('/repos', { signal })), can('*') ? quiet(get('/backups/move', { signal })) : null, panel && Promise.race([panel, soon()]),
    can('alerts.manage') ? quiet(get('/channels', { signal })) : null,
    can('monitoring.view') ? quiet(get('/alerts', { signal })) : null,
  ]);
  const [items] = withoutPreviews(apps.items), bad = items.filter((a) => ['crashed', 'failed'].includes(a.state)), busy = items.filter((a) => a.state === 'deploying');
  const lost = items.filter((a) => a.unchecked && a.state === 'running'), warned = alerts?.rules.some((r) => r.firing || r.servers.some((s) => s.firing));
  const saved = new Map(); // the newest backup of every app and of the panel, they come newest first
  for (const b of backups?.items || []) if (b.status !== 'running' && !saved.has(b.kind + b.appId)) saved.set(b.kind + b.appId, b);
  const unsaved = [...saved.values()].some((b) => b.status === 'failed' && (!b.appId || apps.items.some((x) => x.id === b.appId))); // nobody can make a new one of a deleted app

  const name = state.me.name.split(' ')[0];
  const [title, text] = !items.length ? [t('Hello {0}, what shall we put online?', 'Merhaba {0}, neyi yayına alalım?', name), t('Pick your code from GitHub or start with a ready-made app. Gocker does the rest.', "GitHub'daki kodunuzu seçin ya da hazır bir uygulamayla başlayın. Gerisini Gocker halleder.")]
    : bad.length ? [bad.length === 1 ? t('{0} needs your attention', '{0} ilginizi bekliyor', bad[0].name) : t('{0} apps need your attention', '{0} uygulama ilginizi bekliyor', bad.length), tx(bad[0].health) || t('Open it to see what happened.', 'Ne olduğunu görmek için açın.')]
      : lost.length ? [lost.length === 1 ? t('{0} cannot be checked', '{0} kontrol edilemiyor', lost[0].name) : t('{0} apps cannot be checked', '{0} uygulama kontrol edilemiyor', lost.length), tx(lost[0].health)]
      : busy.length ? [t('A new version is on its way', 'Yeni sürüm yolda'), busy.map((a) => a.name).join(', ')]
        : warned ? [t('There is a warning', 'Bir uyarı var'), t('Look under “Warn me when” on the page Resources.', 'Kaynaklar sayfasındaki “Şu durumda uyar” bölümüne bakın.')]
        : unsaved ? [t('A backup failed', 'Bir yedek alınamadı'), t('The page Backups says why.', 'Nedeni Yedekler sayfasında yazıyor.')]
        : [t('All your apps are fine', 'Uygulamalarınızın hepsi iyi'), t('Nothing needs you right now.', 'Şu an yapmanız gereken bir şey yok.')];
  const lead = h('p', null, text), check = h('section', { class: 'card' }, h('h2', null, t('Security check', 'Güvenlik kontrolü')), skeleton());
  if (safety) safety.then((s) => {
    if (!s) { check.hidden = true; return; }
    const urgent = s.items.filter((c) => c.status === 'bad');
    if (urgent.length && items.length && !bad.length && !lost.length && !busy.length && !warned && !unsaved) fill(lead, t('The machine has something to fix, see the security check.', 'Makinede düzeltilmesi gereken bir şey var, güvenlik kontrolüne bakın.'));
    check.lastChild.replaceWith(h('div', { class: 'stack' }, h('div', { class: 'row' }, h('span', { class: 'stat' }, h('span', { class: 'value' }, s.score), h('span', { class: 'muted' }, ' / 100'))), urgent.length ? urgent.slice(0, 3).map((c) => h('div', { class: 'row', style: 'flex-wrap:nowrap' }, h('span', { class: 'tag bad' }, t('Fix', 'Düzelt')), [(s.servers || []).find((x) => x.id === c.group)?.name, tx(c.title)].filter(Boolean).join(': '))) : h('p', { class: 'muted' }, t('No urgent problem found.', 'Acil bir sorun bulunmadı.')), h('a', { href: '#/security' }, t('Open the check', 'Kontrolü aç'))));
  }).catch(() => {}); // the page was left
  const convert = h('div', { style: 'display:contents' });
  if (panel) panel.then((r) => fill(convert, takeoverCard(r, !items.length))).catch(() => {});

  return [
    h('section', { class: 'hero' }, h('div', null, h('h1', { tabindex: '-1' }, title), lead, h('div', { class: 'row', style: 'margin-top:1.1rem' }, bad.length ? btn(t('See what happened', 'Ne olduğuna bak'), null, { href: '#/apps/' + bad[0].id, kind: 'primary' }) : lost.length ? btn(t('See more', 'Ayrıntılara bak'), null, { href: '#/apps/' + lost[0].id, kind: 'primary' }) : items.length && !busy.length && warned ? btn(t('See the warning', 'Uyarıya bak'), null, { href: '#/monitoring', kind: 'primary' }) : items.length && !busy.length && unsaved ? btn(t('See the backups', 'Yedeklere bak'), null, { href: '#/backups', kind: 'primary' }) : can('apps.create') && btn(t('New app', 'Yeni uygulama'), null, { href: '#/apps/new', kind: 'primary', icon: 'plus' }))), h('img', { src: '/assets/img/gocker.svg', alt: '' })),
    arrivalHint(move?.arrival), convert,
    checklist({ items, repos, access, backups, channels }),
    items.length ? h('section', { class: 'stack' }, h('div', { class: 'between' }, h('h2', null, t('Apps', 'Uygulamalar')), h('a', { href: '#/apps' }, t('See all', 'Tümünü gör'))), h('div', { class: 'grid' }, items.slice(0, 6).map(appCard))) : null,
    h('div', { class: 'grid two' },
      system && card(t('This machine', 'Bu makine'), h('div', { class: 'stack' },
        gauge(t('Processor', 'İşlemci'), system.now.cpu, percent(system.now.cpu)),
        gauge(t('Memory', 'Bellek'), system.now.memUsed / system.memoryTotal * 100, `${bytes(system.now.memUsed)} / ${bytes(system.memoryTotal)}`),
        gauge(t('Disk', 'Disk'), system.now.diskUsed / system.diskTotal * 100, `${bytes(system.now.diskUsed)} / ${bytes(system.diskTotal)}`),
        h('a', { href: '#/monitoring' }, t('See the history', 'Geçmişi gör')))),
      safety && check),
    deployments.items.length ? h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Latest versions', 'Son sürümler'))), h('div', { class: 'list' }, deployments.items.map((d) => h('a', { href: `#/apps/${d.appId}/versions/${d.id}` }, h('div', { class: 'grow' }, h('div', { class: 'break' }, h('strong', null, d.appName), ' · ', deployTitle(d)), h('div', { class: 'small muted' }, deployMeta(d))), deployState(d))))) : null,
  ];
}

// watchApps calls refresh soon after an app changed, and after the connection was gone for a while. Pages call it
// before they ask for their data, so that no change falls in between.
// While a question is open it waits, so nothing disappears under the person's hands.
let caughtUp = 0;
export function watchApps(signal, refresh, ms, appId) {
  const soon = debounce(() => { if (signal.aborted) return; if (document.querySelector('dialog[open]')) soon(); else refresh(); }, ms);
  const asked = Date.now();
  let first = true;
  live('/events', { open: () => {
    // In a tab that was opened in the background the first connection comes long after the data. At most every 30
    // seconds, or on a very slow line each load would ask for the next one.
    const late = first && Date.now() - asked > 1500 && Date.now() - caughtUp > 30000;
    if (late) caughtUp = Date.now();
    if (late || !first) soon();
    first = false;
  }, status: (e) => { if (!appId || e.appId === appId) soon(); } }, signal);
}

const gauge = (label, value, text) => h('div', { class: 'stack-s' }, h('div', { class: 'between small' }, h('span', null, label), h('span', { class: 'num muted' }, text)), meter(value, label));

// usageRow is the processor and memory an app uses right now. It is empty while the app does not run.
let figures = new Map();
function usageRow(id) {
  const row = h('div', { class: 'use small', 'data-use': id });
  drawUsage(row);
  return row;
}
function drawUsage(row) {
  const u = figures.get(row.dataset.use);
  row.hidden = !u;
  if (!u) return row.replaceChildren();
  const part = u.memoryLimit ? u.memoryBytes / u.memoryLimit * 100 : 0;
  fill(row, h('span', null, h('span', { class: 'faint' }, t('Processor', 'İşlemci')), h('strong', { class: 'num' }, percent(u.cpuPercent))),
    h('span', null, h('span', { class: 'faint' }, t('Memory', 'Bellek')), h('strong', { class: 'num' }, bytes(u.memoryBytes)), u.memoryLimit > 0 && h('span', { class: 'faint num' }, '/ ' + bytes(u.memoryLimit))),
    u.memoryLimit > 0 && meter(part, t('Memory', 'Bellek')));
}

// watchUsage keeps the figures on all cards of the page fresh, for as long as somebody can see them.
export function watchUsage(signal) {
  let timer;
  const look = async () => {
    clearTimeout(timer);
    const r = document.hidden ? null : await get('/metrics/apps', { signal, quiet: true }).catch(() => null);
    if (signal.aborted) return;
    if (r) { figures = new Map(r.items.map((u) => [u.appId, u])); document.querySelectorAll('[data-use]').forEach(drawUsage); }
    timer = setTimeout(look, 10000);
  };
  const back = () => { if (!document.hidden) look(); };
  document.addEventListener('visibilitychange', back, { signal });
  signal.addEventListener('abort', () => clearTimeout(timer));
  look();
}

export const appCard = (a) => h('a', { class: 'card stack-s', href: '#/apps/' + a.id }, h('div', { class: 'row', style: 'flex-wrap:nowrap' }, appIcon(a), h('div', { class: 'grow' }, h('h3', { class: 'break' }, a.name), h('div', { class: 'small muted break' }, a.preview.title || (a.url ? a.url.replace(/^https?:\/\//, '') : a.repoName || a.image), a.serverName && ' · ' + a.serverName))), a.tags.length > 0 && h('div', { class: 'row', style: 'gap:.35rem' }, a.tags.map((x) => h('span', { class: 'tag' }, x))), h('div', { class: 'between' }, appState(a), a.current && h('span', { class: 'small faint' }, t('version {0}', 'sürüm {0}', a.current.number))), usageRow(a.id));

// Keeping "Only this machine" is a choice too. The access page remembers here that it was made.
const decided = () => { try { return !!localStorage.getItem('gocker.access'); } catch { return false; } };

// The first steps for somebody new. It disappears once everything is done.
function checklist({ items, repos, access, backups, channels }) {
  const steps = [ // whoever has an app without GitHub may not need it
    can('repos.manage') && [repos?.items.length > 0 || items.length > 0, 'github', t('Connect GitHub', "GitHub'ı bağlayın"), t('So new code goes online by itself.', 'Yeni kodunuz kendiliğinden yayına çıksın.'), '#/repos'],
    can('apps.create') && [items.length > 0, 'rocket', t('Publish your first app', 'İlk uygulamanızı yayınlayın'), t('From your code or ready-made.', 'Kendi kodunuzdan ya da hazır olarak.'), '#/apps/new'],
    [state.me.twoFactor, 'phone', t('Turn on two-step sign-in', 'İki adımlı girişi açın'), t('A stolen password is then not enough.', 'Parolanız çalınsa bile yetmez.'), '#/settings/profile'],
    access && [access.mode !== 'local' || decided(), 'tunnel', t('Choose how you reach the panel', 'Panele nasıl ulaşacağınızı seçin'), t('Privately from your phone and laptop.', 'Telefon ve bilgisayarınızdan, özel olarak.'), '#/access'],
    channels && [channels.items.some((c) => c.enabled), 'bell', t('Choose where Gocker tells you when something breaks', 'Bir şey bozulduğunda nereye haber verileceğini seçin'), t('By mail, in a chat or on your phone.', 'E-postayla, bir sohbette ya da telefonunuzda.'), '#/notifications/channels'],
    backups && can('*') && [backups.schedule.panel && (backups.schedule.all || !backups.left.length), 'archive', t('Turn on daily backups', 'Günlük yedeği açın'), backups.schedule.panel ? t('Some apps that keep data are in no backup yet.', 'Veri saklayan bazı uygulamalar henüz hiçbir yedekte yok.') : t('For the day something goes wrong.', 'Bir gün bir şey ters giderse diye.'), '#/backups'],
  ].filter(Boolean);
  const left = steps.filter((s) => !s[0]);
  if (!left.length) return null;
  return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('First steps', 'İlk adımlar')), h('span', { class: 'muted small num' }, `${steps.length - left.length} / ${steps.length}`)), h('div', { class: 'list' }, left.map(([, ic, title, text, href]) => h('a', { href }, h('span', { class: 'tile warm' }, icon(ic)), h('div', { class: 'grow' }, h('h3', null, title), h('div', { class: 'small muted' }, text)), icon('next')))));
}

export function debounce(fn, ms) { let id; return () => { clearTimeout(id); id = setTimeout(fn, ms); }; }
