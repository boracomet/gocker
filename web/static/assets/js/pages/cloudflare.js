// The connection to Cloudflare: names that lead here by themselves, the permanent tunnel and a certificate for a private panel.
import { get, put, del } from '../api.js';
import { t, tx, around } from '../i18n.js';
import { h, fill, btn, card, note, form, field, check, confirm, status, toast } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';

const TOKENS = 'https://dash.cloudflare.com/profile/api-tokens';

// lead repeats a request when the person agrees to replace what a name leads to now.
export async function lead(send) {
  try { return await send(false); } catch (e) {
    if (e.code !== 'record_exists') throw e;
    if (!await confirm(t('Replace the record?', 'Kayıt değiştirilsin mi?'), e.message, t('Replace', 'Değiştir'), { danger: true })) return null;
    return send(true);
  }
}

export default async function cloudflare({ signal, refresh }) {
  const c = await get('/cloudflare', { signal });
  return h('div', { class: 'stack-l' }, c.problem && note('warn', tx(c.problem)), c.connected ? [domains(c), c.panel.name && can('*') && ownName(c.panel)] : connect());

  function tokenForm(label, cancel) {
    return form({ class: 'narrow', label, cancel, onsubmit: async (v) => { await put('/cloudflare', { token: v.token }); toast(t('Connected to Cloudflare', 'Cloudflare’e bağlandı')); refresh(); } },
      field('token', t('API token', 'API anahtarı'), { type: 'password', required: true, autocomplete: 'off', help: t('Kept encrypted. Gocker never shows it again.', 'Şifreli saklanır. Gocker onu bir daha göstermez.') }));
  }

  function recipe() {
    const right = (...parts) => h('li', null, parts.map((p, i) => [i > 0 && ' → ', h('strong', null, p)]));
    return h('ol', { class: 'steps' },
      h('li', null, h('div', { class: 'stack-s' }, h('p', null, around(t('Open {0} at Cloudflare, press “Create Token” and choose “Create Custom Token”.', 'Cloudflare’de {0} sayfasını açın, “Create Token” düğmesine basın ve “Create Custom Token” seçeneğini seçin.'), h('a', { href: TOKENS, target: '_blank', rel: 'noopener' }, 'API Tokens'))))),
      h('li', null, h('div', { class: 'stack-s' }, h('p', null, t('Add these three permissions. The words are the ones Cloudflare shows.', 'Şu üç izni ekleyin. Sözcükler Cloudflare’in gösterdiği gibidir.')), h('ul', { class: 'dots' }, right('Zone', 'Zone', 'Read'), right('Zone', 'DNS', 'Edit'), right('Account', 'Cloudflare Tunnel', 'Edit')))),
      h('li', null, h('div', { class: 'stack-s' }, h('p', null, t('Under “Zone Resources” choose the domains Gocker may use. Create the token and paste it here.', '“Zone Resources” altında Gocker’ın kullanabileceği alan adlarını seçin. Anahtarı oluşturup buraya yapıştırın.')))));
  }

  function connect() {
    return card(t('Connect Cloudflare', 'Cloudflare’i bağla'), h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('If your domains are at Cloudflare, Gocker can do the part that is hardest for most people:', 'Alan adlarınız Cloudflare’deyse Gocker çoğu kişinin en çok zorlandığı kısmı üstlenebilir:')),
      h('ul', { class: 'dots muted' }, h('li', null, t('It creates the DNS record when you give an app a domain, and removes it again.', 'Bir uygulamaya alan adı verdiğinizde DNS kaydını oluşturur, sonra da kaldırır.')),
        h('li', null, t('A permanent tunnel puts apps online from a machine at home, without an open port.', 'Kalıcı tünel, evdeki bir makineden açık port olmadan uygulama yayınlar.')),
        h('li', null, t('It gets certificates for names that nobody can reach from the internet, such as a private panel.', 'Özel bir panel gibi internetten ulaşılamayan adlar için sertifika alır.'))),
      recipe(), tokenForm(t('Connect', 'Bağla'))));
  }

  function domains(c) {
    const box = h('div', { hidden: true, style: 'padding:0 1.25rem 1.25rem' });
    const tunnel = (z) => ({ open: status('ok', t('Tunnel open', 'Tünel açık')), connecting: status('busy', t('Tunnel connecting', 'Tünel bağlanıyor')), failed: status('bad', t('Tunnel broken', 'Tünel kopuk')) }[z.tunnel]);
    const replace = () => { box.hidden = false; fill(box, h('div', { class: 'stack' }, recipe(), tokenForm(t('Replace', 'Değiştir'), () => { box.hidden = true; }))); };
    const leave = async () => { if (await confirm(t('Disconnect Cloudflare?', 'Cloudflare bağlantısı kesilsin mi?'), t('Names that come through the permanent tunnel stop working at once. DNS records stay at Cloudflare as they are.', 'Kalıcı tünelden gelen adlar hemen çalışmaz olur. DNS kayıtları Cloudflare’de olduğu gibi kalır.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/cloudflare'); refresh(); } };
    const share = check('on', t('Everybody who manages an app may use these domains for it', 'Bir uygulamayı yöneten herkes bu alan adlarını onun için kullanabilsin'), c.everyone, t('Off: only people who may change the panel’s settings.', 'Kapalıyken: yalnızca panelin ayarlarını değiştirebilenler.'));
    share.querySelector('input').onchange = async (e) => { const on = e.target.checked; try { await put('/cloudflare/everyone', { on }); toast(t('Saved', 'Kaydedildi')); } catch (err) { e.target.checked = !on; toast(err.message, 'bad'); } };
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Your domains at Cloudflare', 'Cloudflare’deki alan adlarınız')), h('div', { class: 'row' }, btn(t('New token', 'Yeni anahtar'), replace, { kind: 's' }), btn(t('Disconnect', 'Bağlantıyı kes'), leave, { kind: 's quiet' }))),
      box, h('div', { class: 'list' }, c.zones.map((z) => h('div', null, icon('globe'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, z.name), h('div', { class: 'small muted break' }, tx(z.problem) || z.account)), tunnel(z)))),
      h('div', { class: 'stack', style: 'padding:1rem 1.25rem 1.25rem' }, h('p', { class: 'muted' }, t('Open an app, choose “Addresses” and type a name under one of these domains. Gocker does the rest.', 'Bir uygulamayı açın, “Adresler” sekmesine geçip bu alan adlarından birinin altında bir ad yazın. Gerisini Gocker yapar.')), share));
  }

  function ownName(p) {
    const set = (on) => lead((replace) => put('/cloudflare/panel', { on, replace })).then((r) => { if (r) { toast(t('Saved', 'Kaydedildi')); refresh(); } });
    return card(t('The panel under a private name', 'Özel adla panel'), h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('{0} can lead to the private address {1}. Only devices in your private network get there, but with a real certificate: no browser warning, and sign-in with a fingerprint works.', '{0}, {1} özel adresine götürebilir. Oraya yalnızca özel ağınızdaki cihazlar ulaşır, ama gerçek bir sertifikayla: tarayıcı uyarı vermez, parmak iziyle giriş çalışır.', p.name, p.address || '…')),
      p.on && (p.secure ? h('div', null, status('ok', t('Works', 'Çalışıyor')), ' ', h('a', { href: 'https://' + p.name, class: 'break' }, 'https://' + p.name)) : status('busy', t('Waiting for the certificate', 'Sertifika bekleniyor'))),
      !p.address && note('warn', t('Set up private access first.', 'Önce özel erişimi kurun.')),
      h('div', { class: 'row' }, p.on ? btn(t('Turn off', 'Kapat'), () => set(false), { kind: 's' }) : btn(t('Turn on', 'Aç'), () => set(true), { kind: 'primary', disabled: !p.address }))));
  }
}
