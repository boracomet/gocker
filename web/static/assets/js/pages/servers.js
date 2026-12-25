// The machines apps run on: this one, and others that the panel reaches over SSH.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, bytes, percent, num, ago, clock, duration, around } from '../i18n.js';
import { h, fill, btn, card, head, note, meter, form, field, check, choices, dialog, confirm, command, status, chart, tabs, toast, keepFocus, empty } from '../ui.js';
import { can, go } from '../main.js';
import { screen } from './terminal.js';

const look = (s) => status(...({
  new: ['busy', t('Looking', 'Bakılıyor')], ready: ['ok', t('Ready', 'Hazır')], away: ['bad', t('Not reachable', 'Ulaşılamıyor')], unready: ['warn', t('Docker is missing', 'Docker eksik')],
}[s.state] || ['', s.state]));
const share = (used, total) => total ? used / total * 100 : 0;
const line = (label, value, pct) => h('div', { class: 'stack-xs' }, h('div', { class: 'between small' }, h('span', { class: 'muted' }, label), h('span', { class: 'num' }, value)), meter(pct, label));
const apps = (n) => n === 1 ? t('1 app', '1 uygulama') : t('{0} apps', '{0} uygulama', num(n));

const figures = (s) => h('div', { class: 'stack-s' },
  line(t('Processor', 'İşlemci'), s.cpu < 0 ? '–' : percent(s.cpu), Math.max(s.cpu, 0)),
  s.memKnown && line(t('Memory', 'Bellek'), `${bytes(s.memUsed)} / ${bytes(s.memTotal)}`, share(s.memUsed, s.memTotal)),
  line(t('Disk', 'Disk'), `${bytes(s.diskUsed)} / ${bytes(s.diskTotal)}`, share(s.diskUsed, s.diskTotal)));

const serverCard = (s, bill) => h('a', { class: 'card stack-s', href: '#/servers/' + s.id }, h('div', { class: 'between' }, h('h3', { class: 'break' }, s.name), look(s)),
  h('div', { class: 'small muted break' }, [s.host, s.os, apps(s.apps), bill].filter(Boolean).join(' · ')),
  s.state === 'away' || s.state === 'unready' ? h('p', { class: 'small' }, tx(s.problem)) : s.checked > 0 && figures(s));

const hereCard = (here, n, bill) => h('a', { class: 'card stack-s', href: '#/monitoring' }, h('div', { class: 'between' }, h('h3', null, t('This machine', 'Bu makine')), status('ok', t('The panel runs here', 'Panel burada'))),
  h('div', { class: 'small muted break' }, [here.hostname, here.platform || here.os, apps(n), bill].filter(Boolean).join(' · ')),
  figures({ cpu: here.now.cpu, memKnown: true, memUsed: here.now.memUsed, memTotal: here.memoryTotal, diskUsed: here.now.diskUsed, diskTotal: here.diskTotal }));

export const direct = (on) => check('direct', t('Visitors come to this server directly', 'Ziyaretçiler doğrudan bu sunucuya gelsin'), on, t('Its sites then work even while the panel is off, with their own certificates. Needs ports 80 and 443 free and open there. Turned off, visitors come through the panel\'s machine.', 'Böylece siteleri panel kapalıyken de çalışır ve kendi sertifikalarını alır. Orada 80 ve 443 portlarının boş ve açık olması gerekir. Kapalıysa ziyaretçiler panelin makinesinden geçer.'));

