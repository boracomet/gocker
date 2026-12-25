// Moving in from another panel: where it is → what comes along → what is left to do.
import { get, post } from '../api.js';
import { t, tx } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, choices, command, empty, status } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';
import { lookTakeover, takeoverCard } from '../parts.js';
import { dataCard } from './movedata.js';

export const kinds = { database: ['database', () => t('Database', 'Veritabanı')], app: ['rocket', () => t('App', 'Uygulama')], compose: ['stack', () => t('Several containers', 'Birkaç konteyner')] };
export const kind = (i) => (kinds[i.kind] || kinds.app)[1]();
export const notes = (list) => list.length > 0 && h('ul', { class: 'small muted', style: 'margin:.2rem 0 0;padding:0' }, list.map((n) => h('li', null, typeof n === 'string' ? n : tx(n))));

export const keyHelp = (panel) => h('p', { class: 'small muted' }, panel === 'coolify'
  ? t('You make the key in Coolify under Keys & Tokens → API tokens, with the permissions read and read:sensitive. The API has to be switched on in its settings.', 'Anahtarı Coolify’da Keys & Tokens → API tokens bölümünde, read ve read:sensitive izinleriyle oluşturursunuz. API’nin ayarlardan açılmış olması gerekir.')
  : t('You make the key in Dokploy under Settings → Profile → API/CLI Keys. Leave the limit of requests switched off there.', 'Anahtarı Dokploy’da Settings → Profile → API/CLI Keys bölümünde oluşturursunuz. Oradaki istek sınırını kapalı bırakın.'));

// What came over stays in this browser until the person is done with it: the commands for the data are in no other place.
const KEY = 'gocker.movein';
const kept = () => { try { const v = JSON.parse(localStorage.getItem(KEY)); return Array.isArray(v?.list) && Array.isArray(v.keys) ? v : null; } catch { return null; } };
const keep = (v) => { try { v ? localStorage.setItem(KEY, JSON.stringify(v)) : localStorage.removeItem(KEY); } catch { /* not kept */ } };

