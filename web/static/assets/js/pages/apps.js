import { get } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, head, empty, keepFocus } from '../ui.js';
import { can } from '../main.js';
import { appCard, watchApps, watchUsage } from './home.js';

let query = '', tag = ''; // kept while the page refreshes itself

export default async function apps({ signal, refresh }) {
  const list = h('div', { class: 'grid' });
  let items = [];
  const tags = h('div', { class: 'row', role: 'group', 'aria-label': t('Tags', 'Etiketler') });
  const draw = () => {
    const q = query.toLocaleLowerCase(), refocus = keepFocus(list), all = [...new Set(items.flatMap((a) => a.tags))].sort((a, b) => a.localeCompare(b));
    if (!all.includes(tag)) tag = '';
    fill(tags, all.length > 0 && ['', ...all].map((x) => h('button', { type: 'button', class: 'btn s ' + (x === tag ? 'primary' : 'quiet'), 'aria-pressed': String(x === tag), onclick: (e) => { tag = x; const at = [...tags.children].indexOf(e.currentTarget); draw(); tags.children[at]?.focus(); } }, x || t('All', 'Tümü'))));
    tags.hidden = !all.length;
    fill(list, items.filter((a) => (!tag || a.tags.includes(tag)) && [a.name, a.url, a.repoName, ...a.tags].join(' ').toLocaleLowerCase().includes(q)).map(appCard));
    refocus();
  };
  // Only the list is drawn again, so typing in the search is not interrupted.
  watchApps(signal, async () => {
    if (!items.length) return refresh(); // no list yet
    const r = await get('/apps', { signal }).catch(() => null);
    if (!r) return;
    if (!r.items.length) return refresh();
    items = r.items;
    draw();
  }, 1200);
  ({ items } = await get('/apps', { signal }));
  draw();
  watchUsage(signal);
  const add = can('apps.create') && btn(t('New app', 'Yeni uygulama'), null, { href: '#/apps/new', kind: 'primary', icon: 'plus' });
  return [
    head(t('Apps', 'Uygulamalar'), t('Everything Gocker keeps running for you.', 'Gocker’ın sizin için çalışır tuttuğu her şey.'), items.length ? add : null),
    items.length > 8 && h('input', { class: 'input', type: 'search', style: 'max-width:340px', placeholder: t('Search', 'Ara'), 'aria-label': t('Search apps', 'Uygulamalarda ara'), value: query, oninput: (e) => { query = e.target.value; draw(); } }),
    tags, items.length ? list : h('div', { class: 'card' }, empty(t('No apps yet', 'Henüz uygulama yok'), can('apps.create') ? t('Bring your own code or start with one of the ready-made apps.', 'Kendi kodunuzu getirin ya da hazır uygulamalardan biriyle başlayın.') : t('When somebody gives your role access to an app, it shows up here.', 'Rolünüze bir uygulama için erişim verildiğinde burada görünür.'), add, true)),
  ];
}
