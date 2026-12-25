// The firewall: who is shut out, which countries may open the sites, and which ports of the machine answer.
import { get, post, put, del } from '../api.js';
import { t, tx, ago, dateTime, num, lang } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, choices, confirm, dialog, tabs, toast, command } from '../ui.js';
import { worldMap } from '../worldmap.js';

const many = (n) => num(n || 0);
const lines = (v) => v.split(/[\s,;]+/).filter(Boolean);
let names;
const country = (code) => { if (!code) return ''; try { return (names ||= new Intl.DisplayNames([lang()], { type: 'region' })).of(code) || code; } catch { return code; } };
const list = (codes) => codes.map(country).sort((a, b) => a.localeCompare(b, lang())).join(', ');
const reason = (b) => ({ probe: t('looked for security holes', 'güvenlik açığı aradı'), flood: t('far too many requests', 'çok fazla istek gönderdi'), login: t('kept guessing passwords', 'sürekli parola denedi'), misses: t('tried hundreds of addresses that do not exist', 'olmayan yüzlerce adres denedi'), hand: t('blocked by hand', 'elle engellendi') })[b.reason] || b.reason;

const MODES = () => [['off', t('Open to every country', 'Her ülkeye açık')], ['block', t('Closed for these countries', 'Şu ülkelere kapalı')], ['only', t('Open only to these countries', 'Yalnızca şu ülkelere açık')]];
const CHECKS = () => [['auto', t('Only during an attack', 'Yalnızca saldırı sırasında')], ['always', t('Always', 'Her zaman')], ['never', t('Never, for programs and APIs', 'Hiçbir zaman (programlar ve API için)')]];
const rule = (c) => c.mode === 'block' ? t('Closed for: {0}', 'Kapalı: {0}', list(c.list)) : c.mode === 'only' ? t('Open only to: {0}', 'Yalnızca açık: {0}', list(c.list)) : t('Open to every country', 'Her ülkeye açık');

// pickCountries is a list to tick, with a field to find one. ALL is for the time before the list was downloaded.
const ALL = 'AD AE AF AG AI AL AM AO AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG US UY UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW'.split(' ');
function pickCountries(codes, chosen, changed = () => {}) {
  const on = new Set(chosen), box = h('div', { class: 'countries', role: 'group', 'aria-label': t('Countries', 'Ülkeler') }), said = h('p', { class: 'small muted', 'aria-live': 'polite' });
  const all = [...new Set([...(codes.length ? codes : ALL), ...chosen])].map((c) => [c, country(c)]).filter(([c, n]) => c !== n || on.has(c)).sort((a, b) => a[1].localeCompare(b[1], lang()));
  let word = '';
  const tell = () => { said.textContent = on.size ? t('Chosen: {0}', 'Seçilen: {0}', list([...on])) : t('Nothing is chosen yet.', 'Henüz seçim yok.'); changed(); };
  const draw = () => fill(box, all.filter(([c, n]) => n.toLocaleLowerCase(lang()).includes(word) || c.toLowerCase() === word).map(([c, n]) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: on.has(c), onchange: (e) => { if (e.target.checked) on.add(c); else on.delete(c); tell(); } }), h('span', null, n))));
  const can = (c) => all.some(([a]) => a === c), toggle = (c) => { if (!can(c)) return; if (!on.delete(c)) on.add(c); draw(); tell(); };
  draw(); tell();
  const find = field('', t('Find a country', 'Ülke ara'), { type: 'search', oninput: (e) => { word = e.target.value.trim().toLocaleLowerCase(lang()); draw(); }, onkeydown: (e) => { if (e.key === 'Enter') e.preventDefault(); } });
  return { box: h('div', { class: 'stack-s' }, find, box, said), get: () => [...on], has: (c) => on.has(c), can, toggle };
}

// countryFields are the choice and, when it needs one, the map and the list of countries.
function countryFields(codes, value, inherit) {
  let mode = value ? value.mode : inherit ? 'same' : 'off', pick;
  const listed = () => mode === 'block' || mode === 'only';
  const map = worldMap({ name: country, can: (c) => pick.can(c), pick: (c) => pick.toggle(c) }), paint = () => { if (pick && listed()) map.show(mode === 'only' ? (c) => !pick.has(c) : pick.has, mode === 'block'); };
  pick = pickCountries(codes, value?.list || [], paint);
  const part = h('div', { class: 'stack', hidden: !listed() }, map.box, pick.box);
  const select = field('mode', t('Who may open it?', 'Kimler açabilsin?'), { value: mode, options: [...(inherit ? [['same', t('The same as for all sites', 'Bütün sitelerle aynı')]] : []), ...MODES()], onchange: (e) => { mode = e.target.value; part.hidden = !listed(); paint(); } });
  paint();
  return { nodes: [h('div', { class: 'form narrow' }, select), part], get: (v) => v.mode === 'same' ? null : { mode: v.mode, list: v.mode === 'off' ? [] : pick.get() } };
}

