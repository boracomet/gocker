// Every sentence is written in both languages right where it is used: t('Save', 'Kaydet').
let locale = 'en';
try { locale = localStorage.getItem('gocker.locale') || ((navigator.language || '').startsWith('tr') ? 'tr' : 'en'); } catch { /* storage is off */ }
document.documentElement.lang = locale;

export const lang = () => locale;
export function setLang(l) {
  locale = l === 'tr' ? 'tr' : 'en';
  document.documentElement.lang = locale;
  try { localStorage.setItem('gocker.locale', locale); } catch { /* not kept */ }
}
export const t = (en, tr) => (locale === 'tr' ? tr : en);
// tx reads a {en, tr} text that came from the server.
export const tx = (text) => (text ? (locale === 'tr' ? text.tr || text.en : text.en) || '' : '');

const tag = () => (locale === 'tr' ? 'tr-TR' : 'en-GB');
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
  if (s < 60) return s + t(' s', ' sn');
  if (s < 3600) return Math.floor(s / 60) + t(' min ', ' dk ') + (s % 60) + t(' s', ' sn');
  if (s < 86400) return Math.floor(s / 3600) + t(' h ', ' sa ') + Math.floor((s % 3600) / 60) + t(' min', ' dk');
  const d = Math.floor(s / 86400);
  return d + t(d === 1 ? ' day' : ' days', ' gün');
}
