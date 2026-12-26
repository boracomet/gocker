// One app: overview, versions, live output, variables, addresses, settings.
import { get, post, put, patch, del, live } from '../api.js';
import { t, tx, bytes, percent, clock, dateTime, ago, around } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, choices, confirm, dialog, tabs, toast, logView, empty, chart, copy, status, command, keepFocus } from '../ui.js';
import { icon } from '../icons.js';
import { can, go } from '../main.js';
import { appState, deployState, deployTitle, deployMeta, isBusy, envEditor, publishError, noPort, publicOnly, readOnly, certTerms, portProblems, traffic, serviceFields, trustBox, partState, foldersFrom, folderVariable } from '../parts.js';
import { watchApps } from './home.js';
import { codeScan } from './codescan.js';
import { visits } from './visits.js';
import { screen } from './terminal.js';
import { tasks } from './tasks.js';
import { files } from './files.js';
import { foldersCard } from './folders.js';
import { trialCard, tryFirst } from './trial.js';
import { configCard } from './configs.js';
import { appFileCard, fromFile, keepFromFile } from './appfile.js';
import { allProjects, environmentField, givenList } from './projects.js';
import { copyCard, copyNote } from './copy.js';
import { promoteTo } from './promote.js';
import { saveCard } from './recipes.js';
import { lead } from './cloudflare.js';
import { ways } from './address.js';
import { guardCard, noticeCard } from './visitors.js';
import { portsCard } from './ports.js';
import { hurried, releaseCard, waitingNote } from './release.js';
import { previewNote, previewsCard } from './previews.js';
import { sender, codeNotes } from '../send.js';

const HERE = ['localhost', '127.0.0.1', '[::1]'].includes(location.hostname);
const CHANGE = () => t('Saved. Publish again so the app uses it.', 'Kaydedildi. Uygulamanın kullanması için yeniden yayınlayın.');

