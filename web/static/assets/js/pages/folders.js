// The folders of the machine that an app has. Only people who look after the whole panel change them.
import { put } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, card, check, dialog, field, form, confirm, toast } from '../ui.js';
import { can } from '../main.js';

export function foldersCard(a, list, saved) {
  const mine = can('*') && !a.preview.of;
  if (a.driver !== 'docker' || (!mine && !list.length)) return null;
  const box = h('div');
  const save = async (items) => { const r = await put(`/apps/${a.id}/folders`, { items }); list = r.items; draw(); toast(t('Saved', 'Kaydedildi')); saved(r.needsDeploy); };
  const edit = (f) => dialog(f ? t('Folder of this machine', 'Bu makinenin bir klasörü') : t('Add a folder of this machine', 'Bu makineden bir klasör ekle'), (close) => form({ label: t('Save', 'Kaydet'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
    const now = { folder: v.folder.trim(), path: v.path.trim(), readOnly: v.readOnly };
    await save(f ? list.map((x) => (x === f ? now : x)) : [...list, now]);
    close();
  } },
  field('folder', a.serverName ? t('Folder on {0}', '{0} üzerindeki klasör', a.serverName) : t('Folder on this machine', 'Bu makinedeki klasör'), { value: f?.folder || '', mono: true, placeholder: '/mnt/photos', required: true, help: t('It has to exist. Choose one with only what the app needs. On macOS and Windows, Docker Desktop has to share it: Settings, Resources, File sharing.', 'Var olmalıdır. İçinde yalnızca uygulamanın ihtiyaç duydukları olan bir klasör seçin. macOS ve Windows’ta Docker Desktop’ın onu paylaşması gerekir: Settings, Resources, File sharing.') }),
  field('path', t('Place in the app', 'Uygulamadaki yeri'), { value: f?.path || '', mono: true, placeholder: '/photos', required: true }),
  check('readOnly', t('Only read', 'Yalnızca oku'), f ? f.readOnly : true, t('The app sees the files but cannot change or delete them. Without this, an app that is broken into can.', 'Uygulama dosyaları görür ama değiştiremez ve silemez. Bu kapalıysa, ele geçirilen bir uygulama bunu yapabilir.')),
  h('p', { class: 'small muted' }, t('Everybody who manages this app can reach what is in the folder. Backups do not include it, and copies and previews of the app do not get it.', 'Bu uygulamayı yöneten herkes klasörün içindekilere ulaşabilir. Yedekler onu içermez; uygulamanın kopyaları ve önizlemeleri de onu almaz.'))));
  const drop = async (f) => { if (await confirm(t('Take {0} away from the app?', '{0} uygulamadan alınsın mı?', f.folder), t('The files stay on the machine. The version that runs now keeps the folder until you publish again.', 'Dosyalar makinede kalır. Şu anda çalışan sürüm, yeniden yayınlayana kadar klasörü görmeye devam eder.'), t('Take away', 'Al'))) await save(list.filter((x) => x !== f)); };
  const row = (f) => h('div', null, h('div', { class: 'grow', style: 'min-width:0' }, h('span', { class: 'mono break' }, f.folder), h('div', { class: 'small muted break' }, t('In the app: {0}', 'Uygulamada: {0}', f.path), ' · ', f.readOnly ? t('only read', 'yalnızca okuma') : t('read and write', 'okuma ve yazma'))),
    mine && btn(t('Change', 'Değiştir'), () => edit(f), { kind: 's quiet', aria: t('Change {0}', '{0} için değiştir', f.folder) }), mine && btn(t('Take away', 'Al'), () => drop(f), { kind: 's quiet', aria: t('Take {0} away', '{0} klasörünü al', f.folder) }));
  const draw = () => fill(box, card(t('Folders of this machine', 'Bu makinenin klasörleri'),
    h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('Photos, films or a network storage (NAS) that is mounted on the machine. If that is not connected, the app does not start, so that it never fills the empty folder below it.', 'Fotoğraflar, filmler ya da makineye bağlanmış bir ağ depolama alanı (NAS). Bağlı değilse uygulama başlamaz; böylece altındaki boş klasör hiç doldurulmaz.')),
    list.length > 0 && h('div', { class: 'list' }, list.map(row)),
    mine ? h('div', { style: 'margin-top:.8rem' }, btn(t('Add a folder of this machine', 'Bu makineden bir klasör ekle'), () => edit(), { kind: 's' })) : h('p', { class: 'small muted' }, t('Only people who look after the whole panel can change this.', 'Bunu yalnızca tüm paneli yönetenler değiştirebilir.'))));
  draw();
  return box;
}
