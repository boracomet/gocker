import { get, post, put, del, ensureConfirmed } from '../api.js';
import { t, bytes, ago } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, dialog, confirm, empty, status, toast } from '../ui.js';
import { icon } from '../icons.js';

export default async function backups({ signal, refresh }) {
  const [b, apps] = await Promise.all([get('/backups', { signal }), get('/apps', { signal })]);
  const st = { running: ['busy', t('Running', 'Sürüyor')], done: ['ok', t('Ready', 'Hazır')], failed: ['bad', t('Failed', 'Başarısız')] };
  const now = () => dialog(t('Back up now', 'Şimdi yedekle'), (close) => form({ label: t('Start', 'Başlat'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await post('/backups', v.what === 'panel' ? { kind: 'panel' } : { kind: 'app', appId: v.what }); close(); reload(); } }, field('what', t('What', 'Neyi'), { options: [['panel', t('The panel (settings, people, apps list)', 'Paneli (ayarlar, kişiler, uygulama listesi)')], ...apps.items.map((a) => [a.id, a.name + t(' (its stored data)', ' (saklanan verileri)')])] }), note('info', t('An app with stored data pauses for a moment while it is copied, so the copy is consistent.', 'Verisi olan bir uygulama, kopya tutarlı olsun diye yedeklenirken kısa süre durur.'))));
  const download = async (i) => { if (await ensureConfirmed()) h('a', { href: `/api/v1/backups/${i.id}/download`, download: true }).click(); };
  const list = h('div'), running = (items) => items.some((i) => i.status === 'running');
  const drawList = (items) => fill(list, items.length ? h('section', { class: 'card flush' }, h('div', { class: 'list' }, items.map((i) => h('div', null, icon('archive'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, i.kind === 'panel' ? t('Panel', 'Panel') : i.appName || i.appId), h('div', { class: 'small muted break' }, [ago(i.createdAt), i.size && bytes(i.size), i.error].filter(Boolean).join(' · '))), status(...st[i.status]),
      i.status === 'done' && btn(t('Download', 'İndir'), () => download(i), { kind: 's' }), i.status === 'done' && i.kind === 'app' && btn(t('Restore', 'Geri yükle'), async () => { if (await confirm(t(`Put back the data of ${i.appName}?`, `${i.appName} verileri geri yüklensin mi?`), t('Its current data is replaced with this copy. We save the current data first.', 'Şimdiki verilerin yerine bu kopya gelir. Önce şimdiki verileri yedekleriz.'), t('Restore', 'Geri yükle'), { danger: true })) { await post(`/backups/${i.id}/restore`); toast(t('Started', 'Başladı')); reload(); } }, { kind: 's' }),
      i.status !== 'running' && btn('', async () => { if (await confirm(t('Delete this backup?', 'Bu yedek silinsin mi?'), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) { await del('/backups/' + i.id); reload(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))))
      : h('div', { class: 'card' }, empty(t('No backups yet', 'Henüz yedek yok'), t('Make the first one now, it takes a few seconds.', 'İlkini şimdi alın, birkaç saniye sürer.'))));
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
    head(t('Backups', 'Yedekler'), t('Copies for the day something goes wrong.', 'Bir şey ters gittiğinde elinizde bir kopya olsun.'), btn(t('Back up now', 'Şimdi yedekle'), now, { kind: 'primary', icon: 'archive' })),
    card(t('Every day, by itself', 'Her gün, kendiliğinden'), form({ class: 'narrow', onsubmit: async (v) => { await put('/backups/schedule', { panel: v.panel, hour: Number(v.hour), keep: v.keep, apps: [...b.schedule.apps.filter((id) => !apps.items.some((a) => a.id === id)), ...apps.items.filter((a) => v['app_' + a.id]).map((a) => a.id)] }); toast(t('Saved', 'Kaydedildi')); refresh(); } }, check('panel', t('The panel', 'Panel'), b.schedule.panel, t('Settings, people, the list of apps and their variables.', 'Ayarlar, kişiler, uygulama listesi ve değişkenleri.')), apps.items.map((a) => check('app_' + a.id, a.name, b.schedule.apps.includes(a.id))),
      h('div', { class: 'cols' }, field('hour', t('At', 'Saat'), { value: b.schedule.hour, options: Array.from({ length: 24 }, (_, i) => [i, String(i).padStart(2, '0') + ':00']) }), field('keep', t('Keep the newest', 'Son kaç yedek kalsın'), { type: 'number', min: 1, max: 60, value: b.schedule.keep })))),
    note('warn', t('These copies are on the same disk. Download one now and then and keep it somewhere else. A panel backup contains the encryption key, so store it like a password.', 'Bu kopyalar aynı diskte duruyor. Arada bir indirip başka bir yerde saklayın. Panel yedeği şifreleme anahtarını da içerir, bu yüzden onu bir parola gibi koruyun.'), h('div', { class: 'small muted break' }, b.folder)),
    list,
  ];
}
