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
  google: ['Google Cloud Storage', () => 'https://storage.googleapis.com', 'auto'],
  wasabi: ['Wasabi', (r) => `https://s3.${r}.wasabisys.com`, 'eu-central-1'],
  scaleway: ['Scaleway', (r) => `https://s3.${r}.scw.cloud`, 'fr-par'],
  ovh: ['OVHcloud', (r) => `https://s3.${r}.io.cloud.ovh.net`, 'gra'],
  akamai: ['Akamai (Linode)', (r) => `https://${r}.linodeobjects.com`, 'de-fra-1'],
  vultr: ['Vultr', (r) => `https://${r}.vultrobjects.com`, 'ams1'],
  storj: ['Storj', () => 'https://gateway.storjshare.io', 'global'],
  supabase: ['Supabase', () => 'https://<project>.storage.supabase.co/storage/v1/s3', 'eu-central-1'],
  other: [t('Another one that speaks S3 (MinIO, Garage…)', 'S3 konuşan başka bir yer (MinIO, Garage…)'), () => '', 'us-east-1'],
  dav: [t('WebDAV (Nextcloud, network storage)', 'WebDAV (Nextcloud, ağ depolaması)'), () => 'davs://<server>/remote.php/dav/files/<user>', ''],
  sftp: [t('SFTP (network storage, storage box, another server)', 'SFTP (ağ depolaması, storage box, başka bir sunucu)'), () => 'sftp://', ''],
  ftps: [t('FTPS (web hosting, older network storage)', 'FTPS (web barındırma, eski ağ depolaması)'), () => 'ftps://', ''],
};

const makeUp = () => Array.from(crypto.getRandomValues(new Uint8Array(20)), (n) => 'abcdefghjkmnpqrstuvwxyz23456789'[n % 31]).join('').replace(/(.{5})(?=.)/g, '$1-');

const input = (f) => f.querySelector('input,select');
// signsIn: a folder on another computer, where one signs in with a name and a password.
const signsIn = (address) => /^(sftp|davs|ftps):\/\//.test(address.trim());

// place asks where the storage is and how to get in. old is what is known already.
export function place(old = {}, isNew = true) {
  const pick = field('provider', t('Provider', 'Sağlayıcı'), { options: Object.entries(providers).map(([id, p]) => [id, p[0]]) });
  const region = field('region', t('Region', 'Bölge'), { value: old.region ?? providers.s3[2] });
  const bucket = field('bucket', t('Bucket', 'Kova'), { value: old.bucket, required: true });
  const user = field('accessKey', '', { value: old.accessKey, required: true, autocomplete: 'off' });
  const secret = field('secret', '', { type: 'password', required: isNew, autocomplete: 'off', placeholder: isNew ? '' : t('unchanged', 'değişmedi') });
  const endpoint = field('endpoint', t('Address', 'Adres'), { value: old.endpoint ?? providers.s3[1](providers.s3[2]), required: true });
  const where = h('div', { class: 'cols' }, region, bucket);
  const words = () => {
    const at = input(endpoint).value.trim(), box = signsIn(at);
    where.hidden = box;
    user.querySelector('label').textContent = box ? t('User name', 'Kullanıcı adı') : t('Access key', 'Erişim anahtarı');
    secret.querySelector('label').textContent = at.startsWith('sftp://') ? t('Password or private key', 'Parola ya da özel anahtar') : box ? t('Password of the account', 'Hesabın parolası') : t('Secret key', 'Gizli anahtar');
  };
  const preset = (fresh) => { const p = providers[input(pick).value]; if (fresh) input(region).value = p[2]; const at = p[1](input(region).value.trim() || p[2]); if (at) input(endpoint).value = at; else if (fresh) input(endpoint).value = ''; words(); };
  input(pick).addEventListener('change', () => preset(true));
  input(region).addEventListener('input', () => preset(false));
  // Nextcloud and others show the address with https://, and web hosts write ftp://.
  const usual = { dav: ['https://', 'davs://'], ftps: ['ftp://', 'ftps://'] };
  input(endpoint).addEventListener('input', () => { const at = input(endpoint), [from, to] = usual[input(pick).value] || []; if (from && at.value.trim().startsWith(from)) at.value = to + at.value.trim().slice(from.length); words(); });
  words();
  return { pick, where, endpoint, user, secret };
}

