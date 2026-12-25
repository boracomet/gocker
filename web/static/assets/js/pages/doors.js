// My servers: what the devices in the tunnel can reach besides the panel. Only for people with every right.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, btn, card, note, form, field, check, steps, dialog, confirm, status, toast, run, copy } from '../ui.js';
import { icon } from '../icons.js';

export const mayReach = (on) => check('servers', t('May also reach my servers', 'Sunucularıma da ulaşabilsin'), on, t('Turn this off for people who only need the panel.', 'Yalnızca panele ihtiyacı olanlar için bunu kapatın.'));

// line is what people paste or open to use a door.
const line = (d, m) => d.kind === 'ssh' ? `ssh -p ${d.port} ${m.user ? m.user + '@' : ''}${d.address}` : d.web ? `http://${d.address}:${d.port}` : `${d.address}:${d.port}`;
const machine = (m) => m.name || t('This machine', 'Bu makine');

export async function doors(signal, refresh) {
  const s = await get('/tunnel/servers', { signal });
  const intro = note('info', h('p', null, t('Your phone and laptop can reach your servers through the tunnel of this machine. No port is opened to the internet and nothing is installed on the servers.', 'Telefonunuz ve bilgisayarınız, bu makinenin tüneli üzerinden sunucularınıza ulaşabilir. İnternete hiçbir port açılmaz ve sunuculara hiçbir şey kurulmaz.')), h('p', null, t('This works as long as this machine and Gocker are running.', 'Bu, bu makine ve Gocker çalıştığı sürece işler.')));
  if (!s.allowed) return h('div', { class: 'stack-l' }, intro, note('warn', tx(s.problem), ' ', h('a', { href: '#/access/devices' }, t('Open the tunnel', 'Tüneli aç'))));

  const turnOff = async () => {
    if (!await confirm(t('Close the way to the servers?', 'Sunuculara giden yol kapatılsın mı?'), t('All doors shut at once and open connections end. The doors come back as they are when you switch it on again.', 'Tüm kapılar hemen kapanır ve açık bağlantılar kesilir. Yeniden açtığınızda kapılar olduğu gibi geri gelir.'), t('Switch off', 'Kapat'), { danger: true })) return;
    await put('/tunnel/servers', { on: false }); refresh();
  };
  const turnOn = () => dialog(t('Which devices may reach the servers?', 'Hangi cihazlar sunuculara ulaşabilsin?'), (close) => form({ label: t('Switch on', 'Aç'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await put('/tunnel/servers', { on: true, devices: s.devices.filter((d) => v[d.id]).map((d) => d.id) }); close(true); } },
    s.devices.length ? s.devices.map((d) => check(d.id, d.name, d.servers)) : h('p', { class: 'muted' }, t('No device is in the tunnel yet. You can add one afterwards.', 'Tünelde henüz cihaz yok. Sonra ekleyebilirsiniz.')),
    h('p', { class: 'small muted' }, t('SSH of every server is reachable at once, and still asks for its own key or password. Everything else stays closed until you open it.', 'Her sunucunun SSH bağlantısına hemen ulaşılır ve yine kendi anahtarını ya da parolasını sorar. Geri kalan her şey siz açana kadar kapalı kalır.')))).then((yes) => yes && refresh());

  const top = card(null, h('div', { class: 'between' },
    h('div', null, h('h2', null, t('Reach my servers through this tunnel', 'Sunucularıma bu tünelden ulaş')), s.on ? status(s.ready ? 'ok' : 'warn', s.ready ? t('On', 'Açık') : t('Not ready yet', 'Henüz hazır değil')) : status('', t('Off', 'Kapalı')), s.on && tx(s.problem) && h('p', { class: 'small muted' }, tx(s.problem))),
    s.on ? btn(t('Switch off', 'Kapat'), turnOff, { kind: 's' }) : btn(t('Switch on', 'Aç'), turnOn, { kind: 'primary' })));
  if (!s.on) return h('div', { class: 'stack-l' }, intro, top);

  return h('div', { class: 'stack-l' }, intro, top,
    s.steps.length > 0 && card(t('What is left to do', 'Yapılacaklar'), steps(s.steps)),
    h('p', { class: 'muted' }, t('Inside the tunnel a port has 20000 added: 5432 becomes 25432.', 'Tünelin içinde porta 20000 eklenir: 5432, 25432 olur.')),
    s.items.map((m) => place(m, s, refresh)),
    devices(s, refresh));
}