// add asks for the address first. Nothing secret is sent before a person has seen who answers there.
const add = (cmd, done) => dialog(t('Add a server', 'Sunucu ekle'), (close) => {
  const box = h('div', { class: 'stack' });
  const first = (old = {}) => fill(box, h('p', { class: 'muted' }, t('A server needs only SSH, which nearly every rented one has. Gocker puts no program of its own there.', 'Sunucuda yalnızca SSH olması yeter; kiralanan sunucuların neredeyse hepsinde vardır. Gocker oraya kendi programını kurmaz.')),
    form({ label: t('Continue', 'Devam'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => second(v, await post('/servers/look', { host: v.host, port: v.port })) },
      field('host', t('Address', 'Adres'), { mono: true, value: old.host, required: true, placeholder: '203.0.113.7', help: t('The IP address or name your provider shows.', 'Sağlayıcınızın gösterdiği IP adresi ya da ad.') }),
      h('div', { class: 'cols' }, field('user', t('Account there', 'Oradaki hesap'), { mono: true, value: old.user || 'root', required: true }), field('port', t('SSH port', 'SSH portu'), { type: 'number', min: 1, max: 65535, value: old.port || 22 })),
      field('name', t('Name in the panel', 'Paneldeki adı'), { value: old.name, maxlength: 60, placeholder: t('for example: Frankfurt', 'örneğin: Frankfurt') })));
  const second = (v, seen) => {
    const pass = field('password', t('Password of {0}', '{0} hesabının parolası', v.user), { type: 'password', autocomplete: 'off', help: t('Used once to leave the panel\'s key there. It is not stored.', 'Panelin anahtarını oraya bırakmak için bir kez kullanılır. Saklanmaz.') });
    const key = h('div', { class: 'stack-s' }, command(cmd, t('Run this on the server as {0}, then press Add:', 'Bunu sunucuda {0} hesabıyla çalıştırın, sonra Ekle deyin:', v.user)));
    const show = (how) => { pass.hidden = how !== 'password'; pass.querySelector('input').disabled = how !== 'password'; key.hidden = how === 'password'; };
    show('password');
    fill(box, h('div', { class: 'stack-xs' }, h('strong', null, t('This server answered at {0}:', '{0} adresinde şu sunucu yanıt verdi:', seen.host)), h('code', { class: 'break' }, seen.fingerprint),
      h('p', { class: 'small muted' }, t('This is its fingerprint. If your provider shows one, compare them. From now on the panel only talks to a server with exactly this one.', 'Bu, sunucunun parmak izidir. Sağlayıcınız bir parmak izi gösteriyorsa karşılaştırın. Panel bundan sonra yalnızca tam olarak bu parmak izini taşıyan sunucuyla konuşur.'))),
    form({ label: t('Add', 'Ekle'), footClass: 'dlg-foot', cancel: () => first(v), onsubmit: async (w) => {
      const r = await post('/servers', { name: v.name, host: seen.host, port: seen.port, user: v.user, hostKey: seen.hostKey, password: w.how === 'password' ? w.password : '', direct: w.direct });
      close(); done(r.item);
    } },
    choices('how', t('How the panel gets in', 'Panel nasıl girsin'), [
      { value: 'password', icon: 'key', title: t('With the password, once', 'Parolayla, bir kez'), text: t('The easiest way.', 'En kolay yol.') },
      { value: 'command', icon: 'code', title: t('With a command', 'Bir komutla'), text: t('When you already sign in with a key.', 'Sunucuya zaten anahtarla giriyorsanız.') }], 'password', show),
    pass, key, direct(true)));
  };
  first();
  return box;
}, { sticky: true });

const change = (s, done) => dialog(t('Change {0}', '{0} sunucusunu değiştir', s.name), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await patch('/servers/' + s.id, v); close(); toast(t('Saved', 'Kaydedildi')); done(); } },
  field('name', t('Name in the panel', 'Paneldeki adı'), { value: s.name, maxlength: 60 }), field('host', t('Address', 'Adres'), { mono: true, value: s.host, help: t('Only when the same server moved to another address. For another server, add a new one.', 'Yalnızca aynı sunucunun adresi değiştiyse. Başka bir sunucu için yenisini ekleyin.') }),
  h('div', { class: 'cols' }, field('user', t('Account there', 'Oradaki hesap'), { mono: true, value: s.user }), field('port', t('SSH port', 'SSH portu'), { type: 'number', min: 1, max: 65535, value: s.port })), direct(s.direct)));

