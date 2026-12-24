// Sending a folder or a packed file from this computer. A folder is packed here, without any library.
import { upload } from './api.js';
import { t, tx, percent } from './i18n.js';
import { h, fill, btn, note, run } from './ui.js';
import { icon } from './icons.js';

const LIMIT = 1024 ** 3; // the server refuses more
// The server leaves these out too; leaving them out here saves sending them. Keep it like leftOut in internal/gitsrc.
const JUNK = new Set(['.git', '.hg', '.svn', 'node_modules', '.venv', 'venv', '__pycache__', '.next', '.nuxt', '.svelte-kit', '.turbo', '.parcel-cache', '.gradle', '.terraform', '__macosx', '.ds_store', 'thumbs.db', 'desktop.ini', '.idea', '.vs']);
const junk = (name) => JUNK.has(name.toLowerCase()) || name.startsWith('._');
const packed = (name) => /\.(zip|tar|tgz|tar\.gz)$/i.test(name);
const tooBig = () => new Error(t('This is too big. Gocker accepts up to 1 GB and 200,000 files. Leave out videos, databases and other large files.', 'Bu çok büyük. Gocker en fazla 1 GB ve 200.000 dosya kabul eder. Videoları, veritabanlarını ve diğer büyük dosyaları dışarıda bırakın.'));

// sender is a place to drop a folder or a packed file on. o: appId (for an app that exists), signal, and
// done(answer), which gets what the server found.
export function sender(o) {
  const box = h('div', { class: 'stack-s' }), stop = new AbortController();
  o.signal?.addEventListener('abort', () => stop.abort(), { signal: stop.signal });
  const folder = h('input', { type: 'file', webkitdirectory: true, hidden: true, onchange: () => take(() => fromPicker(folder.files)) });
  const file = h('input', { type: 'file', accept: '.zip,.tar,.tgz,.gz', hidden: true, onchange: () => file.files[0] && take(() => ({ name: file.files[0].name, blob: file.files[0] })) });
  const drop = h('div', { class: 'drop', ondragover: (e) => { e.preventDefault(); drop.classList.add('over'); }, ondragleave: (e) => { if (!drop.contains(e.relatedTarget)) drop.classList.remove('over'); }, ondrop: (e) => {
    e.preventDefault();
    drop.classList.remove('over');
    // Only now does the browser still give them out, not after the first pause.
    const entries = [...e.dataTransfer.items].filter((i) => i.kind === 'file').map((i) => i.webkitGetAsEntry?.()).filter(Boolean), one = e.dataTransfer.files[0];
    take(async () => (one && packed(one.name) && (entries.length ? entries.length === 1 && entries[0].isFile : true) ? { name: one.name, blob: one } : fromDrop(entries)));
  } }, icon('folder'), h('strong', null, t('Drop your folder or a zip file here', 'Klasörünüzü ya da bir zip dosyasını buraya bırakın')),
  h('div', { class: 'row' }, 'webkitdirectory' in folder && btn(t('Choose a folder', 'Klasör seç'), () => folder.click(), { kind: 's primary' }), btn(t('Choose a zip file', 'Zip dosyası seç'), () => file.click(), { kind: 's' })),
  h('p', { class: 'small muted' }, t('It is sent to your own panel only. Left out: node_modules, .git, the .env file and everything your .gitignore names.', 'Yalnızca kendi panelinize gönderilir. Dışarıda bırakılanlar: node_modules, .git, .env dosyası ve .gitignore’da yazan her şey.')), folder, file);
  const problem = h('div');
  const start = () => fill(box, problem, drop);
  start();

  const take = (read) => run(null, async () => {
    fill(problem);
    const bar = h('i'), text = h('span', { class: 'small muted num', role: 'status' }, t('Reading the files…', 'Dosyalar okunuyor…'));
    const meter = h('div', { class: 'meter ok', role: 'progressbar', 'aria-label': t('Sent', 'Gönderilen'), 'aria-valuemin': 0, 'aria-valuemax': 100 }, bar);
    const own = new AbortController();
    fill(box, h('div', { class: 'drop busy' }, icon('folder'), meter, text, btn(t('Cancel', 'Vazgeç'), () => own.abort(), { kind: 's quiet' })));
    try {
      const { name, blob } = await read();
      if (own.signal.aborted || stop.signal.aborted) return start();
      if (blob.size > LIMIT) throw tooBig();
      const answer = await upload(`/uploads?name=${encodeURIComponent(name)}&appId=${encodeURIComponent(o.appId || '')}`, blob, { plain: true, signal: AbortSignal.any([own.signal, stop.signal]), onprogress: (part) => {
        bar.style.width = part * 100 + '%';
        meter.setAttribute('aria-valuenow', Math.round(part * 100));
        fill(text, part < 1 ? t('Sending, {0}', 'Gönderiliyor, {0}', percent(part * 100)) : t('Looking at the code…', 'Koda bakılıyor…'));
      } });
      await o.done(answer);
    } catch (e) {
      start();
      folder.value = file.value = ''; // the same one may be chosen again
      if (e.name !== 'AbortError') fill(problem, note('bad', e.name === 'NotFoundError' || e.name === 'NotReadableError' ? t('The browser could not read one of the files. Pack the folder as a zip file and choose that.', 'Tarayıcı dosyalardan birini okuyamadı. Klasörü zip olarak paketleyip onu seçin.') : e.message));
    }
  });
  return box;
}

