// The name under which every new app gets its address by itself.
import { get, put } from '../api.js';
import { t, tx } from '../i18n.js';
import { h, card, form, field, check, choices, note, toast, fill } from '../ui.js';

// zoneOf is the longest of the domains that a name belongs to.
export const zoneOf = (name, zones) => zones.filter((z) => name === z || name.endsWith('.' + z)).sort((a, b) => b.length - a.length)[0];

// ways are the choices of how a name leads here. Only some domains can have a tunnel, so they are drawn again when the
// name gets under another one. onchange gets what somebody chose.
export function ways({ zones, tunnels = zones }, value, direct, onchange) {
  if (!zones.length) return null;
  const box = h('fieldset', { class: 'bare', hidden: true });
  let drawn;
  return { box, under(name) {
    const zone = zoneOf(name, zones), tunnel = tunnels.includes(zone);
    if (zone && drawn !== tunnel) {
      const first = value === 'tunnel' && !tunnel ? direct.disabled ? '' : 'record' : value === 'record' && direct.disabled ? tunnel ? 'tunnel' : '' : value;
      drawn = tunnel;
      fill(box, choices('via', t('How visitors get here', 'Ziyaretçiler nasıl gelsin'), [
        { value: 'record', icon: 'globe', title: t('Directly', 'Doğrudan'), ...direct },
        tunnel && { value: 'tunnel', icon: 'cloud', title: t('Through the permanent tunnel', 'Kalıcı tünelle'), text: t('Also from home, without an open port. Cloudflare passes the visitors on and can read what they send.', 'Evden de olur, açık port gerekmez. Ziyaretçileri Cloudflare iletir ve gönderdiklerini okuyabilir.') },
        { value: '', icon: 'note', title: t('I set the record myself', 'Kaydı kendim ekleyeceğim') }].filter(Boolean), first, onchange));
    }
    box.hidden = box.disabled = !zone;
    return zone ? box.querySelector('[name=via]').value : null; // null = the name is under none of the domains
  } };
}

// addressCard is for the settings. now.zones: the domains that Gocker can make records for. ips: the addresses of
// this machine that are reachable from outside.
export function addressCard(now, refresh, ips = []) {
  const { zones } = now, ip = ips.find((x) => /^[\d.]+$/.test(x));
  const said = h('div');
  const host = field('host', t('Name', 'Ad'), { mono: true, required: false, value: now.host, placeholder: zones[0] || 'apps.example.com', help: ' ', oninput: () => show() }), text = host.querySelector('.help');
  const via = ways(now, now.host ? now.via : 'record', { text: t('Gocker makes a DNS record for every app. All share one certificate.', 'Gocker her uygulama için bir DNS kaydı oluşturur. Hepsi tek sertifikayı kullanır.') }, () => show());
  const show = () => {
    const name = host.querySelector('input').value.trim().toLowerCase().replace(/^\*\./, ''), way = via?.under(name), shown = name || zones[0] || 'apps.example.com';
    text.textContent = t('An app called “blog” then opens at {0}.', '“blog” adlı bir uygulama {0} adresinde açılır.', 'blog.' + shown) + (way ? '' : ' ' + (ip ? t('Make one DNS record for this at your domain provider: type A, name {0}, value {1}, the address of this machine.', 'Bunun için alan adı sağlayıcınızda tek bir DNS kaydı oluşturun: tür A, ad {0}, değer {1}. Bu, makinenin adresidir.', '*.' + shown, ip) : t('Make one DNS record for this at your domain provider: type A, name {0}, value the public IP address of this machine.', 'Bunun için alan adı sağlayıcınızda tek bir DNS kaydı oluşturun: tür A, ad {0}, değer bu makinenin dış IP adresi.', '*.' + shown)));
  };
  show();
  return card(t('Address for new apps', 'Yeni uygulamaların adresi'), form({ class: 'narrow', onsubmit: async (v) => {
    const r = await put('/address', { host: v.host, via: v.via || '', existing: v.existing });
    toast(t('Saved', 'Kaydedildi'));
    if (r.added.length || r.left.length || r.check && !r.check.ok) fill(said, r.left.length > 0 && note('warn', t('These apps got no address, because visitors go straight to their server and your record leads to this machine: {0}. Add a domain to each of them.', 'Şu uygulamalar adres almadı, çünkü ziyaretçiler doğrudan onların sunucusuna gidiyor, kaydınız ise bu makineye götürüyor: {0}. Her birine bir alan adı ekleyin.', r.left.join(', '))), r.added.length > 0 && note('ok', t('These addresses are new: {0}', 'Yeni adresler: {0}', r.added.join(', '))), r.check && !r.check.ok && note('warn', tx(r.check.message)));
    else refresh();
  } }, h('p', { class: 'muted' }, t('Say once under which name your apps open, and every new one gets its address by itself. Leave it empty to give addresses by hand.', 'Uygulamalarınızın hangi ad altında açılacağını bir kez söyleyin, her yeni uygulama adresini kendiliğinden alsın. Adresleri elle vermek için boş bırakın.')),
    host, via?.box, check('existing', t('Also for the apps that have no address yet', 'Henüz adresi olmayan uygulamalara da ver'), false),
    h('p', { class: 'small muted' }, t('Whoever knows such an address can open the app. Under “Addresses” of an app you can set a password.', 'Böyle bir adresi bilen herkes uygulamayı açabilir. Uygulamanın “Adresler” sayfasından parola koyabilirsiniz.')), said));
}

export const newAddress = (signal) => get('/address', { signal }).catch(() => ({ host: '', zones: [] }));