export default async function app({ params, signal, refresh }) {
  const { id, sub } = params, tab = params.tab || 'overview';
  let update = refresh; // the addresses tab draws only its list again, so a half-typed name stays
  if (!sub && ['overview', 'versions', 'addresses'].includes(tab)) watchApps(signal, () => update(), 1000, id);
  const data = await get('/apps/' + id, { signal }), a = data.item;
  const use = a.level !== 'view', manage = a.level === 'manage', base = '#/apps/' + id;
  const act = (what, ok) => async () => { await post(`/apps/${id}/${what}`); toast(ok); refresh(); };
  const publish = async () => { const r = await hurried((more) => post(`/apps/${id}/deploy`, more), manage); if (r) go(`/apps/${id}/versions/${r.deployment.id}`); };
  // Newer code for an app without a repository: send it, look at what was left out, publish.
  const newCode = () => dialog(t('Send new code', 'Yeni kod gönder'), (close) => {
    const box = h('div', { class: 'stack' }), gone = new AbortController();
    signal.addEventListener('abort', () => close(), { signal: gone.signal });
    queueMicrotask(() => box.closest('dialog').addEventListener('close', () => gone.abort()));
    const ready = async (sent) => {
      const online = async () => { const r = await hurried((more) => post(`/apps/${id}/deploy`, { uploadId: sent.item.id, ...more }), manage); if (!r) return; close(); go(`/apps/${id}/versions/${r.deployment.id}`); };
      fill(box, h('p', null, h('strong', { class: 'break' }, sent.item.name), h('span', { class: 'small muted' }, ' ', t('{0} files, {1}', '{0} dosya, {1}', sent.item.files, bytes(sent.item.size)))), codeNotes(sent, t('The variables of this app stay as they are.', 'Bu uygulamanın değişkenleri olduğu gibi kalır.')),
        h('div', { class: 'dlg-foot' }, btn(t('Cancel', 'Vazgeç'), () => close()), btn(t('Publish', 'Yayınla'), online, { kind: 'primary', icon: 'rocket' })));
    };
    fill(box, h('p', { class: 'muted' }, t('It takes the place of the code you sent before. The app keeps running until the new version works.', 'Daha önce gönderdiğiniz kodun yerini alır. Yeni sürüm çalışana kadar uygulama çalışmaya devam eder.')), sender({ appId: id, signal: gone.signal, done: ready }));
    return box;
  }, { wide: true });
  const running = a.desired === 'running', published = !!a.currentDeploymentId;
  const multi = a.driver === 'compose', kin = multi && !!a.compose.project; // kin: it ran before Gocker took it over
  const spread = a.machines?.length > 1, each = a.load?.now ?? a.copies, copies = each * (spread ? a.machines.length : 1); // spread: it runs on several machines
  const locked = (a.driver === 'process' || (multi && a.compose.trusted)) && !can('host.run'); // what it starts runs on the machine itself
  const lockedNote = () => note('info', multi ? t('This app may use the machine itself, so only people who may start programs there can change this. Ask an administrator.', 'Bu uygulama makinenin kendisini kullanabiliyor, bu yüzden bunu yalnızca orada program çalıştırabilen kişiler değiştirebilir. Bir yöneticiye sorun.') : t('This app runs directly on the machine, so only people who may start programs there can change this. Ask an administrator.', 'Bu uygulama doğrudan makinede çalışıyor, bu yüzden bunu yalnızca orada program çalıştırabilen kişiler değiştirebilir. Bir yöneticiye sorun.'));

  const opens = () => a.url && (a.url !== a.localUrl || HERE);
  // *.localhost always means the computer the browser runs on. Behind an SSH tunnel this page cannot tell that Gocker
  // is somewhere else, so every such address comes with the way to reach it from there.
  const elsewhere = () => {
    const url = new URL(a.localUrl), port = url.port || '80';
    if (port === '80') url.port = '8080'; // the person's own computer may not allow port 80
    return h('details', { class: 'small' }, h('summary', null, t('Gocker runs on another machine?', 'Gocker başka bir makinede mi çalışıyor?')), h('div', { class: 'stack-s' },
      command(`ssh -o ExitOnForwardFailure=yes -L ${url.port}:127.0.0.1:${port} ${t('YOUR-USER@YOUR-SERVER', 'KULLANICINIZ@SUNUCUNUZ')}`, t('Run this on your own computer and keep the window open:', 'Bunu kendi bilgisayarınızda çalıştırın ve pencereyi açık bırakın:')),
      h('p', { class: 'muted' }, around(t('Then open {0}', 'Sonra şu adresi açın: {0}'), h('a', { href: url.origin, target: '_blank', rel: 'noopener' }, url.origin)))));
  };
  const onlyThere = () => HERE ? t('Only on this machine. ', 'Yalnızca bu makinede açılır. ') : t('This address only works on the server itself. ', 'Bu adres yalnızca sunucunun kendisinde açılır. ');
  const address = () => [opens() ? h('a', { href: a.url, target: '_blank', rel: 'noopener' }, a.url) : a.url || '–',
    a.share?.status === 'open' && h('div', { class: 'break' }, h('a', { href: a.share.url, target: '_blank', rel: 'noopener' }, a.share.url), ' ', h('span', { class: 'small muted' }, t('temporary', 'geçici'))),
    a.url && a.url === a.localUrl && [h('div', { class: 'small muted' }, onlyThere(), manage && h('a', { href: base + '/addresses' }, t('Add your own domain', 'Kendi alan adınızı ekleyin'))), elsewhere()]];

  const strip = () => tabs([['overview', t('Overview', 'Genel'), base], ['versions', t('Versions', 'Sürümler'), base + '/versions'], ['logs', t('Live output', 'Canlı çıktı'), base + '/logs'], a.web && ['visits', t('Visits', 'Ziyaretler'), base + '/visits'], manage && (a.driver === 'docker' || (multi && !locked)) && ['terminal', t('Terminal', 'Terminal'), base + '/terminal'], manage && (a.driver === 'docker' || (multi && !locked)) && ['files', t('Files', 'Dosyalar'), base + '/files'], manage && (a.driver === 'docker' || (multi && !locked)) && ['tasks', t('Tasks', 'Görevler'), base + '/tasks'], manage && ['variables', t('Variables', 'Değişkenler'), base + '/variables'], (a.web || multi || (manage && (a.port > 0 || a.driver === 'docker'))) && ['addresses', t('Addresses', 'Adresler'), base + '/addresses'], use && (a.driver !== 'process' || a.source === 'git' || a.source === 'upload') && ['scan', t('Security scan', 'Güvenlik taraması'), base + '/scan'], manage && ['settings', t('Settings', 'Ayarlar'), base + '/settings']], tab, a.name);
  let bar = strip();
  const top = [
    head(a.name, a.in || null, [
      opens() && running && published && btn(t('Open', 'Aç'), null, { href: a.url, target: '_blank', icon: 'open' }),
      a.source === 'upload' && manage && !locked && btn(t('Send new code', 'Yeni kod gönder'), newCode, { kind: 'primary', icon: 'upload' }),
      use && data.canTry && !a.trial && btn(t('Try first', 'Önce dene'), async () => { const d = await tryFirst(a); if (d) go(`/apps/${id}/versions/${d.id}`); }, { icon: 'flow' }),
      use && btn(a.trial ? t('Try the newest', 'En yenisini dene') : !a.latest ? t('Publish', 'Yayınla') : a.source === 'git' ? t('Publish newest code', 'En yeni kodu yayınla') : t('Publish again', 'Yeniden yayınla'), publish, { kind: a.trial || (a.source === 'upload' && manage && !locked) ? '' : 'primary', icon: 'rocket' }),
    ].filter(Boolean), ['#/apps', t('Apps', 'Uygulamalar')]),
    bar,
  ];
  const needsPublish = (m) => { fill(m, note('info', CHANGE(), h('div', { style: 'margin-top:.5rem' }, btn(t('Publish now', 'Şimdi yayınla'), publish, { kind: 's primary' })))); m.scrollIntoView({ block: 'center' }); };

  const inner = a.driver !== 'process' && a.port > 0 && !a.preview.of && !data.connection.length && (a.web ? 'http://' : '') + a.slug + ':' + a.port; // in the network the containers share
  // The panel does not do this itself: the commands run where the app runs, next to a file somebody has put there.
  const database = data.bring.some((s) => / < \S+$/.test(s.command));
  const bringing = () => [h('p', { class: 'muted', style: 'margin-bottom:.9rem' }, a.serverName ? t('From another host or your own computer. Put the file on the server {0}, open a terminal there in the same folder and run the command. An administrator finds both here in the menu, under Files and Terminal.', 'Başka bir sunucudan ya da kendi bilgisayarınızdan. Dosyayı {0} sunucusuna koyun, orada aynı klasörde bir terminal açıp komutu çalıştırın. Yöneticiler ikisini de buradaki menüde bulur: Dosyalar ve Terminal.', a.serverName) : t('From another host or your own computer. Put the file on the machine of this panel, open a terminal there in the same folder and run the command. An administrator finds both here in the menu, under Files and Terminal.', 'Başka bir sunucudan ya da kendi bilgisayarınızdan. Dosyayı bu panelin makinesine koyun, orada aynı klasörde bir terminal açıp komutu çalıştırın. Yöneticiler ikisini de buradaki menüde bulur: Dosyalar ve Terminal.')),
    h('div', { class: 'stack' }, data.bring.map((s) => command(s.command, tx(s.title))))];

  if (tab === 'versions' && sub) return [...top, await version(sub)];
  const page = { overview, versions, logs, variables, addresses, settings, scan: () => codeScan(a, signal), visits: () => visits(a, signal), terminal: () => manage && inside(), tasks: () => tasks(a, sub, signal, refresh), files: () => perService(false, (service, stop) => files(a, stop, multi ? service : '')) }[tab];
  if (!page) throw Object.assign(new Error(t('This page does not exist.', 'Böyle bir sayfa yok.')), { status: 404 });
  return [...top, await page()];

  // perService shows something of the main service, or of another one that is chosen. draw gets its name and a signal.
  async function perService(all, draw) {
    if (!multi && !(all && a.copiesUp > 1)) return draw('', signal);
    if (!multi) return perCopy(draw);
    const { items } = await get(`/apps/${id}/services`, { signal }).catch(() => ({ items: [] }));
    const box = h('div'), names = items.map((p) => p.service), wanted = names.includes(a.compose.service) ? a.compose.service : names[0] || '';
    let stop;
    const show = (name) => { stop?.abort(); stop = new AbortController(); fill(box, draw(name, AbortSignal.any([signal, stop.signal]))); };
    const pick = names.length > 0 && h('div', { style: 'max-width:320px' }, field('service', t('Service', 'Servis'), { value: all ? '' : wanted, options: [...(all ? [['', t('All of them', 'Hepsi')]] : []), ...names.map((n) => [n, n])], onchange: (e) => show(e.target.value) }));
    show(all ? '' : wanted);
    return h('div', { class: 'stack' }, pick, box);
  }

  // perCopy lets people choose one of the copies of an app. Their output is kept apart, so that lines stay in order.
  function perCopy(draw) {
    const box = h('div');
    let stop;
    const show = (n) => { stop?.abort(); stop = new AbortController(); fill(box, draw('', AbortSignal.any([signal, stop.signal]), n)); };
    const one = (n) => t('Copy {0}', '{0}. kopya', n), on = (m, n) => [`${n}&server=${encodeURIComponent(m.serverId || 'panel')}`, m.up > 1 ? `${tx(m.name)}, ${one(n).toLowerCase()}` : tx(m.name)];
    const options = spread ? a.machines.flatMap((m) => Array.from({ length: m.up }, (_, i) => on(m, i + 1))) : Array.from({ length: a.copiesUp }, (_, i) => [String(i + 1), one(i + 1)]);
    show(options[0][0]);
    return h('div', { class: 'stack' }, h('div', { style: 'max-width:320px' }, field('copy', spread ? t('Machine', 'Makine') : t('Copy', 'Kopya'), { value: options[0][0], options, onchange: (e) => show(e.target.value) })), box);
  }

  async function inside() {
    return h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('You are inside the container of this app. Changes to its files are gone with the next version, except in folders that are kept.', 'Bu uygulamanın konteynerinin içindesiniz. Dosyalarda yaptığınız değişiklikler, saklanan klasörler dışında, bir sonraki sürümle kaybolur.')), await perService(false, (service, stop) => screen(id, stop, '', service)));
  }

  // A version that never started has its reason in the publishing log, one that crashes later has it in its output.
  function whyBad() {
    return (a.state === 'crashed' || a.latest) && btn(t('See what happened', 'Ne olduğuna bak'), null, { href: a.state === 'crashed' ? base + '/logs' : `${base}/versions/${a.latest.id}`, kind: 's' });
  }

  // newsNote tells about a newer image: the same name with new content, or a later version of a ready-made app.
  function newsNote() {
    const { newer, offer } = a.news || {};
    if (!published || a.state === 'stopped' || !newer && !offer) return null;
    const change = async () => {
      if (!await confirm(t('Change to {0}?', '{0} sürümüne geçilsin mi?', offer), data.volumes.length > 0 ? t('The new version may change the stored data, and going back does not undo that. Make a backup first.', 'Yeni sürüm saklanan verileri değiştirebilir; önceki sürüme dönmek bunu geri almaz. Önce bir yedek alın.') : t('If it does not work, the version that is online stays.', 'Çalışmazsa yayındaki sürüm yerinde kalır.'), t('Change', 'Geç'))) return;
      Object.assign(a, (await patch('/apps/' + id, { image: offer })).item);
      await publish();
    };
    const tell = (text, may, label, act) => note('info', text, may && h('div', { class: 'row', style: 'margin-top:.6rem' }, btn(label, act, { kind: 's' })));
    return [newer && tell(t('The registry has a newer image for {0}.', 'Depoda {0} için daha yeni bir imaj var.', a.image), use, t('Publish the newer image', 'Yeni imajı yayınla'), publish),
      offer && tell(t('This ready-made app has a newer version: {0}.', 'Bu hazır uygulamanın daha yeni bir sürümü var: {0}.', offer), manage, t('Change to it', 'Bu sürüme geç'), change)];
  }

  async function serviceCard() {
    if (!multi || !published) return null;
    const { items } = await get(`/apps/${id}/services`, { signal }).catch(() => ({ items: [] }));
    return items.length > 0 && card(t('Services', 'Servisler'), h('div', { class: 'list' }, items.map((p) => h('div', null, h('div', { class: 'grow' }, h('strong', null, p.service), p.service === a.compose.service && h('span', { class: 'small muted' }, ' · ' + t('answers the visitors', 'ziyaretçileri karşılar')), h('div', { class: 'small muted break' }, p.image, p.startedAt > 0 && p.state === 'running' && ` · ${ago(p.startedAt)}`, p.restarts > 0 && ' · ' + t('restarted {0} times', '{0} kez yeniden başladı', p.restarts))), partState(p)))));
  }

  async function overview() {
    const bad = ['crashed', 'failed'].includes(a.state), box = h('div', { class: 'grid two' }), services = await serviceCard();
    get(`/metrics?range=1h&app=${id}`, { signal }).then((m) => {
      if (m.points.length < 2) return;
      const o = { stepSeconds: m.stepSeconds, time: clock };
      box.append(card(t('Processor, last hour', 'İşlemci, son bir saat'), chart(m.points, [{ label: 'CPU', get: (p) => p.cpu }], { ...o, min: 5, format: percent, label: t('Processor use', 'İşlemci kullanımı') })), card(t('Memory, last hour', 'Bellek, son bir saat'), chart(m.points, [{ label: 'RAM', color: 2, get: (p) => p.memUsed }], { ...o, min: 1e7, format: bytes, label: t('Memory use', 'Bellek kullanımı') })));
      box.append(...traffic(m.points, o, t('Network, last hour', 'Ağ, son bir saat'), t('Disk traffic, last hour', 'Disk trafiği, son bir saat')));
    }).catch(() => {});
    return h('div', { class: 'stack-l' }, previewNote(a),
      bad && note('bad', h('strong', null, tx(a.health) || publishError(a.latest) || t('The app is not running.', 'Uygulama çalışmıyor.')), h('div', { class: 'row', style: 'margin-top:.6rem' }, whyBad())),
      a.unchecked && a.state === 'running' && note('warn', tx(a.health)),
      a.state === 'sleeping' && note('info', tx(a.health), use && h('div', { class: 'row', style: 'margin-top:.6rem' }, btn(t('Wake it now', 'Şimdi uyandır'), act('start', t('It is awake', 'Uyandı')), { icon: 'play', kind: 's' }))),
      a.paused && note('warn', t('Visitors see the maintenance page at the moment, not the app.', 'Ziyaretçiler şu anda uygulamayı değil, bakım sayfasını görüyor.'), manage && h('div', { class: 'row', style: 'margin-top:.6rem' }, btn(t('Let visitors in again', 'Ziyaretçileri yeniden içeri al'), async () => { await patch(`/apps/${id}/notice`, { on: false }); toast(t('The app is open again', 'Uygulama yeniden açık')); refresh(); }, { kind: 's' }))),
      !bad && a.latest?.status === 'failed' && note('warn', a.state === 'running' ? t('The newest version could not start, so the one before it keeps running. ', 'En yeni sürüm başlatılamadı, bu yüzden bir önceki çalışmaya devam ediyor. ') : t('The newest version could not start. ', 'En yeni sürüm başlatılamadı. '), h('a', { href: `${base}/versions/${a.latest.id}` }, t('See why', 'Nedenine bak'))),
      a.waiting && waitingNote(a, refresh, `${base}/versions/${a.waiting.deployment.id}`),
      !a.waiting && !isBusy(a.latest) && newsNote(),
      a.trial && trialCard(a, data.you, signal, refresh),
      card(null, h('div', { class: 'between', style: 'margin-bottom:1.1rem' }, appState(a), use && published && h('div', { class: 'row' }, running ? [btn(t('Restart', 'Yeniden başlat'), act('restart', t('Restarted', 'Yeniden başlatıldı')), { icon: 'restart', kind: 's' }), btn(t('Stop', 'Durdur'), async () => { if (await confirm(t('Stop {0}?', '{0} durdurulsun mu?', a.name), t('Nobody can reach it until you start it again. Its data stays.', 'Yeniden başlatana kadar kimse ulaşamaz. Verileri kalır.'), t('Stop', 'Durdur'))) await act('stop', t('Stopped', 'Durduruldu'))(); }, { icon: 'stop', kind: 's' })] : btn(t('Start', 'Başlat'), act('start', t('Started', 'Başlatıldı')), { icon: 'play', kind: 's primary' }))),
        h('dl', { class: 'kv' },
          a.web && [h('dt', null, t('Address', 'Adres')), h('dd', { class: 'break' }, address(), a.guarded && h('div', { class: 'small muted' }, t('Not open to everybody', 'Herkese açık değil'), manage && [' · ', h('a', { href: base + '/addresses' }, t('Who can open it', 'Kim açabilir'))]))],
          h('dt', null, t('Comes from', 'Kaynağı')), h('dd', { class: 'break' }, a.source === 'git' ? `${a.repoName} · ${a.tagPattern ? t('Git tags {0}', 'Git etiketleri {0}', a.tagPattern) : a.branch}` : a.source === 'upload' ? (a.code ? [a.code.name, h('div', { class: 'small muted' }, t('{0} files, {1}, sent {2}', '{0} dosya, {1}, gönderildi: {2}', a.code.files, bytes(a.code.size), ago(a.code.createdAt)))] : t('code that was sent, but it is not on this machine any more', 'gönderilen kod, ama artık bu makinede değil')) : !multi ? a.image : kin ? t('project {0} in {1}', '{0} projesi, {1} klasöründe', a.compose.project, a.compose.folder) : t('its own compose file', 'kendi compose dosyası')),
          a.current && [h('dt', null, t('Live version', 'Yayındaki sürüm')), h('dd', null, h('a', { href: `${base}/versions/${a.current.id}` }, deployTitle(a.current)), h('div', { class: 'small muted' }, deployMeta(a.current)))],
          a.source === 'git' && [h('dt', null, t('New code', 'Yeni kod')), h('dd', null, a.autoDeploy ? t('Goes online by itself', 'Kendiliğinden yayına çıkar') : t('Waits for you to publish', 'Yayınlamanızı bekler'))],
          a.news && published && [h('dt', null, t('Newer images', 'Daha yeni imajlar')), h('dd', null, a.autoDeploy ? t('Go online by themselves', 'Kendiliğinden yayına çıkar') : t('Gocker tells you', 'Gocker haber verir'), h('div', { class: 'small muted' }, a.news.checkedAt ? t('Last checked: {0}', 'Son kontrol: {0}', ago(a.news.checkedAt)) : t('Not checked yet', 'Henüz kontrol edilmedi')))],
          inner && [h('dt', null, t('For other apps', 'Diğer uygulamalar için')), h('dd', null, h('div', { class: 'row', style: 'flex-wrap:nowrap' }, h('code', { class: 'break' }, inner), btn('', () => copy(inner), { icon: 'copy', kind: 's quiet icon', aria: t('Copy', 'Kopyala') })), h('div', { class: 'small muted' }, t('Write this into a variable of the other app, if that one runs in a container too. It needs no public address then.', 'Bunu diğer uygulamanın bir değişkenine yazın; o da konteynerde çalışıyor olmalı. O zaman herkese açık bir adres gerekmez.')))],
          h('dt', null, t('Runs', 'Çalıştığı yer')), h('dd', null, multi ? (a.serverName ? t('in several containers on {0}', '{0} sunucusunda, birkaç konteynerde', a.serverName) : t('in several containers', 'birkaç konteynerde')) : a.driver !== 'docker' ? t('directly on this machine', 'doğrudan bu makinede') : a.serverName ? t('in a container on {0}', '{0} sunucusunda, konteynerde', a.serverName) : t('in a container', 'konteynerde')),
          spread && [h('dt', null, t('Machines', 'Makineler')), h('dd', null, a.machines.map((m) => h('div', null, tx(m.name), !running ? null : m.away ? h('span', { class: 'muted' }, ' · ', t('does not answer', 'yanıt vermiyor')) : m.up < each ? h('span', { class: 'muted' }, ' · ', t('getting ready', 'hazırlanıyor')) : null)))],
          (copies > 1 || spread || a.load) && [h('dt', null, t('Copies', 'Kopyalar')), h('dd', null, a.copiesUp >= copies || !running ? String(copies) : t('{0} of {1} ready', '{1} kopyanın {0} tanesi hazır', a.copiesUp, copies), a.load && byLoad())])),
      services,
      data.connection.length > 0 && card(t('Sign-in and connection', 'Giriş ve bağlantı bilgileri'), h('p', { class: 'muted', style: 'margin-bottom:.9rem' }, t('For your first sign-in, and for other apps on this panel that need to reach it.', 'İlk girişiniz ve bu panelde ona ulaşması gereken diğer uygulamalar için.')), h('dl', { class: 'kv' }, data.connection.map((c) => [h('dt', null, tx(c.label)), h('dd', { class: 'row', style: 'flex-wrap:nowrap' }, secretText(c))]))),
      manage && running && !a.web && a.port > 0 && card(t('Reach it from your own computer', 'Kendi bilgisayarınızdan bağlanın'), h('p', { class: 'muted', style: 'margin-bottom:.9rem' }, t('For DBeaver, TablePlus, psql and other programs. No port is opened to the internet: everything goes through this panel. You need the gocker program on that computer.', 'DBeaver, TablePlus, psql ve benzeri programlar için. İnternete port açılmaz, her şey bu panelin içinden geçer. O bilgisayarda gocker programı kurulu olmalı.')),
        h('div', { class: 'stack' }, command('gocker login ' + location.origin, t('Once, to sign in. It asks for a key from Settings → Devices and keys:', 'Bir kez, giriş yapmak için. Ayarlar → Oturumlar ve anahtarlar bölümünden bir anahtar ister:')), command('gocker connect ' + a.slug, t('Then this, as long as you need it. It shows the address for your program:', 'Sonra, ihtiyacınız olduğu sürece bu. Programınıza yazacağınız adresi gösterir:')))),
      database && running && card(t('Bring your data along', 'Verilerinizi getirin'), bringing()),
      box);
  }

  function secretText(c) {
    if (c.secret && !c.value) return h('span', { class: 'muted' }, t('hidden for your role', 'rolünüze gizli'));
    const code = h('code', { class: 'break' }, c.secret ? '••••••••••••' : c.value);
    return [code, c.secret && btn(t('Show', 'Göster'), (() => { let on = false; return () => { on = !on; code.textContent = on ? c.value : '••••••••••••'; }; })(), { kind: 's quiet' }), btn('', () => copy(c.value), { icon: 'copy', kind: 's quiet icon', aria: t('Copy', 'Kopyala') })];
  }

  async function versions() {
    const [{ items }, promote] = await Promise.all([get(`/apps/${id}/deployments?limit=30`, { signal }), manage && promoteTo(a, signal)]);
    if (!items.length) return h('div', { class: 'card' }, empty(t('No versions yet', 'Henüz sürüm yok'), t('Publish the app and its history starts here.', 'Uygulamayı yayınlayın, geçmişi burada başlar.')));
    return h('div', { class: 'card flush' }, h('div', { class: 'list' }, items.map((d) => h('div', null, h('a', { class: 'grow', href: `${base}/versions/${d.id}`, style: 'color:inherit;text-decoration:none' }, h('strong', { class: 'break' }, deployTitle(d)), h('div', { class: 'small muted' }, `#${d.number} · ` + deployMeta(d))), deployState(d), promote && ['live', 'trial'].includes(d.status) && promote(d), use && d.canRollback && d.id !== a.currentDeploymentId && btn(t('Go back to this', 'Buna dön'), () => rollback(d), { icon: 'undo', kind: 's' })))));
  }
  async function rollback(d) {
    if (!await confirm(t('Go back to this version?', 'Bu sürüme dönülsün mü?'), t('"{0}" goes live again with today\'s variables. Stored data does not change.', '"{0}" bugünkü değişkenlerle yeniden yayına çıkar. Saklanan veriler değişmez.', deployTitle(d)), t('Go back', 'Geri dön'))) return;
    const r = await post(`/apps/${id}/rollback`, { deploymentId: d.id });
    go(`/apps/${id}/versions/${r.deployment.id}`);
  }

  async function version(depId) {
    let { item: d } = await get('/deployments/' + depId, { signal });
    const log = logView(t('Publishing log', 'Yayın günlüğü')), info = h('div', { class: 'stack' });
    const stages = [['queued', t('Waiting', 'Sırada')], ['building', t('Building', 'Hazırlanıyor')], ['starting', t('Starting', 'Başlatılıyor')], d.trial ? ['trial', t('On trial', 'Deneniyor')] : ['live', t('Live', 'Yayında')]];
    const draw = () => fill(info,
      h('div', { class: 'between' }, h('div', null, h('h2', { class: 'break' }, deployTitle(d)), h('p', { class: 'small muted' }, `#${d.number} · ` + deployMeta(d), d.commitAuthor && ` · ${d.commitAuthor}`)), h('div', { class: 'row' }, deployState(d), use && isBusy(d) && btn(t('Cancel', 'İptal et'), async () => { await post(`/deployments/${depId}/cancel`); }, { kind: 's' }))),
      isBusy(d) && h('ol', { class: 'row small', style: 'gap:.4rem 1.2rem' }, stages.map(([s, label], i) => { const now = stages.findIndex((x) => x[0] === d.status); return h('li', null, i < now ? status('ok', label) : i === now ? status('busy', label) : status('', label)); })),
      d.status === 'live' && d.id === (a.currentDeploymentId || d.id) && (a.state === 'crashed' ? note('bad', h('strong', null, tx(a.health) || t('The app is not running.', 'Uygulama çalışmıyor.')), h('div', { class: 'row', style: 'margin-top:.6rem' }, whyBad()))
        : a.url && a.state !== 'stopped' && note('ok', h('strong', null, t('It is online.', 'Yayında.')), ' ', address())),
      d.status === 'trial' && note('ok', h('strong', null, t('It runs beside the live version.', 'Yayındaki sürümün yanında çalışıyor.')), ' ', h('a', { href: base }, t('Look at it and decide who gets it', 'Bakın ve kimlerin göreceğine karar verin'))),
      d.status === 'waiting' && a.waiting?.deployment.id === d.id && waitingNote(a, refresh),
      d.status === 'canceled' && publishError(d) && note('info', publishError(d)),
      d.status === 'skipped' && note('info', t('No new version was needed. What is live stays. The log below says why.', 'Yeni bir sürüm gerekmedi. Yayındaki sürüm kalıyor. Nedeni aşağıdaki günlükte yazıyor.')),
      d.status === 'failed' && note('bad', h('strong', null, publishError(d) || t('This version could not go live.', 'Bu sürüm yayına alınamadı.')), a.state === 'running' && d.id === a.latest?.id && a.current?.number < d.number && h('p', null, t('The version before it keeps running.', 'Bir önceki sürüm çalışmaya devam ediyor.'))));
    draw();
    // Reconnects start over with the lines so far, so the view is emptied each time the stream opens.
    live(`/deployments/${depId}/stream`, { open: log.clear, log: (m) => log.add(m.line), status: async (s) => { d = { ...d, ...s }; draw(); if (!isBusy(d)) { Object.assign(a, (await get('/apps/' + id, { signal })).item); draw(); } } }, signal);
    return h('section', { class: 'card stack' }, info, log.el);
  }

  async function logs() {
    if (!a.currentDeploymentId) return h('div', { class: 'card' }, empty(t('Nothing to show yet', 'Henüz gösterecek bir şey yok'), t('Publish the app first.', 'Önce uygulamayı yayınlayın.')));
    const text = h('p', { class: 'muted' }, t('Exactly what your app writes, as it happens.', 'Uygulamanızın yazdıkları, anı anına.'));
    if (!a.trial) return h('section', { class: 'stack-s' }, text, await perService(true, output), earlier());
    // Two versions write at the same time; the reader chooses one.
    const box = h('div');
    let stop;
    const show = (which) => { stop?.abort(); stop = new AbortController(); const s = AbortSignal.any([signal, stop.signal]); fill(box, which === 'trial' ? output('', s, '1', 'trial') : output('', s, which)); };
    show('1');
    const lives = Array.from({ length: Math.max(1, a.copiesUp) }, (_, i) => [String(i + 1), `#${a.current.number} · ` + t('live', 'yayında') + (a.copiesUp > 1 ? ' · ' + t('Copy {0}', '{0}. kopya', i + 1) : '')]);
    return h('section', { class: 'stack-s' }, text, h('div', { style: 'max-width:320px' }, field('version', t('Version', 'Sürüm'), { value: '1', options: [...lives, ['trial', `#${a.trial.version.number} · ` + t('on trial', 'deneniyor')]], onchange: (e) => show(e.target.value) })), box, earlier());
  }
  // The live output begins with the last lines; everything before that, also of earlier versions, is found here.
  function earlier() {
    const log = logView(t('What was found', 'Bulunanlar')), msg = h('div', { role: 'status' }), box = h('div', { hidden: true, class: 'stack-s' }, msg, log.el);
    const ms = (v) => v ? new Date(v).getTime() : '', when = new Intl.DateTimeFormat(document.documentElement.lang || 'en', { dateStyle: 'short', timeStyle: 'medium' });
    const search = async (v) => {
      const r = await get(`/apps/${id}/logs/search?` + new URLSearchParams({ q: v.q, from: ms(v.from), to: ms(v.to) }), { signal });
      log.clear();
      for (const l of r.items) log.add(`${l.at ? when.format(l.at) : ''}  ${l.version ? '#' + l.version : ''}  ${l.line}`);
      fill(msg, !r.items.length && h('p', { class: 'muted' }, t('No line was found.', 'Hiçbir satır bulunamadı.')), r.more && note('info', t('These are the newest {0} lines. Choose a shorter time or more exact words to see older ones.', 'Bunlar en yeni {0} satır. Daha eskilerini görmek için daha kısa bir zaman ya da daha belirli sözcükler seçin.', r.items.length)), r.missing && note('warn', t('Not everything could be read, so lines may be missing here. Please try again in a moment.', 'Her şey okunamadı, bu yüzden burada eksik satırlar olabilir. Lütfen birazdan yeniden deneyin.')));
      box.hidden = false; log.el.hidden = !r.items.length;
    };
    return h('details', null, h('summary', null, t('Search earlier output', 'Önceki çıktılarda ara')), h('div', { class: 'stack-s' }, h('p', { class: 'small muted' }, t('Also finds what earlier versions wrote. Gocker keeps the end of it, up to 5 MB on the disk for each app; the oldest goes first.', 'Önceki sürümlerin yazdıklarını da bulur. Gocker bunların sonunu saklar: her uygulama için diskte en çok 5 MB. Önce en eskisi silinir.')),
      form({ label: t('Search', 'Ara'), onsubmit: search }, h('div', { class: 'cols' }, field('q', t('Lines with', 'Şunu içeren satırlar'), { type: 'search', spellcheck: 'false', placeholder: t('empty = all', 'boş = hepsi') }), field('from', t('From', 'Başlangıç'), { type: 'datetime-local' }), field('to', t('Until', 'Bitiş'), { type: 'datetime-local' }))), box));
  }
  function output(service, signal, copy = '1', version = '') {
    const log = logView(t('What the app prints', 'Uygulamanın yazdıkları')), msg = h('div');
    const search = h('input', { class: 'input', type: 'search', style: 'max-width:300px', placeholder: t('Show only lines with…', 'Yalnızca şunu içeren satırlar…'), 'aria-label': t('Filter the output', 'Çıktıyı süz'), spellcheck: 'false', oninput: () => log.filter(search.value) });
    live(`/apps/${id}/logs?tail=300&copy=${copy}&service=${encodeURIComponent(service)}&version=${version}`, { open: () => { fill(msg); log.clear(); }, log: (m) => log.add(m.line), error: () => fill(msg, note('warn', t('The output cannot be read right now. ', 'Çıktı şu anda okunamıyor. '), btn(t('Try again', 'Tekrar dene'), refresh, { kind: 's' }))) }, signal);
    return h('div', { class: 'stack-s' }, search, msg, log.el);
  }

  async function variables() {
    const [{ items, fromFile, given: placed, reaches }, { items: shared }] = await Promise.all([get(`/apps/${id}/env`, { signal }), can('settings.manage') ? get('/variables', { signal }) : { items: [] }]), building = a.source === 'git' && a.driver === 'docker', has = (list, v) => list.some((i) => i.key === v.key), outer = placed.filter((v) => !has(items, v)), given = fromFile.filter((v) => !has(items, v) && !has(placed, v)), editor = envEditor(items, true, building, shared), msg = h('div');
    return h('div', { class: 'stack' }, msg, !a.preview.of && copyNote(a, reaches), h('section', { class: 'card' }, h('p', { class: 'muted', style: 'margin-bottom:1rem' }, t('Settings your app reads when it starts, such as passwords and keys. Stored encrypted; secret ones are never shown again.', 'Uygulamanızın başlarken okuduğu ayarlar: parolalar, anahtarlar gibi. Şifreli saklanır, gizli olanlar bir daha gösterilmez.')),
      building && h('details', { class: 'small', style: 'margin-bottom:1rem' }, h('summary', null, t('Does the build need a secret, such as a key for private packages?', 'Hazırlama sırasında gizli bir değer mi gerekiyor, örneğin özel paketlerin anahtarı?')), h('div', { class: 'stack-s muted' },
        h('p', null, t('Choose “While building too” next to it. It is there while packages are installed and the app is built, and leaves no trace in the finished image. But the code that is built can read it, so choose only what is needed.', 'Yanındaki “Hazırlanırken de” seçeneğini işaretleyin. Değer, paketler kurulurken ve uygulama hazırlanırken kullanılır, bitmiş imajda iz bırakmaz. Ama hazırlanan kod onu okuyabilir; bu yüzden yalnızca gerekeni seçin.')),
        h('p', null, t('With your own Dockerfile, write this where a command needs it:', 'Kendi Dockerfile’ınızı kullanıyorsanız, gereken komutta şunu yazın:')), h('code', { class: 'break' }, 'RUN --mount=type=secret,id=NPM_TOKEN NPM_TOKEN="$(cat /run/secrets/NPM_TOKEN)" npm ci'))),
      givenList(outer, a.preview.of ? [t('These come from the app this is a preview of. To use another value in this preview, add one with the same name below.', 'Bunlar, önizlemesi olduğu uygulamadan geliyor. Bu önizlemede başka bir değer kullanmak için aşağıya aynı adla bir tane ekleyin.'), ' ', h('a', { href: `#/apps/${a.preview.of}/settings` }, t('Choose what previews get', 'Önizlemelerin ne alacağını seç'))] : [t('These come from the project {0}. To use another value in this app, add one with the same name below.', 'Bunlar {0} projesinden geliyor. Bu uygulamada başka bir değer kullanmak için aşağıya aynı adla bir tane ekleyin.', a.in), ' ', h('a', { href: '#/projects' }, t('See the project', 'Projeyi gör'))]),
      givenList(given, t('These come from gocker.yaml in the code. To use another value, add one with the same name below.', 'Bunlar koddaki gocker.yaml dosyasından geliyor. Başka bir değer kullanmak için aşağıya aynı adla bir tane ekleyin.')),
      locked ? h('div', { class: 'stack' }, readOnly(editor.el), lockedNote())
        : form({ onsubmit: async () => { const r = await put(`/apps/${id}/env`, { items: editor.get() }); toast(t('Saved', 'Kaydedildi')); if (r.needsDeploy) needsPublish(msg); } }, editor.el)));
  }

  async function addresses() {
    if (!a.web && !multi) return await portsCard(a, [], manage, signal, refresh) || empty(t('No addresses', 'Adres yok'), t('This app is no web page, and none of its ports is open to the outside.', 'Bu uygulama bir web sayfası değil ve hiçbir portu dışarıya açık değil.'));
    const list = h('div', { class: 'list' }), checked = new Map(); // domain → the answer of its Check button
    const problems = h('div', { class: 'stack' });
    // The ports and the dates of certificates are for people who manage the panel; what is wrong with a domain itself everybody sees.
    const askProxy = async () => (can('settings.manage') ? get('/proxy', { signal }).catch(() => null) : null);
    const place = a.serverId && can('apps.create') ? (await get('/places', { signal }).catch(() => null))?.items.find((x) => x.id === a.serverId) : null, far = place?.direct ? place.addrs.join(', ') : '';
    let proxy = await askProxy();
    const certificate = (d) => {
      const c = d.https && proxy?.certificates?.find((x) => x.host === d.host);
      return c && [c.error && c.error !== d.lastError && h('div', null, c.error), c.nextTry > Date.now() && h('div', null, t('Next try by itself: {0}. “Check” tries sooner.', 'Kendiliğinden bir sonraki deneme: {0}. “Kontrol et” daha erken dener.', dateTime(c.nextTry))), c.expiresAt > 0 && h('div', null, t('Certificate until {0}, renewed by itself', 'Sertifika {0} tarihine kadar geçerli, kendiliğinden yenilenir', dateTime(c.expiresAt)))];
    };
    // Only the server knows the proxy's ports: a.url is right for the first name that works, and so for others of the same kind.
    const href = (d) => { if (d.path) return d.status === 'active' && a.url.includes('//' + d.host) && a.url.endsWith(d.path) && a.url; if (d.host.startsWith('*.')) return ''; if (d.via === 'tunnel') return d.status === 'active' && 'https://' + d.host; const first = a.domains.find((x) => !x.path && x.status === 'active' && x.via !== 'tunnel' && a.url.includes('//' + x.host)); return first && d.status === 'active' && d.https === first.https && a.url.replace(first.host, d.host); };
    const answer = (d) => {
      const r = checked.get(d.id);
      if (!r || (d.lastError && d.lastError !== tx(r.message))) return d.lastError; // something newer happened
      return [tx(r.message), !r.ok && r.expected.length > 0 && h('div', null, t('Expected: ', 'Olması gereken: '), h('code', null, r.expected.join(', ')), r.found.length > 0 && [' · ', t('found: ', 'bulunan: '), h('code', null, r.found.join(', '))])];
    };
    const state = (d) => status(...({ active: ['ok', t('Works', 'Çalışıyor')], error: ['bad', t('Problem', 'Sorun var')] }[d.status] || ['busy', d.via === 'tunnel' ? t('Tunnel connecting', 'Tünel bağlanıyor') : d.https && !d.lastError ? t('Waiting for the certificate', 'Sertifika bekleniyor') : t('Waiting for DNS', 'DNS bekleniyor')]));
    const row = (d) => h('div', null, icon('globe'), h('div', { class: 'grow' }, h(href(d) ? 'a' : 'span', { href: href(d), target: href(d) && '_blank', rel: href(d) && 'noopener', class: 'break' }, d.host + d.path), d.service && h('span', { class: 'small muted' }, ` → ${d.service}:${d.port}`), h('div', { class: 'small muted break' }, d.path && h('div', null, d.strip ? t('Only this path. The app does not see it.', 'Yalnızca bu yol. Uygulama yolu görmez.') : t('Only this path. The name itself leads to another app.', 'Yalnızca bu yol. Adın kendisi başka bir uygulamaya götürüyor.')), d.via === 'tunnel' && !d.path && !answer(d) && t('Through the permanent tunnel', 'Kalıcı tünel üzerinden'), answer(d), !d.path && certificate(d))), state(d), use && !d.path && btn(t('Check', 'Kontrol et'), async () => { checked.set(d.id, await post(`/apps/${id}/domains/${d.id}/check`)); await reload(); }, { kind: 's' }), manage && btn('', async () => { if (await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', d.host + d.path), [t('The app no longer answers at this address.', 'Uygulama artık bu adreste yanıt vermez.'), !d.path && away.some((x) => x.host === d.host) && ' ' + t('Its paths, which lead to other apps, go with it.', 'Başka uygulamalara götüren yolları da onunla birlikte kalkar.')], t('Remove', 'Kaldır'), { danger: true })) { await del(`/apps/${id}/domains/${d.id}`); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Remove', 'Kaldır') }));
    // What leads away from a name of this app: shop.example.com/api to another one.
    const names = await get(`/apps/${id}/domains`, { signal }).catch(() => ({ zones: [], paths: [] }));
    const away = names.paths;
    const awayRow = (x) => h('div', null, icon('next'), h('div', { class: 'grow' }, h('span', { class: 'break' }, x.host + x.path), h('div', { class: 'small muted' }, x.appId ? around(t('This path leads to {0}.', 'Bu yol {0} uygulamasına götürüyor.'), h('a', { href: '#/apps/' + x.appId }, x.appName)) : t('This path leads to an app that you may not see.', 'Bu yol, görme yetkinizin olmadığı bir uygulamaya götürüyor.'))),
      manage && btn('', async () => { if (await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', x.host + x.path), t('This app then answers there too.', 'Orada da artık bu uygulama yanıt verir.'), t('Remove', 'Kaldır'), { danger: true })) { await del(`/apps/${id}/domains/${x.id}`); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Remove', 'Kaldır') }));
    const local = a.localUrl && h('div', null, icon('laptop'), h('div', { class: 'grow' }, HERE ? h('a', { href: a.localUrl, target: '_blank', rel: 'noopener', class: 'break' }, a.localUrl) : h('span', { class: 'break' }, a.localUrl), h('div', { class: 'small muted' }, HERE ? t('Always there, only on this machine.', 'Her zaman var, yalnızca bu makinede açılır.') : t('Always there, only on the server itself.', 'Her zaman var, yalnızca sunucunun kendisinde açılır.')), elsewhere()));
    // A temporary address from Cloudflare. The server opens it in the background and tells every open page how it goes.
    const quick = h('div', { class: 'stack' });
    const drawQuick = () => {
      const s = a.share, refocus = keepFocus(quick), going = s && s.status !== 'failed';
      const end = () => btn(t('Close it', 'Kapat'), async () => { await del(`/apps/${id}/share`); await reload(); toast(t('The temporary address is closed', 'Geçici adres kapatıldı')); }, { kind: 's' });
      const start = (label) => btn(label, async () => { a.share = (await post(`/apps/${id}/share`)).share; draw(); }, { icon: 'cloud', kind: s ? 's' : '', disabled: !published });
      fill(quick, h('p', { class: 'muted' }, t('No domain yet? Show the app to somebody with a random address from Cloudflare. It works from anywhere, also behind a home router, and needs no open port.', 'Alan adınız yok mu? Uygulamayı Cloudflare’in verdiği rastgele bir adresle birine gösterin. Her yerden, ev yönlendiricisinin arkasından bile açılır ve açık port gerektirmez.')),
        s?.status === 'failed' && note('bad', tx(s.problem)),
        going && h('div', { class: 'between', style: 'flex-wrap:wrap' }, h('div', { class: 'row', style: 'flex:1 1 22rem;min-width:0' }, s.url ? [h('a', { href: s.url, target: '_blank', rel: 'noopener', class: 'break' }, s.url), btn('', () => copy(s.url), { icon: 'copy', kind: 's quiet icon', aria: t('Copy', 'Kopyala') })]
          : h('span', { class: 'muted' }, s.status === 'preparing' ? t('Fetching Cloudflare’s program. This happens only the first time.', 'Cloudflare’in programı alınıyor. Bu yalnızca ilk seferde olur.') : t('Waiting until Cloudflare switches the address on. That can take seconds, at busy times 20 minutes or more. It goes on by itself, also when you leave.', 'Cloudflare’in adresi açması bekleniyor. Bu birkaç saniye, yoğun zamanlarda 20 dakika ya da daha uzun sürebilir. Siz ayrılsanız da kendiliğinden devam eder.'))),
        h('div', { class: 'row' }, status(...({ open: ['ok', t('Works', 'Çalışıyor')], preparing: ['busy', t('Preparing', 'Hazırlanıyor')] }[s.status] || ['busy', t('Connecting', 'Bağlanıyor')])), end())),
        going && a.guarded && note('info', t('What you chose under “Who can open it” counts for this address too.', '“Kim açabilir” bölümünde seçtikleriniz bu adres için de geçerlidir.')),
        going && note('warn', t('Everybody who knows this address can open the app. It ends when you close it or when Gocker restarts, and the next one is different.', 'Bu adresi bilen herkes uygulamayı açabilir. Siz kapatınca ya da Gocker yeniden başlayınca biter, sonraki adres farklı olur.')),
        !going && h('div', { class: 'row' }, start(s ? t('Try again', 'Tekrar dene') : t('Get a temporary address', 'Geçici adres al')), !published && h('span', { class: 'small muted' }, t('Publish the app first.', 'Önce uygulamayı yayınlayın.'))),
        !going && h('p', { class: 'small muted' }, t('For trying things out, not for a real site: Cloudflare promises no uptime, allows 200 requests at the same time and does not pass on live event streams. If this machine does not have the program cloudflared, Gocker fetches it from GitHub (20 to 56 MB). ', 'Denemek içindir, gerçek bir site için değil: Cloudflare kesintisiz çalışma sözü vermez, aynı anda 200 isteğe izin verir ve canlı olay akışlarını iletmez. Bu makinede cloudflared programı yoksa Gocker onu GitHub’dan alır (20 ile 56 MB arası). '),
          around(t('Using it accepts the {0}.', 'Kullanarak {0} kabul etmiş olursunuz.'), h('a', { href: 'https://www.cloudflare.com/website-terms/', target: '_blank', rel: 'noopener' }, t('terms of Cloudflare', 'Cloudflare koşullarını')))));
      refocus();
    };
    // A name made from the machine's IP address by the public service sslip.io. It stays, unlike the temporary one.
    const fromIP = () => {
      // Visitors of an app on another server arrive there. Whoever may not see its address leaves the field empty.
      const own = !a.serverId || place && !place.direct ? proxy?.publicIps : place?.addrs, ip = own?.find((x) => /^[\d.]+$/.test(x)) || '', example = ip || '203.0.113.10';
      return card(t('Address from the IP address', 'IP adresinden adres'), form({ class: 'narrow', label: t('Create the address', 'Adresi oluştur'), onsubmit: async (v) => { const r = await post(`/apps/${id}/domains/ip`, { address: v.address }); toast(t('{0} is added', '{0} eklendi', r.item.host)); refresh(); } },
        h('p', { class: 'muted' }, t('The other way without a domain: the free service sslip.io turns an IP address into a name. {0} leads to {1}. This address stays, and visitors come straight to the machine.', 'Alan adı olmadan ikinci yol: ücretsiz sslip.io hizmeti bir IP adresini ada çevirir. {0}, {1} adresine götürür. Bu adres kalıcıdır ve ziyaretçiler doğrudan makineye gelir.', `${a.slug}.${example.replaceAll('.', '-')}.sslip.io`, example)),
        field('address', a.serverId ? t('IP address where visitors arrive', 'Ziyaretçilerin geldiği IP adresi') : t('IP address of this machine', 'Bu makinenin IP adresi'), { mono: true, value: ip, placeholder: '203.0.113.10', required: false, help: t('Needs ports 80 and 443 open to the internet. An address in your own network, such as 192.168.1.20, works too, but only there and without https.', '80 ve 443 portlarının internete açık olması gerekir. 192.168.1.20 gibi kendi ağınızdaki bir adres de olur, ama yalnızca orada ve https olmadan çalışır.') }),
        h('p', { class: 'small muted' }, t('For a real site use your own domain: this name changes when the machine gets another IP address, and it only works as long as sslip.io does.', 'Gerçek bir site için kendi alan adınızı kullanın: makinenin IP adresi değişirse bu ad da değişir ve yalnızca sslip.io çalıştığı sürece çalışır.'))));
    };
    const draw = () => {
      if (manage) drawQuick();
      const refocus = keepFocus(list), blocked = place?.direct ? [] : portProblems(proxy?.httpProblem, a.domains.some((d) => d.https && d.via !== 'tunnel') && proxy?.httpsProblem);
      fill(problems, blocked);
      problems.hidden = !blocked.length;
      fill(list, local, a.domains.map(row), away.map(awayRow));
      refocus();
    };
    // Every service of a compose app can have names of its own.
    let to = null, services = [];
    if (multi && manage) {
      const { items } = await get(`/apps/${id}/services`, { signal }).catch(() => ({ items: [] }));
      services = items;
      const port = field('port', t('Its port', 'Portu'), { type: 'number', min: 1, max: 65535, value: a.port || '', help: t('The port inside the container, in “8080:80” the second one.', 'Konteynerin içindeki port; “8080:80” yazımında ikincisi.') });
      const known = items.length > 0, choose = (name) => { port.querySelector('input').value = name === a.compose.service ? a.port || '' : items.find((p) => p.service === name)?.ports[0] || ''; };
      to = h('div', { class: 'cols' }, field('service', t('Leads to the service', 'Götürdüğü servis'), { value: a.compose.service || items[0]?.service || '', ...(known ? { options: items.map((p) => [p.service, p.service]), onchange: (e) => choose(e.target.value) } : { mono: true }) }), port);
      if (known && !a.compose.service) choose(items[0].service);
    }
    // A name under a domain whose account is connected needs no visit to the domain provider.
    async function adding() {
      const { zones, recordIps } = names, reachable = recordIps?.length > 0;
      const ip = !a.serverId && proxy?.publicIps?.find((x) => /^[\d.]+$/.test(x));
      const byHand = ip ? t('First open the website where you bought the domain and find its DNS settings. Add a record of type A: the name is your domain, the value is {0}, the address of this machine. Then type the domain here.', 'Önce alan adını aldığınız sitede DNS ayarlarını açın. A türünde bir kayıt ekleyin: ad alanına alan adınızı, değer alanına bu makinenin adresini yazın: {0}. Sonra alan adını buraya yazın.', ip) : far ? t('First open the website where you bought the domain and find its DNS settings. Add a record of type A: the name is your domain, the value is the address of the server {0} ({1}). Then type the domain here.', 'Önce alan adını aldığınız sitede DNS ayarlarını açın. A türünde bir kayıt ekleyin: ad alanına alan adınızı, değer alanına {0} sunucusunun adresini yazın ({1}). Sonra alan adını buraya yazın.', a.serverName, far) : t('First open the website where you bought the domain and find its DNS settings. Add a record of type A: the name is your domain, the value is the public IP address of this machine (numbers like 203.0.113.10, your server provider shows them). Then type the domain here.', 'Önce alan adını aldığınız sitede DNS ayarlarını açın. A türünde bir kayıt ekleyin: ad alanına alan adınızı, değer alanına bu makinenin dış IP adresini yazın (203.0.113.10 gibi sayılar, sunucu sağlayıcınız gösterir). Sonra alan adını buraya yazın.');
      const own = check('https', t('Secure connection (https)', 'Güvenli bağlantı (https)'), true, [t('Free certificate, renewed by itself. Needs ports 80 and 443 open to the internet. ', 'Ücretsiz sertifika, kendiliğinden yenilenir. 80 ve 443 portlarının internete açık olması gerekir. '), certTerms()]);
      const host = field('host', t('Domain', 'Alan adı'), { mono: true, placeholder: zones.length ? 'blog.' + zones[0] : 'blog.example.com', help: zones.length ? ' ' : byHand, oninput: () => show() }), text = host.querySelector('.help');
      const via = ways(names, 'record', { disabled: !reachable, text: reachable ? t('Gocker creates the DNS record: {0}.', 'DNS kaydını Gocker oluşturur: {0}.', recordIps.join(', ')) : t('Not possible: this machine has no public address of its own.', 'Olmaz: bu makinenin kendine ait bir dış adresi yok.') }, () => show());
      const strip = check('strip', t('Leave the path out for the app', 'Yolu uygulamaya gösterme'), false, t('Then the app gets /users when somebody opens /api/users. Leave this off when the app itself knows its path.', 'O zaman biri /api/users adresini açınca uygulama /users görür. Uygulama yolunu kendisi biliyorsa kapalı bırakın.'));
      const show = () => {
        const [name, ...path] = host.querySelector('input').value.trim().toLowerCase().replace(/^https?:\/\//, '').split('/'), part = path.join('') !== '';
        strip.hidden = !part;
        own.hidden = part;
        if (part) { if (via) via.box.hidden = via.box.disabled = true; text.textContent = t('Only this path will lead here. The name itself has to belong to an app already; its certificate and DNS record count for the path too. A password does not: who can open the path is what you choose here, for this app.', 'Yalnızca bu yol buraya götürür. Adın kendisi zaten bir uygulamanın olmalı; sertifikası ve DNS kaydı yol için de geçerlidir. Parolası geçerli değildir: yolu kimin açabileceğini burada, bu uygulama için seçersiniz.'); return; }
        if (!via) { text.textContent = byHand; return; }
        const way = via.under(name);
        own.hidden = way === 'tunnel';
        text.textContent = way ? '' : !name ? t('Under one of your connected domains ({0}) Gocker does the rest by itself.', 'Bağlı alan adlarınızdan birinin altında ({0}) gerisini Gocker kendisi yapar.', zones.slice(0, 5).join(', ') + (zones.length > 5 ? ', …' : '')) : byHand;
      };
      show();
      return form({ class: 'narrow', label: t('Add', 'Ekle'), onsubmit: async (v) => { if (await lead((replace) => post(`/apps/${id}/domains`, { host: v.host.trim(), https: v.https, strip: v.strip, ...(v.via && { via: v.via, replace }), ...(to && { service: v.service, port: v.port }) }))) refresh(); } }, host, h('p', { class: 'small muted' }, t('With a star, such as *.example.com, the app answers under every name of that kind, for example one per customer. A name that another app has stays with that app.', '*.example.com gibi yıldızlı bir adla uygulama o türden her adda yanıt verir, örneğin müşteri başına bir ad. Başka bir uygulamanın adı onda kalır.'), ' ', t('With a path, such as shop.example.com/api, a part of a name leads to this app.', 'shop.example.com/api gibi bir yolla adın bir bölümü bu uygulamaya götürür.')), via?.box, own, strip, to);
    }
    const reload = async () => { const [x, p] = await Promise.all([get('/apps/' + id, { signal }), askProxy()]); Object.assign(a, x.item); proxy = p; draw(); };
    update = () => reload().catch(() => {}); // the next change tries again
    draw();
    return h('div', { class: 'stack-l' }, problems, h('section', { class: 'card flush' }, list), ...(manage ? await Promise.all([guardCard(id, signal, (on) => { a.guarded = on; draw(); }), noticeCard(id, signal, (on) => { a.paused = on; })]) : []), manage && a.web && card(t('Temporary address', 'Geçici adres'), quick), manage && a.web && fromIP(), manage && card(t('Add your domain', 'Alan adınızı ekleyin'), await adding()), await portsCard(a, services, manage, signal, refresh).catch(() => null));
  }

  // byLoad says why as many copies run as do, when that follows their load.
  function byLoad() {
    const l = a.load, used = [
      l.cpu >= 0 && (a.cpuMilli ? t('{0} of the processor limit', 'işlemci sınırının {0} kadarı', percent(l.cpu)) : t('{0} of a processor core each', 'her biri bir işlemci çekirdeğinin {0} kadarı', percent(l.cpu))),
      l.memory >= 0 && t('{0} of the memory limit', 'bellek sınırının {0} kadarı', percent(l.memory))].filter(Boolean);
    return h('div', { class: 'small muted' }, h('div', null, t('Between {0} and {1}, as the load needs.', 'Yüke göre {0} ile {1} arasında.', a.copies, a.copiesMax), ' ', tx(l.state)),
      running && used.length > 0 && h('div', null, t('In use: {0}', 'Kullanılan: {0}', used.join(', '))), l.changed > 0 && h('div', null, tx(l.why), ' ', ago(l.changed)));
  }

  function shareWork() {
    return t('The app must be able to share its work, as programs that take tasks from a queue do. Otherwise every copy does the same work again.', 'Uygulama işini paylaşabilmelidir; kuyruktan görev alan programlar bunu yapar. Yoksa her kopya aynı işi yeniden yapar.');
  }

  // Several machines at once are for apps that keep nothing on any of them.
  async function machinesCard() {
    if (!can('apps.create') || kin || multi || a.preview.of || database) return null;
    const all = (await get('/places', { signal }).catch(() => ({ items: [] }))).items;
    const places = [{ id: 'panel', name: t("The panel's machine", 'Panelin makinesi'), ready: true }, ...all].filter((p) => p.id !== (a.serverId || 'panel'));
    if (!all.length || (data.volumes.length && !spread)) return null;
    const home = a.serverId ? a.serverName : t("the panel's machine", 'panelin makinesi');
    return card(t('Run on several machines', 'Birkaç makinede çalıştır'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, a.web ? t('Visitors are shared among the machines, and when one does not answer the others go on. Only for apps that keep their data elsewhere, such as in a database.', 'Ziyaretçiler makineler arasında paylaşılır, biri yanıt vermezse ötekiler devam eder. Yalnızca verisini başka yerde, örneğin bir veritabanında tutan uygulamalar için.') : shareWork()), form({ label: t('Save', 'Kaydet'), onsubmit: async (v) => {
      await patch(`/apps/${id}`, { alsoOn: places.filter((p) => v['on-' + p.id]).map((p) => p.id) });
      toast(t('Saved', 'Kaydedildi'));
      refresh();
    } }, h('p', null, t('It runs on {0}. Also on:', 'Çalıştığı yer: {0}. Ayrıca:', home)),
    places.map((p) => check('on-' + p.id, p.name, a.alsoOn.includes(p.id), !p.ready && t('Not ready at the moment', 'Şu anda hazır değil'))),
    a.web && note('info', t('Everybody comes in through the machine of this panel, and so does the way to a database on another machine. So that one has to stay on.', 'Herkes bu panelin makinesinden geçer, başka makinedeki bir veritabanına giden yol da. Bu yüzden o makine açık kalmalıdır.'), a.serverId && a.domains?.length > 0 && ' ' + t('The DNS records of its domains have to show the address of that machine.', 'Alan adlarının DNS kaydı o makinenin adresini göstermelidir.'))));
  }

  // Another machine is offered when there is one and this person may put apps there.
  async function movingCard() {
    if (!can('apps.create') || !published || kin) return null;
    const places = (await get('/places', { signal }).catch(() => ({ items: [] }))).items.filter((p) => p.id !== a.serverId);
    if (a.serverId) places.unshift({ id: '', name: t("The panel's machine", 'Panelin makinesi'), ready: true });
    if (!places.length) return null;
    const kept = multi || data.volumes.length > 0;
    return card(t('Move to another machine', 'Başka makineye taşı'), form({ class: 'narrow', label: t('Move', 'Taşı'), onsubmit: async (v) => {
      const to = places.find((p) => p.id === v.serverId);
      if (!await confirm(t('Move {0} to {1}?', '{0} şuraya taşınsın mı: {1}?', a.name, to.name), kept ? t('The app is stopped while its data is copied and compared, so it is away for that time. If anything goes wrong it starts again where it is now.', 'Verileri kopyalanıp karşılaştırılırken uygulama durur, o süre boyunca açılmaz. Bir şey ters giderse şu an çalıştığı yerde yeniden başlar.') : t('It starts there first and only then stops here, so visitors notice nothing.', 'Önce orada başlar, ancak ondan sonra burada durur; ziyaretçiler bir şey fark etmez.'), t('Move', 'Taşı'))) return;
      const r = await post(`/apps/${id}/move`, { serverId: v.serverId });
      go(`/apps/${id}/versions/${r.deployment.id}`);
    } }, field('serverId', t('Where to', 'Nereye'), { options: places.map((p) => [p.id, p.ready ? p.name : t('{0} (not ready)', '{0} (hazır değil)', p.name)]) }),
    a.domains?.length > 0 && note('info', t('Afterwards the DNS record of its domains has to show the address of the new machine.', 'Taşıdıktan sonra alan adlarının DNS kaydı yeni makinenin adresini göstermelidir.'))));
  }
  async function leftCard() {
    const { items } = await get(`/apps/${id}/left`, { signal }).catch(() => ({ items: [] }));
    if (!items.length) return null;
    return card(t('Old data on other machines', 'Eski makinede kalan veriler'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('Kept from before the move, in case you need it. Delete it once everything works.', 'Taşımadan önceki veriler, gerekir diye saklandı. Her şey çalışıyorsa silebilirsiniz.')),
      h('div', { class: 'list' }, items.map((l) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, tx(l.name)), h('div', { class: 'small muted' }, ago(l.at))), btn(t('Delete', 'Sil'), async () => {
        if (!await confirm(t('Delete the old data on {0}?', '{0} üzerindeki eski veriler silinsin mi?', tx(l.name)), t('This cannot be undone. The app and its current data are not touched.', 'Bu geri alınamaz. Uygulamaya ve şu anki verilerine dokunulmaz.'), t('Delete', 'Sil'), { danger: true })) return;
        await del(`/apps/${id}/left?server=${encodeURIComponent(l.serverId)}`); toast(t('Deleted', 'Silindi')); refresh();
      }, { kind: 's danger' })))));
  }

  // The compose file of an app that has no repository.
  async function fileCard(msg) {
    if (a.source !== 'compose') return null;
    const { text } = await get(`/apps/${id}/compose`, { signal }).catch((e) => ({ text: null, e }));
    const area = field('text', 'compose.yaml', { rows: 18, mono: true, value: text || '', disabled: locked || text === null });
    return card(t('Compose file', 'Compose dosyası'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, kin ? t('Gocker uses this copy. The file in the folder {0} is not changed.', 'Gocker bu kopyayı kullanır. {0} klasöründeki dosya değişmez.', a.compose.folder) : t('What runs, and which folders are kept. Stored encrypted.', 'Neyin çalışacağı ve hangi klasörlerin saklanacağı burada yazar. Şifreli saklanır.')),
      locked || text === null ? h('div', { class: 'stack' }, area, locked && lockedNote()) : form({ names: { composeText: 'text' }, onsubmit: async (v) => { const r = await put(`/apps/${id}/compose`, { text: v.text }); toast(t('Saved', 'Kaydedildi')); if (r.needsDeploy) needsPublish(msg); } }, area));
  }

  async function settings() {
    const msg = h('div'), git = a.source === 'git', code = git || a.source === 'upload', proc = a.driver === 'process';
    const vols = h('textarea', { class: 'input mono', rows: 3, name: 'vols', disabled: locked || a.fromFile.includes('volumes'), 'aria-label': t('Storage folders', 'Depolama klasörleri'), placeholder: proc ? 'data' : 'data:/app/data', value: data.volumes.map((v) => (proc ? v.name : `${v.name}:${v.path}`)).join('\n'), oninput: () => tell() });
    const folders = () => foldersFrom(vols.value, proc, data.volumes);
    const where = h('div', { class: 'small muted stack-s', style: 'margin-top:.6rem' });
    const tell = () => { if (proc) fill(where, folders().map((v) => h('div', { class: 'break' }, v.name, ' → ', h('code', null, folderVariable(v.name))))); };
    tell();
    const fixed = locked || a.fromFile.includes('volumes');
    const configs = manage && !multi && await configCard(id, { proc, locked, lockedNote, saved: (need) => need && needsPublish(msg) }, signal);
    const rules = manage && await releaseCard(id, signal), previews = manage && git && !kin && !a.preview.of && await previewsCard(a, signal), projects = await allProjects(signal);
    const [moving, old, file, machines, parts] = manage && !proc ? await Promise.all([movingCard(), leftCard(), fileCard(msg), machinesCard(), multi ? get(`/apps/${id}/services`, { signal }).then((r) => r.items).catch(() => []) : null]) : [];
    return h('div', { class: 'stack-l' }, msg,
      h('section', { class: 'card' }, keepFromFile(a, form({ class: 'narrow', onsubmit: async (v) => { const r = await patch('/apps/' + id, { ...(multi ? several(v) : v), tags: v.tags.split(','), watch: v.watch?.split(','), sleepAfter: v.sleepAfter && +v.sleepAfter }); toast(t('Saved', 'Kaydedildi')); const web = a.web; Object.assign(a, r.item); if (a.web !== web) bar.replaceWith(bar = strip()); if (r.needsDeploy) needsPublish(msg); } },
        h('div', { class: 'cols' }, field('name', t('Name', 'Ad'), { value: a.name, maxlength: 60 }), field('tags', t('Tags', 'Etiketler'), { value: a.tags.join(', '), placeholder: t('shop, client A', 'mağaza, müşteri A'), help: t('For finding apps in the list. Separate them with commas.', 'Uygulamaları listede bulmak için. Virgülle ayırın.') })),
        !locked && environmentField(projects, a.environmentId),
        git ? h('div', { class: 'cols' }, field('branch', t('Branch', 'Dal'), { value: a.branch, mono: true, disabled: locked }), field('rootDir', t('Folder', 'Klasör'), { value: a.rootDir, mono: true, disabled: locked, placeholder: t('top of the repository', 'deponun en üstü') })) : code ? field('rootDir', t('Folder', 'Klasör'), { value: a.rootDir, mono: true, disabled: locked, placeholder: t('top of the folder you send', 'gönderdiğiniz klasörün en üstü') }) : !multi && field('image', t('Image', 'İmaj'), { value: a.image, mono: true, help: a.source === 'image' && publicOnly() }),
        git && field('tagPattern', t('Only new Git tags', 'Yalnızca yeni Git etiketleri'), { value: a.tagPattern, mono: true, disabled: locked, placeholder: 'v*', help: t('Leave it empty and everything new on the branch counts. With v*, only a new tag such as v1.4.0 is a new version, and the one with the highest number wins.', 'Boş bırakırsanız daldaki her yenilik sayılır. v* yazarsanız yalnızca v1.4.0 gibi yeni bir etiket yeni sürüm olur ve en yüksek numaralı etiket geçerlidir.') }),
        git && check('autoDeploy', t('Publish new code by itself', 'Yeni kodu kendiliğinden yayınla'), a.autoDeploy),
        a.news && check('autoDeploy', t('Publish newer images by itself', 'Yeni imajları kendiliğinden yayınla'), a.autoDeploy, t('Once a night Gocker asks the registry. An app that stores data is backed up first, and when the new version does not work, the old one stays. A name such as “latest” can also bring a new main version.', 'Gocker her gece depoya sorar. Veri saklayan bir uygulama önce yedeklenir; yeni sürüm çalışmazsa eskisi yerinde kalır. “latest” gibi bir ad yeni bir ana sürüm de getirebilir.')),
        git && field('watch', t('Folders this app is built from', 'Uygulamanın hazırlandığı klasörler'), { value: a.watch.join(', '), mono: true, disabled: locked, placeholder: 'packages/shared', help: t('For a repository with several apps: new code is published by itself only when something changed in these folders, in the folder of the app or in a file at the top. Separate them with commas. Empty: Gocker decides by what the build can see.', 'Birden fazla uygulaması olan depolar için: yeni kod, yalnızca bu klasörlerde, uygulamanın kendi klasöründe ya da en üstteki bir dosyada bir şey değiştiyse kendiliğinden yayınlanır. Virgülle ayırın. Boşsa Gocker, hazırlama sırasında görülebilen dosyalara göre karar verir.') }),
        multi && code && field('composeFile', t('Compose file', 'Compose dosyası'), { value: a.compose.file, mono: true, disabled: locked, placeholder: 'compose.yaml', help: t('Only when it has another name, such as docker-compose.prod.yml.', 'Yalnızca adı farklıysa, örneğin docker-compose.prod.yml.') }),
        code && !proc && !multi && h('div', { class: 'cols' }, field('buildMethod', t('How it is built', 'Nasıl hazırlansın'), { value: a.buildMethod, options: [['auto', t('Gocker decides', 'Gocker karar versin')], ['dockerfile', t('With my Dockerfile', "Benim Dockerfile'ımla")]] }), field('dockerfile', 'Dockerfile', { value: a.dockerfile, mono: true })),
        code && !multi && field('buildCmd', t('Build command', 'Hazırlama komutu'), { value: a.buildCmd, mono: true, disabled: locked }), !multi && field('runCmd', t('Start command', 'Başlatma komutu'), { value: a.runCmd, mono: true, disabled: locked, help: t('Empty = the usual one.', 'Boş = olağan komut.') }),
        !multi && field('beforeCmd', t('Command before a new version', 'Yeni sürümden önceki komut'), { mono: true, value: a.beforeCmd, disabled: locked, help: t('Optional. Runs once inside each new version before visitors get it, for example to update the database. If it fails, the version that is online stays. That one keeps running meanwhile, so it must cope with the changes.', 'İsteğe bağlı. Her yeni sürümün içinde, ziyaretçiler onu görmeden önce bir kez çalışır; örneğin veritabanını günceller. Hata verirse yayındaki sürüm yerinde kalır. O sürüm bu sırada çalışmayı sürdürür, bu yüzden yapılan değişikliklerle de çalışabilmelidir.') }),
        !multi && check('web', t('It is a web page or API', 'Bu bir web sayfası ya da API'), a.web, t('Gives it an address people can open.', 'İnsanların açabileceği bir adres verir.')),
        a.web && check('noIndex', t('Keep it out of search engines', 'Arama motorlarından uzak tut'), a.noIndex, t('Asks Google and others not to list its pages. It is no lock: everybody with the address can still open it.', 'Google ve diğerlerinden sayfaları listelememesini ister. Bu bir kilit değildir: adresi bilen herkes yine açabilir.')),
        (a.web && !a.compose.trusted || a.sleepAfter > 0) && sleepField(),
        multi && serviceFields(parts, a.compose.service, a.port),
        h('div', { class: 'cols' }, !multi && field('port', t('Port', 'Port'), { type: 'number', min: 0, max: 65535, value: a.port || '', help: noPort() }), field('healthPath', t('Health page', 'Sağlık sayfası'), { value: a.healthPath, mono: true, help: t('Leave it empty if unsure. A page inside your app, such as /healthz, that Gocker opens to see that a new version works.', 'Emin değilseniz boş bırakın. Yeni sürümün çalıştığını anlamak için Gocker’ın açtığı, uygulamanızın içindeki bir sayfa; örneğin /healthz.') })),
        multi && !kin && can('host.run') && trustBox(a.compose.trusted, git),
        !proc && !multi && h('div', { class: 'cols' }, field('memoryMb', t('Memory limit (MB)', 'Bellek sınırı (MB)'), { type: 'number', min: 0, value: a.memoryMb, help: t('0 = no limit', '0 = sınırsız') }), field('cpuMilli', t('Processor limit', 'İşlemci sınırı'), { type: 'number', min: 0, step: 100, value: a.cpuMilli, help: t('1000 = one core, 0 = no limit', '1000 = bir çekirdek, 0 = sınırsız') })),
        !multi && !database && (data.volumes.length === 0 || a.copies > 1 || a.copiesMax > 0) && h('div', { class: spread ? '' : 'cols' }, field('copies', spread ? t('How many copies run on each machine', 'Her makinede kaç kopya çalışsın') : t('How many copies run', 'Kaç kopya çalışsın'), { type: 'number', min: 1, max: 10, value: a.copies, help: a.web ? t('Several copies share the visitors and answer for each other when one fails. Only for apps that keep their data elsewhere, such as in a database. Limits count for each copy.', 'Birkaç kopya ziyaretçileri paylaşır, biri kapanırsa diğerleri yanıt verir. Yalnızca verisini başka yerde, örneğin bir veritabanında tutan uygulamalar için. Sınırlar her kopya için ayrı geçerlidir.') : [shareWork(), ' ', t('Limits count for each copy.', 'Sınırlar her kopya için ayrı geçerlidir.')] }), (!spread || a.copiesMax > 0) && field('copiesMax', t('Up to, when they are busy', 'Yoğunken en çok'), { type: 'number', min: 0, max: 10, value: a.copiesMax, help: t('0 = always the same number. Otherwise Gocker adds a copy when they use more than 75% of their processor or memory limit for 2 to 3 minutes, and takes one away after 10 quiet minutes. Without a processor limit, one core counts for each copy.', '0 = hep aynı sayı. Yoksa Gocker, işlemci ya da bellek sınırlarının %75’inden fazlasını 2-3 dakika boyunca kullanırlarsa bir kopya ekler, 10 sakin dakikadan sonra bir kopya kaldırır. İşlemci sınırı yoksa her kopya için bir çekirdek esas alınır.') }))))),
      file,
      !multi && card(t('Storage that stays', 'Kalıcı depolama'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, proc ? t('One name per line. Gocker makes the folder, and the app reads its place from the variable shown below.', 'Her satıra bir ad. Klasörü Gocker oluşturur, uygulama yerini aşağıda gösterilen değişkenden okur.') : t('Everything else an app writes is gone with the next version. One folder per line, such as data:/app/data.', 'Uygulamanın başka yere yazdığı her şey bir sonraki sürümde silinir. Her satıra bir klasör, örneğin data:/app/data.')), fixed ? h('div', { class: 'stack' }, h('div', null, vols, where), locked ? lockedNote() : fromFile()) : form({ onsubmit: async () => { const r = await put(`/apps/${id}/volumes`, { items: folders() }); toast(t('Saved', 'Kaydedildi')); if (r.needsDeploy) needsPublish(msg); } }, h('div', null, vols, where)),
        !database && data.bring.length > 0 && running && h('details', { style: 'margin-top:1rem' }, h('summary', null, t('Put existing files into them', 'Var olan dosyaları içlerine koyun')), bringing())),
      manage && foldersCard(a, data.folders, (need) => need && needsPublish(msg)),
      manage && code && !multi && appFileCard(a), configs, rules, previews, manage && !locked && !kin && !a.preview.of && can('apps.create') && copyCard(a, projects), manage && !kin && !a.preview.of && can('settings.manage') && ['image', 'template', 'compose'].includes(a.source) && saveCard(a), machines, moving, old,
      card(t('Delete this app', 'Bu uygulamayı sil'), h('div', { class: 'between' }, h('p', { class: 'muted' }, kin ? t('Gocker forgets it. Its containers and data stay as they are.', 'Gocker onu unutur. Konteynerleri ve verileri olduğu gibi kalır.') : t('Stops it and removes its versions and addresses.', 'Durdurur, sürümlerini ve adreslerini kaldırır.')), btn(t('Delete', 'Sil'), remove, { kind: 'danger', icon: 'trash' }))));
  }

  async function remove() {
    const r = await confirm(t('Delete {0}?', '{0} silinsin mi?', a.name), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true, check: !kin && (multi || data.volumes.length > 0) && t('Also delete its stored data', 'Saklanan verilerini de sil'), checkHelp: t('Without this the data stays on the disk. The owner finds it again under Resources.', 'İşaretlemezseniz veriler diskte kalır. Sahip onları Kaynaklar sayfasında yeniden bulur.') });
    if (!r) return;
    const url = `/apps/${id}?data=${r.extra ? 1 : 0}`;
    let later = [];
    try {
      ({ later } = await del(url));
    } catch (e) {
      if (e.code !== 'driver_unavailable' || !a.serverId) throw e;
      const sure = await confirm(t('The server does not answer', 'Sunucu yanıt vermiyor'), [e.message, h('br'), h('br'), t('Is this server gone for good? Then Gocker can forget {0}. What is stored on that server cannot be reached any more.', 'Bu sunucu artık hiç yok mu? O zaman Gocker {0} uygulamasını unutabilir. O sunucuda saklananlara artık ulaşılamaz.', a.name), ' ', !kin && t('Should the server come back after all, what is left of the app is removed there.', 'Sunucu yine de geri gelirse uygulamadan kalanlar oradan kaldırılır.')], t('The server is gone, forget the app', 'Sunucu artık yok, uygulamayı unut'), { danger: true });
      if (!sure) return;
      ({ later } = await del(url + '&force=1'));
    }
    toast(later.length ? t('Deleted. What is left on {0} goes as soon as that machine answers again.', 'Silindi. {0} üzerinde kalanlar, o makine yeniden yanıt verince silinecek.', later.map(tx).join(', ')) : t('Deleted', 'Silindi'));
    go('/apps');
  }

  // several puts the answers about a compose app where the server expects them.
  // sleepField offers a few times, and the one that was set in another way.
  function sleepField() {
    const times = [[0, t('Never', 'Asla')], ...[5, 15, 30, 60, 180, 720, 1440, 4320, 10080, a.sleepAfter].filter((m, i, all) => m && all.indexOf(m) === i).sort((x, y) => x - y).map((m) => [m, m === 60 ? t('After an hour without a visitor', 'Bir saat ziyaretçi gelmezse') : m === 1440 ? t('After a day without a visitor', 'Bir gün ziyaretçi gelmezse') : m % 1440 === 0 ? t('After {0} days without a visitor', '{0} gün ziyaretçi gelmezse', m / 1440) : m % 60 === 0 ? t('After {0} hours without a visitor', '{0} saat ziyaretçi gelmezse', m / 60) : t('After {0} minutes without a visitor', '{0} dakika ziyaretçi gelmezse', m)])];
    return [field('sleepAfter', t('Let it sleep when nobody visits', 'Kimse gelmeyince uyusun'), { value: a.sleepAfter, options: times, help: t('An app that sleeps needs no memory. The next visitor wakes it and waits a few seconds; search engines and bots count as visitors too. Only visitors through its address wake it, not other apps that reach it directly inside the private network. While it sleeps, nothing in it works in the background.', 'Uyuyan bir uygulama bellek kullanmaz. Gelen ilk ziyaretçi onu uyandırır ve birkaç saniye bekler; arama motorları ve botlar da ziyaretçi sayılır. Onu yalnızca adresinden gelen ziyaretçiler uyandırır, özel ağın içinden doğrudan ulaşan diğer uygulamalar uyandırmaz. Uyurken içinde arka planda hiçbir şey çalışmaz.') }),
      tx(a.sleepNote) && note('warn', t('It stays awake for now.', 'Şimdilik uyanık kalıyor.'), ' ', tx(a.sleepNote))];
  }

  function several({ composeFile: file, composeService: service, trusted, ...v }) {
    return { ...v, port: service ? v.port : 0, web: !!service, compose: { file, service, trusted } };
  }
}
