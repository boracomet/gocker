// Pieces that several pages about apps share.
import { get } from './api.js';
import { t, tx, ago, duration, around, bytes } from './i18n.js';
import { h, fill, btn, status, dialog, toast, note, form, field, check, card, chart } from './ui.js';
import { icon } from './icons.js';

export const appState = (a) => a.unchecked && a.state === 'running' ? status('warn', t('Cannot be checked', 'Kontrol edilemiyor')) : status(...({
  running: ['ok', t('Running', 'Çalışıyor')], stopped: ['', t('Stopped', 'Durduruldu')], sleeping: ['', t('Sleeping', 'Uyuyor')], deploying: ['busy', t('Publishing', 'Yayınlanıyor')],
  crashed: ['bad', t('Keeps crashing', 'Sürekli çöküyor')], failed: ['bad', t('Could not start', 'Başlatılamadı')], new: ['', t('Not published yet', 'Henüz yayınlanmadı')],
}[a.state] || ['', a.state]));

export const deployState = (d) => status(...({
  queued: ['busy', t('Waiting', 'Sırada')], building: ['busy', t('Building', 'Hazırlanıyor')], starting: ['busy', t('Starting', 'Başlatılıyor')], waiting: ['warn', d.waitsFor === 'freeze' ? t('Goes live later', 'Sonra yayına girecek') : t('Waits for approval', 'Onay bekliyor')], live: ['ok', t('Live', 'Yayında')], trial: ['ok', t('On trial', 'Deneniyor')],
  replaced: ['', t('Earlier version', 'Önceki sürüm')], failed: ['bad', t('Failed', 'Başarısız')], canceled: ['', t('Canceled', 'İptal edildi')], superseded: ['', t('Skipped for a newer one', 'Yenisi geldiği için atlandı')], skipped: ['', t('Not needed', 'Gerekmedi')],
}[d.status] || ['', d.status]));
export const isBusy = (d) => ['queued', 'building', 'starting'].includes(d?.status);

export const trigger = (d) => ({ manual: t('by hand', 'elle'), push: t('new code on GitHub', "GitHub'a yeni kod geldi"), poll: t('new code found', 'yeni kod bulundu'), rollback: t('went back', 'geri dönüş'), promote: t('tried in another app', 'başka bir uygulamada denendi'), create: t('first version', 'ilk sürüm'), config: t('settings changed', 'ayar değişikliği'), move: t('moved', 'taşındı'), arrive: t('with the panel', 'panelle birlikte'), takeover: t('from the old panel', 'eski panelden'), image: t('newer image', 'daha yeni imaj') })[d.trigger] || d.trigger;
export const deployTitle = (d) => d.trigger === 'move' ? t('Moved to another machine', 'Başka makineye taşındı') : d.trigger === 'arrive' && !d.commitMessage ? t('Came here with the panel', 'Panelle birlikte geldi') : d.trigger === 'takeover' ? t('Taken over from the old panel', 'Eski panelden devralındı') : d.commitMessage || (d.trigger === 'rollback' ? t('Back to an earlier version', 'Önceki bir sürüme dönüş') : t('Version {0}', 'Sürüm {0}', d.number));
export const deployMeta = (d) => [trigger(d), d.branch?.startsWith('refs/tags/') && d.branch.slice(10), d.commitSha && d.commitSha.slice(0, 7), d.createdByName, ago(d.createdAt), d.finishedAt && d.startedAt && duration(d.finishedAt - d.startedAt)].filter(Boolean).join(' · ');

export const noPort = () => t('Leave it empty if the program does not listen on a port, as most bots do.', 'Program bir port dinlemiyorsa boş bırakın; botların çoğu dinlemez.');

export const publicOnly = () => t('For a private image, an administrator adds its registry under Settings → Private images first.', 'Özel bir imaj için bir yönetici önce deposunu Ayarlar → Özel imajlar bölümünden ekler.');

export const appIcon = (a) => h('span', { class: 'tile' + (a.source === 'template' ? ' warm' : '') }, icon(a.driver === 'compose' ? 'stack' : a.source === 'git' ? 'code' : a.source === 'upload' ? 'folder' : a.web ? 'globe' : a.source === 'template' ? 'database' : 'box'));

// readOnly shows form fields that this person may look at but not change.
export const readOnly = (...c) => h('fieldset', { class: 'form', disabled: true, style: 'border:0;padding:0;margin:0;min-width:0' }, c);

