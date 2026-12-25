import { get } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, head, empty, keepFocus } from '../ui.js';
import { can } from '../main.js';
import { appCard, watchApps, watchUsage } from './home.js';
import { allProjects } from './projects.js';
import { withoutPreviews } from './previews.js';

let query = '', tag = ''; // kept while the page refreshes itself

export default async function apps({ signal, refresh }) {
  const list = h('div', { class: 'stack-l' });
  let items = [], projects = [];
  const tags = h('div', { class: 'row', role: 'group', 'aria-label': t('Tags', 'Etiketler') });
  const draw = () => {
    const q = query.toLocaleLowerCase(), refocus = keepFocus(list), all = [...new Set(items.flatMap((a) => a.tags))].sort((a, b) => a.localeCompare(b));
    if (!all.includes(tag)) tag = '';
    fill(tags, all.length > 0 && ['', ...all].map((x) => h('button', { type: 'button', class: 'btn s ' + (x === tag ? 'primary' : 'quiet'), 'aria-pressed': String(x === tag), onclick: (e) => { tag = x; const at = [...tags.children].indexOf(e.currentTarget); draw(); tags.children[at]?.focus(); } }, x || t('All', 'Tümü'))));
    tags.hidden = !all.length;
    const [found, previews] = withoutPreviews(items.filter((a) => (!tag || a.tags.includes(tag)) && [a.name, a.url, a.repoName, a.in, ...a.tags].join(' ').toLocaleLowerCase().includes(q)));
    const grid = (part) => h('div', { class: 'grid' }, part.map(appCard));
    const places = projects.flatMap((p) => p.environments.map((e) => [`${p.name} / ${e.name}`, found.filter((a) => a.environmentId === e.id)])).filter(([, part]) => part.length);
    const rest = found.filter((a) => !projects.some((p) => p.environments.some((e) => e.id === a.environmentId)));
    const section = ([name, part]) => part.length > 0 && h('section', { class: 'stack-s' }, h('h2', { class: 'break' }, name), grid(part));
    if (!found.length && !previews.length && items.length) fill(list, h('p', { class: 'muted' }, t('No app fits. Try another word or tag.', 'Uyan uygulama yok. Başka bir sözcük ya da etiket deneyin.')));
    else fill(list, places.length ? [...places, [t('In no project', 'Hiçbir projede'), rest]].map(section) : grid(found), section([t('Previews of pull requests', 'Pull request önizlemeleri'), previews]));
    refocus();
  };
  // Only the list is drawn again, so typing in the search is not interrupted.
  watchApps(signal, async () => {
    if (!items.length) return refresh(); // no list yet
    const r = await Promise.all([get('/apps', { signal }), allProjects(signal)]).catch(() => null);
    if (!r) return;
    if (!r[0].items.length) return refresh();
    [{ items }, projects] = r;
    draw();
  }, 1200);
  [{ items }, projects] = await Promise.all([get('/apps', { signal }), allProjects(signal)]);
  draw();
  watchUsage(signal);
  const add = can('apps.create') && btn(t('New app', 'Yeni uygulama'), null, { href: '#/apps/new', kind: 'primary', icon: 'plus' });
  return [
    head(t('Apps', 'Uygulamalar'), t('Everything Gocker keeps running for you.', 'Gocker’ın sizin için çalışır tuttuğu her şey.'), items.length ? [(projects.length > 0 || can('settings.manage')) && btn(t('Projects', 'Projeler'), null, { href: '#/projects', kind: 'quiet' }), add].filter(Boolean) : null),
    items.length > 8 && h('input', { class: 'input', type: 'search', style: 'max-width:340px', placeholder: t('Search', 'Ara'), 'aria-label': t('Search apps', 'Uygulamalarda ara'), value: query, oninput: (e) => { query = e.target.value; draw(); } }),
    tags, items.length ? list : h('div', { class: 'card' }, empty(t('No apps yet', 'Henüz uygulama yok'), can('apps.create') ? t('Bring your own code or start with one of the ready-made apps.', 'Kendi kodunuzu getirin ya da hazır uygulamalardan biriyle başlayın.') : t('When somebody gives your role access to an app, it shows up here.', 'Rolünüze bir uygulama için erişim verildiğinde burada görünür.'), add, true)),
  ];
}