export default async function movein({ signal }) {
  const [{ items: machines }, here] = await Promise.all([get('/drivers', { signal }), lookTakeover(signal)]), docker = machines.find((d) => d.name === 'docker');
  const body = h('div', { class: 'stack-l' });
  let from = { panel: 'coolify', url: '', key: '' }; // stays in this page and is gone with it

  function ask() {
    const how = h('div');
    const tell = (panel) => fill(how, keyHelp(panel));
    tell(from.panel);
    fill(body, takeoverCard(here, true), dataCard(signal), !docker?.available && note('warn', tx(docker?.problem) || t('Docker was not found. Apps from another panel need it.', 'Docker bulunamadı. Başka bir panelden gelen uygulamalar ona ihtiyaç duyar.')),
      card(null, form({ class: 'narrow', label: t('Show what is there', 'Orada ne var, göster'), onsubmit: async (v) => {
        from = { panel: v.panel, url: v.url.trim(), key: v.key.trim() };
        pick(await post('/movein/look', from, { signal }));
      } },
      choices('panel', t('Where are your apps now?', 'Uygulamalarınız şu anda nerede?'), [{ value: 'coolify', icon: 'cloud', title: 'Coolify' }, { value: 'dokploy', icon: 'box', title: 'Dokploy' }], from.panel, tell),
      field('url', t('Address of that panel', 'O panelin adresi'), { value: from.url, mono: true, inputmode: 'url', placeholder: 'https://panel.example.com', help: t('As you see it in the browser.', 'Tarayıcıda gördüğünüz gibi.') }),
      field('key', t('API key', 'API anahtarı'), { value: from.key, type: 'password', autocomplete: 'off' }), how,
      note('info', t('Gocker only reads there and changes nothing. The key is not stored.', 'Gocker orada yalnızca okur, hiçbir şeyi değiştirmez. Anahtar saklanmaz.')),
      h('p', { class: 'small muted' }, t('The data does not come along by itself. At the end you get commands that copy it, where Gocker knows how.', 'Veriler kendiliğinden gelmez. Gocker’ın nasıl kopyalanacağını bildiği veriler için sonda komutlar verilir.')))));
  }

  function pick({ items, notes: about }) {
    const back = h('div', null, btn(t('Back', 'Geri'), ask, { kind: 'quiet s', icon: 'back' }));
    if (!items.length) return fill(body, back, card(null, empty(t('Nothing there', 'Orada bir şey yok'), t('This key sees no apps in that panel.', 'Bu anahtar o panelde hiçbir uygulama görmüyor.'))));
    const boxes = new Map(), places = new Map();
    for (const i of items) { const p = [i.project, i.environment].filter(Boolean).join(' / '); places.set(p, [...(places.get(p) || []), i]); }
    const foreign = (i) => i.source === 'git' && !i.repoId, far = items.some((i) => !i.blocked && !i.near && (i.volumes || i.kind === 'database'));
    const row = (i) => {
      const box = h('input', { type: 'checkbox', checked: !i.blocked && !i.here, disabled: !!i.blocked, onchange: count });
      boxes.set(i, box);
      const holds = [i.variables && t(i.variables === 1 ? '1 variable' : '{0} variables', '{0} değişken', i.variables), i.volumes && t(i.volumes === 1 ? '1 folder with data' : '{0} folders with data', '{0} veri klasörü', i.volumes), i.files && t(i.files === 1 ? '1 file' : '{0} files', '{0} dosya', i.files), i.tasks && t(i.tasks === 1 ? '1 scheduled task' : '{0} scheduled tasks', '{0} zamanlanmış görev', i.tasks)].filter(Boolean);
      return h('label', { style: 'align-items:flex-start;cursor:' + (i.blocked ? 'default' : 'pointer') }, h('span', { class: 'check' }, box), h('div', { class: 'grow', style: 'min-width:0' },
        h('div', { class: 'row', style: 'gap:.5rem' }, icon(kinds[i.kind]?.[0] || 'rocket'), h('strong', { class: 'break' }, i.name), h('span', { class: 'small muted' }, kind(i))),
        h('div', { class: 'small muted break' }, [i.from, ...holds].filter(Boolean).join(' · ')),
        i.domains.length > 0 && h('div', { class: 'small break' }, i.domains.join(', ')),
        i.blocked ? h('p', { class: 'small', style: 'margin:.3rem 0 0' }, status('warn', t('Stays there', 'Orada kalır')), ' ', tx(i.blocked)) : notes([...(i.here ? [t('An app with this name is here already.', 'Bu adla bir uygulama zaten burada.')] : []), ...(i.near?.copies ? [t('It runs on {0}, which Gocker reaches. Its data can be copied for you afterwards.', '{0} üzerinde çalışıyor ve Gocker oraya ulaşabiliyor. Verileri sonrasında sizin için kopyalanabilir.', tx(i.near.name))] : []), ...i.notes, ...(foreign(i) ? [can('repos.manage') ? t('Its repository gets connected here too. If it is private, connect it under “Code” first and come back.', 'Deposu da buraya bağlanır. Özel bir depoysa önce “Kodlar” bölümünden bağlayıp buraya dönün.') : t('Its repository is not connected here yet. An administrator can do that under “Code”.', 'Deposu henüz buraya bağlı değil. Bir yönetici bunu “Kodlar” bölümünden yapabilir.')] : [])])));
    };
    const label = h('span'), go = btn(label, bring, { kind: 'primary', icon: 'flow' });
    const chosen = () => [...boxes].filter(([, b]) => b.checked).map(([i]) => i);
    function count() {
      const n = chosen().length;
      go.disabled = !n;
      label.textContent = t(n === 1 ? 'Bring 1 over' : 'Bring {0} over', '{0} tanesini getir', n);
    }
    async function bring() {
      const list = chosen(), failed = new Map(), known = new Map();
      for (const i of list.filter(foreign)) { // two apps often share one repository
        try {
          if (!known.has(i.from)) known.set(i.from, (await post('/repos', { cloneUrl: i.from }, { signal })).item);
          i.repoId = known.get(i.from).id;
        } catch (e) {
          if (e.name === 'AbortError') throw e;
          failed.set(i.id, e.message);
        }
      }
      const come = list.filter((i) => !failed.has(i.id));
      const r = come.length ? await post('/movein/bring', { ...from, items: come.map((i) => ({ id: i.id, repoId: i.repoId || '' })) }, { signal }) : { items: [] };
      const out = list.map((i) => failed.has(i.id) ? { ...i, notes: [], steps: [], domains: [], appId: '', problem: failed.get(i.id) } : { ...r.items.find((x) => x.id === i.id) }).filter((i) => i.id);
      if (out.some((i) => i.appId)) from.key = '';
      const old = kept(), keys = [...known.values()].filter((x) => !x.ready);
      const every = [...(old?.list || []).filter((x) => x.appId && !out.some((i) => i.id === x.id)), ...out];
      const all = [...(old?.keys || []).filter((x) => !keys.some((k) => k.id === x.id)), ...keys.map((k) => ({ id: k.id, fullName: k.fullName }))];
      if (every.some((i) => i.appId)) keep({ list: every, keys: all });
      done(every, all, out.length < items.length);
    }
    const all = (on) => { for (const b of boxes.values()) if (!b.disabled) b.checked = on; count(); };
    fill(body, back, about.map((n) => note('warn', tx(n))),
      far && can('host.run') && note('info', h('p', null, t('Shall Gocker copy the data by itself too? Add the old machine under “Servers” first, then look again. Otherwise you get the commands for it.', 'Verileri de Gocker mı kopyalasın? Önce eski makineyi “Sunucular” bölümünde ekleyin, sonra yeniden bakın. Yoksa bunun için komutları alırsınız.')), h('a', { href: '#/servers', target: '_blank' }, t('To the servers', 'Sunuculara git'))),
      h('div', { class: 'between' }, h('p', { class: 'muted' }, t('Choose what comes along. Databases start at once. Apps wait until you publish them, because their data has to come first.', 'Neyin geleceğini seçin. Veritabanları hemen başlar. Uygulamalar siz yayınlayana kadar bekler, çünkü önce verilerinin gelmesi gerekir.')),
        h('div', { class: 'row' }, btn(t('All', 'Hepsi'), () => all(true), { kind: 's quiet' }), btn(t('None', 'Hiçbiri'), () => all(false), { kind: 's quiet' }))),
      [...places].map(([place, list]) => h('section', { class: 'card flush' }, place && h('h2', null, place), h('div', { class: 'list' }, list.map(row)))),
      h('div', { class: 'row' }, go));
    count();
    scrollTo(0, 0);
  }

  function done(list, keys, more) {
    const came = list.filter((i) => i.appId), bad = list.filter((i) => !i.appId), steps = came.filter((i) => i.steps.length && !i.copies), copies = came.filter((i) => i.copies), names = came.flatMap((i) => i.domains);
    const one = (i) => h('div', { style: 'align-items:flex-start' }, icon(kinds[i.kind]?.[0] || 'rocket'), h('div', { class: 'grow', style: 'min-width:0' },
      h('div', { class: 'row', style: 'gap:.5rem' }, i.appId ? h('a', { class: 'break', href: '#/apps/' + i.appId, target: '_blank' }, h('strong', null, i.name)) : h('strong', { class: 'break' }, i.name), i.appId ? i.error ? status('warn', t('Please look at it', 'Bir bakın')) : i.kind === 'database' ? status('ok', t('Starting', 'Başlıyor')) : status('', t('Waits for you', 'Sizi bekliyor')) : status('bad', t('Did not come', 'Gelmedi'))),
      (i.error || i.problem) && h('p', { class: 'small', style: 'margin:.2rem 0 0' }, i.error ? tx(i.error) : i.problem), notes(i.notes)));
    const step = (title, ...c) => h('li', null, h('div', { class: 'stack-s' }, h('h3', null, title), c));
    fill(body,
      came.length ? note(bad.length ? 'warn' : 'ok', h('strong', null, t(came.length === 1 ? '1 app is here now.' : '{0} apps are here now.', '{0} uygulama artık burada.', came.length), bad.length > 0 && [' ', t(bad.length === 1 ? '1 did not come.' : '{0} did not come.', '{0} tanesi gelmedi.', bad.length)]), h('p', null, t('In the old panel nothing has changed. Everything there keeps running until you switch it off yourself.', 'Eski panelde hiçbir şey değişmedi. Siz kapatana kadar oradaki her şey çalışmaya devam eder.')))
        : note('bad', t('Nothing could be brought over.', 'Hiçbir şey getirilemedi.')),
      h('section', { class: 'card flush' }, h('div', { class: 'list' }, [...bad, ...came].map(one))),
      copies.length > 0 && dataCard(signal, new Map(copies.map((i) => [i.appId, i.steps]))),
      came.length > 0 && card(t('What is left to do', 'Geriye kalanlar'), h('ol', { class: 'steps' },
        keys.length > 0 && step(t('Let Gocker read the code', 'Gocker’ın kodu okumasına izin verin'), h('p', { class: 'muted' }, t('Add the key of these repositories on their Git server:', 'Şu depoların anahtarını Git sunucularına ekleyin:'), ' ', keys.map((r, n) => [n > 0 && ', ', h('a', { href: '#/repos/' + r.id, target: '_blank' }, r.fullName)]))),
        copies.length > 0 && step(t('Copy the data', 'Verileri kopyalayın'), h('p', { class: 'muted' }, t('Press the button for it above. Databases of apps with several containers come after you published the app here.', 'Bunun için yukarıdaki düğmeye basın. Birkaç konteynerli uygulamaların veritabanları, siz uygulamayı burada yayınladıktan sonra gelir.'))),
        steps.length > 0 && step(t('Bring the data', 'Verileri taşıyın'), h('p', { class: 'muted' }, t('Best at a quiet hour: what people write in the old apps after that does not come along. The passwords are not in these commands.', 'En iyisi sakin bir saatte yapmak: bundan sonra eski uygulamalara yazılanlar gelmez. Bu komutlarda parola bulunmaz.')),
          steps.some((i) => i.kind === 'database') && h('p', { class: 'muted' }, t('For PostgreSQL, MySQL and MariaDB they copy the one database that is named in the settings. Other databases on the same server stay behind.', 'PostgreSQL, MySQL ve MariaDB için yalnızca ayarlarda adı yazan veritabanını kopyalarlar. Aynı sunucudaki öteki veritabanları gelmez.')),
          steps.map((i) => h('details', null, h('summary', { class: 'break' }, i.name), h('div', { class: 'stack' }, i.steps.map((s) => command(s.command, tx(s.title))))))),
        came.some((i) => i.kind !== 'database') && step(t('Look through the apps and publish them', 'Uygulamalara göz atıp yayınlayın'), h('p', { class: 'muted' }, t('Open each app above, look at its variables and press “Publish”. This list stays in this browser until you say that you are done.', 'Yukarıdaki her uygulamayı açın, değişkenlerine bakın ve “Yayınla”ya basın. Bu liste, işinizin bittiğini söyleyene kadar bu tarayıcıda kalır.'))),
        names.length > 0 && step(t('Lead the addresses here', 'Adresleri buraya yönlendirin'), copies.length > 0 && h('p', { class: 'muted' }, t('Copy the data once more right before that. You find it again under “New app → Bring them over”.', 'Bundan hemen önce verileri bir kez daha kopyalayın. Bunu yine “Yeni uygulama → Buraya getirin” altında bulursunuz.')), h('p', { class: 'muted' }, t('When an app works here, change the DNS record of its address. Under “Addresses” of the app you see where it has to lead:', 'Bir uygulama burada çalışınca adresinin DNS kaydını değiştirin. Nereye yönleneceğini uygulamanın “Adresler” bölümünde görürsünüz:')), h('p', { class: 'small break' }, names.join(', '))),
        step(t('Switch the old ones off', 'Eskileri kapatın'), h('p', { class: 'muted' }, t('Only when visitors arrive here. Two apps that do the same work, such as sending mails, should not run side by side for long. Then delete the key in the old panel.', 'Ancak ziyaretçiler buraya gelmeye başlayınca. Aynı işi yapan iki uygulama, örneğin e-posta gönderenler, uzun süre yan yana çalışmamalı. Sonra eski paneldeki anahtarı silin.'))))),
      h('div', { class: 'row' }, btn(t('To the apps', 'Uygulamalara git'), null, { href: '#/apps', kind: 'primary' }), more && btn(t('Bring more', 'Başkalarını da getir'), ask), btn(t('I am done with this list', 'Bu listeyle işim bitti'), () => { keep(null); ask(); })));
    scrollTo(0, 0);
  }

  const before = kept();
  if (before) done(before.list, before.keys, true); else ask();
  return [head(t('Move in from another panel', 'Başka bir panelden taşın'), t('Bring your apps, databases, variables and addresses from Coolify or Dokploy.', 'Uygulamalarınızı, veritabanlarınızı, değişkenlerinizi ve adreslerinizi Coolify ya da Dokploy’dan getirin.'), null, ['#/apps/new', t('New app', 'Yeni uygulama')]), body];
}