// certTerms belongs wherever https is switched on, because that asks Let's Encrypt, or the authority from the settings,
// for a certificate.
export const certTerms = () => around(t('Using https accepts the {0}, or those of the authority chosen in the settings.', 'https kullanarak {0} ya da ayarlarda seçilen kurumun koşullarını kabul etmiş olursunuz.'), h('a', { href: 'https://letsencrypt.org/repository/', target: '_blank', rel: 'noopener' }, t('terms of Let’s Encrypt', 'Let’s Encrypt koşullarını')));
// portProblems are the reasons why the proxy could not open its ports, as warnings.
export const portProblems = (...texts) => texts.map(tx).filter(Boolean).map((text) => note('warn', text));

const KEY = /^[A-Za-z_][A-Za-z0-9_]*$/;
// Build tools write variables with these names into the public pages, so calling them secret would be wrong.
const PUBLIC = /^(NEXT_PUBLIC_|NUXT_PUBLIC_|PUBLIC_|VITE_|REACT_APP_|VUE_APP_|GATSBY_)/;
// envEditor edits variables. items: [{key, value, secret, build}]. get() returns them; an untouched stored secret comes back as null.
// building: the app is built in a container, where a secret is only there when somebody says so.
// shared are the variables of the panel that may be given to this app.
export function envEditor(items = [], stored = false, building = false, shared = []) {
  const rows = h('div', { class: 'stack-s' }), box = h('div', { class: 'stack-s' });
  const row = (v = { key: '', value: '', secret: false }, old = false) => {
    const key = h('input', { class: 'input mono', placeholder: 'DATABASE_URL', value: v.key, 'aria-label': t('Name', 'Ad'), spellcheck: 'false', autocapitalize: 'off' });
    const hiddenValue = old && v.secret, from = v.shared;
    // A one-line field drops line breaks, so a longer value (a private key) is kept aside until it is changed.
    const long = /[\r\n]/.test(v.value || '') ? v.value : null;
    const value = from ? h('div', { class: 'small muted break' }, t('from the shared variable {0}', 'ortak değişkenden: {0}', from)) : h('input', { class: 'input mono', value: v.value || '', type: v.secret ? 'password' : 'text', autocomplete: 'off', placeholder: hiddenValue ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : '', 'aria-label': t('Value', 'Değer'), spellcheck: 'false' });
    const secret = h('input', { type: 'checkbox', checked: v.secret, disabled: hiddenValue || !!from, onchange: () => { value.type = secret.checked ? 'password' : 'text'; tell(); } });
    const build = h('input', { type: 'checkbox', checked: v.build }), also = building && h('label', { class: 'row small nowrap', style: 'gap:.35rem' }, build, t('While building too', 'Hazırlanırken de'));
    // Names such as VITE_… are in the build anyway.
    const tell = () => { if (also) also.hidden = !secret.checked || PUBLIC.test(key.value.trim()); };
    key.addEventListener('input', tell);
    tell();
    const e = h('div', { class: 'env-row' }, h('div', null, key), h('div', null, value), h('div', { class: 'stack-s' }, h('label', { class: 'row small nowrap', style: 'gap:.35rem' }, secret, t('Secret', 'Gizli')), also), btn('', () => e.remove(), { icon: 'trash', kind: 'quiet icon s', aria: t('Remove', 'Kaldır') }));
    const start = value.value;
    e.read = () => from ? { key: key.value.trim(), value: null, secret: !!v.secret, shared: from, ...(building && { build: !!v.secret && build.checked }) } : ({ key: key.value.trim(), ...(stored && { shared: '' }), value: hiddenValue && !value.value ? null : long !== null && value.value === start ? long : value.value, secret: secret.checked, ...(building && { build: secret.checked && build.checked }) });
    rows.append(e);
    return key;
  };
  items.forEach((v) => row(v, stored));
  const paste = () => dialog(t('Paste a .env file', '.env dosyası yapıştırın'), (close) => {
    const area = h('textarea', { class: 'input mono', rows: 10, placeholder: 'API_KEY=…\nDEBUG=false', 'aria-label': '.env' });
    return [h('p', { class: 'muted' }, t('One NAME=value per line. They are kept secret, except names such as VITE_… or NEXT_PUBLIC_…, which end up in public pages anyway.', 'Her satıra bir AD=değer. Gizli tutulurlar; yalnızca VITE_… ya da NEXT_PUBLIC_… gibi adlar gizlenmez, çünkü onlar zaten herkese açık sayfalara yazılır.')), area, h('div', { class: 'dlg-foot' }, btn(t('Add them', 'Ekle'), () => close(area.value), { kind: 'primary' }))];
  }).then((text) => { for (const v of envFrom(text || '')) { [...rows.children].find((r) => r.read().key === v.key)?.remove(); row(v); } });
  const choose = () => dialog(t('Use a shared variable', 'Ortak değişken kullan'), (close) => form({ footClass: 'dlg-foot', label: t('Add', 'Ekle'), cancel: () => close(), onsubmit: (v) => close(v.shared) },
    field('shared', t('Shared variable', 'Ortak değişken'), { options: shared.map((v) => [v.key, v.key]), help: t('The app gets it under the same name; you can change the name afterwards.', 'Uygulama onu aynı adla alır; adı sonra değiştirebilirsiniz.') }))).then((key) => { const v = shared.find((x) => x.key === key); if (v) row({ key, secret: v.secret, shared: key }); });
  fill(box, rows, h('div', { class: 'row' }, btn(t('Add a variable', 'Değişken ekle'), () => row().focus(), { icon: 'plus', kind: 's' }), shared.length > 0 && btn(t('Use a shared one', 'Ortak olanı kullan'), choose, { kind: 's quiet' }), btn(t('Paste .env', '.env yapıştır'), paste, { kind: 's quiet' })));
  return { el: box, get() {
    const list = [...rows.children].map((r) => r.read()).filter((v) => v.key || v.value);
    const bad = list.find((v) => !KEY.test(v.key));
    if (bad) throw new Error(t('"{0}" cannot be a variable name. Use letters, digits and _.', '"{0}" değişken adı olamaz. Harf, rakam ve _ kullanın.', bad.key));
    return list;
  } };
}
// envFrom makes variables from a .env file.
export const envFrom = (text) => [...new Map(parseEnv(text).map(([key, value]) => [key, { key, value, secret: !PUBLIC.test(key) }])).values()];
export function parseEnv(text) {
  const out = [], line = /^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*=[ \t]*(?:"((?:[^"\\]|\\[^])*)"|'([^']*)'|([^\r\n]*))/gm;
  for (const [, key, double, single, plain] of text.matchAll(line)) {
    out.push([key, double !== undefined ? double.replace(/\\([nr"\\])/g, (_, c) => (c === 'n' ? '\n' : c === 'r' ? '\r' : c)) : single !== undefined ? single : plain.replace(/(^|\s+)#.*$/, '').trim()]);
  }
  return out;
}

// foldersFrom reads the folders that stay, one per line: "data:/app/data", or only the path, whose last part then is the
// name. Without a container nothing can be mounted: a line is a name, and the path (from known) is only kept for the server.
export function foldersFrom(text, onHost, known = []) {
  const lines = text.split('\n').map((l) => l.trim()).filter(Boolean), used = new Set(lines.map((l) => l.split(':')[0].trim()));
  return lines.map((l) => {
    if (l.startsWith('/')) {
      const base = l.split('/').filter(Boolean).pop()?.toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^[-_]+/, '').slice(0, 28) || 'data';
      let name = base;
      for (let n = 2; used.has(name); n++) name = `${base}-${n}`; // two folders may end in the same word
      used.add(name);
      return { name, path: l };
    }
    const [name, ...rest] = l.split(':').map((x) => x.trim());
    return { name, path: rest.join(':') || (onHost ? known.find((v) => v.name === name)?.path || '/data/' + name : '') };
  });
}
export const folderVariable = (name) => 'GOCKER_VOLUME_' + name.toUpperCase().replaceAll('-', '_');

// serviceFields ask which service of a compose file answers the visitors, and on which port.
// parts: the services as far as they are known, else the name is typed.
export function serviceFields(parts, service, port) {
  const known = parts?.length > 0, help = t('Visitors are sent to this one. The others only talk to each other.', 'Ziyaretçiler buna yönlendirilir. Diğerleri yalnızca kendi aralarında konuşur.');
  const number = field('port', t('Its port', 'Portu'), { type: 'number', min: 0, max: 65535, value: port || '', help: t('The port inside the container, in “8080:80” the second one.', 'Konteynerin içindeki port; “8080:80” yazımında ikincisi.') }), input = number.querySelector('input');
  const names = parts?.map((p) => p.name || p.service) || [];
  if (known && service && !names.includes(service)) names.push(service);
  const which = field('composeService', t('Main service', 'Ana servis'), { value: service || '', help, ...(known ? { options: [['', t('None, nobody visits it', 'Hiçbiri, ziyaretçisi yok')], ...names.map((n) => [n, n])] } : { mono: true, placeholder: 'web' }), onchange: (e) => {
    const p = parts?.find((x) => (x.name || x.service) === e.target.value);
    number.hidden = known && !e.target.value;
    if (p) input.value = p.ports[0] || '';
  } });
  number.hidden = known && !service;
  return h('div', { class: 'cols' }, which, number);
}

// trustBox lets a compose app use the machine itself, which only some people may allow.
export const trustBox = (on, git) => check('trusted', t('May use the machine itself', 'Makinenin kendisini kullanabilir'), on, [t('Needed for folders of the machine, open ports, devices or the Docker socket. ', 'Makinenin klasörleri, açık portlar, aygıtlar ya da Docker soketi için gerekir. '), git
  ? t('Whoever can change its repository then controls this machine.', 'Açarsanız deposunu değiştirebilen herkes bu makineyi de yönetebilir.')
  : t('Whoever can change its compose file then controls this machine.', 'Açarsanız compose dosyasını değiştirebilen herkes bu makineyi de yönetebilir.')]);

export const partState = (p) => status(...({ running: ['ok', t('Running', 'Çalışıyor')], restarting: ['bad', t('Keeps crashing', 'Sürekli çöküyor')], done: ['', t('Finished', 'Tamamlandı')] }[p.state] || (p.exitCode ? ['bad', t('Ended with code {0}', '{0} koduyla bitti', p.exitCode)] : ['', t('Stopped', 'Durduruldu')])));

export const publishError = (d) => d?.error && tx(d.error);
export const say = (en, tr) => toast(t(en, tr));

// traffic draws what goes over the network and to the disk. A machine that does not count one of them gets no empty chart.
export const traffic = (points, o, network, disk) => [
  [network, t('Network traffic over time', 'Zamana göre ağ trafiği'), t('in', 'gelen'), 'netRx', t('out', 'giden'), 'netTx'],
  [disk, t('Disk traffic over time', 'Zamana göre disk trafiği'), t('read', 'okunan'), 'diskRead', t('written', 'yazılan'), 'diskWrite'],
].filter(([, , , a, , b]) => points.some((p) => p[a] || p[b])).map(([title, label, one, a, two, b]) =>
  card(title, chart(points, [{ label: one, get: (p) => p[a] }, { label: two, color: 2, get: (p) => p[b] }], { ...o, min: 10240, format: (v) => bytes(v) + '/s', label })));

// Another panel on this machine: pages/takeover.js converts the whole server.
export const panelName = (panel) => ({ coolify: 'Coolify', dokploy: 'Dokploy' })[panel] || panel;
export const lookTakeover = (signal) => get('/takeover', { signal }).catch((e) => { if (e.name === 'AbortError' || e.status === 401) throw e; return null; }); // the other pages do not depend on it
// takeoverCard leads to that page while a conversion is going on; with offer also before and after one.
export function takeoverCard(r, offer) {
  const s = r?.state, phase = s?.phase, wait = { asking: t('Some apps could not be prepared', 'Bazı uygulamalar hazırlanamadı'), live: t('Open your sites and say whether all is well.', 'Sitelerinizi açın ve her şeyin yolunda olup olmadığını söyleyin.'), failed: t('The conversion did not work out', 'Dönüştürme olmadı') }[phase];
  const box = (title, text, label, kind) => h('section', { class: 'card flush' }, h('div', { class: 'list' }, h('div', null, h('span', { class: 'tile warm' }, icon('flow')), h('div', { class: 'grow' }, h('h2', null, title), h('p', { class: 'muted' }, text)), btn(label, null, { href: '#/takeover', kind }))));
  if (wait) return box(t('The conversion of this server waits for you', 'Bu sunucunun dönüştürülmesi sizi bekliyor'), wait, t('Show', 'Göster'), 'primary');
  if (['preparing', 'switching', 'returning'].includes(phase)) return box(phase === 'returning' ? t('Everything is going back', 'Her şey geri dönüyor') : t('This server is being converted', 'Bu sunucu dönüştürülüyor'), t('It goes on by itself, also when you leave.', 'Siz ayrılsanız da kendiliğinden devam eder.'), t('Show', 'Göster'));
  if (!offer) return null;
  if (phase === 'done') return s.commands.length > 0 && box(t('This server runs on Gocker now', 'Bu sunucu artık Gocker ile çalışıyor'), t('Remove what is left of {0}', '{0} panelinden kalanları kaldırın', panelName(s.panel)), t('Show', 'Göster'));
  return r?.found.length > 0 && box(t('{0} runs on this machine', 'Bu makinede {0} çalışıyor', r.found.map((f) => panelName(f.panel)).join(' + ')), t('All its apps move into Gocker in one go, with their data and addresses. One click brings everything back.', 'Bütün uygulamaları, verileri ve adresleriyle birlikte tek seferde Gocker’a geçer. Tek tıkla her şey geri gelir.'), t('Convert the whole server', 'Bütün sunucuyu dönüştür'), 'primary');
}
