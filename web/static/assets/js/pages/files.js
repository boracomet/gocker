// The files inside the container of an app.
import { get, ensureConfirmed } from '../api.js';
import { t, bytes, dateTime } from '../i18n.js';
import { h, fill, btn, note, skeleton } from '../ui.js';
import { icon } from '../icons.js';

export function files(a, signal, service = '') {
  const box = h('div', { class: 'stack' }), input = h('input', { class: 'input mono', 'aria-label': t('Folder', 'Klasör'), spellcheck: 'false', autocapitalize: 'off', autocorrect: 'off' });
  let turn = 0; // only the newest question may draw
  const at = (path, what = '') => `/apps/${a.id}/files${what}?path=${encodeURIComponent(path)}&service=${encodeURIComponent(service)}`;
  const join = (dir, name) => (dir === '/' ? '' : dir) + '/' + name;
  const download = async (path) => { if (await ensureConfirmed()) h('a', { href: '/api/v1' + at(path, '/content'), download: true }).click(); };

  async function open(path, link) {
    const my = ++turn;
    input.value = path;
    fill(box, skeleton());
    try {
      const r = await get(at(path), { signal });
      if (my === turn) show(r);
    } catch (e) {
      if (my !== turn || e.name === 'AbortError') return;
      if (link && e.code === 'not_a_folder') { download(path); return open(link); } // it leads to a file
      fill(box, note('bad', e.message), h('div', { class: 'row' }, path !== '/' && btn(t('Go to the top', 'En üste git'), () => open('/'), { kind: 's' }), e.code === 'no_shell' && btn(t('Download this path', 'Bu yolu indir'), () => download(input.value), { kind: 's' })));
    }
  }

  function show({ path, items, more, kept }) {
    input.value = path;
    const parts = path.split('/').filter(Boolean), stays = (p) => kept.some((k) => p === k || p.startsWith(k + '/'));
    const crumbs = h('nav', { class: 'row small', 'aria-label': t('Folder', 'Klasör') }, btn('/', () => open('/'), { kind: 's quiet' }), parts.map((p, i) => btn(p, () => open('/' + parts.slice(0, i + 1).join('/')), { kind: 's quiet' })));
    const row = (f) => {
      const full = join(path, f.name), folder = f.kind === 'folder', enter = folder || f.kind === 'link';
      return h('div', null, icon(folder ? 'folder' : f.kind === 'link' ? 'open' : 'file'),
        h('div', { class: 'grow', style: 'min-width:0' }, enter ? h('button', { type: 'button', class: 'linklike break', onclick: () => open(full, f.kind === 'link' && path) }, f.name) : h('span', { class: 'break' }, f.name), kept.includes(full) && h('span', { class: 'small muted' }, ' · ' + t('kept between versions', 'sürümler arasında saklanır'))),
        h('span', { class: 'small muted num nowrap' }, f.kind === 'file' && bytes(f.size)), h('span', { class: 'small faint num nowrap wide-only' }, dateTime(f.changedAt)),
        f.kind !== 'other' && btn(t('Download', 'İndir'), () => download(full), { kind: 's quiet', aria: t('Download {0}', '{0} indir', f.name) }));
    };
    fill(box, crumbs, stays(path) && note('info', t('This folder is kept when a new version is published.', 'Bu klasör yeni sürüm yayınlandığında korunur.')),
      h('div', { class: 'card flush' }, items.length ? h('div', { class: 'list' }, items.map(row)) : h('p', { class: 'muted', style: 'padding:1.1rem 1.25rem' }, t('This folder is empty.', 'Bu klasör boş.'))),
      more && note('info', t('There are more files here than can be shown. Download the folder to get them all.', 'Burada gösterilebilenden fazla dosya var. Hepsini almak için klasörü indirin.')));
  }

  open('/');
  return h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Look at the files inside the container of this app and download them. A folder comes as one .tar file.', 'Bu uygulamanın konteynerindeki dosyalara bakın ve indirin. Klasörler tek bir .tar dosyası olarak iner.')),
    h('form', { class: 'with-btn', onsubmit: (e) => { e.preventDefault(); open(input.value.trim() || '/'); } }, input, btn(t('Go', 'Git'), null, { submit: true }), btn(t('Download', 'İndir'), () => download(input.value.trim() || '/'))), box);
}
