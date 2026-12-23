// Pieces that several pages about apps share.
import { t, tx, ago, duration, around } from './i18n.js';
import { h, fill, btn, status, dialog, toast, note, field, check } from './ui.js';
import { icon } from './icons.js';

export const appState = (a) => a.unchecked && a.state === 'running' ? status('warn', t('Cannot be checked', 'Kontrol edilemiyor')) : status(...({
  running: ['ok', t('Running', 'Çalışıyor')], stopped: ['', t('Stopped', 'Durduruldu')], deploying: ['busy', t('Publishing', 'Yayınlanıyor')],
  crashed: ['bad', t('Keeps crashing', 'Sürekli çöküyor')], failed: ['bad', t('Could not start', 'Başlatılamadı')], new: ['', t('Not published yet', 'Henüz yayınlanmadı')],
}[a.state] || ['', a.state]));

export const deployState = (d) => status(...({
  queued: ['busy', t('Waiting', 'Sırada')], building: ['busy', t('Building', 'Hazırlanıyor')], starting: ['busy', t('Starting', 'Başlatılıyor')], live: ['ok', t('Live', 'Yayında')],
  replaced: ['', t('Earlier version', 'Önceki sürüm')], failed: ['bad', t('Failed', 'Başarısız')], canceled: ['', t('Canceled', 'İptal edildi')], superseded: ['', t('Skipped for a newer one', 'Yenisi geldiği için atlandı')],
}[d.status] || ['', d.status]));
export const isBusy = (d) => ['queued', 'building', 'starting'].includes(d?.status);

export const trigger = (d) => ({ manual: t('by hand', 'elle'), push: t('new code on GitHub', "GitHub'a yeni kod geldi"), poll: t('new code found', 'yeni kod bulundu'), rollback: t('went back', 'geri dönüş'), create: t('first version', 'ilk sürüm'), config: t('settings changed', 'ayar değişikliği'), move: t('moved', 'taşındı'), arrive: t('with the panel', 'panelle birlikte') })[d.trigger] || d.trigger;
export const deployTitle = (d) => d.trigger === 'move' ? t('Moved to another machine', 'Başka makineye taşındı') : d.trigger === 'arrive' && !d.commitMessage ? t('Came here with the panel', 'Panelle birlikte geldi') : d.commitMessage || (d.trigger === 'rollback' ? t('Back to an earlier version', 'Önceki bir sürüme dönüş') : t('Version {0}', 'Sürüm {0}', d.number));
export const deployMeta = (d) => [trigger(d), d.commitSha && d.commitSha.slice(0, 7), d.createdByName, ago(d.createdAt), d.finishedAt && d.startedAt && duration(d.finishedAt - d.startedAt)].filter(Boolean).join(' · ');

export const noPort = () => t('Leave it empty if the program does not listen on a port, as most bots do.', 'Program bir port dinlemiyorsa boş bırakın; botların çoğu dinlemez.');

export const publicOnly = () => t('For a private image, an administrator adds its registry under Settings → Private images first.', 'Özel bir imaj için bir yönetici önce deposunu Ayarlar → Özel imajlar bölümünden ekler.');

export const appIcon = (a) => h('span', { class: 'tile' + (a.source === 'template' ? ' warm' : '') }, icon(a.driver === 'compose' ? 'stack' : a.source === 'git' ? 'code' : a.web ? 'globe' : a.source === 'template' ? 'database' : 'box'));

// readOnly shows form fields that this person may look at but not change.
export const readOnly = (...c) => h('fieldset', { class: 'form', disabled: true, style: 'border:0;padding:0;margin:0;min-width:0' }, c);

// certTerms belongs wherever https is switched on, because that asks Let's Encrypt for a certificate.
export const certTerms = () => around(t('Using https accepts the {0}.', 'https kullanarak {0} kabul etmiş olursunuz.'), h('a', { href: 'https://letsencrypt.org/repository/', target: '_blank', rel: 'noopener' }, t('terms of Let’s Encrypt', 'Let’s Encrypt koşullarını')));
// portProblems are the reasons why the proxy could not open its ports, as warnings.
export const portProblems = (...texts) => texts.map(tx).filter(Boolean).map((text) => note('warn', text));