// known asks whether a computer is the right one, before a password is sent there. look fetches its fingerprint.
export async function known(endpoint, before, look) {
  if (!signsIn(endpoint)) return '';
  const { hostKey } = await look(); // empty when a known authority vouches for it
  if (hostKey && hostKey !== before && !await confirm(t('Is this the right computer?', 'Doğru bilgisayar bu mu?'), t('It identifies itself with the fingerprint {0}. Compare it with the one your provider or that computer shows. From now on Gocker sends nothing to another one.', 'Kendini {0} parmak iziyle tanıtıyor. Sağlayıcınızın ya da o bilgisayarın gösterdiğiyle karşılaştırın. Gocker bundan sonra başka birine hiçbir şey göndermez.', hostKey), t('Yes, connect', 'Evet, bağla'))) return null;
  return hostKey;
}

// at is the address of a place; the first one has no ID.
const at = (p, more = '') => '/backups/remote' + more + (p.id ? '?place=' + encodeURIComponent(p.id) : '');

// goes asks what is sent to a place. Apps that the page does not know stay as they are.
function goes(old, apps) {
  const all = check('every', t('All apps, new ones too', 'Bütün uygulamalar, yeni eklenenler de'), old ? old.apps && !old.only.length : true), top = all.querySelector('input');
  const list = h('div', { class: 'picks stack-s', role: 'group', 'aria-label': t('Apps', 'Uygulamalar') }, apps.map((a) => check('app_' + a.id, h('span', { class: 'break' }, a.name), !old || old.apps && (!old.only.length || old.only.includes(a.id)))));
  const show = () => { list.hidden = top.checked || !apps.length; };
  top.addEventListener('change', show);
  show();
  return {
    el: h('fieldset', { class: 'bare stack-s' }, h('legend', { class: 'legend' }, t('What goes there', 'Oraya ne gitsin')), check('panel', t('The panel', 'Panel'), old?.panel ?? true), all, list),
    read: (v) => { const only = v.every ? [] : [...(old?.only || []).filter((id) => !apps.some((a) => a.id === id)), ...apps.filter((a) => v['app_' + a.id]).map((a) => a.id)]; return { panel: !!v.panel, apps: !!v.every || only.length > 0, only }; },
  };
}

