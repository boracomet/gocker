// Converting this machine: what was found → which apps → the switch → is all well → what removes the old panel.
import { get, post, live } from '../api.js';
import { t, tx, bytes, duration, around } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, choices, command, confirm, empty, status, keepFocus } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';
import { panelName } from '../parts.js';
import { kinds, kind, notes, keyHelp } from './movein.js';

const BUSY = ['preparing', 'switching', 'returning'];
const OVER = { preparing: ['ready', 'live', 'failed', 'left'], switching: ['live', 'failed', 'left'], returning: ['returned', 'left'] }; // when an app needs nothing more in this phase

export default async function takeover({ signal, refresh }) {
  const { found, state } = await get('/takeover', { signal });
  const top = head(t('Convert this server', 'Bu sunucuyu dönüştür'), t('Everything another panel runs on this machine moves into Gocker in one go.', 'Bu makinede başka bir panelin çalıştırdığı her şey tek seferde Gocker’a geçer.'), null, ['#/apps', t('Apps', 'Uygulamalar')]);
  const body = h('div', { class: 'stack-l' }), said = h('div', { class: 'sr', role: 'status', 'aria-live': 'polite' }); // stays in place: only a change inside it is read out
  let from = { panel: '' }; // the address and key stay in this page and are gone with it

  const tell = (text) => { if (said.textContent !== text) said.textContent = text; };
  const turn = (...c) => { fill(body, c); scrollTo(0, 0); top.querySelector('h1').focus({ preventScroll: true }); };

  function begin() {
    if (!found.length) return fill(body, card(null, empty(t('No other panel was found here', 'Burada başka bir panel bulunamadı'), t('This works when Coolify or Dokploy runs on the same machine as Gocker. Apps on another machine can be brought over one by one.', 'Bu, Coolify ya da Dokploy Gocker ile aynı makinede çalışıyorsa olur. Başka bir makinedeki uygulamaları tek tek getirebilirsiniz.'), btn(t('Move in from another panel', 'Başka bir panelden taşın'), null, { href: '#/apps/movein' }))));
    const what = h('div', { class: 'stack' });
    const about = (panel) => {
      const f = found.find((x) => x.panel === panel), name = panelName(panel);
      from = { panel };
      fill(what, h('h2', null, t('{0} runs on this machine', 'Bu makinede {0} çalışıyor', [name, f.version].filter(Boolean).join(' '))), f.problem && note('warn', tx(f.problem)),
        h('ul', { class: 'list' }, [
          ['key', t('Gocker makes itself a key in {0}, reads your apps there and sets them up here.', 'Gocker {0} içinde kendine bir anahtar oluşturur, oradaki uygulamalarınızı okur ve burada kurar.', name)],
          ['copy', t('Then your sites are away for a few minutes while their data is copied.', 'Sonra verileri kopyalanırken siteleriniz birkaç dakika kapalı kalır.')],
          ['database', t('Databases come with their data. What a container keeps outside its storage does not come along.', 'Veritabanları verileriyle gelir. Bir konteynerin depolama alanı dışında tuttukları gelmez.')],
          ['globe', t('After that they run here, with the same addresses and passwords.', 'Ardından aynı adresler ve parolalarla burada çalışırlar.')],
          ['shield', t('Nothing old is deleted: {0} and its apps are only switched off.', 'Eski hiçbir şey silinmez: {0} ve uygulamaları yalnızca kapatılır.', name)],
          ['undo', t('One click brings everything back.', 'Tek tıkla her şey geri gelir.')],
        ].map(([i, text]) => h('li', { style: 'padding-inline:0' }, icon(i), h('span', { class: 'grow' }, text)))));
      ask.hidden = !!f.problem;
    };
    const first = (found.find((f) => !f.problem) || found[0]).panel;
    const box = form({ label: t('Show my apps', 'Uygulamalarımı göster'), onsubmit: look }, found.length > 1 && choices('panel', t('Which panel?', 'Hangi panel?'), found.map((f) => ({ value: f.panel, icon: f.panel === 'coolify' ? 'cloud' : 'box', title: panelName(f.panel), text: f.version })), first, about), what), ask = box.lastChild; // the row with the button
    box.append(wait);
    about(first);
    fill(body, card(null, box));
  }

  // reading is for the two requests that go through all of the old panel. When Gocker cannot make a key there by itself,
  // the person is asked for one.
  const wait = h('p', { class: 'small muted', hidden: true }, t('This can take a few minutes, because the data of every app is measured.', 'Her uygulamanın verisi ölçüldüğü için bu birkaç dakika sürebilir.'));
  async function reading(work) {
    wait.hidden = false;
    tell(wait.textContent);
    try { await work(); } catch (e) { tell(''); if (e.code !== 'needs_key' || from.key) throw e; key(e.message); } finally { wait.hidden = true; }
  }
  const look = () => reading(async () => pick(await post('/takeover/look', from, { signal })));

  const toStart = () => h('div', null, btn(t('Back', 'Geri'), begin, { kind: 'quiet s', icon: 'back' }));
  function key(why) {
    turn(toStart(), card(t('Gocker needs a key', 'Gocker’a bir anahtar gerekiyor'), form({ class: 'narrow', label: t('Show my apps', 'Uygulamalarımı göster'), onsubmit: (v) => {
      from = { panel: from.panel, url: v.url.trim() || undefined, key: v.key.trim() };
      return look();
    } }, note('warn', why),
    field('key', t('API key', 'API anahtarı'), { type: 'password', autocomplete: 'off', help: t('It is not stored.', 'Saklanmaz.') }), keyHelp(from.panel),
    field('url', t('Address of that panel', 'O panelin adresi'), { value: from.url, mono: true, inputmode: 'url', placeholder: from.panel === 'coolify' ? 'http://127.0.0.1:8000' : 'http://127.0.0.1:3000', help: t('Only when Gocker does not find it by itself.', 'Yalnızca Gocker onu kendiliğinden bulamazsa.') }), wait)));
  }

  function pick({ items, notes: about, space, problem }) {
    const name = panelName(from.panel);
    if (!items.length) return turn(toStart(), card(null, empty(t('Nothing there', 'Orada bir şey yok'), t('There are no apps in {0}.', '{0} içinde hiç uygulama yok.', name))));
    const places = new Map(), rows = new Map();
    for (const i of items) { const p = [i.project, i.environment].filter(Boolean).join(' / '); places.set(p, [...(places.get(p) || []), i]); }
    const row = (i, n) => {
      const id = `take${rows.size}-${n}`, r = { box: h('input', { type: 'checkbox', id, checked: !i.blocked && !i.idle, disabled: !!i.blocked, 'aria-describedby': id + 'd', onchange: count }) };
      rows.set(i, r);
      if (i.reaches.length && !i.blocked) {
        r.trust = h('input', { type: 'checkbox', onchange: count });
        r.stays = h('div', null, status('warn', t('Stays there without your agreement', 'Onayınız olmadan orada kalır')));
      }
      const holds = [i.size > 0 && t('{0} of data', '{0} veri', bytes(i.size)), i.variables && t(i.variables === 1 ? '1 variable' : '{0} variables', '{0} değişken', i.variables), i.volumes && t(i.volumes === 1 ? '1 folder with data' : '{0} folders with data', '{0} veri klasörü', i.volumes)];
      return h('div', { style: 'align-items:flex-start' }, h('span', { class: 'check' }, r.box), h('div', { class: 'grow stack-xs' + (i.blocked ? ' muted' : '') },
        h('label', { for: id, class: 'row', style: 'gap:.5rem' + (i.blocked ? '' : ';cursor:pointer') }, icon(kinds[i.kind]?.[0] || 'rocket'), h('strong', { class: 'break' }, i.name), h('span', { class: 'small muted' }, kind(i))),
        h('div', { id: id + 'd' },
          h('div', { class: 'small muted break' }, [i.from, ...holds].filter(Boolean).join(' · ')),
          i.domains.length > 0 && h('div', { class: 'small break' }, i.domains.join(', ')),
          i.blocked && h('p', { class: 'small', style: 'margin:.3rem 0 0' }, status('warn', t('Stays there', 'Orada kalır')), ' ', tx(i.blocked)), notes(i.notes)),
        r.trust && h('div', { class: 'stack-xs', style: 'margin-top:.4rem' }, h('label', { class: 'check' }, r.trust, h('span', null, t('{0} may use the machine itself', '{0} makinenin kendisini kullanabilir', i.name), h('span', { class: 'help' }, i.reaches.map(tx).join(' ')))), r.stays)));
    };
    const label = h('span'), go = btn(label, () => start(), { kind: 'primary', icon: 'flow' }), room = h('div', { role: 'status' }), lost = h('div', { role: 'status' });
    const tight = (n) => space.free > 0 && n + 2 ** 30 > space.free; // free is 0 when nobody knows; the server keeps the same reserve
    const stop = !!problem && !tight(space.needed); // too little room is no reason to stop: leaving an app out helps
    const comes = (r) => r.box.checked && (!r.trust || r.trust.checked);
    const line = (box, warn, text) => { if (box.textContent !== text) fill(box, text && note(warn ? 'warn' : 'info', text)); }; // the same sentence is not read out twice
    function count() {
      const all = [...rows], n = all.filter(([, r]) => comes(r)).length;
      for (const [, r] of all) if (r.stays) r.stays.hidden = !r.box.checked || r.trust.checked;
      const need = all.reduce((sum, [i, r]) => sum + (comes(r) ? i.size : 0), 0), full = tight(need);
      line(room, full, full ? t('The copy of the data takes {0} and only {1} are free. At least 1 GB has to stay free. Leave an app out, or make room first.', 'Verilerin kopyası {0} yer tutar ve yalnızca {1} boş. En az 1 GB boş kalmalı. Bir uygulamayı dışarıda bırakın ya da önce yer açın.', bytes(need), bytes(space.free)) : !need ? '' : space.free ? t('The copy of the data takes {0}. {1} are free.', 'Verilerin kopyası {0} yer tutar. {1} boş.', bytes(need), bytes(space.free)) : t('The copy of the data takes {0}.', 'Verilerin kopyası {0} yer tutar.', bytes(need)));
      const away = all.filter(([i, r]) => !comes(r) && i.domains.length).map(([i]) => i.name);
      line(lost, true, away.length ? t('These stay in {0}, and their addresses stop working, because Gocker then answers the visitors of this machine: {1}.', 'Şunlar {0} içinde kalır ve adresleri çalışmaz olur, çünkü bu makinenin ziyaretçilerini artık Gocker karşılar: {1}.', name, away.join(', ')) : '');
      go.disabled = !n || full || stop;
      label.textContent = t(n === 1 ? 'Convert 1 app' : 'Convert {0} apps', '{0} uygulamayı dönüştür', n);
    }
    const start = () => reading(async () => {
      const list = [...rows].filter(([, r]) => comes(r)).map(([i, r]) => ({ id: i.id, trust: !!r.trust, repoId: '' }));
      const s = await post('/takeover/start', { ...from, items: list }, { signal });
      from = { panel: from.panel };
      turn();
      show(s);
    });
    const all = (on) => { for (const r of rows.values()) if (!r.box.disabled) r.box.checked = on; count(); };
    turn(toStart(), stop && note('bad', tx(problem)), about.map((n) => note('warn', tx(n))),
      h('div', { class: 'between' }, h('p', { class: 'muted' }, t('What has a tick comes along. Apps that are stopped there have none at first.', 'İşaretli olanlar gelir. Orada durmuş olan uygulamalar başta işaretsizdir.')),
        h('div', { class: 'row' }, btn(t('All', 'Hepsi'), () => all(true), { kind: 's quiet' }), btn(t('None', 'Hiçbiri'), () => all(false), { kind: 's quiet' }))),
      [...places].map(([place, list]) => h('section', { class: 'card flush' }, place && h('h2', null, place), h('div', { class: 'list' }, list.map(row)))),
      h('div', { class: 'stack' }, room, lost, h('p', { class: 'muted' }, t('Gocker asks for your password and starts. Your sites stay up until everything is prepared.', 'Gocker parolanızı sorar ve başlar. Her şey hazırlanana kadar siteleriniz açık kalır.')), h('div', { class: 'row' }, go), wait));
    tell(t('{0} apps found', '{0} uygulama bulundu', items.length));
    count();
  }

  // From here on the server says how far it is. Its messages can get lost, above all when Gocker restarts in between,
  // so the page also asks by itself after a few seconds of silence.
  let last = '', now = null, timer, silent = 0, watching = false;
  const gap = h('div', { hidden: true }, note('info', t('Gocker is not answering at the moment. This page goes on by itself.', 'Gocker şu anda yanıt vermiyor. Bu sayfa kendiliğinden devam eder.')));
  const later = () => { clearTimeout(timer); if (!signal.aborted && now && !['done', 'returned'].includes(now.phase)) timer = setTimeout(again, BUSY.includes(now.phase) || silent ? 4000 : 15000); };
  async function again() {
    clearTimeout(timer);
    if (document.hidden) return; // it asks when the tab is looked at again
    try {
      const r = await get('/takeover', { signal });
      if (!r.state) return refresh();
      show(r.state);
    } catch (e) {
      if (e.name === 'AbortError' || e.status === 401) return;
      gap.hidden = ++silent < 2;
      if (!gap.hidden) tell(gap.textContent);
      later();
    }
  }
  function show(s) {
    now = s;
    silent = 0;
    gap.hidden = true;
    if (!watching) {
      watching = true;
      live('/events', { takeover: (v) => { if (now) show(v); }, error() {} }, signal); // no warning when it breaks: again() goes on
      document.addEventListener('visibilitychange', () => { if (!document.hidden) again(); }, { signal });
      const clock = setInterval(away, 1000);
      signal.addEventListener('abort', () => { clearTimeout(timer); clearInterval(clock); });
    }
    const text = JSON.stringify(s);
    if (text !== last) {
      last = text;
      const inside = body.contains(document.activeElement), refocus = keepFocus(body);
      fill(body, gap, view(s));
      refocus();
      if (inside && !body.contains(document.activeElement)) top.querySelector('h1').focus({ preventScroll: true });
      away();
    }
    later();
  }
  // away writes how long the sites are or were closed. It counts on its own, so it is not part of what is read out.
  const since = h('p', { class: 'num', hidden: true });
  function away() {
    const s = now;
    since.hidden = !s?.downFrom;
    if (since.hidden) return;
    since.textContent = s.downTo ? t('Your sites were away for {0}.', 'Siteleriniz {0} kapalı kaldı.', duration(s.downTo - s.downFrom)) : t('Your sites have been away for {0}.', 'Siteleriniz {0} süredir kapalı.', duration(Date.now() - s.downFrom));
  }

  const mark = (i, name) => status(...({
    waiting: ['', t('Waiting', 'Sırada')], preparing: ['busy', t('Preparing', 'Hazırlanıyor')], ready: ['ok', t('Ready', 'Hazır')], stopping: ['busy', t('Stopping', 'Durduruluyor')],
    copying: ['busy', t('Copying its data', 'Verileri kopyalanıyor')], starting: ['busy', t('Starting', 'Başlatılıyor')], live: ['ok', t('Runs here', 'Burada çalışıyor')], failed: ['bad', t('Did not work', 'Olmadı')],
    left: ['', t('Stays in {0}', '{0} içinde kalıyor', name)], returned: ['', t('Back in {0}', 'Yeniden {0} içinde', name)],
  }[i.status] || ['', i.status]));
  const address = (d, checked) => h('li', { class: 'row small', style: 'gap:.2rem .7rem' }, h('a', { class: 'break', href: d.host.startsWith('*') ? undefined : (d.https ? 'https://' : 'http://') + d.host, target: '_blank', rel: 'noopener' }, d.host),
    checked && d.ok !== null && (d.ok ? status('ok', t('Works', 'Çalışıyor')) : status('bad', t('Does not answer', 'Yanıt vermiyor'))));
  const list = (s) => h('ul', { class: 'card flush list' }, s.items.map((i) => h('li', { style: 'align-items:flex-start' }, icon(kinds[i.kind]?.[0] || 'rocket'), h('div', { class: 'grow stack-xs' },
    h('div', { class: 'row', style: 'gap:.5rem' }, i.appId && i.status !== 'returned' ? h('a', { class: 'break', href: '#/apps/' + i.appId }, h('strong', null, i.name)) : h('strong', { class: 'break' }, i.name), i.project && h('span', { class: 'small muted break' }, i.project)),
    i.error && h('p', { class: 'small' }, tx(i.error)), notes(i.notes),
    i.domains.length > 0 && h('ul', { class: 'stack-xs' }, i.domains.map((d) => address(d, ['switching', 'live'].includes(s.phase))))), mark(i, panelName(s.panel)))));

  async function back(s) {
    const name = panelName(s.panel);
    if (!await confirm(t('Bring everything back?', 'Her şey geri getirilsin mi?'), s.downFrom ? t('The apps here stop and the ones in {0} start again as they were. What was written since the switch, such as new orders or comments, stays here and does not go back.', 'Buradaki uygulamalar durur, {0} içindekiler eskisi gibi yeniden başlar. Geçişten sonra yazılanlar, örneğin yeni siparişler ya da yorumlar burada kalır, geri gitmez.', name) : t('Your apps in {0} keep running as they do now. What was prepared here is put aside.', '{0} içindeki uygulamalarınız şimdiki gibi çalışmaya devam eder. Burada hazırlananlar kenara konur.', name), t('Bring everything back', 'Her şeyi geri getir'), { danger: !!s.downFrom })) return;
    show(await post('/takeover/back'));
  }
  const bar = (n, of, label) => h('div', { class: 'meter ok', role: 'progressbar', 'aria-label': label, 'aria-valuenow': n, 'aria-valuemin': 0, 'aria-valuemax': of }, h('i', { style: `width:${of ? n / of * 100 : 0}%` }));
  const backButton = (s) => btn(t('Bring everything back', 'Her şeyi geri getir'), () => back(s), { icon: 'undo' });
  const toApps = (first) => btn(t('To the apps', 'Uygulamalara git'), null, { href: '#/apps', kind: first ? 'primary' : '' });

  function view(s) {
    const name = panelName(s.panel), bad = s.items.filter((i) => i.status === 'failed'), problem = s.error && note('bad', tx(s.error));
    if (BUSY.includes(s.phase)) {
      const [title, text] = {
        preparing: [t('Everything is being prepared', 'Her şey hazırlanıyor'), t('Your sites are still up. They go away only when everything is ready.', 'Siteleriniz hâlâ açık. Ancak her şey hazır olunca kapanırlar.')],
        switching: [t('Your sites are moving', 'Siteleriniz taşınıyor'), t('The data is copied, then the apps start here one after another.', 'Veriler kopyalanır, sonra uygulamalar burada sırayla başlar.')],
        returning: [t('Everything is going back', 'Her şey geri dönüyor'), t('The apps here stop and the ones in {0} start again as they were.', 'Buradaki uygulamalar durur, {0} içindekiler eskisi gibi yeniden başlar.', name)],
      }[s.phase], done = s.items.filter((i) => OVER[s.phase].includes(i.status)).length, part = t('{0} of {1} apps', '{0} / {1} uygulama', done, s.items.length);
      tell(`${title}. ${part}`);
      return [problem, card(null, h('div', { class: 'stack' }, h('div', { class: 'between' }, h('h2', null, title), h('span', { class: 'small muted num' }, part)), bar(done, s.items.length, title), h('p', { class: 'muted' }, text), s.phase === 'switching' && since,
        h('p', { class: 'small muted' }, t('You can close this page. Gocker goes on by itself.', 'Bu sayfayı kapatabilirsiniz. Gocker kendiliğinden devam eder.')))), list(s)];
    }
    if (s.phase === 'asking') {
      tell(t('Some apps could not be prepared', 'Bazı uygulamalar hazırlanamadı'));
      return [problem, note('warn', h('strong', null, t('Some apps could not be prepared', 'Bazı uygulamalar hazırlanamadı')), h('p', null, t('Nothing has changed for your visitors yet. You can go on without these apps: {0}. They stay in {1}, but their addresses stop working.', 'Ziyaretçileriniz için henüz hiçbir şey değişmedi. Şu uygulamalar olmadan devam edebilirsiniz: {0}. Onlar {1} içinde kalır, ama adresleri çalışmaz olur.', bad.map((i) => i.name).join(', '), name))),
        h('div', { class: 'row' }, btn(t('Go on without them', 'Onlar olmadan devam et'), async () => show(await post('/takeover/go')), { kind: 'primary' }), backButton(s)), list(s)];
    }
    if (s.phase === 'live') {
      const ill = bad.length > 0 || s.items.some((i) => i.domains.some((d) => d.ok === false)), title = ill ? t('Almost everything runs here now', 'Neredeyse her şey artık burada çalışıyor') : t('Everything runs here now', 'Artık her şey burada çalışıyor');
      tell(ill ? `${title}. ${t('Please look at the marked ones.', 'Lütfen işaretli olanlara bakın.')}` : title);
      return [note(ill ? 'warn' : 'ok', h('strong', null, title), ill && h('p', null, t('Please look at the marked ones.', 'Lütfen işaretli olanlara bakın.')), since), problem, list(s),
        card(t('Is all well?', 'Her şey yolunda mı?'), h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Open your sites and look around. Until you say that all is well, one click brings everything back.', 'Sitelerinizi açıp bir göz atın. Her şey yolunda diyene kadar tek tıkla her şey geri gelir.')),
          h('div', { class: 'row' }, btn(t('All is well', 'Her şey yolunda'), () => finish(s), { kind: 'primary', icon: 'check' }), backButton(s))))];
    }
    if (s.phase === 'done') {
      const there = s.items.filter((i) => ['left', 'failed'].includes(i.status)).map((i) => i.name);
      tell(t('This server runs on Gocker now', 'Bu sunucu artık Gocker ile çalışıyor'));
      return [note('ok', h('strong', null, t('This server runs on Gocker now', 'Bu sunucu artık Gocker ile çalışıyor')), since),
        s.commands.length > 0 && card(t('Remove what is left of {0}', '{0} panelinden kalanları kaldırın', name), h('div', { class: 'stack' },
          note('warn', t('These commands delete {0} and all its data for good. Wait a few days, until you are sure that nothing is missing, and make a backup first.', 'Bu komutlar {0} panelini ve bütün verilerini kalıcı olarak siler. Hiçbir şeyin eksik olmadığından emin olana kadar birkaç gün bekleyin ve önce yedek alın.', name)),
          there.length > 0 && note('warn', t('These apps did not come along and are lost with {0}: {1}.', 'Şu uygulamalar gelmedi ve {0} ile birlikte kaybolur: {1}.', name, there.join(', '))),
          s.keep.length > 0 && note('warn', t('Leave the folder {0} where it is. Something here still uses this part of it, or it was not copied: {1}.', '{0} klasörünü yerinde bırakın. Şu bölümünü buradaki bir uygulama hâlâ kullanıyor ya da o kopyalanmadı: {1}.', s.panel === 'coolify' ? '/data/coolify' : '/etc/dokploy', s.keep.join(', '))),
          h('p', { class: 'muted' }, can('*') ? around(t('Run them one after another on this machine, for example in the {0}.', 'Bunları bu makinede sırayla çalıştırın, örneğin şurada: {0}.'), h('a', { href: '#/terminal' }, t('Terminal', 'Terminal'))) : t('Run them one after another on this machine.', 'Bunları bu makinede sırayla çalıştırın.')),
          s.commands.map((c) => command(c.command, tx(c.title))))),
        h('div', { class: 'row' }, toApps(true))];
    }
    // What is left: the old apps run again, or (failed) they never stopped. s.error says why it did not work out.
    const clean = s.phase === 'returned' && !s.error, title = clean ? t('Everything is back as it was', 'Her şey eskisi gibi') : s.partly ? t('Not everything is back yet', 'Her şey henüz geri gelmedi') : t('The conversion did not work out', 'Dönüştürme olmadı');
    tell(title);
    return [note(clean ? 'ok' : 'warn', h('strong', null, title), s.error && h('p', null, tx(s.error)), clean && h('p', null, t('Your apps run in {0} again. The ones that were made here stand still.', 'Uygulamalarınız yeniden {0} içinde çalışıyor. Burada oluşturulanlar duruyor.', name))), list(s),
      card(t('Clean up here', 'Burayı temizleyin'), h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Delete the apps that were made here. After that you can start again whenever you like.', 'Burada oluşturulan uygulamaları silin. Sonra dilediğiniz zaman yeniden başlayabilirsiniz.')), h('div', { class: 'row' }, btn(t('Delete them', 'Onları sil'), () => forget(name), { kind: 'danger', icon: 'trash' }), toApps())))];
  }

  async function finish(s) {
    if (!await confirm(t('Is all well?', 'Her şey yolunda mı?'), t('After this there is no button any more that brings everything back. Nothing of {0} is deleted yet.', 'Bundan sonra her şeyi geri getiren bir düğme kalmaz. {0} panelinden henüz hiçbir şey silinmez.', panelName(s.panel)), t('All is well', 'Her şey yolunda'))) return;
    show(await post('/takeover/done'));
  }
  async function forget(name) {
    if (!await confirm(t('Delete the apps made here?', 'Burada oluşturulan uygulamalar silinsin mi?'), t('They are deleted together with their copy of the data, also what was written here. {0} and its data stay as they are.', 'Verilerinin buradaki kopyasıyla ve burada yazılanlarla birlikte silinirler. {0} ve verileri olduğu gibi kalır.', name), t('Delete them', 'Onları sil'), { danger: true })) return;
    await post('/takeover/forget');
    now = null;
    refresh();
  }

  if (state) show(state); else begin();
  return [top, said, body];
}
