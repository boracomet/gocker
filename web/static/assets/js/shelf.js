// Finding a ready-made app: what it is for, other words for it, and its picture.
import { t, tx } from './i18n.js';
import { h } from './ui.js';
import { icon } from './icons.js';

const TAGS = [
  ['cms', () => t('Websites (CMS)', 'Web siteleri (CMS)')],
  ['media', () => t('Media', 'Medya')],
  ['files', () => t('Files and photos', 'Dosyalar ve fotoğraflar')],
  ['notes', () => t('Notes and wikis', 'Notlar ve wiki')],
  ['team', () => t('Team and office', 'Ekip ve ofis')],
  ['automation', () => t('Automation', 'Otomasyon')],
  ['ai', () => t('Artificial intelligence', 'Yapay zekâ')],
  ['developer', () => t('For developers', 'Geliştiriciler için')],
  ['monitoring', () => t('Monitoring', 'İzleme')],
  ['analytics', () => t('Statistics', 'İstatistik')],
  ['security', () => t('Security and privacy', 'Güvenlik ve gizlilik')],
  ['messages', () => t('Messages', 'Mesajlar')],
  ['reading', () => t('Reading', 'Okuma')],
  ['money', () => t('Money', 'Para')],
  ['home', () => t('At home', 'Ev')],
  ['search', () => t('Search engines', 'Arama motorları')],
];
export const tagsOf = (items) => TAGS.filter(([id]) => items.some((x) => x.tags.includes(id))).map(([id, name]) => [id, name()]);
const nameOf = (id) => TAGS.find(([k]) => k === id)?.[1]() || id;

// flat makes words comparable: small letters without their accents, so that "fotograf" finds "fotoğraf".
export const flat = (s) => s.toLowerCase().normalize('NFD').replace(/\p{M}/gu, '').replaceAll('ı', 'i');

// slip tells whether two words differ by one typing mistake at most.
export function slip(a, b) {
  if (Math.abs(a.length - b.length) > 1) return false;
  let i = 0;
  while (i < a.length && a[i] === b[i]) i++;
  const rest = (x, n) => x.slice(i + n);
  return rest(a, 1) === rest(b, 1) || rest(a, 1) === rest(b, 0) || rest(a, 0) === rest(b, 1) || (a[i] === b[i + 1] && a[i + 1] === b[i] && rest(a, 2) === rest(b, 2));
}

// seek returns the apps that fit every word, the best first: by name, then by tags and other words, then by what is
// said about them. Only when nothing fits, a typing mistake is forgiven.
export function seek(items, text) {
  const want = flat(text).split(/[\s,]+/).filter(Boolean);
  if (!want.length) return items;
  const known = items.map((x) => ({ x, name: flat(x.name), words: flat([x.id, x.words || '', ...x.tags, ...x.tags.map(nameOf)].join(' ')), about: flat(tx(x.description)) }));
  const points = (k, w) => (k.name.startsWith(w) ? 8 : k.name.includes(w) ? 6 : k.words.split(/[\s()]+/).some((v) => v.startsWith(w)) ? 4 : k.about.includes(w) ? 1 : 0);
  const near = (k, w) => (w.length > 3 && `${k.name} ${k.words}`.split(/[\s()]+/).some((v) => slip(v, w)) ? 1 : 0);
  for (const rate of [points, near]) {
    const found = known.map((k) => { const p = want.map((w) => rate(k, w)); return [p.every(Boolean) ? p.reduce((a, b) => a + b) : 0, k.x]; }).filter(([p]) => p);
    if (found.length) return found.sort(([a, x], [b, y]) => b - a || x.name.localeCompare(y.name)).map(([, x]) => x);
  }
  return [];
}

// some picks n at random.
export function some(items, n) {
  const list = [...items];
  for (let i = list.length - 1; i > 0; i--) { const j = Math.floor(Math.random() * (i + 1)); [list[i], list[j]] = [list[j], list[i]]; }
  return list.slice(0, n);
}

// The logos belong to the makers of the apps and only say which one it is. Source: selfh.st/icons, licence CC BY 4.0
// (https://creativecommons.org/licenses/by/4.0/), unchanged. Those of Pursae and Gockpit come from their own code.
export const logo = (x) => (x.logo ? h('span', { class: 'tile logo' }, h('img', { src: `/assets/logos/${x.id}.svg`, alt: '', width: 26, height: 26, loading: 'lazy' })) : h('span', { class: 'tile warm' }, icon(x.icon)));

export const site = (x) => x.site && h('a', { class: 'small', href: x.site, target: '_blank', rel: 'noopener noreferrer', 'aria-label': t('Website of {0}', '{0} web sitesi', x.name) }, new URL(x.site).host.replace(/^www\./, ''));

// marks are the words on an app that stand out.
export const marks = (x) => (x.pick || x.beta) && h('div', { class: 'row' }, x.pick && h('span', { class: 'tag info' }, t('Recommended by the maker', 'Üreticinin tavsiyesi')), x.beta && h('span', { class: 'tag warn' }, t('Beta', 'Beta')));