export default async function firewall({ params, signal, refresh }) {
  const tab = params.tab || 'attacks';
  const strip = tabs([['attacks', t('Attacks', 'Saldırılar'), '#/firewall'], ['countries', t('Countries', 'Ülkeler'), '#/firewall/countries'], ['ports', t('Ports', 'Portlar'), '#/firewall/ports']], tab, t('Firewall', 'Güvenlik duvarı'));
  const top = (action) => [head(t('Firewall', 'Güvenlik duvarı'), t('Keeps attackers away from your sites and lets everybody else through.', 'Saldırganları sitelerinizden uzak tutar, diğer herkesi içeri alır.'), action), strip];
  if (tab === 'ports') return ports();
  const f = await get('/firewall', { signal }), s = f.settings;
  const save = (change) => put('/firewall/settings', { auto: s.auto, strength: s.strength, countries: s.countries, always: s.always, ...change });
  return tab === 'countries' ? countries() : attacks();

  function attacks() {
    const timer = setInterval(() => { if (!document.hidden && !document.querySelector('dialog[open]') && !document.activeElement?.closest('form')) refresh(); }, 20000);
    signal.addEventListener('abort', () => clearInterval(timer));
    const running = f.attacks.filter((a) => !a.endedAt), over = f.attacks.filter((a) => a.endedAt), d = f.day;
    const turn = async () => {
      if (s.auto && !await confirm(t('Turn the protection off?', 'Koruma kapatılsın mı?'), t('Attackers are then only stopped when you block their address yourself.', 'Saldırganlar o zaman yalnızca siz adreslerini engellerseniz durdurulur.'), t('Turn off', 'Kapat'), { danger: true })) return;
      await save({ auto: !s.auto }); refresh();
    };
    const figure = (n, label) => h('div', { class: 'stat' }, h('div', { class: 'value' }, many(n)), h('div', { class: 'label' }, label));
    const block = () => dialog(t('Block an address', 'Adres engelle'), (close) => form({ label: t('Block', 'Engelle'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await post('/firewall/bans', { address: v.address, hours: Number(v.hours), note: v.note }); close(); refresh(); } },
      field('address', t('IP address or network', 'IP adresi ya da ağ'), { mono: true, placeholder: '203.0.113.10', help: t('A whole network looks like 203.0.113.0/24.', 'Bütün bir ağ şöyle yazılır: 203.0.113.0/24.') }),
      field('hours', t('For how long?', 'Ne kadar süre?'), { value: 0, options: [[1, t('an hour', 'bir saat')], [24, t('a day', 'bir gün')], [168, t('a week', 'bir hafta')], [720, t('30 days', '30 gün')], [0, t('until I unblock it', 'ben kaldırana kadar')]] }),
      field('note', t('Note', 'Not'), { maxlength: 200, placeholder: t('Optional', 'İsteğe bağlı') })));
    const free = async (b) => { await del('/firewall/bans/' + b.address); toast(t('{0} gets through again', '{0} yeniden girebilir', b.address)); refresh(); };
    return [...top(btn(t('Block an address', 'Adres engelle'), block, { icon: 'plus' })),
      running.map((a) => note('warn', h('strong', null, t('{0} gets unusually many requests', '{0} alışılmadık sayıda istek alıyor', a.app)), h('p', null, t('Up to {0} per minute, since {1}. New visitors are checked for a moment before they get in; so far {2} of {3} showed a real browser.', 'Dakikada en çok {0} istek, başlangıcı: {1}. Yeni ziyaretçiler girmeden önce kısaca denetleniyor; şimdiye kadar {3} adresten {2} tanesi gerçek bir tarayıcı gösterdi.', many(a.peak), ago(a.startedAt), many(a.passed), many(a.asked))))),
      f.behindCloudflare && note('warn', t('Your sites are behind Cloudflare, and Gocker sees its addresses instead of your visitors’. Tell Gocker Cloudflare’s networks with GOCKER_FRONT (the page Configuration of the guide shows the command), or use a Cloudflare tunnel. Until then nobody who comes through Cloudflare is blocked.', 'Siteleriniz Cloudflare’in arkasında ve Gocker ziyaretçileriniz yerine onun adreslerini görüyor. Cloudflare’in ağlarını GOCKER_FRONT ile Gocker’a bildirin (komut kılavuzun Configuration sayfasında) ya da Cloudflare tüneli kullanın. O zamana kadar Cloudflare üzerinden gelen hiç kimse engellenmez.')),
      h('section', { class: 'card stack' },
        h('div', { class: 'between' }, h('div', { class: 'row' }, h('h2', null, t('Protection against attacks', 'Saldırılara karşı koruma')), h('span', { class: 'tag ' + (s.auto ? 'ok' : 'bad') }, s.auto ? t('On', 'Açık') : t('Off', 'Kapalı'))), btn(s.auto ? t('Turn off', 'Kapat') : t('Turn on', 'Aç'), turn, { kind: s.auto ? 's quiet' : 's primary' })),
        h('p', { class: 'muted' }, t('Gocker learns how many visitors are normal for each site. Whoever looks for holes, guesses passwords or sends far too many requests is shut out for a while, longer each time.', 'Gocker her site için ne kadar ziyaretçinin normal olduğunu öğrenir. Açık arayan, parola deneyen ya da çok fazla istek gönderen bir süreliğine dışarıda kalır; her seferinde daha uzun.')),
        s.auto && choices('strength', t('How strict?', 'Ne kadar sıkı?'), [
          { value: 'calm', title: t('Relaxed', 'Gevşek'), text: t('Many people share one address: schools, companies', 'Çok kişi aynı adresi paylaşıyorsa: okul, şirket') },
          { value: 'normal', title: t('Normal', 'Normal'), text: t('Right for most sites', 'Çoğu site için doğru seçim') },
          { value: 'strict', title: t('Strict', 'Sıkı'), text: t('Small sites, or when attacks still get through', 'Küçük siteler ya da saldırılar hâlâ geçiyorsa') },
        ], s.strength, async (v) => { try { await save({ strength: v }); s.strength = v; toast(t('Saved', 'Kaydedildi')); } catch (e) { toast(e.message, 'bad'); } })),
      h('section', { class: 'card stack' }, h('h2', null, t('Stopped in the last 24 hours', 'Son 24 saatte durdurulanlar')), h('div', { class: 'grid four' },
        figure(d.banned, t('requests of blocked addresses', 'engelli adreslerden istek')), figure(d.fast, t('requests that came too fast', 'çok hızlı gelen istek')), figure(d.country, t('requests from closed countries', 'kapalı ülkelerden istek')), figure(d.check, t('browser checks', 'tarayıcı denetimi')),
        Object.keys({ ...d, ...f.month }).some((k) => k.startsWith('wall.')) && figure((d['wall.banned'] || 0) + (d['wall.closed'] || 0) + (d['wall.flood'] || 0), t('packets stopped at the ports', 'portlarda durdurulan paket')))),
      h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Blocked addresses', 'Engelli adresler')), f.banned > 0 && h('span', { class: 'small muted' }, many(f.banned))),
        f.bans.length ? h('div', { class: 'list' }, f.bans.map((b) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, b.address), h('div', { class: 'small muted break' }, [reason(b), country(b.country), b.until ? t('until {0}', 'bitiş: {0}', dateTime(b.until)) : t('until you unblock it', 'siz kaldırana kadar'), b.note].filter(Boolean).join(' · '))), btn(t('Unblock', 'Engeli kaldır'), () => free(b), { kind: 's quiet' }))))
          : h('p', { class: 'muted', style: 'padding:0 1.25rem 1.25rem' }, t('Nobody is blocked at the moment.', 'Şu anda kimse engelli değil.'))),
      farBox('attacks'),
      over.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Earlier rushes', 'Geçmiş yoğunluklar'))), h('div', { class: 'list' }, over.map((a) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, a.app), h('div', { class: 'small muted' }, [dateTime(a.startedAt), t('up to {0} requests per minute', 'dakikada en çok {0} istek', many(a.peak))].join(' · '))), a.verdict && h('span', { class: 'tag ' + (a.verdict === 'attack' ? 'warn' : 'ok') }, a.verdict === 'attack' ? t('Attack', 'Saldırı') : t('Real visitors', 'Gerçek ziyaretçi')))))),
      h('details', { open: s.always.length > 0 }, h('summary', null, t('Addresses that are always let in', 'Her zaman içeri alınan adresler')), form({ class: 'narrow', onsubmit: async (v) => { await save({ always: lines(v.always) }); toast(t('Saved', 'Kaydedildi')); refresh(); } },
        field('always', t('One per line', 'Her satıra bir tane'), { rows: 3, mono: true, value: s.always.join('\n'), placeholder: '203.0.113.10', help: t('For example a service that checks your sites very often. You yourself are never blocked while you are signed in.', 'Örneğin sitelerinizi çok sık yoklayan bir servis. Panelde oturumunuz açıkken siz zaten engellenmezsiniz.') }))),
    ];
  }

  // Servers that receive their visitors themselves have a web server of their own, which can do a part of this.
  function farBox(kind, items = []) {
    if (!f.elsewhere.length) return null;
    const attacks = kind === 'attacks', name = (id) => items.find((a) => a.id === id)?.name || id;
    const tell = (x) => [
      !x.on && tx(x.problem),
      attacks && x.on && (x.watching ? t('Blocked addresses stay out, and new attackers are noticed.', 'Engelli adresler giremez ve yeni saldırganlar fark edilir.') : tx(x.blind) || t('Blocked addresses stay out. New attackers are not noticed at the moment.', 'Engelli adresler giremez. Yeni saldırganlar şu anda fark edilmiyor.')),
      attacks && x.on && x.left > 0 && t('{0} older bans did not fit.', '{0} eski engel sığmadı.', many(x.left)),
      !attacks && x.on && (x.open.length ? t('These apps are open to every country there, because the list of networks is too long: {0}. Choose fewer countries, or let visitors come through the panel’s machine.', 'Şu uygulamalar orada her ülkeye açık, çünkü ağ listesi çok uzun: {0}. Daha az ülke seçin ya da ziyaretçiler panelin makinesinden geçsin.', x.open.map(name).join(', ')) : t('Closed countries stay out here too.', 'Kapalı ülkeler buraya da giremez.')),
    ].filter(Boolean).join(' ');
    const fine = (x) => x.on && (attacks ? (x.watching || !s.auto) && !x.left : !x.open.length);
    return h('section', { class: 'card flush' }, h('div', { style: 'margin-bottom:.6rem' }, h('h2', null, t('Servers that visitors reach directly', 'Ziyaretçilerin doğrudan ulaştığı sunucular')),
      attacks && h('p', { class: 'small muted' }, t('A rush of visitors is not told from an attack there and browsers are not checked. What is stopped there is not in the numbers above.', 'Orada ziyaretçi yoğunluğu saldırıdan ayırt edilmez ve tarayıcılar denetlenmez. Orada durdurulanlar yukarıdaki sayılarda yer almaz.'))),
    h('div', { class: 'list' }, f.elsewhere.map((x) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, x.name), h('div', { class: 'small muted' }, tell(x))), h('span', { class: 'tag ' + (fine(x) ? 'ok' : 'warn') }, fine(x) ? t('Protected', 'Korunuyor') : t('Look here', 'Buna bakın'))))));
  }

  async function countries() {
    const { items } = await get('/apps', { signal }), web = items.filter((a) => a.web || a.driver === 'compose'), c = f.countries;
    const all = countryFields(c.codes, s.countries, false);
    const fetchList = async () => { await post('/firewall/countries/update'); toast(t('The list is up to date', 'Liste güncel')); refresh(); };
    const change = (a) => dialog(a.name, (close) => {
      const own = s.apps[a.id] || { countries: null, check: 'auto' }, part = countryFields(c.codes, own.countries, true);
      return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await put('/firewall/apps/' + a.id, { countries: part.get(v), check: v.check }); close(); refresh(); } }, part.nodes,
        field('check', t('Check visitors’ browsers', 'Ziyaretçinin tarayıcısını denetle'), { value: own.check, options: CHECKS(), help: t('A short page in between that people hardly notice and that programs cannot pass.', 'Araya giren kısa bir sayfa: insanlar neredeyse fark etmez, programlar geçemez.') }));
    }, { wide: true });
    return [...top(),
      c.failed && note('warn', t('The newest list of countries could not be downloaded. Gocker tries again every hour.', 'Güncel ülke listesi indirilemedi. Gocker her saat yeniden dener.')),
      card(t('For all sites', 'Bütün siteler için'), form({ names: { countries: 'mode' }, onsubmit: async (v) => { const next = all.get(v); await save({ countries: next }); toast(t('Saved', 'Kaydedildi')); refresh(); } }, all.nodes),
        h('p', { class: 'small muted', style: 'margin-top:1rem' }, f.you.country ? t('You are in {0} right now. ', 'Şu anda bağlandığınız ülke: {0}. ', country(f.you.country)) : '', t('Visitors with a VPN can get around this. The panel itself stays reachable from everywhere.', 'VPN kullananlar bunu aşabilir. Panelin kendisi her yerden erişilebilir kalır.'))),
      web.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Single sites', 'Tek tek siteler'))), h('div', { class: 'list' }, web.map((a) => { const own = s.apps[a.id]; return h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, a.name), h('div', { class: 'small muted break' }, [own?.countries ? rule(own.countries) : t('The same as for all sites', 'Bütün sitelerle aynı'), own?.check === 'always' && t('checks every browser', 'her tarayıcıyı denetler'), own?.check === 'never' && t('never checks browsers', 'tarayıcı denetlemez')].filter(Boolean).join(' · '))), btn(t('Change', 'Değiştir'), () => change(a), { kind: 's' })); }))),
      farBox('countries', items),
      h('div', { class: 'row small muted' }, c.at ? t('List of countries from {0}, renewed every day.', 'Ülke listesinin tarihi: {0}. Her gün yenilenir.', dateTime(c.at)) : t('The list of countries is downloaded as soon as you close something.', 'Ülke listesi, bir şeyi kapattığınız anda indirilir.'), btn(t('Renew now', 'Şimdi yenile'), fetchList, { kind: 's quiet', icon: 'restart' })),
    ];
  }

  async function ports() {
    const p = await get('/firewall/ports', { signal }), w = p.wall, skew = Date.now() - p.now;
    if (!p.possible && !w.on) return [...top(), note('', tx(p.problem)), p.missing && command('sudo apt install nftables', t('On Debian and Ubuntu:', 'Debian ve Ubuntu’da:')), h('p', { class: 'muted' }, t('The protection against attacks and the countries work without it.', 'Saldırı koruması ve ülke ayarları bu olmadan da çalışır.'))];
    const apply = async (next) => { await put('/firewall/ports', next); refresh(); };
    const keep = async () => { await post('/firewall/ports/keep'); toast(t('The rules stay', 'Kurallar kalıcı oldu')); refresh(); };
    const who = (r) => [r.from.length > 3 ? t('{0} networks', '{0} ağ', r.from.length) : r.from.join(', '), list(r.countries)].filter(Boolean).join(', ') || t('everybody', 'herkes');
    const edit = (r, i) => dialog(r ? t('Change rule', 'Kuralı değiştir') : t('New rule', 'Yeni kural'), (close) => {
      const pick = pickCountries([], r?.countries || []), kind = r?.countries.length ? 'countries' : r?.from.length ? 'from' : 'all';
      const from = h('div', { hidden: kind !== 'from' }, field('from', t('Addresses or networks', 'Adresler ya da ağlar'), { rows: 3, mono: true, value: (r?.from || []).join('\n'), placeholder: '203.0.113.10' })), lands = h('div', { hidden: kind !== 'countries' }, pick.box);
      return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
        const next = { ports: v.ports, proto: v.proto, allow: v.allow === 'yes', note: v.note, from: v.who === 'from' ? lines(v.from) : [], countries: v.who === 'countries' ? pick.get() : [] };
        if (v.who !== 'all' && !next.from.length && !next.countries.length) throw new Error(t('Choose at least one.', 'En az bir tane seçin.'));
        await put('/firewall/ports', { ...w, rules: r ? w.rules.map((x, n) => n === i ? next : x) : [...w.rules, next] }); close(); refresh();
      } },
      h('div', { class: 'cols' }, field('ports', t('Port', 'Port'), { value: r?.ports || '', placeholder: '5432', help: t('Also 80,443 or 8000-8010', '80,443 ya da 8000-8010 de olur') }), field('proto', t('Kind', 'Tür'), { value: r?.proto || 'tcp', options: [['tcp', 'TCP'], ['udp', 'UDP']] })),
      h('div', { class: 'cols' }, field('allow', t('What happens?', 'Ne olsun?'), { value: r && !r.allow ? 'no' : 'yes', options: [['yes', t('Let in', 'İzin ver')], ['no', t('Keep out', 'Engelle')]] }), field('who', t('Whom?', 'Kime?'), { value: kind, options: [['all', t('Everybody', 'Herkese')], ['from', t('Certain addresses', 'Belirli adreslere')], ['countries', t('Certain countries', 'Belirli ülkelere')]], onchange: (e) => { from.hidden = e.target.value !== 'from'; lands.hidden = e.target.value !== 'countries'; } })),
      from, lands, field('note', t('Note', 'Not'), { value: r?.note || '', maxlength: 60, placeholder: t('Optional', 'İsteğe bağlı') }));
    });
    const drop = async (i) => { if (await confirm(t('Delete this rule?', 'Bu kural silinsin mi?'), t('It applies at once, and is taken back after a minute unless you keep it.', 'Hemen uygulanır; onaylamazsanız bir dakika sonra geri alınır.'), t('Delete', 'Sil'), { danger: true })) await apply({ ...w, rules: w.rules.filter((_, n) => n !== i) }); };
    const move = (i) => { const rules = [...w.rules]; [rules[i - 1], rules[i]] = [rules[i], rules[i - 1]]; return apply({ ...w, rules }); };
    const off = async () => { if (await confirm(t('Open every port?', 'Bütün portlar açılsın mı?'), t('Every program on this machine can then be reached again, unless another firewall stands before it. Your rules are kept.', 'Bu makinedeki her programa yeniden erişilebilir, önünde başka bir güvenlik duvarı yoksa. Kurallarınız saklanır.'), t('Turn off', 'Kapat'), { danger: true })) await apply({ ...w, on: false }); };
    const known = p.presets.find((x) => JSON.stringify(x.wall) === JSON.stringify({ ...w, keys: x.wall.keys }));
    const start = async (x) => {
      if (w.on && !known && w.rules.length && !await confirm(tx(x.name), t('Your own rules are replaced.', 'Kendi kurallarınızın yerine geçer.'), t('Replace', 'Değiştir'))) return;
      await apply(x.wall);
    };
    const bar = h('div', { hidden: !p.until });
    if (p.until) {
      const left = h('strong', { class: 'num' }), count = () => { const s = Math.ceil((p.until + skew - Date.now()) / 1000); left.textContent = Math.max(0, s); if (s < -1) { clearInterval(timer); refresh(); } };
      const timer = setInterval(count, 500); count();
      signal.addEventListener('abort', () => clearInterval(timer));
      fill(bar, note('warn', h('div', { class: 'between' }, h('div', null, h('strong', null, t('Does everything still work?', 'Her şey hâlâ çalışıyor mu?')), h('p', null, t('Check that you still reach your server and your sites. Without your answer the earlier rules come back in this many seconds: ', 'Sunucunuza ve sitelerinize hâlâ ulaşabildiğinize bakın. Yanıt vermezseniz eski kuralların geri gelmesine kalan saniye: '), left)), btn(t('Yes, keep the rules', 'Evet, kurallar kalsın'), keep, { kind: 'primary' }))));
    }
    const inside = (n) => p.opened.some((o) => o.proto === 'tcp' && o.port === n) || w.rules.some((r) => r.allow && r.proto === 'tcp' && r.ports.split(',').some((x) => { const [a, b] = x.split('-').map(Number); return n >= a && n <= (b || a); }));
    const flags = form({ onsubmit: async (v) => apply({ ...w, rest: v.closed ? 'closed' : 'open', lan: v.lan, ping: v.ping, flood: v.flood, keys: v.keys }) },
      check('closed', t('Close every port without a rule', 'Kuralı olmayan bütün portları kapat'), w.rest === 'closed'), check('flood', t('Stop floods of connections', 'Bağlantı yağmurunu durdur'), w.flood, t('Also slows down whoever keeps guessing SSH passwords.', 'SSH parolası deneyip duranları da yavaşlatır.')),
      check('lan', t('The local network may reach everything', 'Yerel ağ her şeye erişebilsin'), w.lan), check('ping', t('Answer to ping', "Ping'e yanıt ver"), w.ping),
      check('keys', t('Keep apps away from the keys of this machine', 'Uygulamaları bu makinenin anahtarlarından uzak tut'), w.keys, t('Many cloud companies hand out keys and start scripts at an address inside the machine. Leave this off only when an app needs the role of the machine, for example to reach storage at AWS.', 'Birçok bulut şirketi, anahtarları ve başlangıç betiklerini makinenin içindeki bir adresten verir. Bunu yalnızca bir uygulama makinenin rolüne ihtiyaç duyuyorsa kapalı bırakın, örneğin AWS deposuna ulaşmak için.')));
    return [...top(w.on && btn(t('New rule', 'Yeni kural'), () => edit(), { icon: 'plus' })), bar,
      p.problem && note('bad', tx(p.problem)),
      h('section', { class: 'card stack' }, h('div', { class: 'between' }, h('div', { class: 'row' }, h('h2', null, t('Ports of this machine', 'Bu makinenin portları')), h('span', { class: 'tag ' + (w.on ? 'ok' : '') }, w.on ? t('On', 'Açık') : t('Off', 'Kapalı'))), w.on && btn(t('Turn off', 'Kapat'), off, { kind: 's quiet' })),
        h('p', { class: 'muted' }, t('Choose what fits. New rules are tried for a minute first, so you cannot lock yourself out. They also hold for ports of containers, and other firewalls such as ufw keep working.', 'Size uyanı seçin. Yeni kurallar önce bir dakika denenir, bu yüzden kendinizi dışarıda bırakamazsınız. Konteynerlerin portları için de geçerlidir; ufw gibi başka duvarlar çalışmaya devam eder.')),
        h('div', { class: 'choices' }, p.presets.map((x) => h('button', { type: 'button', class: 'choice', 'aria-pressed': String(x === known), onclick: (e) => { const b = e.currentTarget; b.disabled = true; start(x).catch((err) => toast(err.message, 'bad')).finally(() => { b.disabled = false; }); } }, h('span', null, h('strong', null, tx(x.name)), h('span', null, tx(x.help))))))),
      w.on && h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Rules', 'Kurallar')), h('span', { class: 'small muted' }, t('The first one that fits counts', 'Uyan ilk kural geçerlidir'))), h('div', { class: 'list' }, w.rules.map((r, i) => h('div', null, h('span', { class: 'tag ' + (r.allow ? 'ok' : 'bad') }, r.allow ? t('Let in', 'İzin') : t('Keep out', 'Engel')), h('div', { class: 'grow' }, h('strong', { class: 'break' }, r.ports + (r.proto === 'udp' ? ' (UDP)' : '')), h('div', { class: 'small muted break' }, [who(r), r.note].filter(Boolean).join(' · '))), i > 0 && btn(t('Up', 'Yukarı'), () => move(i), { kind: 's quiet' }), btn(t('Change', 'Değiştir'), () => edit(r, i), { kind: 's quiet' }), btn('', () => drop(i), { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }))),
        p.opened.map((o) => h('div', null, h('span', { class: 'tag ok' }, t('Let in', 'İzin')), h('div', { class: 'grow' }, h('strong', null, o.port + (o.proto === 'udp' ? ' (UDP)' : '')), h('div', { class: 'small muted break' }, t('Opened for {0}, on its Addresses page', '{0} için, onun Adresler sayfasında açıldı', o.app) + (o.from.length ? ' · ' + o.from.join(', ') : ''))))),
        h('div', null, h('span', { class: 'tag ' + (w.rest === 'closed' ? 'bad' : 'ok') }, w.rest === 'closed' ? t('Keep out', 'Engel') : t('Let in', 'İzin')), h('div', { class: 'grow' }, t('Everything else', 'Geri kalan her şey'))))),
      w.on && h('details', null, h('summary', null, t('More', 'Daha fazla')), flags),
      p.programs.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('What waits for connections here', 'Burada bağlantı bekleyenler'))), h('div', { class: 'list' }, p.programs.map((x) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'num' }, x.port), x.name && h('span', { class: 'muted' }, ' · ' + x.name)), w.on && (w.rest === 'open' || inside(x.port) ? h('span', { class: 'tag' }, t('Reachable', 'Erişilebilir')) : h('span', { class: 'tag ok' }, t('Closed', 'Kapalı'))))))),
      h('details', null, h('summary', null, t('If you ever lock yourself out', 'Kendinizi dışarıda bırakırsanız')), command('sudo gocker firewall off', t('Type this on the server itself, for example in your provider’s console:', 'Bunu sunucunun kendisinde yazın, örneğin sağlayıcınızın konsolunda:'))),
    ];
  }
}
