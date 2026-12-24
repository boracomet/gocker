// Moving the panel to another computer: the card in the settings, and what arrived here from another one.
import { get, post, del, ensureConfirmed } from '../api.js';
import { t, bytes, dateTime, around } from '../i18n.js';
import { h, fill, btn, card, note, form, field, dialog, confirm, status, toast } from '../ui.js';

const samePasswords = (v) => { if (v.passphrase !== v.again) throw Object.assign(new Error(t('The two passwords are not the same.', 'İki parola aynı değil.')), { field: 'again' }); };

// moveCard gives two parts: what arrived here lately, and the card for leaving. They draw themselves again while
// something is going on. first is what GET /backups/move said.
export function moveCard(first, signal) {
  const box = card(t('Move the panel to another computer', 'Paneli başka bir bilgisayara taşı')), body = h('div', { class: 'stack' }), came = h('div', { style: 'display:contents' });
  let timer, last = '';
  signal.addEventListener('abort', () => clearTimeout(timer));
  const look = (ms) => { clearTimeout(timer); timer = setTimeout(async () => { try { draw(await get('/backups/move', { signal, quiet: true })); } catch (e) { if (e.name !== 'AbortError') look(3000); } }, ms); };
  const names = (list) => list.length > 5 ? t('{0} and {1} more', '{0} ve {1} tane daha', list.slice(0, 5).join(', '), list.length - 5) : list.join(', ');

  const prepare = (m) => dialog(t('Prepare the move', 'Taşımayı hazırla'), (close) => form({ label: t('Prepare', 'Hazırla'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { samePasswords(v); await post('/backups/move', { passphrase: v.passphrase }); close(); look(0); } },
    m.apps.length > 0 && note('warn', t('The apps on this computer stop now and start again on the new one, so that nothing gets lost in between: {0}.', 'Arada hiçbir şey kaybolmasın diye bu bilgisayardaki uygulamalar şimdi durur ve yeni bilgisayarda yeniden başlar: {0}.', names(m.apps))),
    field('passphrase', t('A password for the file', 'Dosya için bir parola'), { type: 'password', autocomplete: 'new-password', help: t('At least 12 characters. You type it once more on the new computer. The file holds everything, also your keys.', 'En az 12 karakter. Yeni bilgisayarda bir kez daha yazarsınız. Dosyada anahtarlarınız dahil her şey bulunur.') }),
    field('again', t('Password again', 'Parola tekrar'), { type: 'password', autocomplete: 'new-password' })));

  const giveUp = async () => { if (await confirm(t('Call off the move?', 'Taşımadan vazgeçilsin mi?'), t('The file is deleted and the apps on this computer start again.', 'Dosya silinir ve bu bilgisayardaki uygulamalar yeniden başlar.'), t('Call it off', 'Vazgeç'))) { await del('/backups/move'); look(300); } };
  const load = async () => { if (await ensureConfirmed()) h('a', { href: '/api/v1/backups/move/file', download: true }).click(); };
  const rest = async () => {
    if (!await confirm(t('Put this panel to rest?', 'Bu panel dinlenmeye alınsın mı?'), t('Do this once the file is complete on your disk. This panel then looks after nothing any more, and its file is gone from here. If the move does not work out, the command gocker wake on this computer brings it back.', 'Bunu dosya diskinize tamamen indikten sonra yapın. Bu panel artık hiçbir şeye bakmaz ve dosya buradan silinir. Taşıma olmazsa bu bilgisayarda gocker wake komutu paneli geri getirir.'), t('Put it to rest', 'Dinlenmeye al'))) return;
    await post('/backups/move/rest');
    clearTimeout(timer);
    fill(body, note('ok', h('strong', null, t('This panel rests now.', 'Bu panel artık dinleniyor.')), h('p', null, t('Go on at the new computer: install Gocker there, open its first page and choose “I am moving from another computer”.', 'Yeni bilgisayarda devam edin: Gocker’ı oraya kurun, ilk sayfasını açın ve “Başka bir bilgisayardan taşınıyorum” seçeneğini seçin.'))));
  };

  const doing = { stop: (m) => t('Stopping {0} ({1} of {2})…', '{0} durduruluyor ({1} / {2})…', m.app, m.part, m.of), data: (m) => t('Copying the data of {0} ({1} of {2})…', '{0} verileri kopyalanıyor ({1} / {2})…', m.app, m.part, m.of), pack: () => t('Putting everything into one file…', 'Her şey tek bir dosyada toplanıyor…') };
  function draw(m) {
    const now = JSON.stringify(m);
    if (now !== last) {
      last = now;
      fill(came, m.arrival && arrivalCard(m.arrival, look));
      if (m.step === 'ready') fill(body,
        note('info', t('The file is ready. Until the new panel runs, the apps of this computer stand still.', 'Dosya hazır. Yeni panel çalışana kadar bu bilgisayardaki uygulamalar duruyor.')),
        h('ol', { class: 'steps' },
          step(t('Download the file', 'Dosyayı indirin'), h('div', { class: 'row' }, btn(t('Download ({0})', 'İndir ({0})', bytes(m.size)), load, { kind: 'primary' }))),
          step(t('Put this panel to rest', 'Bu paneli dinlenmeye alın'), h('p', { class: 'muted' }, t('Two panels must not look after the same servers.', 'Aynı sunuculara iki panel birden bakmamalı.')), h('div', { class: 'row' }, btn(t('Put it to rest', 'Dinlenmeye al'), rest))),
          step(t('Go on at the new computer', 'Yeni bilgisayarda devam edin'), h('p', { class: 'muted' }, t('Install Gocker there and open its first page. Choose “I am moving from another computer”, then the file.', 'Gocker’ı oraya kurup ilk sayfasını açın. “Başka bir bilgisayardan taşınıyorum” seçeneğini, sonra dosyayı seçin.')))),
        h('div', { class: 'row' }, btn(t('Call off the move', 'Taşımadan vazgeç'), giveUp, { kind: 'quiet' })));
      else if (m.step) fill(body, h('p', { role: 'status' }, status('busy', doing[m.step](m))), h('div', { class: 'row' }, btn(t('Call off the move', 'Taşımadan vazgeç'), giveUp, { kind: 'quiet' })));
      else fill(body,
        m.problem && note('bad', h('strong', null, t('The move could not be prepared.', 'Taşıma hazırlanamadı.')), h('p', null, m.problem)),
        h('p', { class: 'muted' }, t('From your own computer to a server, back again, or between two servers; the system may be another one. People, settings, apps and their data go along in one encrypted file.', 'Kendi bilgisayarınızdan bir sunucuya, geri ya da iki sunucu arasında; işletim sistemi farklı olabilir. Kişiler, ayarlar, uygulamalar ve verileri şifreli tek bir dosyada gider.')),
        m.far > 0 && h('p', { class: 'muted' }, t('{0} apps on other servers keep running all the time; the new panel finds them there.', 'Diğer sunuculardaki {0} uygulama bu sırada hep çalışır; yeni panel onları orada bulur.', m.far)),
        m.stay.length > 0 && note('warn', t('These were running before Gocker and stay on this computer: {0}.', 'Bunlar Gocker’dan önce de çalışıyordu ve bu bilgisayarda kalır: {0}.', names(m.stay))),
        h('div', { class: 'row' }, btn(t('Prepare the move', 'Taşımayı hazırla'), () => prepare(m))));
    }
    if (m.step && m.step !== 'ready' || m.arrival && !m.arrival.done) look(800);
    else if (m.step) look(5000);
  }
  draw(first);
  box.append(body);
  return [came, box];
}

const step = (title, ...rest) => h('li', null, h('div', { class: 'stack-s' }, h('h3', null, title), rest));

// arrivalCard tells which apps run here already after a move.
function arrivalCard(a, look) {
  const st = { waiting: ['', t('Waiting', 'Sırada')], data: ['busy', t('Its data goes in', 'Verileri yerleştiriliyor')], start: ['busy', t('Being published', 'Yayına alınıyor')], failed: ['bad', t('Not yet', 'Henüz olmadı')] };
  const failed = a.apps.some((v) => v.state === 'failed');
  const wall = a.wall && note('warn', around(t('The firewall for ports is off here, because its rules were made for the other machine. Look through them and turn it on: {0}', 'Port kuralları burada kapalı, çünkü öteki makine için yazılmıştı. Gözden geçirip açın: {0}'), h('a', { href: '#/firewall/ports' }, t('Firewall', 'Güvenlik duvarı'))));
  if (a.standby) return card(a.from ? t('Took over from {0}', '{0} makinesinden devralındı', a.from) : t('Took over from another machine', 'Başka bir makineden devralındı'), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('That machine is in the list of servers now. When it comes back, its apps are looked after from here with all their data, and the panel there rests.', 'O makine artık sunucular listesinde. Geri geldiğinde uygulamalarına tüm verileriyle buradan bakılır, oradaki panel de dinlenir.'), ' ', t('State of the settings: {0}.', 'Ayarların tarihi: {0}.', dateTime(a.at))),
    h('p', { class: 'muted' }, t('Names whose DNS you look after yourself have to lead to this machine now, unless their app runs only on another server.', 'DNS kaydını kendiniz yönettiğiniz adlar, uygulaması yalnızca başka bir sunucuda çalışmıyorsa artık bu makineye yönlenmeli.')), wall,
    a.apps.length > 0 && h('div', { class: 'list' }, a.apps.map((v) => h('div', null, h('div', { class: 'grow' }, h('a', { href: '#/apps/' + v.id }, h('strong', { class: 'break' }, v.name)), v.error && h('div', { class: 'small' }, v.error))))),
    a.done && h('div', { class: 'row' }, btn(t('To the servers', 'Sunuculara git'), null, { href: '#/servers' }), btn(t('Hide this', 'Bunu gizle'), async () => { await del('/backups/move/arrival'); toast(t('Hidden', 'Gizlendi')); look(0); }, { kind: 'quiet' }))));
  return card(a.from ? t('Moved here from {0}', '{0} bilgisayarından taşındı', a.from) : t('Moved here from another computer', 'Başka bir bilgisayardan taşındı'), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, a.done && !failed ? t('Everything is here. Names whose DNS you look after yourself have to lead to this computer now; the page of each app shows its address.', 'Her şey burada. DNS kaydını kendiniz yönettiğiniz adlar artık bu bilgisayara yönlenmeli; adresi her uygulamanın sayfasında görürsünüz.') : a.done ? t('Some apps do not run here yet. Their data is safe.', 'Bazı uygulamalar burada henüz çalışmıyor. Verileri güvende.') : t('The apps come up one after another. You can leave this page.', 'Uygulamalar sırayla açılıyor. Bu sayfadan ayrılabilirsiniz.'), a.at > 0 && ' ' + t('State of the data: {0}.', 'Verilerin tarihi: {0}.', dateTime(a.at))), wall,
    a.apps.length > 0 && h('div', { class: 'list' }, a.apps.map((v) => h('div', null, h('div', { class: 'grow' }, h('a', { href: '#/apps/' + v.id }, h('strong', { class: 'break' }, v.name)), v.error && h('div', { class: 'small' }, v.error)), status(...(st[v.state] || ['ok', v.run ? t('Runs here', 'Burada çalışıyor') : t('Is here, was stopped', 'Burada, zaten duruyordu')]))))),
    a.done && h('div', { class: 'row' }, failed && btn(t('Try again', 'Yeniden dene'), async () => { await post('/backups/move/arrival'); look(300); }, { kind: 'primary' }), btn(t('Hide this', 'Bunu gizle'), async () => { await del('/backups/move/arrival'); toast(t('Hidden', 'Gizlendi')); look(0); }, { kind: 'quiet' }))));
}

// arrivalHint is the line on the home page while apps are still on their way, or when some did not make it.
export const arrivalHint = (a) => a?.standby ? note('warn', around(t('The standby panel took over because the machine before gave no sign of life. {0}', 'Önceki makine yaşam işareti vermediği için yedek panel devraldı. {0}'), h('a', { href: '#/settings/panel' }, t('Show', 'Göster')))) : a && (!a.done || a.apps.some((v) => v.state === 'failed')) ? note(a.done ? 'warn' : 'info', around(a.done ? t('Some apps do not run on this computer yet. {0}', 'Bazı uygulamalar bu bilgisayarda henüz çalışmıyor. {0}') : t('The panel has just moved here, its apps come up one after another. {0}', 'Panel buraya yeni taşındı, uygulamaları sırayla açılıyor. {0}'), h('a', { href: '#/settings/panel' }, t('Show', 'Göster')))) : null;
