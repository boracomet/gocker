// The security scan of one app, its code and its images, and the list of all apps on the security page.
import { get, post, put } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, fill, btn, card, note, form, check, empty, status, toast, keepFocus } from '../ui.js';
import { can } from '../main.js';

const LEVELS = ['critical', 'high', 'medium', 'low'];
const level = (l) => ({ critical: ['bad', t('Urgent', 'Acil')], high: ['bad', t('Serious', 'Ciddi')], medium: ['warn', t('Medium', 'Orta')], low: ['', t('Minor', 'Küçük')] })[l] || ['', l];
const kinds = () => ({ secret: t('Passwords and keys in the code', 'Kodda kalmış parola ve anahtarlar'), package: t('Packages with known holes', 'Bilinen açığı olan paketler'), dockerfile: 'Dockerfile' });

export function countTags(c) {
  const some = LEVELS.filter((l) => c?.[l] > 0);
  return some.length ? some.map((l) => h('span', { class: 'tag ' + level(l)[0] }, `${c[l]} ${level(l)[1].toLowerCase()}`)) : h('span', { class: 'tag ok' }, t('Nothing found', 'Bir şey bulunmadı'));
}

const parts = (versions) => (versions || '').split(',').map((v) => v.trim()).filter(Boolean);
// compare orders versions well enough to name the highest: 1.10 after 1.9, and 2.0.0 after 2.0.0-rc.1.
function compare(a, b) {
  const [x, y] = [a, b].map((v) => v.replace(/^v/, '').split(/[.+-]/));
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    if (x[i] === y[i]) continue;
    const [n, m] = [x[i] ?? '0', y[i] ?? '0'].map((p) => (/^\d/.test(p) ? parseInt(p, 10) : -1));
    if (n !== m) return n - m;
    if (x[i] !== undefined && y[i] !== undefined) return /^\d+$/.test(x[i]) ? 1 : /^\d+$/.test(y[i]) ? -1 : x[i].localeCompare(y[i], 'en', { numeric: true }); // deb12u10 after deb12u9
  }
  return 0;
}
// byPackage puts the holes of one package together, because one old package can have dozens and one update closes them.
function byPackage(list) {
  const packs = new Map();
  for (const f of list) packs.set(f.package, [...(packs.get(f.package) || []), f]);
  return [...packs].map(([name, all]) => ({ name: name === 'stdlib' ? 'Go' : name, all, severity: LEVELS.find((l) => all.some((f) => f.severity === l)), versions: [...new Set(all.flatMap((f) => parts(f.version)))].sort(compare), fixedIn: all.flatMap((f) => parts(f.fixedIn)).sort(compare).at(-1) || '', open: all.filter((f) => !f.fixedIn).length }));
}

