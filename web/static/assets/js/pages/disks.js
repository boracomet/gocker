// The file manager: two folders side by side, of this machine or of a server, and what is on its way between them.
import { get, post, put, del, upload, ensureConfirmed } from '../api.js';
import { t, tx, bytes, dateTime, lang } from '../i18n.js';
import { h, fill, btn, head, note, dialog, form, field, confirm, run, meter, status, toast, skeleton } from '../ui.js';
import { icon } from '../icons.js';

const KEY = 'gocker.files', KIND = 'application/x-gocker-files';
const join = (dir, name) => (dir === '/' ? '' : dir) + '/' + name;
const query = (o) => new URLSearchParams(Object.entries(o).filter(([, v]) => v !== undefined && v !== '')).toString();

// What is being sent from this browser. It goes on while other pages are open, so it does not belong to one drawing of this page.
const sending = [];
let changed = () => {}, held = null; // held: what is being dragged, since a page may not look into a drag before the drop
window.addEventListener('beforeunload', (e) => { if (sending.some((x) => x.state === 'running')) e.preventDefault(); });

// askHow asks what to do with names that are taken: "replace", "both", "skip" or undefined.
const askHow = (names) => dialog(names.length === 1 ? t('{0} is there already', '{0} zaten var', names[0]) : t('{0} names are there already', '{0} ad zaten var', names.length), (close) => [
  names.length > 1 && h('p', { class: 'break small muted' }, names.slice(0, 8).join(', ') + (names.length > 8 ? ' …' : '')),
  h('p', { class: 'muted' }, t('When you replace something, the old one goes to the trash of that machine.', 'Değiştirirseniz eskisi o makinenin çöpüne gider.')),
  h('div', { class: 'dlg-foot' }, btn(t('Skip', 'Atla'), () => close('skip')), btn(t('Keep both', 'İkisini de tut'), () => close('both')), btn(t('Replace', 'Değiştir'), () => close('replace'), { kind: 'primary' }))]);

// gather finds the files in what was dropped, also those in folders. The entries must be taken before anything is awaited.
async function gather(items) {
  const entries = [...items].map((i) => i.webkitGetAsEntry?.() || i.getAsFile?.()).filter(Boolean), out = [];
  const walk = async (e, dir) => {
    if (e instanceof File) return out.push({ file: e, name: dir + e.name });
    if (e.isFile) return out.push({ file: await new Promise((ok, no) => e.file(ok, no)), name: dir + e.name });
    const reader = e.createReader();
    for (;;) {
      const some = await new Promise((ok, no) => reader.readEntries(ok, no)); // at most 100 at once
      if (!some.length) return;
      for (const one of some) await walk(one, dir + e.name + '/');
    }
  };
  for (const e of entries) await walk(e, '');
  return out;
}

// send uploads files one after the other into a folder.
async function send(files, place, where, dir, taken) {
  if (!files.length || !await ensureConfirmed()) return;
  let how = '';
  const tops = [...new Set(files.map((f) => f.name.split('/')[0]))], there = tops.filter((n) => taken.has(n));
  if (there.length && !(how = await askHow(there))) return;
  const stop = new AbortController(), sum = files.reduce((n, f) => n + f.file.size, 0);
  const job = { up: true, names: tops.slice(0, 3), count: tops.length, place, where, dir, state: 'running', files: files.length, filesDone: 0, bytes: sum, bytesDone: 0, skipped: 0, stop: () => stop.abort() };
  sending.unshift(job);
  changed(job);
  let before = 0;
  try {
    for (const { file, name } of files) {
      const go = (conflict) => upload('/files/content?' + query({ place, dir, name, conflict }), file, { signal: stop.signal, onprogress: (n) => { job.bytesDone = before + n * file.size; changed(); } });
      let r;
      try { r = await go(how); } catch (e) {
        if (e.code !== 'exists') throw Object.assign(e, { file: name });
        if (!(how = await askHow([name]))) throw Object.assign(new Error('canceled'), { name: 'AbortError' });
        r = await go(how);
      }
      if (r.skipped) job.skipped++;
      job.filesDone++;
      job.bytesDone = before += file.size;
    }
    job.state = 'done';
  } catch (e) {
    job.state = e.name === 'AbortError' ? 'canceled' : 'failed';
    job.problem = (e.file ? e.file + ': ' : '') + e.message;
  }
  changed(job);
}