export async function clean(serverId) {
  if (!await confirm(t('Clean up after builds?', 'Hazırlık kalıntıları temizlensin mi?'), t('Deletes what Docker kept from building apps. Running apps and their data are not touched. The next build of each app takes longer once.', "Docker'ın uygulama hazırlarken sakladığı kalıntıları siler. Çalışan uygulamalara ve verilerine dokunulmaz. Her uygulamanın bir sonraki hazırlığı bir kez daha uzun sürer."), t('Clean up', 'Temizle'))) return;
  const r = await post('/drivers/clean', { serverId });
  toast(r.freed ? t('Freed: {0}', 'Boşaltılan yer: {0}', bytes(r.freed)) : t('There was nothing to clean up', 'Temizlenecek bir şey yoktu'));
}

// builds lets one strong machine make the versions of all apps.
const builds = (on, items) => card(t('Where new versions are made', 'Yeni sürümler nerede hazırlansın'), form({ label: t('Save', 'Kaydet'), onsubmit: async (v) => { await put('/builds', v); toast(t('Saved', 'Kaydedildi')); } },
  field('on', t('Machine', 'Makine'), { value: on, options: [['', t('Each app on its own machine', 'Her uygulama kendi makinesinde')], ['panel', t('This machine', 'Bu makine')], ...items.map((s) => [s.id, s.name])],
    help: t('Making a version out of code needs much more memory than running it. Let a strong machine do it, and a small server only gets the finished version. Apps of several containers are always made where they run.', 'Koddan sürüm hazırlamak, onu çalıştırmaktan çok daha fazla bellek ister. Bunu güçlü bir makineye bırakırsanız küçük sunucuya yalnızca hazır sürüm gider. Birden çok konteynerli uygulamalar her zaman çalıştıkları yerde hazırlanır.') })));

// again asks for fresh figures while somebody looks, and says in late when they do not come.
function again(signal, fn, late) {
  let timer;
  const look = async () => { clearTimeout(timer); if (!document.hidden) await fn().then(() => { late.hidden = true; }, (e) => { if (signal.aborted) return; late.hidden = false; fill(late, note('warn', t('What you see here is from before. The newest figures did not arrive: {0}', 'Burada gördükleriniz eski. En yeni değerler gelmedi: {0}', e.message))); }); if (!signal.aborted) timer = setTimeout(look, 5000); };
  document.addEventListener('visibilitychange', () => { if (!document.hidden) look(); }, { signal });
  signal.addEventListener('abort', () => clearTimeout(timer));
  timer = setTimeout(look, 3000);
}

// renting tells what was opened at companies. The file for that is only loaded when there is something.
async function renting(signal) {
  const r = await get('/rent', { signal }).catch((e) => ({ problem: e.message }));
  return r.problem || r.orders.length || r.accounts.length ? { r, ui: !r.problem && await import('./rent.js') } : null;
}