// codeScan is the "Security scan" tab of an app.
export async function codeScan(app, signal) {
  const box = h('div', { class: 'stack-l' }), manage = app.level === 'manage', ownCode = app.source === 'git' || app.source === 'upload';
  const unfolded = new Set(); // what the person opened stays open when the list is drawn again
  let timer, failed = false;
  signal.addEventListener('abort', () => clearTimeout(timer));
  async function load() {
    clearTimeout(timer);
    const s = document.hidden && box.firstChild ? null : await get(`/apps/${app.id}/scan`, { signal });
    if (signal.aborted) return;
    if (s) { failed = false; draw(s); }
    if (!s || s.status === 'running') timer = setTimeout(poll, 3000);
  }
  // One failed question does not end the watching, because the scan goes on without us. The message comes only once.
  const poll = () => load().catch((e) => {
    if (e.name === 'AbortError' || e.status === 401) return;
    if (!failed) toast(e.message, 'bad');
    failed = true;
    timer = setTimeout(poll, 10000);
  });
  const start = async () => { await post(`/apps/${app.id}/scan`); await poll(); };
  function draw(s) {
    const open = s.findings.filter((f) => !f.ignored), ignored = s.findings.filter((f) => f.ignored), again = btn(t('Scan now', 'Şimdi tara'), start, { icon: 'shield', kind: 'primary' });
    if (s.status === 'unsupported') return fill(box, h('div', { class: 'card' }, empty(t('Nothing to scan', 'Taranacak bir şey yok'), t('This app has neither code of yours nor an image.', 'Bu uygulamada ne sizin kodunuz ne de bir imaj var.'))));
    if (s.status === 'never') return fill(box, h('div', { class: 'card' }, empty(t('Not scanned yet', 'Henüz taranmadı'), ownCode ? t('We look for passwords left in the code, risky build settings, and packages with known holes in the code and in the image.', 'Kodda unutulmuş parolalara, riskli kurulum ayarlarına, kodda ve imajda açığı bilinen paketlere bakarız.') : t('We look for packages with known holes in the image this app runs from.', 'Bu uygulamanın çalıştığı imajda açığı bilinen paketlere bakarız.'), again)));
    const refocus = keepFocus(box);
    fill(box,
      h('section', { class: 'card stack' }, h('div', { class: 'between' }, h('div', { class: 'row' }, s.status === 'running' ? status('busy', t('Scanning…', 'Taranıyor…')) : countTags(s.counts), s.truncated && h('span', { class: 'tag warn' }, t('not complete', 'eksik'))), s.status !== 'running' && again),
        h('p', { class: 'small muted' }, [s.finishedAt && t('Last scan: {0}', 'Son tarama: {0}', ago(s.finishedAt)), s.commitSha && s.commitSha.slice(0, 7), s.files && t('{0} files', '{0} dosya', s.files), s.packages && t('{0} packages', '{0} paket', s.packages)].filter(Boolean).join(' · ')),
        s.status === 'failed' && note('bad', tx(s.error) || t('The scan could not finish.', 'Tarama tamamlanamadı.')), (s.notes || []).map((n) => note('warn', tx(n))),
        s.truncated && !s.notes?.length && note('warn', t('The scan reached a limit, so there may be more than this list shows.', 'Tarama bir sınıra ulaştı; bu listede olmayan başka bulgular da olabilir.')),
        !s.online && (s.packages > 0 || s.images.some((i) => i.packages > 0)) && note('info', t('Packages were not compared with the list of known holes. That needs a question to osv.dev, which an administrator can allow on the security page.', 'Paketler bilinen açıklar listesiyle karşılaştırılmadı. Bunun için osv.dev’e sorulması gerekir; bir yönetici güvenlik sayfasından izin verebilir.'))),
      Object.entries(kinds()).map(([kind, name]) => group(name, open.filter((f) => f.kind === kind))),
      s.images.map((i) => image(i, open.filter((f) => f.kind === 'image' && f.file === i.file), s.online)),
      s.images.some((i) => i.packages > 0) && h('p', { class: 'small muted' }, t('Only the packages of the system in an image are compared, not the programs that were copied into it.', 'Yalnızca imajdaki sistemin paketleri karşılaştırılır, imaja sonradan kopyalanan programlar değil.')),
      ignored.length > 0 && fold(' ignored', {}, h('summary', null, t('Ignored ({0})', 'Yok sayılanlar ({0})', ignored.length)), group(null, ignored)));
    refocus();
  }
  const fold = (key, props, ...c) => h('details', { ...props, open: unfolded.has(key), ontoggle: (e) => (e.currentTarget.open ? unfolded.add(key) : unfolded.delete(key)) }, c);
  const line = (title, sub, severity) => h('summary', { style: 'color:inherit;font-weight:400' }, h('span', { class: 'between', style: 'display:inline-flex;width:calc(100% - 1.4rem);vertical-align:middle' }, h('span', { class: 'break' }, h('strong', null, title), h('span', { class: 'small muted', style: 'display:block' }, sub)), h('span', { class: 'tag ' + level(severity)[0] }, level(severity)[1])));
  const update = (versions, fixedIn) => versions + (fixedIn ? ' → ' + fixedIn : '');
  const worst = (a, b) => LEVELS.indexOf(a.severity) - LEVELS.indexOf(b.severity);
  const alone = (f) => !f.package || f.advisory?.startsWith('MAL-'); // a harmful package must go, no update helps
  const rows = (list) => h('div', { class: 'list' }, [...list.filter(alone), ...byPackage(list.filter((f) => !alone(f)))].sort(worst).map((x) => (!x.all ? finding(x) : x.all.length === 1 ? finding(x.all[0]) : pack(x))));
  const group = (name, list) => list.length > 0 && h('section', { class: 'card flush' }, name && h('div', { class: 'between' }, h('h2', null, name)), rows(list));
  const image = (i, list, asked) => {
    const waiting = LEVELS.reduce((n, l) => n + i.unfixed[l], 0), grave = i.unfixed.critical + i.unfixed.high, compared = asked && i.packages > 0 && !tx(i.note);
    return h('section', { class: 'card flush' }, h('div', { class: 'stack-s', style: 'padding:1.1rem 1.25rem ' + (list.length ? '.4rem' : '1.1rem') }, h('h2', { class: 'break' }, i.service ? t('Image of {0}', '{0} imajı', i.service) : t('The image it runs from', 'Çalıştığı imaj')),
      h('p', { class: 'small muted break' }, [i.name || t('built by Gocker', 'Gocker kurdu'), i.system, i.packages > 0 && t('{0} packages', '{0} paket', i.packages)].filter(Boolean).join(' · ')),
      tx(i.note) && h('p', { class: 'small' }, tx(i.note)),
      compared && !list.length && h('p', null, t('No known hole that could be closed today.', 'Bugün kapatılabilecek bilinen bir açık yok.')),
      compared && waiting > 0 && h('p', { class: 'small muted' }, t('{0} more known holes have no fix yet, {1} of them urgent or serious. You cannot do anything about them today. We ask again every day and list them here once there is a fix.', 'Bilinen {0} açık için daha düzeltme çıkmadı; {1} tanesi acil ya da ciddi. Bunlar için bugün yapabileceğiniz bir şey yok. Her gün yeniden sorarız, düzeltmesi çıkan burada listelenir.', waiting, grave))),
    list.length > 0 && rows(list));
  };
  const pack = (p) => fold((p.all[0].ignored ? ' ignored ' : '') + p.name, { style: 'display:block' },
    line(p.name, [update(p.versions.join(', '), p.fixedIn), t('{0} known holes', 'bilinen {0} açık', p.all.length), p.open > 0 && t('{0} without a fix so far', '{0} tanesinin henüz düzeltmesi yok', p.open)].filter(Boolean).join(' · '), p.severity),
    h('div', { style: 'padding-left:1.1rem' }, p.fixedIn && h('p', null, tx(p.all.find((f) => parts(f.fixedIn).includes(p.fixedIn)).fix)), h('div', { class: 'list' }, p.all.sort(worst).map((f) => finding(f, true)))));
  const finding = (f, nested) => fold(f.key, { style: 'display:block' + (nested ? ';padding-inline:0' : '') },
    line(nested ? f.advisory || tx(f.title) : tx(f.title), f.package ? (nested ? '' : f.package + ' ') + update(f.version, f.fixedIn) : f.file + (f.line ? ':' + f.line : ''), f.severity),
    h('div', { class: 'stack-s', style: 'padding-left:1.1rem' }, h('p', { class: 'muted' }, tx(f.detail)), h('p', null, tx(f.fix)), f.package && f.kind !== 'image' && h('p', { class: 'small muted break' }, t('Found in {0}', 'Bulunduğu dosya: {0}', f.file)), h('div', { class: 'row' }, f.link && btn(f.advisory || t('Read more', 'Ayrıntılar'), null, { href: f.link, target: '_blank', icon: 'open', kind: 's' }), manage && btn(f.ignored ? t('Show it again', 'Yeniden göster') : t('Ignore this', 'Bunu yok say'), async () => { await post(`/apps/${app.id}/scan/ignore`, { key: f.key, ignored: !f.ignored }); await poll(); }, { kind: 's quiet' }))));
  await load();
  return box;
}

