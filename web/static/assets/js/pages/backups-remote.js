import { get, post, put, del } from '../api.js';
import { t, bytes, ago, dateTime } from '../i18n.js';
import { h, btn, card, note, form, field, check, dialog, confirm, empty, status, toast } from '../ui.js';

// Where people already have an account. The address needs the region in most of them.
const providers = {
  s3: ['Amazon S3', (r) => `https://s3.${r}.amazonaws.com`, 'eu-central-1'],
  r2: ['Cloudflare R2', () => 'https://<account-id>.r2.cloudflarestorage.com', 'auto'],
  b2: ['Backblaze B2', (r) => `https://s3.${r}.backblazeb2.com`, 'eu-central-003'],
  hetzner: ['Hetzner', (r) => `https://${r}.your-objectstorage.com`, 'fsn1'],
  spaces: ['DigitalOcean Spaces', (r) => `https://${r}.digitaloceanspaces.com`, 'fra1'],
  other: [t('Another one (MinIO, Garage…)', 'Başka bir yer (MinIO, Garage…)'), () => '', 'us-east-1'],
};

const makeUp = () => Array.from(crypto.getRandomValues(new Uint8Array(20)), (n) => 'abcdefghjkmnpqrstuvwxyz23456789'[n % 31]).join('').replace(/(.{5})(?=.)/g, '$1-');

const settings = (r, done) => dialog(t('Copies in another place', 'Başka bir yerde kopyalar'), (close) => {
  const old = r.settings || {}, isNew = !r.on;
  const pick = field('provider', t('Provider', 'Sağlayıcı'), { options: Object.entries(providers).map(([id, p]) => [id, p[0]]) });
  const region = field('region', t('Region', 'Bölge'), { value: old.region ?? providers.s3[2] });
  const endpoint = field('endpoint', t('Address', 'Adres'), { value: old.endpoint ?? providers.s3[1](providers.s3[2]), required: true });
  const pass = field('passphrase', t('Passphrase', 'Parola'), { type: 'text', autocomplete: 'off', required: isNew, help: isNew ? t('The copies are encrypted with it before they leave this machine. Write it down in another place: without it nobody can open them, not even you.', 'Kopyalar bu makineden çıkmadan önce onunla şifrelenir. Başka bir yere not edin: o olmadan kimse açamaz, siz bile.') : t('Leave it empty to keep it. Older copies keep the old one.', 'Aynı kalsın diye boş bırakın. Eski kopyalar eski parolayla kalır.') });
  const input = (f) => f.querySelector('input,select');
  const preset = (fresh) => { const p = providers[input(pick).value]; if (fresh) input(region).value = p[2]; const at = p[1](input(region).value.trim() || p[2]); if (at) input(endpoint).value = at; else if (fresh) input(endpoint).value = ''; };
  input(pick).addEventListener('change', () => preset(true));
  input(region).addEventListener('input', () => preset(false));
  return form({ label: t('Connect', 'Bağla'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
    await put('/backups/remote', { endpoint: v.endpoint, region: v.region, bucket: v.bucket, folder: v.folder, accessKey: v.accessKey, secret: v.secret, passphrase: v.passphrase, apps: v.apps, keep: v.keep });
    close(); toast(t('Connected. New backups are sent there by themselves.', 'Bağlandı. Yeni yedekler oraya kendiliğinden gönderilir.')); done();
  } },
  h('p', { class: 'muted' }, t('Any storage that speaks S3 works. Create a bucket there and an access key that may read and write it.', 'S3 konuşan her depolama olur. Orada bir kova (bucket) ve onu okuyup yazabilen bir erişim anahtarı oluşturun.')),
  isNew && pick, h('div', { class: 'cols' }, region, field('bucket', t('Bucket', 'Kova'), { value: old.bucket, required: true })), endpoint,
  field('folder', t('Folder in it', 'İçindeki klasör'), { value: old.folder, help: t('Only needed when several panels use the same bucket.', 'Yalnızca aynı kovayı birden çok panel kullanıyorsa gerekir.') }),
  field('accessKey', t('Access key', 'Erişim anahtarı'), { value: old.accessKey, required: true, autocomplete: 'off' }),
  field('secret', t('Secret key', 'Gizli anahtar'), { type: 'password', required: isNew, autocomplete: 'off', placeholder: isNew ? '' : t('unchanged', 'değişmedi') }),
  pass, isNew && h('div', null, btn(t('Make one up', 'Bir tane üret'), () => { input(pass).value = makeUp(); }, { kind: 's' })),
  check('apps', t('Apps too, not only the panel', 'Yalnızca panel değil, uygulamalar da'), old.apps ?? true),
  field('keep', t('Keep the newest there', 'Orada son kaç yedek kalsın'), { type: 'number', min: 1, max: 365, value: old.keep ?? 14 }));
}, { sticky: true });

