import { get, post, put, del, upload, ensureConfirmed } from '../api.js';
import { t, bytes, ago, dateTime, clock, dayName, percent } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, command, dialog, confirm, empty, status, toast } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';
import { remoteCard } from './backups-remote.js';
import { momentsCard } from './backups-moments.js';

const pauses = () => t('An app with stored data pauses for a moment while it is copied, so the copy is consistent. PostgreSQL, MySQL, MariaDB and MongoDB from the catalogue go on working.', 'Verisi olan bir uygulama, kopya tutarlı olsun diye yedeklenirken kısa süre durur. Katalogdaki PostgreSQL, MySQL, MariaDB ve MongoDB çalışmaya devam eder.');
const full = (hour) => String(hour).padStart(2, '0') + ':00';
const often = (every) => (every === 24 ? t('Every day', 'Her gün') : every === 1 ? t('Every hour', 'Her saat') : t('Every {0} hours', '{0} saatte bir', every));
// The times of one day, the long lists cut short.
const times = (hour, every) => { const all = Array.from({ length: 24 / every }, (_, i) => full((hour % every) + i * every)); return all.length > 4 ? all.slice(0, 3).join(', ') + ' …' : all.join(', '); };

export default async function backups({ signal, refresh }) {
  const b = await get('/backups', { signal });
  // A backup of the panel holds every secret, so it is only for owners and administrators.
  const all = can('*'), mine = b.apps;
  const st = { running: ['busy', t('Running', 'Sürüyor')], done: ['ok', t('Ready', 'Hazır')], failed: ['bad', t('Failed', 'Başarısız')] };
  // Everything is ticked at first. The backups are made one after the other, so only one app pauses at a time.
  const now = () => dialog(t('Back up now', 'Şimdi yedekle'), (close) => {
    const boxes = [...(all ? [['', t('The panel (settings, people, apps list)', 'Paneli (ayarlar, kişiler, uygulama listesi)')]] : []), ...mine.map((a) => [a.id, t('{0} (its stored data)', '{0} (saklanan verileri)', a.name)])]
      .map(([id, text]) => { const el = check('', h('span', { class: 'break' }, text), true); return { id, el, box: el.querySelector('input') }; });
    const every = check('', t('All', 'Hepsi'), true), top = every.querySelector('input'), several = boxes.length > 1;
    top.onchange = () => { for (const b of boxes) b.box.checked = top.checked; };
    for (const b of boxes) b.box.onchange = () => { const n = boxes.filter((x) => x.box.checked).length; top.checked = n === boxes.length; top.indeterminate = n > 0 && n < boxes.length; };
    return form({ label: t('Start', 'Başlat'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async () => {
      const on = boxes.filter((b) => b.box.checked).map((b) => b.id);
      if (!on.length) throw new Error(t('Choose at least one.', 'En az bir tane seçin.'));
      await post('/backups', { panel: on.includes(''), apps: on.filter(Boolean) });
      close(); reload();
    } }, h('div', { class: 'stack-s' }, several && every, h('div', { class: 'stack-s' + (several ? ' picks' : ''), role: 'group', 'aria-label': t('What', 'Neyi') }, boxes.map((b) => b.el))),
    note('info', pauses()));
  });
  const download = async (i) => { if (await ensureConfirmed()) h('a', { href: `/api/v1/backups/${i.id}/download`, download: true }).click(); };

  const tryOut = async (i) => { await post(`/backups/${i.id}/try`); toast(t('We are opening it. Nothing in use changes.', 'Yedeği açıyoruz. Kullanımdaki hiçbir şey değişmez.')); reload(); };

  const target = (list, label, help) => field('appId', label, { options: list.map((a) => [a.id, a.name]), help });
  const chosen = (v) => { if (!v.appId) throw Object.assign(new Error(t('Please choose an app.', 'Lütfen bir uygulama seçin.')), { field: 'appId' }); return v.appId; };
  // The app of the backup comes first. When it is gone nothing is chosen, so no other app loses its data by accident.
  const restore = (i) => dialog(t('Restore this backup', 'Bu yedeği geri yükle'), (close) => {
    const own = mine.find((a) => a.id === i.appId), others = mine.filter((a) => a !== own);
    return form({ label: t('Restore', 'Geri yükle'), danger: true, footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const appId = chosen(v); await post(`/backups/${i.id}/restore`, appId === i.appId ? {} : { appId }); close(); toast(t('Started', 'Başladı')); reload(); } },
      h('p', { class: 'muted' }, t('Data of {0} from {1}. It replaces the data of the app you choose; we save that first.', '{0} verileri, {1}. Seçtiğiniz uygulamanın verilerinin yerine geçer; önce onları yedekleriz.', i.appName || i.appId, dateTime(i.createdAt))),
      !own && note('info', t('This app is gone. Create one of the same kind first, then choose it here.', 'Bu uygulama artık yok. Önce aynı türden bir uygulama oluşturun, sonra burada onu seçin.')),
      target([own || { id: '', name: t('Choose…', 'Seçin…') }, ...others], t('Into which app', 'Hangi uygulamaya'), t('Another app needs storage folders with the same names.', 'Başka bir uygulamada aynı adlı depolama klasörleri olmalı.')));
  });

  // The panel cannot replace the database it is working with, so this happens in the terminal.
  const restorePanel = (i) => dialog(t('Restore the panel', 'Paneli geri yükle'), (close) => h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('This brings back the settings, people and apps as they were on {0}. It is done in the terminal of the machine, because Gocker has to stop for it. What is there now is kept beside it.', 'Bu, ayarları, kişileri ve uygulamaları {0} tarihindeki hâliyle geri getirir. Gocker bunun için durmak zorunda olduğundan makinenin terminalinde yapılır. Şu anki veriler yanında saklanır.', dateTime(i.createdAt))),
    note('info', t('Download the backup first. On a new computer, install Gocker there and copy the file to it.', 'Önce yedeği indirin. Yeni bir bilgisayarda oraya Gocker’ı kurup dosyayı kopyalayın.')),
    command('sudo gocker service stop', t('1. Stop Gocker', '1. Gocker’ı durdurun')),
    command('sudo gocker restore ' + i.file, t('2. Put the file back, in the folder where it lies', '2. Dosyanın bulunduğu klasörde onu geri yükleyin')),
    command('sudo gocker service start', t('3. Start Gocker again', '3. Gocker’ı yeniden başlatın')),
    h('p', { class: 'small muted' }, t('On Windows leave out “sudo” and open the terminal as administrator.', 'Windows’ta “sudo” yazmayın ve terminali yönetici olarak açın.')),
    h('div', { class: 'dlg-foot' }, btn(t('Download', 'İndir'), () => download(i)), btn(t('Close', 'Kapat'), () => close(), { kind: 'primary' }))));

  const bring = () => dialog(t('Upload a backup', 'Yedek yükle'), (close) => {
    const stop = new AbortController(), fillBar = h('i'), text = h('span', { class: 'small muted num' });
    signal.addEventListener('abort', () => { stop.abort(); close(); }, { signal: stop.signal });
    const bar = h('div', { class: 'meter ok', role: 'progressbar', 'aria-label': t('Sent', 'Gönderilen'), 'aria-valuemin': 0, 'aria-valuemax': 100 }, fillBar), progress = h('div', { class: 'stack-s', hidden: true }, bar, text);
    const at = (part) => { fillBar.style.width = part * 100 + '%'; bar.setAttribute('aria-valuenow', Math.round(part * 100)); fill(text, part < 1 ? percent(part * 100) : t('Checking the file…', 'Dosya denetleniyor…')); };
    return form({ label: t('Upload', 'Yükle'), footClass: 'dlg-foot', cancel: () => { stop.abort(); close(); }, onsubmit: async (v, f) => {
      const file = f.elements.file.files[0], appId = chosen(v);
      if (!file) throw Object.assign(new Error(t('Please choose a file.', 'Lütfen bir dosya seçin.')), { field: 'file' });
      try { await upload('/backups/upload?appId=' + encodeURIComponent(appId), file, { signal: stop.signal, onprogress: (part) => { progress.hidden = false; at(part); } }); } finally { progress.hidden = true; }
      close();
      toast(t('Uploaded. You can restore it from the list.', 'Yüklendi. Listeden geri yükleyebilirsiniz.'));
      reload();
    } }, h('p', { class: 'muted' }, t('An app backup you downloaded from this or another Gocker. Nothing changes in the app until you restore it.', 'Bu ya da başka bir Gocker’dan indirdiğiniz uygulama yedeği. Geri yükleyene kadar uygulamada hiçbir şey değişmez.')),
    field('file', t('File', 'Dosya'), { type: 'file', accept: '.gz,.tgz' }), target(mine, t('For which app', 'Hangi uygulama için')), progress);
  }, { sticky: true });

  const list = h('div'), running = (items) => items.some((i) => i.status === 'running');
  const row = (i) => h('div', null, icon('archive'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, i.kind === 'panel' ? t('Panel', 'Panel') : i.appName || i.appId), h('div', { class: 'small muted break' }, [clock(i.createdAt), i.size && bytes(i.size), i.remote === 'done' && t('also in the storage', 'depolamada da var'), i.error].filter(Boolean).join(' · ')), i.tried && h('div', { class: 'small muted break', style: i.tried.bad ? 'color:var(--bad)' : '' }, t('Tried {0}: {1}', 'Denendi, {0}: {1}', ago(i.tried.at), i.tried.text))), status(...(i.status === 'done' && i.tried?.bad ? ['bad', t('Does not work', 'Çalışmıyor')] : st[i.status])),
    i.status === 'done' && btn(t('Try it', 'Dene'), () => tryOut(i), { kind: 's' }),
    i.status === 'done' && btn(t('Download', 'İndir'), () => download(i), { kind: 's' }), i.status === 'done' && btn(t('Restore', 'Geri yükle'), () => (i.kind === 'app' ? restore(i) : restorePanel(i)), { kind: 's' }),
    i.status !== 'running' && btn('', async () => { if (await confirm(t('Delete this backup?', 'Bu yedek silinsin mi?'), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) { await del('/backups/' + i.id); reload(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }));
  // One group per day. The newest is open, a short list as a whole, and what somebody opened or closed stays that way.
  const opened = new Map();
  const drawList = (items) => {
    if (!items.length) return fill(list, h('div', { class: 'card' }, empty(t('No backups yet', 'Henüz yedek yok'), t('Make the first one now, it takes a few seconds.', 'İlkini şimdi alın, birkaç saniye sürer.'))));
    const days = new Map();
    for (const i of items) { const day = new Date(i.createdAt).toDateString(); days.set(day, [...(days.get(day) || []), i]); }
    fill(list, h('section', { class: 'card flush days' }, [...days].map(([day, own], n) => {
      const size = own.reduce((sum, i) => sum + i.size, 0), failed = own.filter((i) => i.status === 'failed').length, inside = h('div', { class: 'list' });
      const show = () => { if (group.open && !inside.firstChild) fill(inside, own.map(row)); };
      const group = h('details', { open: opened.get(day) ?? (n === 0 || items.length <= 8), ontoggle: () => { opened.set(day, group.open); show(); } },
        h('summary', null, h('span', null, h('strong', null, dayName(own[0].createdAt)), h('span', { class: 'small muted' }, [own.length === 1 ? t('1 backup', '1 yedek') : t('{0} backups', '{0} yedek', own.length), size > 0 && bytes(size)].filter(Boolean).join(' · ')), failed > 0 && status('bad', t('{0} failed', '{0} başarısız', failed)))), inside);
      show();
      return group;
    })));
  };
  // Before anybody chose something, every app is ticked and new ones too: nobody thinks of the backup on the day they add a database.
  const fresh = all && !b.planned;
  const saveSchedule = async (v) => {
    const others = b.schedule.apps.filter((id) => !mine.some((a) => a.id === id)), on = mine.filter((a) => v['app_' + a.id]).map((a) => a.id);
    await put('/backups/schedule', { panel: v.panel ?? b.schedule.panel, hour: all ? Number(v.hour) : b.schedule.hour, every: all ? Number(v.every) : b.schedule.every, keep: all ? v.keep : b.schedule.keep, try: v.try ?? b.schedule.try, all: v.all ?? b.schedule.all, apps: [...others, ...on], skip: mine.map((a) => a.id).filter((id) => !on.includes(id)) });
    toast(t('Saved', 'Kaydedildi')); refresh();
  };
  const every = field('every', t('How often', 'Ne sıklıkla'), { value: b.schedule.every, options: [24, 12, 6, 3, 2, 1].map((n) => [n, often(n)]) }), at = h('div'), rest = h('div', { class: 'stack-s' }), choice = every.querySelector('select');
  const plan = () => {
    const n = Number(choice.value);
    fill(at, field('hour', t('At', 'Saat'), { value: b.schedule.hour % n, options: Array.from({ length: n }, (_, i) => [i, times(i, n)]) }));
    at.hidden = n === 1;
    fill(rest, n < 24 && [h('p', { class: 'small muted' }, t('About half of those kept are the newest, the others one for each day before.', 'Saklananların yaklaşık yarısı en yenilerdir, ötekiler önceki her gün için birer tanedir.')), h('p', { class: 'small muted' }, pauses())]);
  };
  choice.onchange = plan;
  plan();
  let timer;
  // Only the list is drawn again, so a half-changed schedule stays as it is.
  async function reload() {
    clearTimeout(timer);
    const n = document.hidden ? null : await get('/backups', { signal }).catch(() => null);
    if (signal.aborted) return;
    if (n) drawList(n.items);
    if (!n || running(n.items)) timer = setTimeout(reload, 3000);
  }
  signal.addEventListener('abort', () => clearTimeout(timer));
  drawList(b.items);
  if (running(b.items)) timer = setTimeout(reload, 3000);
  return [
    head(t('Backups', 'Yedekler'), t('Copies for the day something goes wrong.', 'Bir şey ters gittiğinde elinizde bir kopya olsun.'), [mine.length > 0 && btn(t('Upload a backup', 'Yedek yükle'), bring), (all || mine.length > 0) && btn(t('Back up now', 'Şimdi yedekle'), now, { kind: 'primary', icon: 'archive' })]),
    card(t('Regularly, by itself', 'Düzenli, kendiliğinden'), form({ class: 'narrow', onsubmit: saveSchedule },
      fresh && h('p', { class: 'muted' }, t('Nothing is backed up by itself yet. Choose and save.', 'Henüz hiçbir şey kendiliğinden yedeklenmiyor. Seçip kaydedin.')),
      b.left.length > 0 && note('warn', t('These apps keep data, but are not backed up by themselves: {0}', 'Bu uygulamalar veri saklıyor ama kendiliğinden yedeklenmiyor: {0}', b.left.map((a) => a.name).join(', '))),
      all && check('panel', t('The panel', 'Panel'), b.schedule.panel, t('Settings, people, the list of apps and their variables.', 'Ayarlar, kişiler, uygulama listesi ve değişkenleri.')), mine.map((a) => check('app_' + a.id, a.name, b.schedule.apps.includes(a.id) || fresh)),
      all && check('all', t('New apps too', 'Yeni uygulamalar da'), b.schedule.all || fresh, t('Every app with stored data that you add later is backed up as well.', 'Sonradan eklediğiniz, veri saklayan her uygulama da yedeklenir.')),
      all && h('div', { class: 'cols' }, every, at), all && field('keep', t('Keep the newest', 'Son kaç yedek kalsın'), { type: 'number', min: 1, max: 60, value: b.schedule.keep }), all && rest,
      all && check('try', t('Try the backups once a week', 'Yedekleri haftada bir dene'), b.schedule.try, t('Gocker opens the newest one away from everything in use, and a database reads it into a copy that is deleted afterwards. You only hear from us when one does not work.', 'Gocker en yenisini kullanımdaki her şeyden uzakta açar; veritabanı yedeği, sonra silinen bir kopyaya yüklenir. Yalnızca biri çalışmazsa haber veririz.')),
      !all && h('p', { class: 'small muted' }, [often(b.schedule.every), b.schedule.every > 1 && times(b.schedule.hour, b.schedule.every), t('Keep the newest', 'Son kaç yedek kalsın') + ': ' + b.schedule.keep].filter(Boolean).join(' · ')))),
    await momentsCard({ signal, reload }),
    all ? await remoteCard({ signal, refresh, reload, folder: b.folder, apps: mine }) : !b.remote && note('warn', t('These copies are on the same disk. If it breaks they are lost too, so download one now and then and keep it somewhere else.', 'Bu kopyalar aynı diskte duruyor. Disk bozulursa onlar da kaybolur; arada bir indirip başka bir yerde saklayın.'), h('div', { class: 'small muted break' }, b.folder)),
    all && h('p', { class: 'small muted' }, t('A panel backup you download contains the encryption key, so guard it like a password.', 'İndirdiğiniz panel yedeği şifreleme anahtarını da içerir, onu bir parola gibi koruyun.')),
    list,
  ];
}