function place(m, s, refresh) {
  const shut = async (d) => {
    if (!await confirm(t('Close {0}?', '{0} kapatılsın mı?', d.name), t('Open connections through this door end at once. The program itself goes on.', 'Bu kapıdan geçen açık bağlantılar hemen kesilir. Programın kendisi çalışmaya devam eder.'), t('Close', 'Kapat'), { danger: true })) return;
    await del('/tunnel/doors/' + d.id); refresh();
  };
  const row = (d) => h('div', null, icon(d.kind === 'ssh' ? 'code' : d.web ? 'globe' : 'tunnel'), h('div', { class: 'grow' },
    h('strong', null, d.name), h('div', null, h('code', { class: 'break' }, line(d, m))),
    d.kind === 'ssh' && !m.user && h('p', { class: 'small muted' }, t('Put the name of your account and an @ in front of the address.', 'Adresin önüne hesabınızın adını ve @ işaretini yazın.')),
    d.kind === 'app' && h('p', { class: 'small muted' }, t('The door stays the same when the app moves to another machine.', 'Uygulama başka bir makineye taşınsa da kapı aynı kalır.')),
    tx(d.problem) && h('p', { class: 'small' }, status(d.state === 'busy' ? 'bad' : 'warn', tx(d.problem))),
    h('div', { class: 'small muted' }, d.lastAt ? t('Last used {0} by {1}', 'Son kullanım: {0}, {1}', ago(d.lastAt), d.lastDevice) : t('Not used yet', 'Henüz kullanılmadı'))),
  h('div', { class: 'row' }, d.web && d.state === 'open' && btn(t('Open', 'Aç'), null, { href: line(d, m), target: '_blank', rel: 'noopener', kind: 's' }), btn(t('Copy', 'Kopyala'), () => copy(line(d, m)), { icon: 'copy', kind: 's' }), btn(t('Close', 'Kapat'), () => shut(d), { kind: 's quiet' })));
  return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('div', null, h('h2', null, machine(m)), h('div', { class: 'small muted' }, m.address ? h('code', null, m.address) : t('Up to 29 servers can have an address in the tunnel.', 'Tünelde en fazla 29 sunucunun adresi olabilir.'), !m.online && [' · ', t('cannot be reached at the moment', 'şu anda ulaşılamıyor')])),
    m.address && btn(t('Open a door', 'Kapı aç'), () => open(m, s.apps, refresh), { icon: 'plus', kind: 's' })),
  m.doors.length ? h('div', { class: 'list' }, m.doors.map(row)) : h('p', { class: 'muted' }, t('Every door here is closed.', 'Buradaki tüm kapılar kapalı.')));
}

const programs = { postgres: ['PostgreSQL', 5432], mysql: ['MySQL / MariaDB', 3306], redis: ['Redis', 6379] };

function open(m, apps, refresh) {
  return dialog(t('Open a door', 'Kapı aç'), (close) => {
    const kinds = [...Object.entries(programs).map(([k, [name]]) => [k, name]), ['web', t('Web page', 'Web sayfası')], ['port', t('Another port', 'Başka bir port')], !m.id && apps.length > 0 && ['app', t('An app', 'Bir uygulama')], !m.doors.some((d) => d.kind === 'ssh') && ['ssh', 'SSH']].filter(Boolean);
    const rest = h('div', { class: 'form' });
    const draw = (kind) => {
      const port = programs[kind]?.[1];
      rest.replaceChildren(...[
        kind === 'app' && field('appId', t('App', 'Uygulama'), { options: apps.map((a) => [a.id, a.name]) }),
        kind === 'app' && check('web', t('It is a web page', 'Bu bir web sayfası'), true),
        (kind === 'web' || kind === 'port') && field('name', t('Name', 'Ad'), { maxlength: 60, placeholder: kind === 'web' ? 'Grafana' : '' }),
        kind !== 'app' && kind !== 'ssh' && field('target', t('Port over there', 'Oradaki port'), { type: 'number', min: 1, max: 65535, value: port || (kind === 'web' ? 80 : '') }),
        kind !== 'app' && kind !== 'ssh' && h('details', null, h('summary', null, t('Advanced', 'Gelişmiş')), field('host', t('Where it answers, seen from that machine', 'O makineden bakınca nerede yanıt veriyor'), { mono: true, value: '127.0.0.1', help: t('Usually 127.0.0.1. A device in the network of that machine also works, for example 192.168.1.50.', 'Genellikle 127.0.0.1. O makinenin ağındaki bir cihaz da olur, örneğin 192.168.1.50.') })),
        kind !== 'app' && kind !== 'ssh' && note('warn', t('The program over there sees your devices as its own machine. If it asks nobody on its own machine for a password, it asks nobody here either.', 'Oradaki program cihazlarınızı kendi makinesi sanır. Kendi makinesindekilere parola sormuyorsa burada da kimseye sormaz.')),
      ].filter(Boolean));
    };
    draw(kinds[0][0]);
    return form({ label: t('Open', 'Aç'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const kind = v.what === 'app' || v.what === 'ssh' ? v.what : 'port';
      const r = await post('/tunnel/doors', { serverId: m.id, kind, appId: v.appId, host: v.host?.trim(), target: v.target, name: programs[v.what]?.[0] || v.name?.trim(), web: v.what === 'web' || !!v.web });
      close(r);
    } }, field('what', t('What do you want to reach?', 'Neye ulaşmak istiyorsunuz?'), { options: kinds, onchange: (e) => draw(e.target.value) }), rest);
  }).then(async (r) => {
    if (!r) return;
    if (tx(r.note)) await dialog(r.item.name, () => note('warn', tx(r.note)));
    else toast(t('The door is open', 'Kapı açıldı'));
    refresh();
  });
}

function devices(s, refresh) {
  const change = async (d, box) => {
    const r = await patch('/tunnel/peers/' + d.id, { servers: box.checked }).catch((e) => { box.checked = !box.checked; throw e; });
    if (r.steps.length) await dialog(t('One last step', 'Son bir adım'), () => steps(r.steps));
    refresh();
  };
  const row = (d) => { const box = h('input', { type: 'checkbox', checked: d.servers, onchange: () => run(box, () => change(d, box)) }); return h('label', { class: 'check' }, box, h('span', null, d.name)); };
  return card(t('Devices that may reach the servers', 'Sunuculara ulaşabilen cihazlar'), s.devices.length ? h('div', { class: 'form' }, s.devices.map(row)) : h('p', { class: 'muted' }, t('No device is in the tunnel yet.', 'Tünelde henüz cihaz yok.')), h('p', { class: 'small' }, h('a', { href: '#/access/devices' }, t('Add or remove devices', 'Cihaz ekle ya da kaldır'))));
}
