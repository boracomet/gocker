import { get, live } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, head, empty } from '../ui.js';
import { can } from '../main.js';
import { appCard, debounce } from './home.js';

let query = ''; // kept while the page refreshes itself

export default async function apps({ signal, refresh }) {
  const { items } = await get('/apps', { signal });
  const list = h('div', { class: 'grid' });
  const draw = () => { const q = query; fill(list, items.filter((a) => (a.name + a.url + a.repoName).toLocaleLowerCase().includes(q.toLocaleLowerCase())).map(appCard)); };
  draw();
  live('/events', { status: debounce(refresh, 1200) }, signal);
  const add = can('apps.create') && btn(t('New app', 'Yeni uygulama'), null, { href: '#/apps/new', kind: 'primary', icon: 'plus' });
  return [
    head(t('Apps', 'Uygulamalar'), t('Everything Gocker keeps running for you.', 'Gocker’ın sizin için çalışır tuttuğu her şey.'), items.length ? add : null),
    items.length > 8 && h('input', { class: 'input', type: 'search', style: 'max-width:340px', placeholder: t('Search', 'Ara'), 'aria-label': t('Search apps', 'Uygulamalarda ara'), value: query, oninput: (e) => { query = e.target.value; draw(); } }),
    items.length ? list : h('div', { class: 'card' }, empty(t('No apps yet', 'Henüz uygulama yok'), can('apps.create') ? t('Bring your own code or start with one of the ready-made apps.', 'Kendi kodunuzu getirin ya da hazır uygulamalardan biriyle başlayın.') : t('When somebody gives your role access to an app, it shows up here.', 'Rolünüze bir uygulama için erişim verildiğinde burada görünür.'), add, true)),
  ];
}
