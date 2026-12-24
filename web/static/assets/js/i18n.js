// English and Turkish stand right where a sentence is used: t('Save', 'Kaydet'). The other languages come from one
// file per language that maps the English sentence to its translation; it is only loaded when somebody uses it.
// Values are {0}, {1}: t('Hello {0}', 'Merhaba {0}', name).
export const LANGS = [['en', 'English'], ['de', 'Deutsch'], ['es', 'Español'], ['fr', 'Français'], ['pt', 'Português (Brasil)'], ['tr', 'Türkçe'], ['zh', '简体中文'], ['ja', '日本語'], ['ko', '한국어']];
const TAGS = { en: 'en-GB', de: 'de-DE', es: 'es-ES', fr: 'fr-FR', pt: 'pt-BR', tr: 'tr-TR', zh: 'zh-Hans-CN', ja: 'ja-JP', ko: 'ko-KR' };
let locale = 'en', book = {};

export const lang = () => locale;
// setLang changes the language of everything that is drawn from now on.
export async function setLang(l) {
  if (!TAGS[l]) l = 'en';
  let next = {};
  if (l !== 'en' && l !== 'tr') {
    try {
      const r = await fetch(`/assets/lang/${l}.json`);
      if (r.ok) next = await r.json();
    } catch { /* English is better than nothing */ }
  }
  locale = l;
  book = next;
  document.documentElement.lang = TAGS[l];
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

const tag = () => TAGS[locale];
export const num = (n, digits = 0) => new Intl.NumberFormat(tag(), { maximumFractionDigits: digits }).format(n);
export const percent = (n) => new Intl.NumberFormat(tag(), { style: 'percent', maximumFractionDigits: n < 10 ? 1 : 0 }).format(n / 100);
export function bytes(n) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return num(n, n < 10 && i > 1 ? 1 : 0) + ' ' + units[i];
}
export const dateTime = (ms) => new Intl.DateTimeFormat(tag(), { dateStyle: 'medium', timeStyle: 'short' }).format(ms);
export const clock = (ms) => new Intl.DateTimeFormat(tag(), { hour: '2-digit', minute: '2-digit' }).format(ms);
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

let kept = 'en';
try { kept = localStorage.getItem('gocker.locale') || 'en'; } catch { /* storage is off */ }
await setLang(kept);