const settings = (r, apps, done) => dialog(t('Copies in another place', 'Başka bir yerde kopyalar'), (close) => {
  const old = r || {}, isNew = !r, sent = goes(r, apps), { pick, where, endpoint, user, secret } = place(old, isNew);
  const pass = field('passphrase', t('Passphrase', 'Parola'), { type: 'text', autocomplete: 'off', required: isNew, help: isNew ? t('The copies are encrypted with it before they leave this machine. Write it down in another place: without it nobody can open them, not even you.', 'Kopyalar bu makineden çıkmadan önce onunla şifrelenir. Başka bir yere not edin: o olmadan kimse açamaz, siz bile.') : t('Leave it empty to keep it. Older copies keep the old one.', 'Aynı kalsın diye boş bırakın. Eski kopyalar eski parolayla kalır.') });
  return form({ label: t('Connect', 'Bağla'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
    const hostKey = await known(v.endpoint, old.hostKey, () => post('/backups/remote/look', { endpoint: v.endpoint }));
    if (hostKey === null) return;
    await put(isNew ? '/backups/remote?place=new' : at(r), { endpoint: v.endpoint, hostKey, region: v.region, bucket: v.bucket, folder: v.folder, accessKey: v.accessKey, secret: v.secret, passphrase: v.passphrase, ...sent.read(v), keep: v.keep, try: v.try });
    close(); toast(t('Connected. New backups are sent there by themselves.', 'Bağlandı. Yeni yedekler oraya kendiliğinden gönderilir.')); done();
  } },
  h('p', { class: 'muted' }, t('Any storage that speaks S3 works, and any computer with WebDAV, SFTP or FTPS. For S3 create a bucket there and an access key that may read and write it.', 'S3 konuşan her depolama ve WebDAV, SFTP ya da FTPS sunan her bilgisayar olur. S3 için orada bir kova (bucket) ve onu okuyup yazabilen bir erişim anahtarı oluşturun.')),
  isNew && pick, where, endpoint,
  field('folder', t('Folder in it', 'İçindeki klasör'), { value: old.folder, help: t('Needed when several panels use the same place. On another computer it is made in the folder where the account begins.', 'Aynı yeri birden çok panel kullanıyorsa gerekir. Başka bir bilgisayarda, hesabın başladığı klasörün içinde açılır.') }),
  user, secret,
  pass, isNew && h('div', null, btn(t('Make one up', 'Bir tane üret'), () => { input(pass).value = makeUp(); }, { kind: 's' })),
  sent.el,
  field('keep', t('Keep the newest there', 'Orada son kaç yedek kalsın'), { type: 'number', min: 1, max: 365, value: old.keep ?? 14 }),
  check('try', t('Open the newest copy once a month', 'En yeni kopyayı ayda bir aç'), old.try, t('Gocker downloads it, opens it with the passphrase and reads it to the end. You only hear from us when that does not work. Some storages charge for downloads.', 'Gocker onu indirir, parolayla açar ve sonuna kadar okur. Yalnızca bu başarısız olursa haber veririz. Bazı depolamalar indirme için ücret alır.')));
}, { sticky: true });

const look = { waiting: ['busy', t('Waiting', 'Bekliyor')], sending: ['busy', t('Sending', 'Gönderiliyor')], done: ['ok', t('Safe', 'Güvende')], failed: ['bad', t('Not sent', 'Gönderilemedi')] };

const copies = (p, all, reload) => dialog(t('Copies in the storage', 'Depolamadaki kopyalar'), (close) => {
  const act = async (work, text) => { await work(); close(); toast(text); reload(); };
  return h('div', { class: 'stack' }, all.length ? h('div', { class: 'list' }, all.map((c) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, c.kind === 'panel' ? t('Panel', 'Panel') : c.appName), h('div', { class: 'small muted break' }, [dateTime(c.createdAt), c.size && bytes(c.size), c.error].filter(Boolean).join(' · ')), c.tried && h('div', { class: 'small muted break', style: c.tried.bad ? 'color:var(--bad)' : '' }, t('Opened {0}: {1}', 'Açıldı, {0}: {1}', ago(c.tried.at), c.tried.text))),
    status(...(c.status === 'done' && c.tried?.bad ? ['bad', t('Does not work', 'Çalışmıyor')] : look[c.status] || look.waiting)),
    c.status === 'done' && !c.here && btn(t('Bring back', 'Geri getir'), () => act(() => post(`/backups/remote/copies/${c.id}/fetch`), t('It is on its way. Then restore it from the list.', 'Geliyor. Sonra listeden geri yükleyin.')), { kind: 's' }),
    c.status === 'done' && btn(t('Try it', 'Dene'), () => act(() => post(`/backups/remote/copies/${c.id}/try`), t('We are reading it. The result will stand beside the copy.', 'Kopyayı okuyoruz. Sonuç kopyanın yanında yazacak.')), { kind: 's' }),
    c.status !== 'done' && c.here && btn(t('Try again', 'Yeniden dene'), () => act(() => post(`/backups/remote/copies/${c.id}/retry`), t('Started', 'Başladı')), { kind: 's' }),
    btn('', async () => { if (await confirm(t('Delete this copy in the storage?', 'Depolamadaki bu kopya silinsin mi?'), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) act(() => del('/backups/remote/copies/' + c.id), t('Deleted', 'Silindi')); }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }))))
    : empty(t('Nothing there yet', 'Henüz bir şey yok'), t('The next backup is sent there by itself.', 'Bir sonraki yedek oraya kendiliğinden gönderilir.')),
  h('div', { class: 'dlg-foot' }, btn(t('Look for copies', 'Kopya ara'), async () => { const r = await post(at(p, '/scan')); close(); toast(t('Found: {0}', 'Bulunan: {0}', r.found)); reload(); }), btn(t('Close', 'Kapat'), () => close(), { kind: 'primary' })));
});