export default async function disks({ signal }) {
  const [own, { items: servers }] = await Promise.all([get('/files/machine', { signal }), get('/places', { signal })]);
  let kept = [];
  try { kept = JSON.parse(localStorage.getItem(KEY)) || []; } catch { /* nothing usable */ }
  const known = (id) => id === '' || servers.some((x) => x.id === id), name = (id) => (id ? servers.find((x) => x.id === id)?.name || t('A server that is gone', 'Artık olmayan bir sunucu') : t('This machine', 'Bu makine'));
  const sides = [], jobs = h('div', { class: 'stack-s', hidden: true });
  const keep = () => { try { localStorage.setItem(KEY, JSON.stringify(sides.map((s) => ({ place: s.place, path: s.path, hidden: s.hidden })))); } catch { /* not kept */ } };
  const other = (s) => sides[1 - sides.indexOf(s)];

  // carry copies or moves entries to a folder of either side.
  async function carry(from, paths, to, dir, move) {
    const ask = (conflict) => post('/files/transfers', { from, paths, to, dir, move, conflict });
    let r = await ask('');
    if (r.taken) {
      const how = await askHow(r.taken);
      if (!how) return;
      r = await ask(how);
    }
    states.set(r.id, 'running'); // it may be over before we look
    watch();
  }

  function side(place, path, hidden) {
    const s = { place, path, hidden: !!hidden, items: [], chosen: new Set(), el: h('section', { class: 'pane disk card flush' }), load };
    const pick = h('select', { class: 'input', 'aria-label': t('Machine', 'Makine'), onchange: () => { s.place = pick.value; s.path = ''; load(); } }, [['', t('This machine', 'Bu makine')], ...servers.map((x) => [x.id, x.name])].map(([v, l]) => h('option', { value: v, selected: v === place }, l)));
    const where = h('input', { class: 'input mono', 'aria-label': t('Folder', 'Klasör'), spellcheck: 'false', autocapitalize: 'off', autocorrect: 'off' });
    const body = h('div', { class: 'files', tabindex: '-1' }), tools = h('div', { class: 'row tools' }), foot = h('div', { class: 'between small muted foot' });
    const chooser = h('input', { type: 'file', multiple: true, hidden: true, onchange: () => { const files = [...chooser.files].map((file) => ({ file, name: file.name })); chooser.value = ''; give(files, s.path); } });
    let turn = 0, last = -1, order = 'name', trash = '', home = ''; // turn: only the newest question may draw
    const inTrash = () => trash && (s.path === trash || s.path.startsWith(trash + '/'));
    const give = (files, dir) => run(null, () => send(files, s.place, name(s.place), dir, new Set(dir === s.path ? s.items.map((f) => f.name) : [])));

    async function load(next = s.path, link) {
      const my = ++turn, same = next === s.path && s.items.length;
      if (!same) { fill(body, skeleton()); s.chosen.clear(); }
      s.path = next;
      where.value = next === '~trash' ? '' : next;
      try {
        const r = await get('/files?' + query({ place: s.place, path: next }), { signal });
        if (my !== turn) return;
        ({ path: s.path, items: s.items, trash, home } = r);
        s.more = r.more;
        s.broken = false;
        where.value = s.path;
        for (const n of s.chosen) if (!s.items.some((f) => f.name === n)) s.chosen.delete(n);
        last = -1;
        keep();
        draw();
      } catch (e) {
        if (my !== turn || e.name === 'AbortError') return;
        if (link && e.code === 'not_a_folder') { download([next]); return load(link); } // it leads to a file
        s.items = []; s.broken = true;
        draw(e);
      }
    }
    async function download(paths) {
      const address = '/api/v1/files/content?' + new URLSearchParams([['place', s.place], ...paths.map((p) => ['path', p])]);
      if (address.length > 16000) throw new Error(t('That is too much for one download. Choose the folder they are in instead.', 'Bu, tek indirme için çok fazla. Bunun yerine bulundukları klasörü seçin.'));
      if (await ensureConfirmed()) h('a', { href: address, download: true }).click();
    }
    const paths = () => [...s.chosen].map((n) => join(s.path, n));
    const ordered = () => {
      const by = new Intl.Collator(lang(), { numeric: true, sensitivity: 'base' }), folder = (f) => (f.kind === 'folder' ? 0 : 1);
      const how = { name: () => 0, size: (a, b) => b.size - a.size, date: (a, b) => b.changedAt - a.changedAt }[order];
      return s.items.filter((f) => s.hidden || f.name[0] !== '.').sort((a, b) => folder(a) - folder(b) || how(a, b) || by.compare(a.name, b.name));
    };

    // target lets files be dropped on an element. dir tells into which folder.
    const target = (el, dir) => {
      const fits = (e) => !s.broken && (held || e.dataTransfer.types.includes('Files')) && !(held && held.place === s.place && (held.dir === dir || held.paths.some((p) => dir === p || dir.startsWith(p + '/'))));
      const over = (e) => { if (!fits(e)) return; e.preventDefault(); e.stopPropagation(); e.dataTransfer.dropEffect = held && e.shiftKey ? 'move' : 'copy'; body.classList.remove('into'); el.classList.add('into'); };
      el.addEventListener('dragenter', over);
      el.addEventListener('dragover', over);
      el.addEventListener('dragleave', (e) => { if (!el.contains(e.relatedTarget)) el.classList.remove('into'); });
      el.addEventListener('drop', (e) => {
        el.classList.remove('into');
        if (!fits(e)) return;
        e.preventDefault(); e.stopPropagation();
        if (held) { const { place: from, paths: what } = held, move = e.shiftKey; held = null; run(null, () => carry(from, what, s.place, dir, move)); }
        else { const found = gather(e.dataTransfer.items); run(null, async () => give(await found, dir)); }
      });
      return el;
    };

    function row(f, i, list) {
      const full = join(s.path, f.name), enter = f.kind === 'folder' || f.kind === 'link';
      const box = h('input', { type: 'checkbox', class: 'pick', checked: s.chosen.has(f.name), 'aria-label': t('Choose {0}', '{0} öğesini seç', f.name) });
      const el = h('div', { class: 'file' + (s.chosen.has(f.name) ? ' on' : ''), draggable: 'true' }, box, icon(f.kind === 'folder' ? 'folder' : f.kind === 'link' ? 'open' : 'file'),
        enter ? h('button', { type: 'button', class: 'linklike name', onclick: (e) => { e.stopPropagation(); load(full, f.kind === 'link' && s.path); } }, f.name) : h('span', { class: 'name' }, f.name),
        h('span', { class: 'small muted num nowrap' }, f.kind === 'file' && bytes(f.size)), h('span', { class: 'small faint num nowrap when' }, dateTime(f.changedAt)));
      const set = (n, on) => { if (on) s.chosen.add(n); else s.chosen.delete(n); };
      el.addEventListener('click', (e) => {
        const on = !s.chosen.has(f.name);
        if (e.shiftKey && last >= 0) for (const x of list.slice(Math.min(last, i), Math.max(last, i) + 1)) set(x.name, on); else set(f.name, on);
        last = i;
        for (const [n, x] of [...body.querySelectorAll('.file')].entries()) { const yes = s.chosen.has(list[n].name); x.classList.toggle('on', yes); x.querySelector('.pick').checked = yes; }
        buttons();
      });
      el.addEventListener('dragstart', (e) => {
        held = { place: s.place, dir: s.path, paths: s.chosen.has(f.name) ? paths() : [full] };
        e.dataTransfer.effectAllowed = 'copyMove';
        e.dataTransfer.setData(KIND, '1');
      });
      el.addEventListener('dragend', () => { held = null; });
      return f.kind === 'folder' ? target(el, full) : el;
    }

    function buttons() {
      const n = s.chosen.size, o = other(s), right = sides.indexOf(s) === 0, off = s.broken;
      const act = (label, fn, opt = {}) => btn(label, fn, { kind: 's' + (opt.kind || ''), disabled: opt.disabled ?? !n, icon: opt.icon, aria: opt.aria });
      const across = (move) => async () => { if (o.broken) throw new Error(t('Open a folder on the other side first.', 'Önce diğer tarafta bir klasör açın.')); await carry(s.place, paths(), o.place, o.path, move); s.chosen.clear(); draw(); };
      fill(tools, act(t('New folder', 'Yeni klasör'), folder, { disabled: off, icon: 'plus' }), act(t('Upload', 'Yükle'), () => chooser.click(), { disabled: off }),
        act(t('Download', 'İndir'), () => download(paths())), act(t('Rename', 'Adını değiştir'), rename, { disabled: n !== 1 }), inTrash() ? act(t('Empty the trash', 'Çöpü boşalt'), clean, { kind: ' danger', disabled: off || s.path === trash && !s.items.length }) : act(t('Delete', 'Sil'), discard, { kind: ' danger' }),
        h('span', { class: 'row across' }, act(right ? t('Copy →', 'Kopyala →') : t('← Copy', '← Kopyala'), across(false), { aria: t('Copy to the other side', 'Diğer tarafa kopyala') }), act(right ? t('Move →', 'Taşı →') : t('← Move', '← Taşı'), across(true), { aria: t('Move to the other side', 'Diğer tarafa taşı') })));
      const chosen = s.items.filter((f) => s.chosen.has(f.name)), size = chosen.reduce((sum, f) => sum + (f.kind === 'file' ? f.size : 0), 0);
      fill(foot, h('span', null, n ? t('{0} chosen', '{0} seçili', n) + (size ? ' · ' + bytes(size) : '') : t('{0} entries', '{0} öğe', s.items.length)),
        h('span', { class: 'row' }, h('button', { type: 'button', class: 'linklike', onclick: () => { s.hidden = !s.hidden; keep(); draw(); } }, s.hidden ? t('Leave out hidden files', 'Gizli dosyaları gösterme') : t('Show hidden files', 'Gizli dosyaları göster')), h('button', { type: 'button', class: 'linklike', onclick: () => load('~trash') }, t('Trash', 'Çöp'))));
    }

    const folder = () => dialog(t('New folder', 'Yeni klasör'), (close) => form({ label: t('Create', 'Oluştur'), cancel: () => close(), onsubmit: async (v) => { await post('/files/folders', { place: s.place, path: s.path, name: v.name }); close(); load(); } }, field('name', t('Name', 'Ad'), { required: true, autocomplete: 'off' })));
    const rename = () => { const [was] = s.chosen; return dialog(t('Rename', 'Adını değiştir'), (close) => form({ label: t('Rename', 'Adını değiştir'), cancel: () => close(), onsubmit: async (v) => { if (v.name !== was) await post('/files/rename', { place: s.place, path: join(s.path, was), name: v.name }); s.chosen.clear(); close(); load(); } }, field('name', t('Name', 'Ad'), { required: true, value: was, autocomplete: 'off' }))); };
    const discard = async () => {
      const all = [...s.chosen];
      if (!await confirm(all.length === 1 ? t('Delete {0}?', '{0} silinsin mi?', all[0]) : t('Delete {0} entries?', '{0} öğe silinsin mi?', all.length), t('It goes to the trash of that machine. You can fetch it back from there.', 'O makinenin çöpüne gider. Oradan geri alabilirsiniz.'), t('Delete', 'Sil'), { danger: true })) return;
      try { await post('/files/trash', { place: s.place, paths: paths() }); toast(t('In the trash now', 'Çöpe taşındı')); } finally { s.chosen.clear(); sides.forEach((x) => x.place === s.place && !x.broken && x.load()); }
    };

    const clean = async () => {
      if (!await confirm(t('Empty the trash of {0}?', '{0} üzerindeki çöp boşaltılsın mı?', name(s.place)), t('Everything in it is deleted for good. This cannot be undone.', 'İçindeki her şey kalıcı olarak silinir. Bu geri alınamaz.'), t('Empty the trash', 'Çöpü boşalt'), { danger: true })) return;
      try { await del('/files/trash?' + query({ place: s.place })); toast(t('The trash is empty', 'Çöp boş')); } finally { sides.forEach((x) => x.place === s.place && !x.broken && x.load(x === s ? '~trash' : undefined)); }
    };

    function draw(problem) {
      const top = body.scrollTop, below = home && home !== '/' && (s.path === home || s.path.startsWith(home + '/')); // the way to the home folder is known
      const base = below ? home : '', parts = s.path.slice(base.length).split('/').filter(Boolean);
      const crumb = (label, dir) => target(btn(label, () => load(dir), { kind: 's quiet' }), dir);
      const crumbs = h('nav', { class: 'crumbs small', 'aria-label': t('Folder', 'Klasör') }, s.path[0] === '/' && crumb('/', '/'), home && target(btn('', () => load(home), { kind: 's quiet icon', icon: 'home', aria: t('Home folder', 'Ana klasör') }), home), s.path[0] === '/' && parts.map((p, i) => crumb(p, base + '/' + parts.slice(0, i + 1).join('/'))));
      const list = ordered(), sort = (id, label) => h('button', { type: 'button', 'aria-pressed': String(order === id), onclick: () => { order = id; draw(); } }, label);
      fill(s.el, h('div', { class: 'disk-head' }, h('div', { class: 'row' }, pick, h('form', { class: 'with-btn grow', onsubmit: (e) => { e.preventDefault(); load(where.value.trim()); } }, where, btn(t('Go', 'Git'), null, { submit: true }))), crumbs, tools), body, foot, chooser);
      if (problem?.code === 'files_off') fill(body, h('div', { class: 'stack pad' }, h('h2', null, t('The files of this machine are closed', 'Bu makinenin dosyaları kapalı')),
        h('p', { class: 'muted' }, t('Whoever gets into the panel as an administrator could then read and change what is on this machine. Turn it on only when you need it.', 'Açık olduğunda, panele yönetici olarak giren biri bu makinedekileri okuyup değiştirebilir. Yalnızca gerektiğinde açın.')),
        note('warn', own.everything ? t('The panel works as {0}, who may read and change every file on this machine.', 'Panel {0} olarak çalışır; bu hesap makinedeki her dosyayı okuyup değiştirebilir.', own.user) : t('The panel works as {0} and reaches what this account reaches.', 'Panel {0} olarak çalışır ve bu hesabın ulaşabildiklerine ulaşır.', own.user)),
        h('div', null, btn(t('Turn on', 'Aç'), () => allow(true), { kind: 'primary', icon: 'folder' }))));
      else if (problem) fill(body, h('div', { class: 'stack pad' }, note('bad', problem.message), h('div', { class: 'row' }, btn(t('Try again', 'Tekrar dene'), () => load(), { kind: 's', icon: 'restart' }), s.path && btn(t('Home folder', 'Ana klasör'), () => load(''), { kind: 's' }))));
      else fill(body, inTrash() && h('div', { class: 'pad' }, note('info', t('Every deletion has a folder of its own here. Copy or move things back to where they belong. The panel deletes nothing for good; to free the space, empty this folder in the terminal.', 'Burada her silmenin kendi klasörü var. Öğeleri ait oldukları yere geri kopyalayın ya da taşıyın. Panel hiçbir şeyi kalıcı olarak silmez; yer açmak için bu klasörü terminalde boşaltın.'))),
        list.length ? [h('div', { class: 'sort small' }, sort('name', t('Name', 'Ad')), sort('size', t('Size', 'Boyut')), sort('date', t('Changed', 'Değişim'))), list.map(row)] : h('p', { class: 'muted pad' }, s.items.length ? t('Only hidden files are here.', 'Burada yalnızca gizli dosyalar var.') : t('This folder is empty. Drop files here.', 'Bu klasör boş. Dosyaları buraya bırakın.')),
        s.more && h('div', { class: 'pad' }, note('info', t('There are more entries here than can be shown.', 'Burada gösterilebilenden fazla öğe var.'))));
      buttons();
      body.scrollTop = top;
    }
    // Everything on this side that is no folder of its own stands for the folder that is open.
    for (const kind of ['dragenter', 'dragover', 'drop']) body.addEventListener(kind, (e) => {
      const dir = s.path;
      if (e.defaultPrevented || s.broken || !(held || e.dataTransfer.types.includes('Files')) || held && held.place === s.place && held.dir === dir) return;
      e.preventDefault();
      body.classList.toggle('into', kind !== 'drop');
      if (kind !== 'drop') { e.dataTransfer.dropEffect = held && e.shiftKey ? 'move' : 'copy'; return; }
      if (held) { const { place: from, paths: what } = held, move = e.shiftKey; held = null; run(null, () => carry(from, what, s.place, dir, move)); }
      else { const found = gather(e.dataTransfer.items); run(null, async () => give(await found, dir)); }
    });
    body.addEventListener('dragleave', (e) => { if (!body.contains(e.relatedTarget)) body.classList.remove('into'); });
    return s;
  }

  async function allow(on) {
    await put('/files/machine', { machine: on });
    own.machine = on;
    actions();
    sides.forEach((s) => s.place === '' && s.load());
  }

  // The transfers of the panel, with the uploads of this tab in front.
  let states = new Map(), running = [], timer;
  async function watch() {
    clearTimeout(timer);
    try { running = (await get('/files/transfers', { signal })).items; } catch (e) { if (e.name === 'AbortError') return; }
    for (const j of running) {
      const over = states.get(j.id) === 'running' && j.state !== 'running';
      if (over && j.state !== 'canceled') toast((j.state === 'done' ? t('Copied: {0}', 'Kopyalandı: {0}', j.names[0]) : t('Not everything was copied: {0}', 'Her şey kopyalanamadı: {0}', tx(j.error))), j.state === 'done' ? '' : 'bad');
      if (over) for (const s of sides) if (!s.broken && (s.place === j.to || j.move && s.place === j.from)) s.load();
      states.set(j.id, j.state);
    }
    list();
    if (running.some((j) => j.state === 'running') && !signal.aborted) timer = setTimeout(watch, 1000);
  }
  function list() {
    const all = [...sending, ...running];
    jobs.hidden = !all.length;
    fill(jobs, h('h2', null, t('Transfers', 'Aktarımlar')), h('div', { class: 'card flush' }, h('div', { class: 'list' }, all.map((j) => {
      const names = j.names.join(', ') + (j.count > j.names.length ? ' +' + (j.count - j.names.length) : ''), live = j.state === 'running', part = j.bytes ? 100 * j.bytesDone / j.bytes : j.files ? 100 * j.filesDone / j.files : 0;
      const problem = j.up ? j.problem : tx(j.error);
      const label = { running: j.up ? t('Uploading', 'Yükleniyor') : j.move ? t('Moving', 'Taşınıyor') : t('Copying', 'Kopyalanıyor'), done: t('Done', 'Bitti'), failed: t('Failed', 'Başarısız'), canceled: t('Canceled', 'Durduruldu') }[j.state];
      return h('div', { class: 'job' }, h('div', { class: 'grow stack-xs' }, h('strong', { class: 'break' }, names), h('span', { class: 'small muted break' }, (j.up ? t('This browser', 'Bu tarayıcı') : name(j.from)) + ' → ' + (j.up ? j.where : name(j.to)) + ' ' + j.dir),
        live && meter(Math.min(part, 100), label), problem && j.state === 'failed' && h('span', { class: 'small break bad-text' }, problem),
        h('span', { class: 'small muted num' }, t('{0} of {1} files', '{1} dosyadan {0}', j.filesDone, j.files) + ' · ' + bytes(j.bytesDone) + (j.skipped ? ' · ' + t('{0} skipped', '{0} atlandı', j.skipped) : '') + (j.left ? ' · ' + t('{0} cannot be copied', '{0} kopyalanamaz', j.left) : ''))),
        status({ running: 'busy', done: 'ok', failed: 'bad', canceled: '' }[j.state], label),
        btn('', async () => { if (j.up) { if (live) j.stop(); else sending.splice(sending.indexOf(j), 1); list(); } else { await del('/files/transfers/' + j.id); await watch(); } }, { icon: 'x', kind: 'quiet icon s', aria: live ? t('Stop', 'Durdur') : t('Take off the list', 'Listeden çıkar') }));
    }))));
  }
  let queued = false;
  changed = (job) => {
    if (signal.aborted) return;
    if (job && job.state !== 'running') for (const s of sides) if (s.place === job.place && !s.broken) s.load();
    if (queued) return;
    queued = true;
    setTimeout(() => { queued = false; if (!signal.aborted) list(); }, job ? 0 : 250);
  };
  signal.addEventListener('abort', () => clearTimeout(timer));

  const corner = h('div', { class: 'row' });
  const actions = () => fill(corner, own.machine && btn(t('Close the files of this machine', 'Bu makinenin dosyalarını kapat'), async () => { await allow(false); toast(t('The files of this machine are closed', 'Bu makinenin dosyaları kapalı')); }, { kind: 'quiet s' }));
  actions();
  const usual = ['', servers[0]?.id || ''];
  for (const i of [0, 1]) { const k = kept[i], ok = k && known(k.place); sides.push(side(ok ? k.place : usual[i], ok && typeof k.path === 'string' ? k.path : '', ok && k.hidden)); }
  sides.forEach((s) => s.load());
  watch();
  return [head(t('Files', 'Dosyalar'), t('Drag files from one side to the other to copy them, and hold Shift to move them. Files from your desktop can be dropped here too.', 'Kopyalamak için dosyaları bir taraftan diğerine sürükleyin, taşımak için Shift tuşunu basılı tutun. Masaüstünüzdeki dosyaları da buraya bırakabilirsiniz.'), corner), h('div', { class: 'full disks' }, sides.map((s) => s.el)), jobs];
}
