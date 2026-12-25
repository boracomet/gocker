// The data of apps from another machine: what there is, how far the copy is, and once more before the addresses change.
import { get, post } from '../api.js';
import { t, tx, bytes, ago } from '../i18n.js';
import { h, fill, btn, note, confirm, status, keepFocus, command } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';

const engines = { postgresql: 'PostgreSQL', mysql: 'MySQL', mariadb: 'MariaDB', mongodb: 'MongoDB' };
const busy = (i) => i.status === 'queued' || i.status === 'copying';
const about = (s) => ({
  queued: ['', t('Waits for its turn', 'Sırasını bekliyor')], copying: ['warn', t('Copying', 'Kopyalanıyor')], done: ['ok', t('Copied', 'Kopyalandı')],
  later: ['warn', t('Comes later', 'Sonra gelecek')], partly: ['warn', t('Not all of it yet', 'Henüz hepsi değil')], failed: ['bad', t('Did not work', 'Olmadı')],
}[s] || ['', t('Not copied yet', 'Henüz kopyalanmadı')]);

// dataCard is empty while there is nothing to copy. byHand are the commands for people who do it themselves, by app.
export function dataCard(signal, byHand = new Map()) {
  const box = h('section', { class: 'card', hidden: true }), measured = new Set();
  if (!can('settings.manage') || !can('apps.create') || !can('host.run')) return box;
  let timer;
  signal.addEventListener('abort', () => clearTimeout(timer));

  function show({ items }) {
    clearTimeout(timer);
    if (signal.aborted) return;
    const back = keepFocus(box);
    box.hidden = !items.length;
    fill(box, items.length > 0 && draw(items));
    back();
    if (items.some(busy)) timer = setTimeout(again, 2000);
  }
  async function again() {
    if (!box.isConnected) return; // another step of the page draws its own
    if (document.hidden) { timer = setTimeout(again, 2000); return; }
    try { show(await get('/movein/data', { signal })); } catch (e) { if (e.name !== 'AbortError' && e.status !== 401) timer = setTimeout(again, 5000); }
  }
  // measure asks how much there is, once for each app: that can take a while with many files.
  async function measure(items) {
    const want = items.filter((i) => !busy(i) && !measured.has(i.appId) && i.pieces.some((p) => p.size === null)).map((i) => i.appId);
    for (const id of want) measured.add(id);
    if (want.length) show(await post('/movein/data/look', { items: want }, { signal }));
  }
  async function send(what, list, more = {}) { show(await post('/movein/data/' + what, { items: list.map((i) => i.appId), ...more }, { signal })); }
  async function copy(list, all) {
    const asks = list.some((i) => i.asks);
    if ((all || asks) && !await confirm(t('Replace the data here?', 'Buradaki veriler değiştirilsin mi?'),
      all ? t('Everything is copied from the old machine once more. It takes the place of what these apps have stored here, also of what was written here since. An app with stored files stands still here meanwhile. On the old machine nothing changes.', 'Her şey eski makineden bir kez daha kopyalanır. Bu uygulamaların burada depoladıklarının, o zamandan beri burada yazılanların da yerini alır. Dosya saklayan bir uygulama bu sırada burada durur. Eski makinede hiçbir şey değişmez.')
        : t('What comes from the old machine takes the place of what these apps have stored here since they were published. An app with stored files stands still here meanwhile. On the old machine nothing changes.', 'Eski makineden gelenler, bu uygulamaların yayınlandıklarından beri burada depoladıklarının yerini alır. Dosya saklayan bir uygulama bu sırada burada durur. Eski makinede hiçbir şey değişmez.'),
      t('Replace and copy', 'Değiştir ve kopyala'), { danger: true })) return;
    await send('copy', list, all ? { again: true } : { replace: asks });
  }

  const piece = (i, p) => {
    const [kind, label] = about(p.status), from = p.from.filter(Boolean).join(', ');
    return h('li', null, h('div', { class: 'break' }, p.kind === 'database' ? t('{0} database', '{0} veritabanı', engines[p.engine] || p.engine) : t('Files', 'Dosyalar'), from && [': ', h('span', { class: 'mono' }, from)], p.to && [' → ', h('span', { class: 'mono' }, p.to === 'compose-files' ? t('files of the project', 'projenin dosyaları') : p.to)]),
      h('div', { class: 'small muted' }, [p.size === null ? t('size not known', 'boyutu bilinmiyor') : t('{0} on the disk there', 'oradaki diskte {0}', bytes(p.size)), p.done > 0 && t('{0} came', '{0} geldi', bytes(p.done))].filter(Boolean).join(' · '), i.pieces.length > 1 && p.status !== i.status && [' ', status(kind, label)]),
      p.error && h('p', { class: 'small', style: 'margin:.2rem 0 0' }, tx(p.error)));
  };
  const row = (i) => {
    const [kind, label] = about(i.status), some = i.pieces.some((p) => p.status === 'done'), hand = byHand.get(i.appId) || [];
    const doubled = i.pieces.some((p) => p.error && tx(p.error) === tx(i.error));
    return h('div', { style: 'align-items:flex-start' }, icon(i.kind === 'database' ? 'database' : i.kind === 'compose' ? 'stack' : 'rocket'), h('div', { class: 'grow', style: 'min-width:0' },
      h('div', { class: 'row', style: 'gap:.5rem' }, h('a', { class: 'break', href: '#/apps/' + i.appId, target: '_blank' }, h('strong', null, i.name)), status(kind, label), i.at > 0 && !busy(i) && h('span', { class: 'small muted' }, ago(i.at))),
      h('div', { class: 'small muted' }, t('From {0}', 'Geldiği yer: {0}', tx(i.server))),
      h('ul', { class: 'small', style: 'margin:.3rem 0 0;padding:0' }, i.pieces.map((p) => piece(i, p))),
      i.error && !doubled && note(i.status === 'failed' ? 'bad' : 'warn', tx(i.error)),
      hand.length > 0 && i.status !== 'done' && h('details', null, h('summary', null, t('Do it by hand instead', 'Bunun yerine elle yapın')), h('div', { class: 'stack' }, hand.map((s) => command(s.command, tx(s.title))))),
      h('div', { class: 'row', style: 'margin-top:.5rem' }, busy(i) ? btn(t('Stop copying', 'Kopyalamayı durdur'), () => send('stop', [i]), { kind: 's' }) : [
        i.status !== 'done' && btn(some ? t('Copy the rest', 'Kalanını kopyala') : t('Copy the data', 'Verileri kopyala'), () => copy([i]), { kind: 's primary' }),
        some && btn(t('Copy everything again', 'Hepsini yeniden kopyala'), () => copy([i], true), { kind: 's' }),
        btn(t('Take off this list', 'Bu listeden çıkar'), () => send('forget', [i]), { kind: 's quiet' })])));
  };
  function draw(items) {
    const free = items.filter((i) => !busy(i)), rest = free.filter((i) => i.status !== 'done');
    return [h('div', { class: 'between' }, h('h2', null, t('Data on the old machine', 'Eski makinedeki veriler')), items.length > 1 && free.length > 1 && (rest.length > 0
      ? btn(t('Copy the data of all', 'Hepsinin verilerini kopyala'), () => copy(rest), { kind: 'primary s', icon: 'copy' }) : btn(t('Copy all again', 'Hepsini yeniden kopyala'), () => copy(free, true), { kind: 's', icon: 'copy' }))),
    h('p', { class: 'muted' }, t('Gocker copies it from there while the old apps go on running. What they write after that does not come along, so copy again shortly before you change the addresses. Copying takes the place of what the app here has stored.', 'Eski uygulamalar çalışmaya devam ederken Gocker verileri oradan kopyalar. Bundan sonra yazdıkları gelmez, bu yüzden adresleri değiştirmeden kısa süre önce yeniden kopyalayın. Kopya, uygulamanın burada depoladıklarının yerini alır.')),
    items.some((i) => i.pieces.some((p) => p.kind === 'files')) && h('p', { class: 'small muted' }, t('Files that an app changes at that very moment can arrive damaged, above all an SQLite database. For the last copy, stop such an app on the old machine first.', 'Bir uygulamanın tam o anda değiştirdiği dosyalar, özellikle SQLite veritabanları, bozuk gelebilir. Son kopyadan önce böyle bir uygulamayı eski makinede durdurun.')),
    h('div', { class: 'list' }, items.map(row))];
  }

  get('/movein/data', { signal }).then((r) => { show(r); return measure(r.items); }).catch(() => {}); // the rest of the page does not depend on it
  return box;
}
