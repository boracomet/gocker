// The files a person writes here and the app finds in itself, such as nginx.conf.
import { get, put } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, card, form, field, check, confirm, dialog, toast } from '../ui.js';

// o: proc (runs without a container), locked (this person may only look), lockedNote, saved(needsDeploy)
export async function configCard(id, o, signal) {
  let { items } = await get(`/apps/${id}/configs`, { signal });
  const list = h('div', { class: 'list' });
  const save = async (next) => {
    const r = await put(`/apps/${id}/configs`, { items: next });
    ({ items } = await get(`/apps/${id}/configs`, { signal }));
    draw();
    toast(t('Saved', 'Kaydedildi'));
    o.saved(r.needsDeploy);
  };
  const others = (one) => items.filter((f) => f !== one).map((f) => ({ path: f.path, content: null, secret: f.secret })); // null: as it was

  const edit = (f) => dialog(f ? t('Change the file', 'Dosyayı değiştir') : t('Add a file', 'Dosya ekle'), (close) => {
    const text = field('content', t('What is in it', 'İçeriği'), { rows: 14, mono: true, value: f?.content, placeholder: f?.secret ? t('Hidden. It stays as it is until you type something here.', 'Gizli. Buraya bir şey yazana kadar olduğu gibi kalır.') : '' });
    const where = field('path', t('Where the app looks for it', 'Uygulama nerede arıyor'), { mono: true, required: true, value: f?.path, placeholder: o.proc ? 'config/app.toml' : '/etc/nginx/nginx.conf', help: o.proc ? t('Inside the folder of the app, with the name of the file.', 'Uygulamanın klasöründe, dosyanın adıyla birlikte.') : t('With the name of the file. Without a / at the start it begins in the folder the app runs in.', 'Dosyanın adıyla birlikte. Başında / yoksa uygulamanın çalıştığı klasörden başlar.') });
    const pick = h('input', { type: 'file', hidden: true, onchange: async () => {
      const file = pick.files[0];
      if (!file) return;
      if (file.size > 256 << 10) { toast(t('A file here is text and has at most {0} KB.', 'Buradaki bir dosya metindir ve en fazla {0} KB olabilir.', 256), 'bad'); return; }
      text.querySelector('textarea').value = await file.text();
      const p = where.querySelector('input');
      if (!p.value) p.value = file.name;
    } });
    return form({ label: t('Save', 'Kaydet'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      await save([...others(f), { path: v.path, content: f?.secret && !v.content ? null : v.content, secret: v.secret }]);
      close();
    } }, where, text, h('div', null, pick, btn(t('Take it from this computer', 'Bu bilgisayardan al'), () => pick.click(), { kind: 's' })),
    check('secret', t('Keep it hidden', 'Gizli kalsın'), !!f?.secret, t('For passwords and keys: nobody can read it here again, only replace it.', 'Parola ve anahtarlar için: burada bir daha okunamaz, yalnızca değiştirilebilir.')));
  }, { wide: true, sticky: true });

  const drop = async (f) => {
    if (await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', f.path), t('The next version starts without it. What you wrote here is deleted.', 'Bir sonraki sürüm onsuz başlar. Burada yazdığınız içerik silinir.'), t('Remove', 'Kaldır'), { danger: true })) await save(others(f));
  };
  const draw = () => fill(list, items.map((f) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'mono break' }, f.path), f.secret && h('div', { class: 'small muted' }, t('Hidden', 'Gizli'))),
    !o.locked && btn(t('Change', 'Değiştir'), () => edit(f), { kind: 's' }), !o.locked && btn('', () => drop(f), { kind: 'quiet icon s danger', icon: 'trash', aria: t('Remove {0}', '{0} dosyasını kaldır', f.path) }))));
  draw();
  return card(t('Config files', 'Ayar dosyaları'),
    h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('Write a file here, and every version finds it in its place. Neither the code nor the image has to change. What the app itself writes into it is gone with the next version.', 'Dosyayı buraya yazın, her sürüm onu yerinde bulsun. Ne kod ne imaj değişir. Uygulamanın bu dosyaya kendisinin yazdıkları bir sonraki sürümde silinir.')),
    list, o.locked ? o.lockedNote() : h('div', { style: 'margin-top:.8rem' }, btn(t('Add a file', 'Dosya ekle'), () => edit(), { icon: 'plus', kind: 's' })));
}
