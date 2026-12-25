// The companies that look after the DNS of domains: Cloudflare, and below it all others. Names lead to apps by
// themselves as soon as the account of their domain is connected.
import { get, post, put, del } from '../api.js';
import { t, tx } from '../i18n.js';
import { h, fill, btn, card, note, form, field, check, choices, confirm, toast } from '../ui.js';
import { icon } from '../icons.js';
import cloudflare from './cloudflare.js';
import { keyParts, keyNames, keyOf, keyTold, keyKept, newKey, rename } from './rent.js';

export default async function domains({ signal, refresh }) {
  const [c, r] = await Promise.all([get('/cloudflare', { signal }), get('/rent', { signal })]);
  const known = r.companies.filter((x) => x.names), mine = r.accounts.flatMap((a) => { const k = known.find((x) => x.id === a.company); return k ? [[a, k]] : []; });
  const first = new Map(c.zones.map((z) => [z.name, 'Cloudflare'])); // who makes the names of a domain that several have
  return h('div', { class: 'stack-l' }, cloudflare(c, refresh), mine.map(([a, k]) => account(a, k)), known.length > 0 && another());

  function account(a, k) {
    const again = async () => { await post(`/rent/accounts/${a.id}/zones`); toast(t('The list is up to date', 'Liste güncel')); refresh(); };
    const leave = async () => {
      if (!await confirm(t('Disconnect {0}?', '{0} bağlantısı kesilsin mi?', a.name), t('Gocker deletes the key here. The DNS records stay at {0} as they are, but Gocker no longer changes them when an address changes.', 'Gocker buradaki anahtarı siler. DNS kayıtları {0} şirketinde olduğu gibi kalır, ama bir adres değişince Gocker onları artık değiştirmez.', k.name), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) return;
      await del('/rent/accounts/' + a.id);
      refresh();
    };
    const share = check('on', t('Everybody who manages an app may use these domains for it', 'Bir uygulamayı yöneten herkes bu alan adlarını onun için kullanabilsin'), a.everyone, t('Off: only people who may change the panel’s settings.', 'Kapalıyken: yalnızca panelin ayarlarını değiştirebilenler.'));
    share.querySelector('input').onchange = async (e) => { const on = e.target.checked; try { await put(`/rent/accounts/${a.id}/everyone`, { on }); toast(t('Saved', 'Kaydedildi')); } catch (err) { e.target.checked = !on; toast(err.message, 'bad'); } };
    const rows = a.zones.map((z) => {
      const other = first.get(z);
      if (!other) first.set(z, a.name);
      return h('div', null, icon('globe'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, z), other && h('div', { class: 'small muted' }, t('Also at {0}. Gocker makes the records there.', '{0} üzerinde de var. Gocker kayıtları orada oluşturur.', other))));
    });
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', { class: 'break' }, a.name === k.name && a.names ? t('Your domains at {0}', '{0} üzerindeki alan adlarınız', k.name) : a.name), h('div', { class: 'row' },
      btn(t('Look again', 'Yeniden bak'), again, { kind: 's' }), a.names && btn(t('Rename', 'Yeniden adlandır'), () => rename(a, refresh), { kind: 's' }), btn(t('Another key', 'Başka anahtar'), () => newKey(a, k, refresh, 'names'), { kind: 's' }), a.names && btn(t('Disconnect', 'Bağlantıyı kes'), leave, { kind: 's quiet' }))),
      a.name !== k.name && h('p', { class: 'small muted', style: 'padding:0 1.25rem .6rem' }, k.name),
      rows.length ? h('div', { class: 'list' }, rows) : h('div', { style: 'padding:0 1.25rem' + (a.names ? '' : ' 1.25rem') }, !a.names ? note('info', t('So far this account is only used for servers. If its key may change DNS records too, press “Look again”. If not, give it that right at {0}, or press “Another key”: the steps there show what it needs.', 'Bu hesap şimdilik yalnızca sunucular için kullanılıyor. Anahtarı DNS kayıtlarını da değiştirebiliyorsa “Yeniden bak” düğmesine basın. Değiştiremiyorsa ona bu izni {0} üzerinde verin ya da “Başka anahtar” düğmesine basın: oradaki adımlar neyin gerektiğini gösterir.', k.name)) : note('info', t('This key sees no domain. Add one at {0} and look again, or use a key that may change DNS records.', 'Bu anahtar hiçbir alan adı görmüyor. {0} üzerinde bir tane ekleyip yeniden bakın ya da DNS kayıtlarını değiştirebilen bir anahtar kullanın.', k.name))),
      a.names && h('div', { class: 'stack', style: 'padding:1rem 1.25rem 1.25rem' }, share));
  }

  function another() {
    const body = h('div', { class: 'stack' });
    const start = () => fill(body, h('p', { class: 'muted' }, t('Gocker makes the DNS records for your apps there too, and gets certificates for names with a star. Only the permanent tunnel needs Cloudflare. Who looks after your domain?', 'Gocker uygulamalarınızın DNS kayıtlarını orada da oluşturur ve yıldızlı adlar için sertifika alır. Yalnızca kalıcı tünel Cloudflare ister. Alan adınıza kim bakıyor?')),
      choices('company', t('Who looks after your domain?', 'Alan adınıza kim bakıyor?'), known.map((k) => ({ value: k.id, icon: 'globe', title: k.name })), null, (v) => connect(known.find((k) => k.id === v))));
    const connect = (k) => {
      const key = keyParts(k, 'names');
      fill(body, h('div', null, btn(t('Another company', 'Başka bir şirket'), start, { kind: 'quiet s', icon: 'back' })), h('h3', { tabindex: '-1' }, t('Connect your account at {0}', '{0} hesabınızı bağlayın', k.name)), tx(k.namesNote) && h('p', { class: 'muted' }, tx(k.namesNote)), h('div', { class: 'grid two' }, key.help,
        form({ label: t('Connect', 'Bağla'), names: keyNames(k), onsubmit: async (v) => {
          keyTold(k, 'names', await post('/rent/accounts', { company: k.id, name: v.name, key: keyOf(k, v), names: true }), t('Connected to {0}', '{0} bağlandı', k.name));
          refresh();
        } }, key.fields, r.accounts.some((a) => a.company === k.id) && field('name', t('Name in the panel', 'Paneldeki adı'), { maxlength: 60, help: t('So that you can tell your accounts there apart.', 'Oradaki hesaplarınızı birbirinden ayırabilmeniz için.') }), keyKept(k))));
      body.querySelector('h3').focus();
    };
    start();
    return card(t('Your domains are at another company', 'Alan adlarınız başka bir şirkette'), body);
  }
}