// codeNotes are the sentences about what was left out. env: what became of the values in the .env file.
export const codeNotes = (answer, env) => answer.notes.length > 0 && note('info', [...answer.notes.map(tx), answer.env && env].filter(Boolean).map((n) => h('p', { class: 'small' }, n)));

function fromPicker(list) {
  const files = [...list].map((f) => [f.webkitRelativePath || f.name, f]).filter(([path]) => !path.split('/').some(junk));
  if (!files.length) throw nothing();
  return pack(files[0][0].split('/')[0], files);
}
const nothing = () => new Error(t('There are no files in this folder.', 'Bu klasörde dosya yok.'));

// fromDrop walks through dropped folders. What does not belong into an app is not even opened.
async function fromDrop(entries) {
  const files = [], ask = (fn) => new Promise(fn);
  const walk = async (entry, path) => {
    if (junk(entry.name)) return;
    if (files.length > 200000) throw tooBig();
    if (entry.isFile) return files.push([path + entry.name, await ask((ok, no) => entry.file(ok, no))]);
    const reader = entry.createReader();
    for (;;) { // it gives out at most 100 at once
      const some = await ask((ok, no) => reader.readEntries(ok, no));
      if (!some.length) return;
      for (const e of some) await walk(e, path + entry.name + '/');
    }
  };
  for (const e of entries) await walk(e, '');
  if (!files.length) throw nothing();
  return pack(entries.length === 1 ? entries[0].name : t('{0} files', '{0} dosya', files.length), files);
}

// pack makes a .tar.gz. The files are only named here; the browser reads them while it compresses.
async function pack(name, files) {
  const parts = [];
  let size = 0;
  for (const [path, f] of files) {
    if ((size += f.size) > LIMIT) throw tooBig();
    parts.push(...header(path, f.size), f, new Uint8Array((512 - (f.size % 512)) % 512));
  }
  const tar = new Blob([...parts, new Uint8Array(1024)]);
  if (!window.CompressionStream) return { name, blob: tar };
  return { name, blob: await new Response(tar.stream().pipeThrough(new CompressionStream('gzip'))).blob() };
}

// header is the block before a file in a tar archive. A path that does not fit gets a block of its own (POSIX pax).
function header(path, size) {
  const text = new TextEncoder(), bytes = text.encode(path);
  if (bytes.length <= 100) return [block(bytes, size, '0')];
  const rest = text.encode(` path=${path}\n`);
  let n = rest.length + 1;
  while (String(n).length + rest.length !== n) n = String(n).length + rest.length; // the number counts itself too
  const record = new Uint8Array(Math.ceil(n / 512) * 512);
  record.set(text.encode(String(n)));
  record.set(rest, String(n).length);
  return [block(text.encode('path'), n, 'x'), record, block(bytes.slice(0, 100), size, '0')];
}
function block(name, size, kind) {
  const b = new Uint8Array(512), text = new TextEncoder();
  const put = (at, s) => b.set(text.encode(s), at), octal = (at, n, len) => put(at, n.toString(8).padStart(len - 1, '0'));
  b.set(name);
  octal(100, 0o644, 8); octal(108, 0, 8); octal(116, 0, 8); octal(124, size, 12); octal(136, 0, 12);
  put(148, '        '); put(156, kind); put(257, 'ustar'); put(263, '00');
  put(148, b.reduce((a, c) => a + c, 0).toString(8).padStart(6, '0') + '\0 ');
  return b;
}
