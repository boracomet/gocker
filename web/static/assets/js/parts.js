// Pieces that several pages about apps share.
import { t, tx, ago, duration } from './i18n.js';
import { h, fill, btn, status, dialog, toast } from './ui.js';
import { icon } from './icons.js';

export const appState = (a) => status(...({
  running: ['ok', t('Running', 'Çalışıyor')], stopped: ['', t('Stopped', 'Durduruldu')], deploying: ['busy', t('Publishing', 'Yayınlanıyor')],
  crashed: ['bad', t('Keeps crashing', 'Sürekli çöküyor')], failed: ['bad', t('Could not start', 'Başlatılamadı')], new: ['', t('Not published yet', 'Henüz yayınlanmadı')],
}[a.state] || ['', a.state]));

export const deployState = (d) => status(...({
  queued: ['busy', t('Waiting', 'Sırada')], building: ['busy', t('Building', 'Hazırlanıyor')], starting: ['busy', t('Starting', 'Başlatılıyor')], live: ['ok', t('Live', 'Yayında')],
  replaced: ['', t('Earlier version', 'Önceki sürüm')], failed: ['bad', t('Failed', 'Başarısız')], canceled: ['', t('Canceled', 'İptal edildi')], superseded: ['', t('Skipped for a newer one', 'Yenisi geldiği için atlandı')],
}[d.status] || ['', d.status]));
export const isBusy = (d) => ['queued', 'building', 'starting'].includes(d?.status);

export const trigger = (d) => ({ manual: t('by hand', 'elle'), push: t('new code on GitHub', "GitHub'a yeni kod geldi"), poll: t('new code found', 'yeni kod bulundu'), rollback: t('went back', 'geri dönüş'), create: t('first version', 'ilk sürüm'), config: t('settings changed', 'ayar değişikliği') })[d.trigger] || d.trigger;
export const deployTitle = (d) => d.commitMessage || (d.trigger === 'rollback' ? t('Back to an earlier version', 'Önceki bir sürüme dönüş') : t('Version', 'Sürüm') + ' ' + d.number);
export const deployMeta = (d) => [trigger(d), d.commitSha && d.commitSha.slice(0, 7), d.createdByName, ago(d.createdAt), d.finishedAt && d.startedAt && duration(d.finishedAt - d.startedAt)].filter(Boolean).join(' · ');

export const noPort = () => t('Leave it empty if the program does not listen on a port, as most bots do.', 'Program bir port dinlemiyorsa boş bırakın; botların çoğu dinlemez.');

export const appIcon = (a) => h('span', { class: 'tile' + (a.source === 'template' ? ' warm' : '') }, icon(a.source === 'git' ? 'code' : a.web ? 'globe' : a.source === 'template' ? 'database' : 'box'));

const KEY = /^[A-Za-z_][A-Za-z0-9_]*$/;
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
    return [h('p', { class: 'muted' }, t('One NAME=value per line. All of them are kept secret.', 'Her satıra bir AD=değer. Hepsi gizli tutulur.')), area, h('div', { class: 'dlg-foot' }, btn(t('Add them', 'Ekle'), () => close(area.value), { kind: 'primary' }))];
  }).then((text) => { for (const [key, value] of parseEnv(text || '')) { [...rows.children].find((r) => r.read().key === key)?.remove(); row({ key, value, secret: true }); } });
  fill(box, rows, h('div', { class: 'row' }, btn(t('Add a variable', 'Değişken ekle'), () => row().focus(), { icon: 'plus', kind: 's' }), btn(t('Paste .env', '.env yapıştır'), paste, { kind: 's quiet' })));
  return { el: box, get() {
    const list = [...rows.children].map((r) => r.read()).filter((v) => v.key || v.value);
    const bad = list.find((v) => !KEY.test(v.key));
    if (bad) throw new Error(t(`"${bad.key}" cannot be a variable name. Use letters, digits and _.`, `"${bad.key}" değişken adı olamaz. Harf, rakam ve _ kullanın.`));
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

export const publishError = (d) => d?.error && tx(d.error);
export const say = (en, tr) => toast(t(en, tr));
