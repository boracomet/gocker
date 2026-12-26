// The files inside the container of an app.
import { get, post, del, upload, ensureConfirmed } from '../api.js';
import { t, bytes, dateTime, percent } from '../i18n.js';
import { h, fill, btn, note, skeleton, confirm, dialog, field, form, toast } from '../ui.js';
import { icon } from '../icons.js';

export function files(a, signal, service = '') {
  const box = h('div', { class: 'stack' }), state = h('div'), input = h('input', { class: 'input mono', 'aria-label': t('Folder', 'Klasör'), spellcheck: 'false', autocapitalize: 'off', autocorrect: 'off' });
  let turn = 0; // only the newest question may draw
  const at = (path, what = '') => `/apps/${a.id}/files${what}?path=${encodeURIComponent(path)}&service=${encodeURIComponent(service)}`;
  const join = (dir, name) => (dir === '/' ? '' : dir) + '/' + name;
  const download = async (path) => { if (await ensureConfirmed()) h('a', { href: '/api/v1' + at(path, '/content'), download: true }).click(); };

  const several = a.copies > 1 || a.copiesMax > 1 || a.alsoOn.length > 0; // each has files of its own
  let here = null, sending = null; // the folder that is shown, and what stops the upload
  signal?.addEventListener('abort', () => sending?.abort());

  // send puts files into the folder that is shown, one after the other.
  async function send(list) {
    if (!list.length || sending || several || !here || !await ensureConfirmed()) return;
    const { path } = here, stop = sending = new AbortController(), bar = h('i'), text = h('span', { class: 'small muted num', role: 'status' });
    fill(state, h('div', { class: 'card stack-s' }, h('div', { class: 'meter ok' }, bar), h('div', { class: 'between' }, text, btn(t('Cancel', 'Vazgeç'), () => stop.abort(), { kind: 's quiet' }))));
    let lost = false, done = 0, problem = null;
    for (const file of list) {
      const go = (how) => upload(at(path, '/content') + `&name=${encodeURIComponent(file.name)}&conflict=${how}`, file, { signal: stop.signal, onprogress: (n) => { bar.style.width = n * 100 + '%'; fill(text, `${file.name}: ${percent(n * 100)}`, list.length > 1 && ` (${done + 1}/${list.length})`); } });
      try {
        let r;
        try { r = await go(''); } catch (e) {
          if (e.code !== 'exists') throw e;
          if (!await confirm(t('Replace {0}?', '{0} değiştirilsin mi?', file.name), t('A file with this name is here already. What is in it now cannot be brought back.', 'Bu adda bir dosya zaten var. Şu anki içeriği geri getirilemez.'), t('Replace', 'Değiştir'), { danger: true })) continue;
          r = await go('replace');
        }
        done++;
        lost ||= !r.kept;
      } catch (e) {
        if (e.name !== 'AbortError') problem = note('bad', `${file.name}: ${e.message}`);
        break;
      }
    }
    sending = null;
    fill(state, problem);
    if (done) toast(lost ? t('Uploaded, but only until the next version', 'Yüklendi, ama yalnızca sonraki sürüme kadar') : t('Uploaded', 'Yüklendi'));
    if (here?.path === path && !signal?.aborted) open(path);
  }

  const makeFolder = (path) => dialog(t('New folder', 'Yeni klasör'), (close) => form({ label: t('Make the folder', 'Klasörü oluştur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await post(at(path, '/folders'), { name: v.name }); close(); open(path); } }, field('name', t('Name', 'Ad'), { maxlength: 255, required: true })));
  const remove = async (f, full, path) => {
    if (!await confirm(t('Delete {0}?', '{0} silinsin mi?', f.name), f.kind === 'folder' ? t('Everything in this folder goes too. This cannot be undone.', 'Bu klasörün içindeki her şey de silinir. Bu geri alınamaz.') : t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) return;
    await del(at(full));
    toast(t('Deleted', 'Silindi'));
    open(path);
  };
  const picker = h('input', { type: 'file', multiple: true, hidden: true, onchange: () => { const list = [...picker.files]; picker.value = ''; send(list); } });

  // tools stand above the files. They say first how long a file stays in this folder.
  const tools = ({ path, kept }, stays) => several ? note('info', t('This app runs several times at once, and every copy has files of its own. You see those of one copy. Files can only be added when the app runs once.', 'Bu uygulama aynı anda birden çok kez çalışıyor ve her kopyanın kendi dosyaları var. Burada bir kopyanınkileri görüyorsunuz. Dosya eklemek için uygulama bir kez çalışmalı.')) : [
    stays ? note('info', t('This folder is kept when a new version is published.', 'Bu klasör yeni sürüm yayınlandığında korunur.')) : note('warn', t('What you add or delete here lasts only until the next version.', 'Burada ekledikleriniz ve sildikleriniz yalnızca sonraki sürüme kadar geçerlidir.'), ' ',
      kept.length ? [t('These folders stay:', 'Şu klasörler kalıcıdır:'), ' ', kept.map((k) => btn(k, () => open(k), { kind: 's quiet' }))] : a.driver === 'compose' ? t('This container has no folder that stays.', 'Bu konteynerde kalıcı klasör yok.') : t('This app has no folder that stays. Name one under Settings, Storage that stays.', 'Bu uygulamanın kalıcı klasörü yok. Ayarlar, Kalıcı depolama altında bir tane belirtin.')),
    h('div', { class: 'row' }, btn(t('Upload files', 'Dosya yükle'), () => picker.click(), { kind: 's primary' }), btn(t('New folder', 'Yeni klasör'), () => makeFolder(path), { kind: 's' }), h('span', { class: 'small muted wide-only' }, t('You can also drop files here.', 'Dosyaları buraya da bırakabilirsiniz.')))];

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
    here = { path, kept };
    input.value = path;
    const parts = path.split('/').filter(Boolean), stays = (p) => kept.some((k) => p === k || p.startsWith(k + '/'));
    const crumbs = h('nav', { class: 'row small', 'aria-label': t('Folder', 'Klasör') }, btn('/', () => open('/'), { kind: 's quiet' }), parts.map((p, i) => btn(p, () => open('/' + parts.slice(0, i + 1).join('/')), { kind: 's quiet' })));
    const row = (f) => {
      const full = join(path, f.name), folder = f.kind === 'folder', enter = folder || f.kind === 'link';
      return h('div', null, icon(folder ? 'folder' : f.kind === 'link' ? 'open' : 'file'),
        h('div', { class: 'grow', style: 'min-width:0' }, enter ? h('button', { type: 'button', class: 'linklike break', onclick: () => open(full, f.kind === 'link' && path) }, f.name) : h('span', { class: 'break' }, f.name), kept.includes(full) && h('span', { class: 'small muted' }, ' · ' + t('kept between versions', 'sürümler arasında saklanır'))),
        h('span', { class: 'small muted num nowrap' }, f.kind === 'file' && bytes(f.size)), h('span', { class: 'small faint num nowrap wide-only' }, dateTime(f.changedAt)),
        f.kind !== 'other' && btn(t('Download', 'İndir'), () => download(full), { kind: 's quiet', aria: t('Download {0}', '{0} indir', f.name) }),
        !several && btn('', () => remove(f, full, path), { kind: 's quiet icon', icon: 'trash', aria: t('Delete {0}', '{0} sil', f.name) }));
    };
    fill(box, crumbs, tools({ path, kept }, stays(path)),
      h('div', { class: 'card flush' }, items.length ? h('div', { class: 'list' }, items.map(row)) : h('p', { class: 'muted', style: 'padding:1.1rem 1.25rem' }, t('This folder is empty.', 'Bu klasör boş.'))),
      more && note('info', t('There are more files here than can be shown. Download the folder to get them all.', 'Burada gösterilebilenden fazla dosya var. Hepsini almak için klasörü indirin.')));
  }

  open('/');
  const files = (e) => !several && e.dataTransfer.types.includes('Files');
  return h('div', { class: 'stack', ondragover: (e) => { if (files(e)) { e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; } }, ondrop: (e) => {
    if (!files(e)) return;
    e.preventDefault();
    // A folder looks like a file here, but nothing can be read from it.
    const entries = [...e.dataTransfer.items].filter((i) => i.kind === 'file').map((i) => [i.webkitGetAsEntry?.(), i.getAsFile()]), list = entries.filter(([x, file]) => file && !x?.isDirectory).map(([, file]) => file);
    if (list.length < entries.length) toast(t('Folders cannot be dropped here. Make the folder first, then add its files.', 'Buraya klasör bırakılamaz. Önce klasörü oluşturun, sonra dosyalarını ekleyin.'), 'bad');
    send(list);
  } }, h('p', { class: 'muted' }, t('Look at the files inside the container of this app, download them and add others. A folder comes as one .tar file.', 'Bu uygulamanın konteynerindeki dosyalara bakın, onları indirin ve yenilerini ekleyin. Klasörler tek bir .tar dosyası olarak iner.')), picker,
    h('form', { class: 'with-btn', onsubmit: (e) => { e.preventDefault(); open(input.value.trim() || '/'); } }, input, btn(t('Go', 'Git'), null, { submit: true }), btn(t('Download', 'İndir'), () => download(input.value.trim() || '/'))), state, box);
}
