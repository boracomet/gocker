// English and Turkish stand right where a sentence is used: t('Save', 'Kaydet'). The other languages come from one
// file per language that maps the English sentence to its translation; it is only loaded when somebody uses it.
// Values are {0}, {1}: t('Hello {0}', 'Merhaba {0}', name).
export const LANGS = [['en', 'English'], ['de', 'Deutsch'], ['es', 'Español'], ['fr', 'Français'], ['pt', 'Português (Brasil)'], ['tr', 'Türkçe'], ['zh', '简体中文'], ['ja', '日本語'], ['ko', '한국어']];
const TAGS = { en: 'en-GB', de: 'de-DE', es: 'es-ES', fr: 'fr-FR', pt: 'pt-BR', tr: 'tr-TR', zh: 'zh-Hans-CN', ja: 'ja-JP', ko: 'ko-KR' };
export const AWAY = []; // languages that the panel can fetch
const RTL = ['ar', 'ckb', 'dv', 'fa', 'he', 'ks', 'ps', 'sd', 'ug', 'ur', 'yi']; // written from right to left
let locale = 'en', book = {};

export const lang = () => locale;
export const rtl = () => RTL.includes(locale);
// setLang changes the language of everything that is drawn from now on.
export async function setLang(l) {
  if (!LANGS.some(([code]) => code === l)) l = 'en';
  let next = {};
  if (l !== 'en' && l !== 'tr') {
    try {
      const r = await fetch(`/assets/lang/${l}.json`);
      if (r.ok) next = await r.json();
    } catch { /* English is better than nothing */ }
  }
  locale = l;
  book = next;
  document.documentElement.lang = TAGS[l] || l;
  document.documentElement.dir = rtl() ? 'rtl' : 'ltr';
  try { localStorage.setItem('gocker.locale', l); } catch { /* not kept */ }
}

const put = (s, args) => (args?.length ? s.replace(/\{(\d)\}/g, (all, n) => (n in args ? args[n] : all)) : s);
export const t = (en, tr, ...args) => put(locale === 'tr' ? tr : book[en] || en, args);
// around puts an element, such as a link, where {0} stands in the sentence.
export const around = (sentence, element) => { const [before, after] = sentence.split('{0}'); return [before, element, after]; };
// tx reads a text that came from the server: {en, tr} are complete, {key, args} are the parts for other languages.
export function tx(text) {
  if (!text) return '';
  if (locale === 'tr') return text.tr || text.en || '';
  if (locale === 'en' || !text.key) return book[text.en] || text.en || '';
  return put(book[text.key] || text.key, text.args?.map((a) => (typeof a === 'object' ? tx(a) : a)));
}

export const tag = () => [TAGS[locale] || locale, 'en-GB']; // the second one where a browser does not know the first
export const num = (n, digits = 0) => new Intl.NumberFormat(tag(), { maximumFractionDigits: digits }).format(n);
export const percent = (n) => new Intl.NumberFormat(tag(), { style: 'percent', maximumFractionDigits: n < 10 ? 1 : 0 }).format(n / 100);
// bytes writes a size; after stands right behind the unit, such as /s.
export function bytes(n, after = '') {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  const text = num(n, n < 10 && i > 1 ? 1 : 0) + ' ' + units[i] + after;
  return rtl() ? '\u2066' + text + '\u2069' : text; // keeps the number before its unit
}
export const dateTime = (ms) => new Intl.DateTimeFormat(tag(), { dateStyle: 'medium', timeStyle: 'short' }).format(ms);
export const clock = (ms) => new Intl.DateTimeFormat(tag(), { hour: '2-digit', minute: '2-digit' }).format(ms);
// dayName is "Today", "Yesterday" or the date.
export function dayName(ms) {
  const start = (v) => new Date(v).setHours(0, 0, 0, 0), back = Math.round((start(ms) - start(Date.now())) / 86400000);
  const s = back === 0 || back === -1 ? new Intl.RelativeTimeFormat(tag(), { numeric: 'auto' }).format(back, 'day') : new Intl.DateTimeFormat(tag(), { dateStyle: 'full' }).format(ms);
  return s.charAt(0).toLocaleUpperCase(tag()) + s.slice(1);
}
export function ago(ms) {
  if (!ms) return t('never', 'hiç');
  const s = Math.round((ms - Date.now()) / 1000);
  const f = new Intl.RelativeTimeFormat(tag(), { numeric: 'auto' });
  for (const [unit, size] of [['day', 86400], ['hour', 3600], ['minute', 60]]) if (Math.abs(s) >= size) return Math.abs(s) > 86400 * 30 ? dateTime(ms) : f.format(Math.round(s / size), unit);
  return t('just now', 'az önce');
}
export function duration(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  const tr = locale === 'tr'; // its shortest forms mislead: 3d are minutes there, and 2s are hours
  const unit = (n, name, unitDisplay = tr ? 'short' : 'narrow') => {
    const text = new Intl.NumberFormat(tag(), { style: 'unit', unit: name, unitDisplay }).format(Math.floor(n));
    return tr ? text.replace('.', '') : text;
  };
  if (s < 60) return unit(s, 'second');
  if (s < 3600) return unit(s / 60, 'minute') + ' ' + unit(s % 60, 'second');
  if (s < 86400) return unit(s / 3600, 'hour') + ' ' + unit((s % 3600) / 60, 'minute');
  return unit(s / 86400, 'day', 'long');
}

try {
  const r = await fetch('/assets/lang/index.json'); // languages beyond the main ones
  if (r.ok) for (const [code, name, here] of await r.json()) (here ? LANGS : AWAY).push([code, name]);
} catch { /* the main ones are here */ }
let kept = 'en';
try { kept = localStorage.getItem('gocker.locale') || 'en'; } catch { /* storage is off */ }
await setLang(kept);