export default async function servers({ params, signal, refresh }) {
  if (params.id) return one(params, signal, refresh);
  const [first, here, made, rent] = await Promise.all([get('/servers', { signal }), can('monitoring.view') ? get('/system', { signal }).catch(() => null) : null, get('/builds', { signal }), renting(signal)]);
  const grid = h('div', { class: 'grid' }), late = h('div', { hidden: true }), orders = h('div', { class: 'stack', hidden: true }), accounts = h('div', { hidden: true });
  let r = first, rented = rent?.ui ? rent.r : { orders: [] };
  const order = (s) => rented.orders.find((o) => o.server === s.id);
  const put = (box, what) => { const refocus = keepFocus(box); fill(box, what); box.hidden = !box.firstChild; refocus(); };
  // As long as its order is under way a server only stands above: in the list it would look as if something were missing.
  const draw = () => put(grid, [here && hereCard(here, r.here, order({ id: '' }) && rent.ui.bill(rented, order({ id: '' }))), r.items.filter((s) => !order(s) || !rent.ui.moving(order(s))).map((s) => serverCard(s, order(s) && rent.ui.bill(rented, order(s))))]);
  draw();
  again(signal, async () => { r = await get('/servers', { signal, quiet: true }); draw(); }, late);
  rent?.ui && rent.ui.watch(signal, rented, (x, changed) => { rented = x; put(orders, rent.ui.above(x, changed)); put(accounts, rent.ui.accounts(x, changed)); draw(); });
  const mine = () => add(r.command, (s) => go('/servers/' + s.id));
  const plus = btn(t('Add a server', 'Sunucu ekle'), async () => {
    const way = await dialog(t('Add a server', 'Sunucu ekle'), (close) => choices('way', t('Add a server', 'Sunucu ekle'), [
      { value: 'mine', icon: 'laptop', title: t('I have a server', 'Bir sunucum var'), text: t('A rented one or one of your own. The panel signs in there.', 'Kiraladığınız ya da kendinize ait bir sunucu. Panel oraya giriş yapar.') },
      { value: 'new', icon: 'cloud', title: t('Open a new one', 'Yeni bir tane aç'), text: t('At a company that rents them out, through your account there. Gocker sets it up.', 'Sunucu kiraya veren bir şirkette, oradaki hesabınızla. Kurulumu Gocker yapar.') }], null, close));
    if (way === 'new') go('/servers/rent'); else if (way) mine();
  }, { kind: 'primary', icon: 'plus' });
  return [head(t('Servers', 'Sunucular'), t('Run apps on several machines from this one panel, and move them between machines with their data.', 'Uygulamaları tek panelden birden çok makinede çalıştırın, verileriyle birlikte makineler arasında taşıyın.'), r.items.length || rented.orders.length ? plus : null), rent?.r.problem && note('warn', rent.r.problem), orders, late, grid, r.items.length > 0 && builds(made.on, r.items), accounts,
    !r.items.length && !rented.orders.length && h('div', { class: 'card' }, empty(t('Only this machine so far', 'Şimdilik yalnızca bu makine'), t('Add a rented server and your apps can run there, also while this computer is off.', 'Kiraladığınız bir sunucuyu ekleyin; uygulamalarınız bu bilgisayar kapalıyken de orada çalışsın.'),
      h('div', { class: 'row', style: 'justify-content:center' }, btn(t('I have a server', 'Bir sunucum var'), mine, { kind: 'primary', icon: 'plus' }), btn(t('Open a new one', 'Yeni bir tane aç'), null, { href: '#/servers/rent', icon: 'cloud' }))))];
}