const KEY = /^[A-Za-z_][A-Za-z0-9_]*$/;
// Build tools write variables with these names into the public pages, so calling them secret would be wrong.
const PUBLIC = /^(NEXT_PUBLIC_|NUXT_PUBLIC_|PUBLIC_|VITE_|REACT_APP_|VUE_APP_|GATSBY_)/;
// envEditor edits variables. items: [{key, value, secret}]. get() returns them; an untouched stored secret comes back as null.
export function envEditor(items = [], stored = false) {
  const rows = h('div', { class: 'stack-s' }), box = h('div', { class: 'stack-s' });
  const row = (v = { key: '', value: '', secret: false }, old = false) => {
    const key = h('input', { class: 'input mono', placeholder: 'DATABASE_URL', value: v.key, 'aria-label': t('Name', 'Ad'), spellcheck: 'false', autocapitalize: 'off' });
    const hiddenValue = old && v.secret;
    // A one-line field drops line breaks, so a longer value (a private key) is kept aside until it is changed.
    const long = /[\r\n]/.test(v.value || '') ? v.value : null;
    const value = h('input', { class: 'input mono', value: v.value || '', type: v.secret ? 'password' : 'text', autocomplete: 'off', placeholder: hiddenValue ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : '', 'aria-label': t('Value', 'Değer'), spellcheck: 'false' });
    const secret = h('input', { type: 'checkbox', checked: v.secret, disabled: hiddenValue, onchange: () => { value.type = secret.checked ? 'password' : 'text'; } });
    const e = h('div', { class: 'env-row' }, h('div', null, key), h('div', null, value), h('label', { class: 'row small nowrap', style: 'gap:.35rem' }, secret, t('Secret', 'Gizli')), btn('', () => e.remove(), { icon: 'trash', kind: 'quiet icon s', aria: t('Remove', 'Kaldır') }));
    const start = value.value;
    e.read = () => ({ key: key.value.trim(), value: hiddenValue && !value.value ? null : long !== null && value.value === start ? long : value.value, secret: secret.checked });
    rows.append(e);
    return key;
  };
  items.forEach((v) => row(v, stored));
  const paste = () => dialog(t('Paste a .env file', '.env dosyası yapıştırın'), (close) => {
    const area = h('textarea', { class: 'input mono', rows: 10, placeholder: 'API_KEY=…\nDEBUG=false', 'aria-label': '.env' });
    return [h('p', { class: 'muted' }, t('One NAME=value per line. They are kept secret, except names such as VITE_… or NEXT_PUBLIC_…, which end up in public pages anyway.', 'Her satıra bir AD=değer. Gizli tutulurlar; yalnızca VITE_… ya da NEXT_PUBLIC_… gibi adlar gizlenmez, çünkü onlar zaten herkese açık sayfalara yazılır.')), area, h('div', { class: 'dlg-foot' }, btn(t('Add them', 'Ekle'), () => close(area.value), { kind: 'primary' }))];
  }).then((text) => { for (const [key, value] of parseEnv(text || '')) { [...rows.children].find((r) => r.read().key === key)?.remove(); row({ key, value, secret: !PUBLIC.test(key) }); } });
  fill(box, rows, h('div', { class: 'row' }, btn(t('Add a variable', 'Değişken ekle'), () => row().focus(), { icon: 'plus', kind: 's' }), btn(t('Paste .env', '.env yapıştır'), paste, { kind: 's quiet' })));
  return { el: box, get() {
    const list = [...rows.children].map((r) => r.read()).filter((v) => v.key || v.value);
    const bad = list.find((v) => !KEY.test(v.key));
    if (bad) throw new Error(t('"{0}" cannot be a variable name. Use letters, digits and _.', '"{0}" değişken adı olamaz. Harf, rakam ve _ kullanın.', bad.key));
    return list;
  } };
}
export function parseEnv(text) {
  const out = [], line = /^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*=[ \t]*(?:"((?:[^"\\]|\\[^])*)"|'([^']*)'|([^\r\n]*))/gm;
  for (const [, key, double, single, plain] of text.matchAll(line)) {
    out.push([key, double !== undefined ? double.replace(/\\([nr"\\])/g, (_, c) => (c === 'n' ? '\n' : c === 'r' ? '\r' : c)) : single !== undefined ? single : plain.replace(/(^|\s+)#.*$/, '').trim()]);
  }
  return out;
}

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
