// Who can open the panel, and the split-tunnel wizard.
import { get, post, put, del } from '../api.js';
import { t, tx, ago, around } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, choices, tabs, steps, dialog, confirm, empty, command, status, toast, skeleton } from '../ui.js';
import { icon } from '../icons.js';
import { state, can } from '../main.js';
import { certTerms } from '../parts.js';
import { doors, mayReach } from './doors.js';
import { OSES, showCode, newCode } from './device.js';

// "Only this machine" is a good choice too. The first steps on the home page cannot tell it from no choice at all.
const decided = () => { try { localStorage.setItem('gocker.access', '1'); } catch { /* then the step stays */ } };

export default async function access({ params, signal, refresh }) {
  const tab = params.tab || 'who';
  const top = [head(t('Private access', 'Özel erişim'), t('Decide who can even see this panel. The fewer, the safer.', 'Bu paneli kimin görebileceğine karar verin. Ne kadar az kişi, o kadar güvenli.')),
    tabs([['who', t('Who can open it', 'Kim açabilir'), '#/access'], ['devices', t('My devices (tunnel)', 'Cihazlarım (tünel)'), '#/access/devices'], can('*') && ['servers', t('My servers', 'Sunucularım'), '#/access/servers'], ['guide', t('Other ways', 'Diğer yollar'), '#/access/guide']], tab, t('Private access', 'Özel erişim'))];
  return [...top, await ({ who, devices, servers: can('*') && (() => doors(signal, refresh)), guide }[tab] || who)()];

  async function who() {
    const a = await get('/access', { signal });
    const trouble = a.problem?.en && note('warn', tx(a.problem));
    const extra = h('div', { class: 'form' }), all = can('*'); // the server lets others change only the networks
    const lines = (s) => s.split(/[\s,]+/).filter(Boolean);
    const draw = (mode) => fill(extra,
      mode === 'public' && [all && !state.me.twoFactor && note('warn', t('First turn on two-step sign-in for your account.', 'Önce hesabınızda iki adımlı girişi açın.'), ' ', h('a', { href: '#/settings/profile' }, t('Open my profile', 'Profilimi aç'))), all && note('warn', t('Everyone on the internet will see the sign-in page. A tunnel is safer and just as easy to use.', 'İnternetteki herkes giriş sayfasını görür. Tünel daha güvenlidir ve kullanması da bir o kadar kolaydır.')), field('panelHost', t('Address of the panel', 'Panelin adresi'), { mono: true, value: a.panelHost, disabled: !all, placeholder: 'panel.example.com', help: all && [a.publicIps?.length ? t('Its A record must point to {0}. ', 'A kaydı şunu göstermeli: {0}. ', a.publicIps.join(', ')) : t('Its A record must point to this machine. ', 'A kaydı bu makineyi göstermeli. '), certTerms()] })],
      mode !== 'local' && h('details', { open: a.allow.length > 0 || !all }, h('summary', null, t('Also let in these networks', 'Şu ağlara da izin ver')), field('allow', t('Networks', 'Ağlar'), { rows: 2, mono: true, value: a.allow.join('\n'), placeholder: '192.168.1.0/24', help: t('One per line. For example your home or office network. This connection is not encrypted; a tunnel is safer.', 'Her satıra bir tane. Örneğin ev ya da ofis ağınız. Bu bağlantı şifreli değildir; tünel daha güvenlidir.') })),
      h('details', { open: a.hosts.length > 0 }, h('summary', null, t('Names the panel answers to', 'Panelin yanıt verdiği adlar')), field('hosts', t('Names', 'Adlar'), { rows: 2, mono: true, value: a.hosts.join('\n'), disabled: !all, placeholder: 'server.local', help: t('Only if you open the panel by a name instead of its IP address.', 'Yalnızca paneli IP adresi yerine bir adla açıyorsanız.') })));
    draw(a.mode);
    const save = async (v) => { await put('/access', { mode: v.mode, panelHost: v.panelHost ?? a.panelHost, allow: v.allow === undefined ? a.allow : lines(v.allow), hosts: v.hosts === undefined ? a.hosts : lines(v.hosts) }); decided(); toast(t('Saved', 'Kaydedildi')); refresh(); };
    const body = [
      !all && note('info', t('Only owners and administrators can change this, because the links in invitation and password mails lead here.', 'Bunu yalnızca sahipler ve yöneticiler değiştirebilir, çünkü davet ve parola e-postalarındaki bağlantılar buraya gelir.'), a.mode !== 'local' && t(' You can change the list of networks.', ' Siz ağ listesini değiştirebilirsiniz.')),
      choices('mode', t('Who can open the panel', 'Paneli kim açabilir'), [
        { value: 'local', icon: 'laptop', title: t('Only this machine', 'Yalnızca bu makine'), text: t('The safest. From elsewhere you connect over SSH.', 'En güvenlisi. Başka yerden SSH ile bağlanırsınız.') },
        { value: 'tunnel', icon: 'tunnel', title: t('My devices, through a tunnel', 'Cihazlarım, tünelden'), text: t('Recommended. Invisible to everybody else.', 'Önerilen. Başka herkese görünmez.') },
        { value: 'public', icon: 'globe', title: t('The whole internet', 'Tüm internet'), text: t('With a domain, https and two-step sign-in.', 'Alan adı, https ve iki adımlı girişle.') },
      ].map((c) => ({ ...c, disabled: !all })), a.mode, draw), extra, h('p', { class: 'small muted' }, around(t('You are connected from {0}', 'Bağlandığınız adres: {0}'), h('code', null, a.yourIp)))];
    return h('section', { class: 'card stack' }, trouble, all || a.mode !== 'local' ? form({ onsubmit: save }, body) : h('div', { class: 'form' }, body));
  }

  async function devices() {
    const s = await get('/tunnel', { signal });
    const why = note('info', h('strong', null, t('What is a split tunnel?', 'Bölünmüş tünel (split tunnel) nedir?')), h('p', null, t('A private line between your device and this machine. Only the panel, and your servers if you switch that on, go through it; your films, calls and everything else use your normal internet, at full speed.', 'Cihazınızla bu makine arasında özel bir hat. Bu hattan yalnızca panel ve açarsanız sunucularınız geçer; film, görüşme ve geri kalan her şey normal internetinizi tam hızda kullanır.')));
    if (!s.enabled && !can('*')) return h('div', { class: 'stack-l' }, why, note('info', t('The tunnel is not set up yet. Only owners and administrators can do that, because the links in mails lead through it.', 'Tünel henüz kurulmadı. Bunu yalnızca sahipler ve yöneticiler yapabilir, çünkü e-postalardaki bağlantılar oradan geçer.')));
    if (!s.enabled) return h('div', { class: 'stack-l' }, why, card(t('Set it up', 'Kurulum'), form({ class: 'narrow', label: t('Prepare the tunnel', 'Tüneli hazırla'), onsubmit: async (v) => { await post('/tunnel', { endpoint: v.endpoint.trim(), port: v.port, network: v.network.trim() || undefined }); refresh(); } }, h('p', { class: 'muted' }, t('It uses WireGuard, a free and well-tested program. We prepare all the settings; you copy a few commands.', 'WireGuard adlı ücretsiz ve güvenilir programı kullanır. Tüm ayarları biz hazırlarız, siz birkaç komut kopyalarsınız.')), field('endpoint', t('Address of this machine', 'Bu makinenin adresi'), { mono: true, value: s.endpoint, placeholder: '203.0.113.10', help: t('Its public IP address or a domain that points to it. At home: the internet address of your router.', 'Dış IP adresi ya da onu gösteren bir alan adı. Evde: modeminizin internet adresi.') }), h('details', null, h('summary', null, t('Advanced', 'Gelişmiş')), field('port', t('Port (UDP)', 'Port (UDP)'), { type: 'number', min: 1, max: 65535, value: s.port || 51820 }), field('network', t('Addresses inside the tunnel', 'Tünelin içindeki adresler'), { mono: true, value: s.network, placeholder: '10.77.0.0/24', help: t('Only change this if your own network already uses them.', 'Yalnızca kendi ağınız bu adresleri zaten kullanıyorsa değiştirin.') })))));
    const add = () => dialog(t('Add a device', 'Cihaz ekle'), (close) => form({ label: t('Create', 'Oluştur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const r = await post('/tunnel/peers', { name: v.name.trim(), os: v.os, servers: !!v.servers }); close(r); } }, field('name', t('Name', 'Ad'), { placeholder: t('my-phone', 'telefonum'), help: t('Letters, digits and dashes.', 'Harf, rakam ve tire.') }), field('os', t('Kind', 'Türü'), { options: OSES }), can('*') && s.servers && mayReach(true))).then((r) => r && show(r));
    const show = (r) => showCode(r).then(refresh);
    const server = h('div');
    const move = h('details', null, h('summary', null, t('Change the address or port', 'Adresi ya da portu değiştir')), form({ class: 'narrow', label: t('Save', 'Kaydet'), onsubmit: async (v) => { const r = await post('/tunnel', { endpoint: v.endpoint.trim(), port: v.port }); if (r.steps.length) await dialog(t('What is left to do', 'Yapılacaklar'), () => steps(r.steps)); refresh(); } }, field('endpoint', t('Address of this machine', 'Bu makinenin adresi'), { mono: true, value: s.endpoint }), field('port', t('Port (UDP)', 'Port (UDP)'), { type: 'number', min: 1, max: 65535, value: s.port })));
    const openServer = async () => { const c = await get('/tunnel/server-config', { signal }); fill(server, h('div', { class: 'stack' }, steps(c.steps), h('details', null, h('summary', null, c.path), command(c.config)))); };
    return h('div', { class: 'stack-l' }, why,
      card(t('On this machine', 'Bu makinede'), h('div', { class: 'stack' }, h('div', { class: 'between' }, h('div', null, status(s.status.running ? 'ok' : 'warn', s.status.running ? t('The tunnel is up', 'Tünel açık') : t('Not running yet', 'Henüz çalışmıyor')), h('p', { class: 'small muted' }, tx(s.status.message))), btn(t('Show the setup steps', 'Kurulum adımlarını göster'), openServer, { kind: 's' })), server, can('*') && move)),
      h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Devices', 'Cihazlar')), btn(t('Add a device', 'Cihaz ekle'), add, { icon: 'plus', kind: 's primary' })), s.peers.length ? h('div', { class: 'list' }, s.peers.map((p) => h('div', null, icon('phone'), h('div', { class: 'grow' }, h('strong', null, p.name), p.servers && s.servers && [' ', h('span', { class: 'tag' }, t('also the servers', 'sunucular da'))], h('div', { class: 'small muted' }, `${p.address} · ${t('added', 'eklendi:')} ${ago(p.createdAt)}` + (p.lastHandshake > 0 ? ` · ${t('last connected', 'son bağlantı:')} ${ago(p.lastHandshake)}` : ''))), can('*') && btn(t('New code', 'Yeni kod'), () => newCode(p, refresh), { kind: 's quiet' }), btn(t('Remove', 'Kaldır'), async () => { if (!await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', p.name), t('Then run the shown commands on this machine so it takes effect.', 'Ardından geçerli olması için gösterilen komutları bu makinede çalıştırın.'), t('Remove', 'Kaldır'), { danger: true })) return; const r = await del('/tunnel/peers/' + p.id); await dialog(t('One last step', 'Son bir adım'), () => steps(r.steps)); refresh(); }, { kind: 's quiet' })))) : empty(t('No devices yet', 'Henüz cihaz yok'), t('Add your phone or laptop and scan the code.', 'Telefonunuzu ya da bilgisayarınızı ekleyip kodu okutun.'))));
  }

  async function guide() {
    const out = h('div', { class: 'card' });
    let method = 'ssh', os = navigator.platform.startsWith('Win') ? 'windows' : navigator.platform.startsWith('Mac') ? 'macos' : 'linux';
    let turn = 0; // only the newest choice may draw
    const load = async () => { const my = ++turn; fill(out, skeleton()); try { const g = await get(`/tunnel/guide?method=${method}&os=${os}`, { signal }); if (my === turn) fill(out, h('div', { class: 'stack' }, h('div', null, h('h2', null, tx(g.title)), h('p', { class: 'muted' }, tx(g.intro))), steps(g.steps))); } catch (e) { if (my === turn && e.name !== 'AbortError') fill(out, note('bad', e.message)); } };
    load();
    return h('div', { class: 'stack' }, choices('method', t('Method', 'Yöntem'), [{ value: 'ssh', icon: 'code', title: 'SSH', text: t('Nothing to install, one command.', 'Kurulum yok, tek komut.') }, { value: 'tailscale', icon: 'cloud', title: 'Tailscale', text: t('Easiest for several people; needs an account there.', 'Birkaç kişi için en kolayı; orada hesap ister.') }, { value: 'wireguard', icon: 'tunnel', title: 'WireGuard', text: t('What "My devices" uses, step by step.', '"Cihazlarım" bölümünün kullandığı, adım adım.') }], method, (v) => { method = v; load(); }), h('div', { style: 'max-width:260px' }, field('os', t('Your device', 'Cihazınız'), { value: os, options: OSES, onchange: (e) => { os = e.target.value; load(); } })), out);
  }
}