async function one({ id, tab }, signal, refresh) {
  const find = async (o) => (await get('/servers', { signal, ...o })).items.find((x) => x.id === id);
  let s = await find();
  if (!s) throw Object.assign(new Error(t('This server is not in the list any more.', 'Bu sunucu artık listede yok.')), { status: 404 });
  const base = '#/servers/' + id, top = [head(s.name, null, null, ['#/servers', t('Servers', 'Sunucular')]),
    can('*') && tabs([['overview', t('Overview', 'Genel'), base], ['terminal', t('Terminal', 'Terminal'), base + '/terminal']], tab || 'overview', t('Parts of this server', 'Bu sunucunun bölümleri'))];
  if (tab === 'terminal' && can('*')) return [...top, h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Commands run on the server, as {0}.', 'Komutlar sunucuda, {0} hesabıyla çalışır.', s.user)), screen('', signal, id))];

  const inside = can('*') && (await get('/tunnel/servers', { signal }).catch(() => null)); // the page works without it
  const place = inside?.on && inside.items.find((x) => x.id === id)?.address;
  const rent = await renting(signal), order = rent?.ui && rent.r.orders.find((o) => o.server === id), bill = order && rent.ui.bill(rent.r, order);
  const body = h('div', { class: 'stack-l' }), charts = h('div', { class: 'grid two' }), output = h('pre', { class: 'log', style: 'max-height:22rem;overflow:auto;white-space:pre-wrap' });
  const recheck = async () => { const r = await post(`/servers/${id}/check`); s = { ...s, ...r.item, apps: s.apps }; draw(); };
  const claim = async () => { if (!await confirm(t('Look after this server again?', 'Bu sunucuya yeniden bu panel mi baksın?'), t('This panel then looks after all its servers and the other panel leaves them alone. Do this only when the other one is no longer needed: this panel does not know what was changed there since the move.', 'O zaman tüm sunucularına bu panel bakar, diğer panel dokunmaz. Bunu yalnızca diğerine artık gerek yoksa yapın: bu panel, taşımadan sonra orada nelerin değiştiğini bilmez.'), t('Yes, this one', 'Evet, bu panel'), { danger: true })) return; const r = await post(`/servers/${id}/claim`); s = { ...s, ...r.item, apps: s.apps }; draw(); };
  const prepare = async () => { await post(`/servers/${id}/prepare`); s = await find(); draw(); };
  const remove = async () => {
    if (!await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', s.name), t('The panel forgets this server and takes its key away there. Nothing else on the server is deleted.', 'Panel bu sunucuyu unutur ve oradaki anahtarını kaldırır. Sunucudaki başka hiçbir şey silinmez.') + (bill ? ' ' + t('It goes on running and costing money there: {0}.', 'Orada çalışmaya ve ücret işlemeye devam eder: {0}.', bill) : ''), t('Remove', 'Kaldır'), { danger: true })) return;
    await del('/servers/' + id); toast(t('Removed', 'Kaldırıldı')); go('/servers');
  };
  let drawn = '';
  function draw() {
    const now = JSON.stringify(s);
    if (now === drawn) return; // an open menu or selected text stays
    drawn = now;
    const refocus = keepFocus(body), bottom = output.scrollHeight - output.scrollTop - output.clientHeight < 30;
    const pts = s.points.filter((p) => p.cpu >= 0), o = { stepSeconds: 60, time: clock };
    fill(charts, pts.length > 2 && [card(t('Processor', 'İşlemci'), chart(pts, [{ label: 'CPU', get: (p) => p.cpu }], { ...o, max: 100, format: percent, label: t('Processor use over time', 'Zamana göre işlemci kullanımı') })),
      s.memKnown && card(t('Memory', 'Bellek'), chart(pts, [{ label: 'RAM', color: 2, get: (p) => p.mem }], { ...o, max: s.memTotal, format: bytes, label: t('Memory use over time', 'Zamana göre bellek kullanımı') }))]);
    if (s.job) output.textContent = s.job.output || '…';
    fill(body,
      s.state === 'away' && note('bad', h('strong', null, t('The panel cannot reach this server.', 'Panel bu sunucuya ulaşamıyor.')), h('p', null, tx(s.problem)), s.direct && s.apps > 0 && h('p', { class: 'small' }, t('Its sites may still be open for visitors: they do not go through the panel.', 'Siteleri ziyaretçilere açık olabilir: ziyaretçiler panelden geçmez.')), s.taken && h('div', { style: 'margin-top:.6rem' }, btn(t('Let this panel look after it', 'Bu panel baksın'), claim, { kind: 's' }))),
      s.state === 'unready' && !s.job?.running && note('warn', h('strong', null, tx(s.problem)), h('p', null, s.canPrepare ? t('Gocker can do this for you. It uses the installer of Docker itself, from get.docker.com.', "Gocker bunu sizin için yapabilir. Docker'ın kendi kurucusunu kullanır (get.docker.com).") : around(t('This account may not install programs there. Follow the steps at {0}, then check again.', 'Bu hesap orada program kuramıyor. {0} adresindeki adımları izleyin, sonra yeniden kontrol edin.'), h('a', { href: 'https://docs.docker.com/engine/install/', target: '_blank', rel: 'noopener' }, 'docs.docker.com'))),
        s.canPrepare && h('div', { style: 'margin-top:.6rem' }, btn(t('Prepare the server', 'Sunucuyu hazırla'), prepare, { kind: 's primary' }))),
      s.job && (s.job.running || !s.job.ok || s.state !== 'ready') && card(s.job.running ? t('Preparing the server…', 'Sunucu hazırlanıyor…') : s.job.ok ? t('Prepared', 'Hazırlandı') : t('That did not work', 'Bu olmadı'), output),
      s.front.problem && tx(s.front.problem) && note('warn', h('strong', null, t('Visitors do not get in yet.', 'Ziyaretçiler henüz giremiyor.')), h('p', null, tx(s.front.problem))),
      card(null, h('div', { class: 'between', style: 'margin-bottom:1.1rem' }, look(s), h('div', { class: 'row' }, btn(t('Check now', 'Şimdi kontrol et'), recheck, { kind: 's', icon: 'restart' }), btn(t('Change', 'Değiştir'), () => change(s, refresh), { kind: 's' }))),
        h('div', { class: 'grid two' }, h('dl', { class: 'kv' },
          h('dt', null, t('Address', 'Adres')), h('dd', { class: 'break' }, `${s.user}@${s.host}` + (s.port === 22 ? '' : ':' + s.port)),
          place && [h('dt', null, t('In the tunnel', 'Tünelde')), h('dd', null, h('a', { href: '#/access/servers' }, place))],
          s.os && [h('dt', null, t('System', 'Sistem')), h('dd', null, [s.os, s.arch, s.cores && t('{0} cores', '{0} çekirdek', s.cores)].filter(Boolean).join(' · '))],
          s.version && [h('dt', null, t('Containers', 'Konteynerler')), h('dd', null, `${s.engine} ${s.version}`)],
          s.front.on && s.front.version && [h('dt', null, t('Web server', 'Web sunucusu')), h('dd', null, 'Caddy ' + s.front.version.replace(/^v/, ''), tx(s.front.stale) && h('div', { class: 'small muted' }, tx(s.front.stale)))],
          s.uptime > 0 && [h('dt', null, t('On for', 'Açık kalma süresi')), h('dd', null, duration(s.uptime * 1000))],
          h('dt', null, t('Apps', 'Uygulamalar')), h('dd', null, s.apps ? h('a', { href: '#/apps' }, num(s.apps)) : '0'),
          h('dt', null, t('Visitors', 'Ziyaretçiler')), h('dd', null, s.direct ? t('come directly to this server', 'doğrudan bu sunucuya gelir') : t('come through the panel\'s machine', 'panelin makinesinden geçer'), s.direct && s.addrs.length > 0 && h('div', { class: 'small muted break' }, s.addrs.join(', '))),
          bill && [h('dt', null, t('Company', 'Şirket')), h('dd', null, h('a', { href: '#/servers/rent/' + order.id }, bill), h('div', { class: 'small muted' }, t('The price on the day you ordered it.', 'Sipariş ettiğiniz günkü fiyat.')))],
          s.checked > 0 && [h('dt', null, t('Last check', 'Son kontrol')), h('dd', null, ago(s.checked))]),
        s.state !== 'away' && s.checked > 0 && figures(s))),
      charts,
      s.state === 'ready' && can('*') && card(t('Free some space', 'Yer aç'), h('div', { class: 'between' }, h('p', { class: 'muted' }, t('Deletes what Docker kept from building apps.', "Docker'ın uygulama hazırlarken sakladığı kalıntıları siler.")), btn(t('Clean up', 'Temizle'), () => clean(id)))),
      order ? rent.ui.leave(rent.r, order, s.apps > 0, remove) : card(t('Remove this server', 'Bu sunucuyu kaldır'), h('div', { class: 'between' }, h('p', { class: 'muted' }, s.apps ? t('Move or delete its apps first.', 'Önce uygulamalarını taşıyın ya da silin.') : t('The panel forgets it. Nothing else on the server is deleted.', 'Panel onu unutur. Sunucudaki başka hiçbir şey silinmez.')), btn(t('Remove', 'Kaldır'), remove, { kind: 'danger', disabled: s.apps > 0 }))));
    refocus();
    if (bottom) output.scrollTop = output.scrollHeight;
  }
  draw();
  const late = h('div', { hidden: true });
  again(signal, async () => { const x = await find({ quiet: true }); if (x) { s = x; draw(); } }, late);
  return [...top, rent?.r.problem && note('warn', rent.r.problem), late, body];
}