// scanOverview is the part of the security page about the apps.
export async function scanOverview(signal) {
  const admin = can('settings.manage');
  const [list, settings] = await Promise.all([get('/scans', { signal }), admin ? get('/scan/settings', { signal }) : null]);
  if (!list.items.length && !admin) return null;
  return [
    list.items.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Scans of your apps', 'Uygulama taramaları'))), h('div', { class: 'list' }, list.items.map((x) => h('a', { href: `#/apps/${x.appId}/scan` }, h('div', { class: 'grow' }, h('strong', { class: 'break' }, x.appName), h('div', { class: 'small muted' }, x.finishedAt ? t('scanned {0}', 'tarandı: {0}', ago(x.finishedAt)) : t('not scanned yet', 'henüz taranmadı'))), h('div', { class: 'row' }, x.status === 'running' ? status('busy', t('Scanning…', 'Taranıyor…')) : x.status === 'failed' ? status('bad', t('Could not scan', 'Taranamadı')) : x.finishedAt > 0 && countTags(x.counts)))))),
    admin && card(t('Scan settings', 'Tarama ayarları'), form({ class: 'narrow', onsubmit: async (v) => { await put('/scan/settings', v); toast(t('Saved', 'Kaydedildi')); } },
      check('afterDeploy', t('Scan every new version', 'Her yeni sürümü tara'), settings.afterDeploy, t('In the background, it does not slow down publishing.', 'Arka planda çalışır, yayınlamayı yavaşlatmaz.')),
      check('online', t('Compare packages with the list of known holes', 'Paketleri bilinen açıklar listesiyle karşılaştır'), settings.online, t('Sends the names and versions of the packages in your code and images to osv.dev, a free public service. Your code is never sent.', 'Kodunuzdaki ve imajlarınızdaki paketlerin adını ve sürümünü ücretsiz ve herkese açık osv.dev hizmetine gönderir. Kodunuz asla gönderilmez.')))),
  ];
}
