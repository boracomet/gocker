import { get, post, put, del, upload, ensureConfirmed } from '../api.js';
import { t, bytes, ago, dateTime, percent } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, command, dialog, confirm, empty, status, toast } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';
import { remoteCard } from './backups-remote.js';
import { momentsCard } from './backups-moments.js';

export default async function backups({ signal, refresh }) {
  const b = await get('/backups', { signal });
  // A backup of the panel holds every secret, so it is only for owners and administrators.
  const all = can('*'), mine = b.apps;
  const st = { running: ['busy', t('Running', 'Sürüyor')], done: ['ok', t('Ready', 'Hazır')], failed: ['bad', t('Failed', 'Başarısız')] };
  const now = () => dialog(t('Back up now', 'Şimdi yedekle'), (close) => form({ label: t('Start', 'Başlat'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await post('/backups', v.what === 'panel' ? { kind: 'panel' } : { kind: 'app', appId: v.what }); close(); reload(); } }, field('what', t('What', 'Neyi'), { options: [...(all ? [['panel', t('The panel (settings, people, apps list)', 'Paneli (ayarlar, kişiler, uygulama listesi)')]] : []), ...mine.map((a) => [a.id, t('{0} (its stored data)', '{0} (saklanan verileri)', a.name)])] }), note('info', t('An app with stored data pauses for a moment while it is copied, so the copy is consistent. PostgreSQL, MySQL, MariaDB and MongoDB from the catalogue go on working.', 'Verisi olan bir uygulama, kopya tutarlı olsun diye yedeklenirken kısa süre durur. Katalogdaki PostgreSQL, MySQL, MariaDB ve MongoDB çalışmaya devam eder.'))));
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
  const drawList = (items) => fill(list, items.length ? h('section', { class: 'card flush' }, h('div', { class: 'list' }, items.map((i) => h('div', null, icon('archive'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, i.kind === 'panel' ? t('Panel', 'Panel') : i.appName || i.appId), h('div', { class: 'small muted break' }, [ago(i.createdAt), i.size && bytes(i.size), i.remote === 'done' && t('also in the storage', 'depolamada da var'), i.error].filter(Boolean).join(' · ')), i.tried && h('div', { class: 'small muted break', style: i.tried.bad ? 'color:var(--bad)' : '' }, t('Tried {0}: {1}', 'Denendi, {0}: {1}', ago(i.tried.at), i.tried.text))), status(...(i.status === 'done' && i.tried?.bad ? ['bad', t('Does not work', 'Çalışmıyor')] : st[i.status])),
      i.status === 'done' && btn(t('Try it', 'Dene'), () => tryOut(i), { kind: 's' }),
      i.status === 'done' && btn(t('Download', 'İndir'), () => download(i), { kind: 's' }), i.status === 'done' && btn(t('Restore', 'Geri yükle'), () => (i.kind === 'app' ? restore(i) : restorePanel(i)), { kind: 's' }),
      i.status !== 'running' && btn('', async () => { if (await confirm(t('Delete this backup?', 'Bu yedek silinsin mi?'), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) { await del('/backups/' + i.id); reload(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))))
      : h('div', { class: 'card' }, empty(t('No backups yet', 'Henüz yedek yok'), t('Make the first one now, it takes a few seconds.', 'İlkini şimdi alın, birkaç saniye sürer.'))));
  // Before anybody chose something, every app is ticked and new ones too: nobody thinks of the backup on the day they add a database.
  const fresh = all && !b.planned;
  const saveSchedule = async (v) => {
    const others = b.schedule.apps.filter((id) => !mine.some((a) => a.id === id)), on = mine.filter((a) => v['app_' + a.id]).map((a) => a.id);
    await put('/backups/schedule', { panel: v.panel ?? b.schedule.panel, hour: all ? Number(v.hour) : b.schedule.hour, keep: all ? v.keep : b.schedule.keep, try: v.try ?? b.schedule.try, all: v.all ?? b.schedule.all, apps: [...others, ...on], skip: mine.map((a) => a.id).filter((id) => !on.includes(id)) });
    toast(t('Saved', 'Kaydedildi')); refresh();
  };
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
    card(t('Every day, by itself', 'Her gün, kendiliğinden'), form({ class: 'narrow', onsubmit: saveSchedule },
      fresh && h('p', { class: 'muted' }, t('Nothing is backed up every day yet. Choose and save.', 'Henüz hiçbir şey her gün yedeklenmiyor. Seçip kaydedin.')),
      b.left.length > 0 && note('warn', t('These apps keep data and are in no daily backup: {0}', 'Bu uygulamalar veri saklıyor ama hiçbir günlük yedekte yok: {0}', b.left.map((a) => a.name).join(', '))),
      all && check('panel', t('The panel', 'Panel'), b.schedule.panel, t('Settings, people, the list of apps and their variables.', 'Ayarlar, kişiler, uygulama listesi ve değişkenleri.')), mine.map((a) => check('app_' + a.id, a.name, b.schedule.apps.includes(a.id) || fresh)),
      all && check('all', t('New apps too', 'Yeni uygulamalar da'), b.schedule.all || fresh, t('Every app with stored data that you add later is backed up as well.', 'Sonradan eklediğiniz, veri saklayan her uygulama da yedeklenir.')),
      all && h('div', { class: 'cols' }, field('hour', t('At', 'Saat'), { value: b.schedule.hour, options: Array.from({ length: 24 }, (_, i) => [i, String(i).padStart(2, '0') + ':00']) }), field('keep', t('Keep the newest', 'Son kaç yedek kalsın'), { type: 'number', min: 1, max: 60, value: b.schedule.keep })),
      all && check('try', t('Try the backups once a week', 'Yedekleri haftada bir dene'), b.schedule.try, t('Gocker opens the newest one away from everything in use, and a database reads it into a copy that is deleted afterwards. You only hear from us when one does not work.', 'Gocker en yenisini kullanımdaki her şeyden uzakta açar; veritabanı yedeği, sonra silinen bir kopyaya yüklenir. Yalnızca biri çalışmazsa haber veririz.')),
      !all && h('p', { class: 'small muted' }, t('Every day at {0}:00. The newest {1} are kept.', 'Her gün saat {0}:00. Son {1} yedek saklanır.', String(b.schedule.hour).padStart(2, '0'), b.schedule.keep)))),
    await momentsCard({ signal, reload }),
    all ? await remoteCard({ signal, refresh, reload, folder: b.folder }) : !b.remote && note('warn', t('These copies are on the same disk. If it breaks they are lost too, so download one now and then and keep it somewhere else.', 'Bu kopyalar aynı diskte duruyor. Disk bozulursa onlar da kaybolur; arada bir indirip başka bir yerde saklayın.'), h('div', { class: 'small muted break' }, b.folder)),
    all && h('p', { class: 'small muted' }, t('A panel backup you download contains the encryption key, so guard it like a password.', 'İndirdiğiniz panel yedeği şifreleme anahtarını da içerir, onu bir parola gibi koruyun.')),
    list,
  ];
}