// what tells which backups go to a place.
const what = (p, apps) => [p.panel && t('Panel', 'Panel'), p.apps && (p.only.length ? p.only.map((id) => apps.find((a) => a.id === id)?.name).filter(Boolean).join(', ') : t('All apps', 'Bütün uygulamalar'))].filter(Boolean).join(' · ');

export async function remoteCard({ signal, refresh, reload, folder, apps }) {
  const r = await get('/backups/remote', { signal });
  if (!r.on) {
    return card(t('A copy somewhere else', 'Başka bir yerde kopya'), h('div', { class: 'stack' },
      note('warn', t('These copies are on the same disk. If it breaks they are lost too.', 'Bu kopyalar aynı diskte duruyor. Disk bozulursa onlar da kaybolur.'), h('div', { class: 'small muted break' }, folder)),
      h('p', { class: 'muted' }, t('Connect a storage and every backup is encrypted and sent there by itself. After a disaster a new panel finds them again.', 'Bir depolama bağlayın: her yedek şifrelenip oraya kendiliğinden gönderilir. Bir felaketten sonra yeni bir panel onları yeniden bulur.')),
      h('div', null, btn(t('Connect a storage', 'Depolama bağla'), () => settings(null, apps, refresh), { kind: 'primary' }))));
  }
  const one = (p) => {
    const own = r.copies.filter((c) => c.place === p.id), bad = own.filter((c) => c.status !== 'done' && c.error), newest = own.find((c) => c.status === 'done');
    return h('div', { class: 'stack place' },
      bad.length > 0 && note('bad', t('Some copies could not be sent. Gocker keeps trying.', 'Bazı kopyalar gönderilemedi. Gocker denemeye devam ediyor.'), h('div', { class: 'small break' }, bad[0].error)),
      h('div', { class: 'stack-s' },
        h('p', { class: 'break' }, [p.bucket, p.folder].filter(Boolean).join('/') || p.accessKey, h('span', { class: 'muted' }, ' · ', p.endpoint.replace(/^\w+:\/\//, ''))),
        h('p', { class: 'small muted break' }, what(p, apps)),
        h('p', { class: 'small muted' }, newest ? t('Newest copy: {0}. The newest {1} are kept.', 'En yeni kopya: {0}. Son {1} kopya saklanır.', ago(newest.createdAt), p.keep) : t('No copy has been sent yet.', 'Henüz kopya gönderilmedi.'))),
      h('div', { class: 'row wrap' }, btn(t('Show the copies', 'Kopyaları göster'), () => copies(p, own, () => { reload(); refresh(); })), btn(t('Settings', 'Ayarlar'), () => settings(p, apps, refresh), { kind: 'quiet' }),
        btn(t('Disconnect', 'Bağlantıyı kes'), async () => { if (await confirm(t('Disconnect this storage?', 'Bu depolamanın bağlantısı kesilsin mi?'), t('The copies there stay. With the same settings and passphrase they are found again.', 'Oradaki kopyalar kalır. Aynı ayarlar ve parolayla yeniden bulunurlar.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del(at(p)); refresh(); } }, { kind: 'quiet' })));
  };
  return card(t('A copy somewhere else', 'Başka bir yerde kopya'), h('div', { class: 'stack' }, r.places.map(one),
    h('div', { class: 'place' }, btn(t('Connect another place', 'Bir yer daha bağla'), () => settings(null, apps, refresh), { icon: 'plus' }))));
}