const look = { waiting: ['busy', t('Waiting', 'Bekliyor')], sending: ['busy', t('Sending', 'Gönderiliyor')], done: ['ok', t('Safe', 'Güvende')], failed: ['bad', t('Not sent', 'Gönderilemedi')] };

const copies = (all, signal, reload) => dialog(t('Copies in the storage', 'Depolamadaki kopyalar'), (close) => {
  const act = async (work, text) => { await work(); close(); toast(text); reload(); };
  return h('div', { class: 'stack' }, all.length ? h('div', { class: 'list' }, all.map((c) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, c.kind === 'panel' ? t('Panel', 'Panel') : c.appName), h('div', { class: 'small muted break' }, [dateTime(c.createdAt), c.size && bytes(c.size), c.error].filter(Boolean).join(' · '))),
    status(...(look[c.status] || look.waiting)),
    c.status === 'done' && !c.here && btn(t('Bring back', 'Geri getir'), () => act(() => post(`/backups/remote/copies/${c.id}/fetch`), t('It is on its way. Then restore it from the list.', 'Geliyor. Sonra listeden geri yükleyin.')), { kind: 's' }),
    c.status !== 'done' && c.here && btn(t('Try again', 'Yeniden dene'), () => act(() => post(`/backups/remote/copies/${c.id}/retry`), t('Started', 'Başladı')), { kind: 's' }),
    btn('', async () => { if (await confirm(t('Delete this copy in the storage?', 'Depolamadaki bu kopya silinsin mi?'), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) act(() => del('/backups/remote/copies/' + c.id), t('Deleted', 'Silindi')); }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }))))
    : empty(t('Nothing there yet', 'Henüz bir şey yok'), t('The next backup is sent there by itself.', 'Bir sonraki yedek oraya kendiliğinden gönderilir.')),
  h('div', { class: 'dlg-foot' }, btn(t('Look for copies', 'Kopya ara'), async () => { const r = await post('/backups/remote/scan'); close(); toast(t('Found: {0}', 'Bulunan: {0}', r.found)); reload(); }), btn(t('Close', 'Kapat'), () => close(), { kind: 'primary' })));
});

export async function remoteCard({ signal, refresh, reload, folder }) {
  const r = await get('/backups/remote', { signal });
  if (!r.on) {
    return card(t('A copy somewhere else', 'Başka bir yerde kopya'), h('div', { class: 'stack' },
      note('warn', t('These copies are on the same disk. If it breaks they are lost too.', 'Bu kopyalar aynı diskte duruyor. Disk bozulursa onlar da kaybolur.'), h('div', { class: 'small muted break' }, folder)),
      h('p', { class: 'muted' }, t('Connect a storage and every backup is encrypted and sent there by itself. After a disaster a new panel finds them again.', 'Bir depolama bağlayın: her yedek şifrelenip oraya kendiliğinden gönderilir. Bir felaketten sonra yeni bir panel onları yeniden bulur.')),
      h('div', null, btn(t('Connect a storage', 'Depolama bağla'), () => settings(r, refresh), { kind: 'primary' }))));
  }
  const bad = r.copies.filter((c) => c.status !== 'done' && c.error), newest = r.copies.find((c) => c.status === 'done');
  return card(t('A copy somewhere else', 'Başka bir yerde kopya'), h('div', { class: 'stack' },
    bad.length > 0 && note('bad', t('Some copies could not be sent. Gocker keeps trying.', 'Bazı kopyalar gönderilemedi. Gocker denemeye devam ediyor.'), h('div', { class: 'small break' }, bad[0].error)),
    h('p', { class: 'break' }, [r.settings.bucket, r.settings.folder].filter(Boolean).join('/'), h('span', { class: 'muted' }, ' · ', r.settings.endpoint.replace(/^https?:\/\//, ''))),
    h('p', { class: 'small muted' }, newest ? t('Newest copy: {0}. The newest {1} are kept.', 'En yeni kopya: {0}. Son {1} kopya saklanır.', ago(newest.createdAt), r.settings.keep) : t('No copy has been sent yet.', 'Henüz kopya gönderilmedi.')),
    h('div', { class: 'row wrap' }, btn(t('Show the copies', 'Kopyaları göster'), () => copies(r.copies, signal, () => { reload(); refresh(); })), btn(t('Settings', 'Ayarlar'), () => settings(r, refresh), { kind: 'quiet' }),
      btn(t('Disconnect', 'Bağlantıyı kes'), async () => { if (await confirm(t('Disconnect this storage?', 'Bu depolamanın bağlantısı kesilsin mi?'), t('The copies there stay. With the same settings and passphrase they are found again.', 'Oradaki kopyalar kalır. Aynı ayarlar ve parolayla yeniden bulunurlar.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/backups/remote'); refresh(); } }, { kind: 'quiet' }))));
}
