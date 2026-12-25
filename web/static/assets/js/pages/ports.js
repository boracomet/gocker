// Ports of the panel's machine that lead to an app: for game servers, databases, Git over SSH and all that is no web page.
import { get, post, del } from '../api.js';
import { t, tx } from '../i18n.js';
import { h, btn, card, note, form, field, status, confirm, copy, toast } from '../ui.js';
import { addresses, lines } from './visitors.js';

// portsCard draws what is open and the form for one more. services are those of a compose app.
export async function portsCard(a, services, manage, signal, refresh) {
  const p = await get(`/apps/${a.id}/ports`, { signal }), multi = a.driver === 'compose', docker = a.driver === 'docker';
  if (!p.items.length && !p.mayOpen) return null;
  const close = async (o) => {
    if (!await confirm(t('Close port {0}?', '{0} numaralı port kapatılsın mı?', o.port), t('Whoever is connected through it is cut off right away.', 'Bu port üzerinden bağlı olanların bağlantısı hemen kesilir.'), t('Close it', 'Kapat'), { danger: true })) return;
    await del(`/apps/${a.id}/ports/${o.id}`);
    refresh();
  };
  const row = (o) => {
    const at = p.addresses.length ? (p.addresses[0].includes(':') ? `[${p.addresses[0]}]` : p.addresses[0]) + ':' + o.port : '';
    return h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'num' }, `${o.port} (${o.proto.toUpperCase()})`), h('span', { class: 'small muted' }, ` → ${o.service ? o.service + ':' : ''}${o.inside || a.port}`),
      h('div', { class: 'small muted break' }, tx(o.who)), !o.open && h('div', { class: 'small break' }, tx(o.problem)),
      at && h('div', { class: 'row small' }, h('code', { class: 'break' }, at), btn('', () => copy(at), { icon: 'copy', kind: 's quiet icon', aria: t('Copy', 'Kopyala') }))),
    status(...(o.open ? ['ok', t('Open', 'Açık')] : ['bad', t('Leads nowhere', 'Bir yere götürmüyor')])),
    manage && btn('', () => close(o), { icon: 'trash', kind: 's quiet icon', aria: t('Close port {0}', '{0} numaralı portu kapat', o.port) }));
  };
  const opening = () => {
    const main = services.find((s) => s.service === a.compose?.service) || services[0];
    const inside = field('inside', t('Where the app listens', 'Uygulamanın dinlediği port'), { type: 'number', min: 1, max: 65535, value: a.port || main?.ports[0] || '', disabled: !docker && !multi,
      help: docker ? t('The port inside the container. For one other than {0}, or for UDP, publish the app once more afterwards.', 'Konteynerin içindeki port. {0} dışındaki bir port ya da UDP için sonrasında uygulamayı bir kez daha yayınlayın.', a.port || '–') : ' ' });
    const from = addresses('from', t('Only for these addresses (recommended)', 'Yalnızca şu adresler için (önerilir)'), [], '');
    return h('details', { open: !p.items.length && !a.web && !p.database }, h('summary', null, t('Open a port', 'Port aç')),
      form({ class: 'narrow', label: t('Open the port', 'Portu aç'), onsubmit: async (v) => {
        const list = lines(v.from);
        if (!list.length && !await confirm(t('Open port {0} to everybody?', '{0} numaralı port herkese açılsın mı?', v.port), p.database ? t('Everybody who can reach this machine can then try passwords at this database. Most of the time that is not needed.', 'Bu makineye ulaşabilen herkes o zaman bu veritabanında parola deneyebilir. Çoğu zaman buna gerek yoktur.') : t('Everybody who can reach this machine can then talk to the app, also from the internet. Only the app itself can ask for a password.', 'Bu makineye ulaşabilen herkes, internetten de, o zaman uygulamayla konuşabilir. Parolayı yalnızca uygulamanın kendisi sorabilir.'), t('Open it', 'Aç'), { danger: true })) return;
        const r = await post(`/apps/${a.id}/ports`, { port: Number(v.port), proto: v.proto || 'tcp', inside: Number(v.inside) || 0, ...(multi && { service: v.service }), from: list });
        if (r.item.open) toast(t('Port {0} is open', '{0} numaralı port açık', r.item.port));
        refresh();
      } },
      p.database && note('warn', t('This is a database. Other apps on this panel reach it without an open port, and so do you with “gocker connect”. If you open one all the same, name the addresses that may use it.', 'Bu bir veritabanı. Bu paneldeki diğer uygulamalar ona açık port olmadan ulaşır, siz de “gocker connect” ile ulaşırsınız. Yine de açacaksanız kullanabilecek adresleri yazın.')),
      field('port', t('Port that people use', 'İnsanların kullanacağı port'), { type: 'number', min: 1, max: 65535, required: true, value: a.port > 1023 && !a.web ? a.port : '', placeholder: '25565' }),
      docker && !a.serverId && field('proto', t('Kind', 'Tür'), { options: [['tcp', 'TCP'], ['udp', 'UDP']], help: t('Most programs use TCP. Some games and calls use UDP.', 'Programların çoğu TCP kullanır. Bazı oyunlar ve görüşmeler UDP kullanır.') }),
      multi && field('service', t('Leads to the service', 'Götürdüğü servis'), services.length ? { options: services.map((s) => [s.service, s.service]), value: main?.service, onchange: (e) => { inside.querySelector('input').value = services.find((s) => s.service === e.target.value)?.ports[0] || ''; } } : { mono: true, required: true }),
      inside, from,
      h('p', { class: 'small muted' }, t('A rule of your own on the Firewall page counts before this. A home router or the firewall of your cloud company has to let the port through too; Gocker cannot see that.', 'Güvenlik duvarı sayfasındaki kendi kurallarınız bundan önce gelir. Ev yönlendiricinizin ya da bulut şirketinizin güvenlik duvarının da porta izin vermesi gerekir; Gocker bunu göremez.'),
        a.serverId && ' ' + t('The app runs on another server, but the port is one of the panel’s machine.', 'Uygulama başka bir sunucuda çalışıyor, ama port panelin makinesindedir.'))));
  };
  return card(t('Ports for other programs', 'Başka programlar için portlar'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('For what is no web page: game servers, databases, Git over SSH. A new version of the app takes over the port by itself.', 'Web sayfası olmayanlar için: oyun sunucuları, veritabanları, SSH ile Git. Uygulamanın yeni sürümü portu kendiliğinden devralır.')),
    p.items.length > 0 && h('div', { class: 'list' }, p.items.map(row)), p.mayOpen && opening());
}
