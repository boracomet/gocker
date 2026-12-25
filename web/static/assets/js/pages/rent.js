// Servers at companies that rent them out: opening one, how an order goes on, the accounts there, and deleting a server
// again. Nothing here costs money before somebody saw the price and pressed the button that says it.
import { get, post, patch, del } from '../api.js';
import { t, tx, lang, num, bytes, ago } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, choices, dialog, confirm, status, skeleton, toast, keepFocus } from '../ui.js';
import { icon } from '../icons.js';
import { can, go } from '../main.js';
import { direct } from './servers.js';

const GB = 2 ** 30, FIRST = 12; // so many sizes are shown until somebody asks for all
const STEPS = ['ordering', 'starting', 'meeting', 'preparing', 'ready'];

const money = (amount, currency, digits) => new Intl.NumberFormat(document.documentElement.lang, { style: 'currency', currency, maximumFractionDigits: digits }).format(amount);
const price = (o) => money(o.price.month, o.currency);
const monthly = (amount) => t('{0} a month', 'ayda {0}', amount);

let lands;
const land = (code) => { try { return (lands ??= new Intl.DisplayNames([lang()], { type: 'region' })).of(code); } catch { return ''; } }; // '' = the company does not say
const where = (p) => { const l = land(p.country); return l && !p.name.includes(l) ? `${p.name}, ${l}` : p.name; };
// near guesses from the time zone of this browser which place is closest: in the same country, else on the same continent.
function near(places) {
  const mine = new Intl.DateTimeFormat().resolvedOptions().timeZone || '';
  const zones = (p) => { try { const l = new Intl.Locale('und', { region: p.country }); return l.getTimeZones?.() || l.timeZones || []; } catch { return []; } };
  return places.find((p) => zones(p).includes(mine)) || places.find((p) => zones(p).some((z) => z.split('/')[0] === mine.split('/')[0])) || places[0];
}

const specs = (s) => [s.cores === 1 ? t('1 core', '1 çekirdek') : t('{0} cores', '{0} çekirdek', num(s.cores)), t('{0} memory', '{0} bellek', bytes(s.memory)), t('{0} disk', '{0} disk', bytes(s.disk))].join(', ');
const kind = (s) => [s.name, s.arch === 'arm64' ? 'ARM' : 'Intel / AMD', s.own ? t('cores only for you', 'yalnızca size ait çekirdekler') : t('shared cores', 'paylaşılan çekirdekler')].join(' · ');

const rents = (c) => c.servers !== false; // some companies only keep domains
const whose = (r, x) => r.companies.find((c) => c.id === x.company)?.name || x.company;
export const bill = (r, o) => [whose(r, o), monthly(price(o))].join(' · ');

const stuck = (o) => !!tx(o.problem), unlisted = (o) => o.state === 'ready' && !o.listed;
export const moving = (o) => o.state !== 'ready' && !stuck(o);
const sign = (o) => status(...(stuck(o) ? ['warn', t('Waits for you', 'Sizi bekliyor')] : unlisted(o) ? ['warn', t('Still costs money', 'Hâlâ ücret işliyor')]
  : o.state === 'ready' ? ['ok', t('Ready', 'Hazır')] : ['busy', o.state === 'leaving' ? t('Being deleted', 'Siliniyor') : t('Being opened', 'Açılıyor')]));
const doing = (o, who) => ({
  ordering: t('{0} is opening the server.', '{0} sunucuyu açıyor.', who),
  starting: t('The server is starting for the first time.', 'Sunucu ilk kez başlıyor.'),
  meeting: t('The panel waits until the server answers and proves that it is the one you ordered.', 'Panel, sunucunun yanıt vermesini ve sipariş ettiğiniz sunucu olduğunu kanıtlamasını bekliyor.'),
  preparing: t('Docker is being installed there. It runs your apps.', 'Oraya Docker kuruluyor. Uygulamalarınızı o çalıştırır.'),
  ready: t('The server is ready.', 'Sunucu hazır.'),
  leaving: t('{0} is deleting the server.', '{0} sunucuyu siliyor.', who),
}[o.state] || o.state);

// news says how an order stands, in a few words or with everything a person needs who has to decide something.
const news = (o, who) => (stuck(o) ? note('bad', h('p', null, tx(o.problem)))
  : unlisted(o) ? note('warn', h('strong', null, t('This server still costs money.', 'Bu sunucu için hâlâ ücret işliyor.')), h('p', null, t('It is no longer in your list, but it still exists at {0} and costs {1} a month until you delete it.', 'Artık listenizde yok, ama {0} şirketinde hâlâ duruyor ve siz silene kadar ayda {1} tutuyor.', who, price(o))))
    : h('p', { class: 'muted' }, doing(o, who)));

// sure asks for the name of the server first. It answers true when the person typed it and act went well.
const sure = (o, title, button, text, act) => dialog(title, (close) => form({ danger: true, label: button, footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
  if (v.name.trim() !== o.name) throw Object.assign(new Error(t('This is not the name of the server.', 'Sunucunun adı bu değil.')), { field: 'name' });
  await act({ name: o.name });
  close(true);
} }, text, field('name', t('To confirm, type the name of the server: {0}', 'Onaylamak için sunucunun adını yazın: {0}', o.name), { required: true, autocomplete: 'off' })));

// erase deletes a server at its company. Where there never was one to reach, one question is enough.
async function erase(o, who, changed) {
  const title = t('Delete {0} at {1}?', '{1} şirketindeki {0} silinsin mi?', o.name, who), button = t('Delete', 'Sil'), act = (body) => del('/rent/orders/' + o.id, { body });
  if (o.address) {
    if (!await sure(o, title, button, [
      h('p', null, t('The server and everything on it are deleted for good, and then it costs nothing any more. Backups that {0} made of it automatically may be deleted too.', 'Sunucu, üzerindeki her şeyle birlikte kalıcı olarak silinir ve ondan sonra ücret işlemez. {0} şirketinin ondan otomatik olarak aldığı yedekler de silinebilir.', who)),
      h('p', null, t('What somebody added by hand at {0} stays there and goes on costing money, such as snapshots, extra disks and reserved addresses.', '{0} şirketinde elle eklenenler orada kalır ve ücretlendirilmeye devam eder: örneğin anlık görüntüler (snapshot), ek diskler ve ayrılmış adresler.', who))], act)) return;
  } else {
    if (!await confirm(title, t('Whatever {0} has opened for it so far is deleted too, so that it costs nothing.', '{0} bunun için şimdiye kadar ne açtıysa o da silinir, böylece ücret işlemez.', who), button, { danger: true })) return;
    await act({ name: o.name });
  }
  await changed({ ...o, state: 'leaving', problem: null });
}

async function forget(o, who, changed) {
  const text = note('warn', t('Gocker only takes it out of this list. If the server still exists at {0}, it goes on costing money until you delete it there yourself.', 'Gocker onu yalnızca bu listeden çıkarır. Sunucu {0} şirketinde hâlâ duruyorsa, onu orada kendiniz silene kadar ücret işlemeye devam eder.', who));
  if (!await sure(o, t('Forget {0}?', '{0} unutulsun mu?', o.name), t('Forget', 'Unut'), text, (body) => post(`/rent/orders/${o.id}/forget`, body))) return;
  toast(t('Removed', 'Kaldırıldı'));
  await changed();
}

// acts are the buttons of an order that waits for a person. A company this version does not know can delete nothing.
const acts = (r, o, who, changed) => h('div', { class: 'row' },
  stuck(o) && btn(t('Try again', 'Tekrar dene'), async () => changed((await post(`/rent/orders/${o.id}/retry`)).item), { kind: 's primary', icon: 'restart' }),
  o.state !== 'leaving' && btn(t('Delete', 'Sil'), () => erase(o, who, changed), { kind: 's danger' }),
  (o.state === 'leaving' || unlisted(o) || !r.companies.some((c) => c.id === o.company)) && btn(t('Forget', 'Unut'), () => forget(o, who, changed), { kind: 's quiet' }));

// above shows, over the list of servers, the orders that are under way, wait for a person or cost money unseen.
export const above = (r, changed) => r.orders.filter((o) => moving(o) || stuck(o) || unlisted(o)).map((o) => {
  const who = whose(r, o);
  return h('section', { class: 'card stack-s' }, h('div', { class: 'between' }, h('h3', { class: 'break' }, h('a', { href: '#/servers/rent/' + o.id }, o.name)), sign(o)),
    h('p', { class: 'small muted break' }, [who, where(o.place), monthly(price(o))].join(' · ')), news(o, who),
    moving(o) ? h('div', null, btn(t('See how it goes', 'Nasıl gittiğine bak'), null, { kind: 's', href: '#/servers/rent/' + o.id })) : acts(r, o, who, changed));
});

// watch draws the orders. While one is under way and somebody looks, it asks every three seconds how that one goes on;
// otherwise it asks nothing. draw gets the state, a function for whoever changed something, and whether the panel is silent.
export function watch(signal, r, draw) {
  let timer, seq = 0, drawn = '';
  const show = (x, silent = false) => {
    for (const o of r.orders) if (o.state === 'leaving' && moving(o) && !x.orders.some((n) => n.id === o.id)) toast(t('{0} is deleted and costs nothing any more.', '{0} silindi, artık ücret işlemiyor.', o.name));
    r = x;
    clearTimeout(timer);
    if (r.orders.some(moving)) timer = setTimeout(ask, 3000);
    const now = JSON.stringify([r, silent]);
    if (now !== drawn) { drawn = now; draw(r, changed, silent); }
  };
  const ask = async () => {
    if (document.hidden) return;
    const my = ++seq;
    let silent = false;
    const x = await get('/rent', { signal }).catch((e) => { silent = !e.status || e.status >= 500; return r; });
    if (my === seq && !signal.aborted) show(x, silent);
  };
  const changed = (item) => { if (item) show({ ...r, orders: r.orders.map((o) => (o.id === item.id ? item : o)) }); return ask(); };
  document.addEventListener('visibilitychange', () => { if (!document.hidden && r.orders.some(moving)) ask(); }, { signal });
  signal.addEventListener('abort', () => clearTimeout(timer));
  show(r);
}

// leave is the last card on the page of a server that was opened here: there are two ways to get rid of it.
export const leave = (r, o, busy, takeOut) => h('section', { class: 'card flush' }, h('h2', null, t('Remove this server', 'Bu sunucuyu kaldır')), h('div', { class: 'list' },
  busy && h('p', { class: 'muted' }, t('Move or delete its apps first.', 'Önce uygulamalarını taşıyın ya da silin.')),
  [[t('Delete it at {0}', '{0} şirketinde sil', whose(r, o)), t('With everything on it. You are asked once more before that.', 'Üzerindeki her şeyle birlikte. Silinmeden önce size bir kez daha sorulur.'), btn(t('Delete', 'Sil'), () => erase(o, whose(r, o), () => go('/servers')), { kind: 'danger', disabled: busy })],
    [t('Only take it out of Gocker', 'Yalnızca Gocker’dan çıkar'), t('It stays at {0} with everything on it and goes on costing {1} a month there.', 'Üzerindeki her şeyle {0} şirketinde kalır ve orada ayda {1} tutmaya devam eder.', whose(r, o), price(o)), btn(t('Take it out', 'Çıkar'), takeOut, { disabled: busy })],
  ].map(([title, text, button]) => h('div', null, h('div', { class: 'grow' }, h('strong', null, title), h('div', { class: 'small muted' }, text)), button))));

// What a key consists of and how it is made stands in the file of each company. The page for domains uses this too.
// keyParts are the steps to a key and the questions for it. main is what the page is about, 'servers' or 'names'. Where a
// company does both, a switch adds what a key for both needs; both tells how it stands at first.
export function keyParts(c, main, both) {
  const other = main === 'names' ? 'servers' : 'names', help = h('div', { class: 'stack' });
  const fields = c.fields.map((f) => [f.only, field('key_' + f.id, tx(f.label), { help: tx(f.help), placeholder: f.example, mono: true, required: true, autocomplete: 'off', ...(f.long ? { rows: 6 } : f.secret ? { type: 'password' } : {}) })]);
  const draw = (all) => {
    const on = (use) => !use || use === main || all;
    const rights = [on('servers') && c.rights, on('names') && c.namesRights].filter(Boolean).join('&');
    fill(help, h('div', null, btn(t('Open the page at {0}', '{0} sayfasını aç', c.name), null, { href: c.make + (rights && '?' + rights), target: '_blank', icon: 'open', kind: 's' })),
      h('ol', { class: 'steps' }, c.steps.filter((s) => on(s.only)).map((s) => h('li', null, h('p', null, tx(s.text))))));
    for (const [only, f] of fields) { f.hidden = !on(only); f.querySelector('input, textarea').disabled = !on(only); }
  };
  const more = c.servers && c.names && (other === 'names' || can('servers.manage')) && check('both', main === 'names' ? t('This key should also open servers', 'Bu anahtar sunucu da açsın') : t('This key should also look after domains', 'Bu anahtar alan adlarıyla da ilgilensin'), both, t('The steps then show what it needs for both.', 'Adımlar o zaman ikisi için de gerekenleri gösterir.'));
  if (more) more.querySelector('input').onchange = (e) => draw(e.target.checked);
  draw(more && both);
  return { help, fields: [more, fields.map(([, f]) => f)] };
}
export const keyNames = (c) => ({ key: 'key_' + c.fields[0]?.id, ...Object.fromEntries(c.fields.map((f) => [f.id, 'key_' + f.id])) });
export const keyOf = (c, v) => Object.fromEntries(c.fields.flatMap((f) => { const x = v['key_' + f.id]; return x === undefined ? [] : [[f.id, x.trim()]]; })); // without what was not asked
// keyTold says what a new key turned out to be good for.
export const keyTold = (c, main, { item, can }, text) => toast([text + (can.length ? '.' : ''), ...can.map(tx)].join(' '), can.length && !item[main] ? 'bad' : '');
export const keyKept = (c) => h('p', { class: 'small muted' }, c.names ? t('The key is kept encrypted on this machine and only used for servers and domains you set up here.', 'Anahtar bu makinede şifreli saklanır ve yalnızca burada kurduğunuz sunucular ve alan adları için kullanılır.')
  : t('The key is kept encrypted on this machine and only used for servers you open here.', 'Anahtar bu makinede şifreli saklanır ve yalnızca burada açtığınız sunucular için kullanılır.'));

export function newKey(a, c, done, main = 'servers') {
  const key = keyParts(c, main, a[main === 'names' ? 'servers' : 'names']);
  return dialog(t('Another key for {0}', '{0} için başka bir anahtar', a.name), (close) => form({ footClass: 'dlg-foot', names: keyNames(c), cancel: () => close(), onsubmit: async (v) => {
    const got = await patch('/rent/accounts/' + a.id, { key: keyOf(c, v), names: main === 'names' });
    close(); keyTold(c, main, got, t('Saved', 'Kaydedildi')); await done();
  } }, key.help, key.fields, keyKept(c)), { sticky: true });
}

export const rename = (a, done) => dialog(t('Rename {0}', '{0} adını değiştir', a.name), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
  await patch('/rent/accounts/' + a.id, { name: v.name });
  close(); toast(t('Saved', 'Kaydedildi')); await done();
} }, field('name', t('Name in the panel', 'Paneldeki adı'), { value: a.name, maxlength: 60, required: true })));

async function drop(a, who, done) {
  if (!await confirm(t('Forget {0}?', '{0} unutulsun mu?', a.name), t('Gocker deletes its key here. Your account at {0} stays as it is; you can take the key back there as well.', 'Gocker buradaki anahtarını siler. {0} hesabınız olduğu gibi kalır; anahtarı orada da geçersiz kılabilirsiniz.', who) + (a.zones.length ? ' ' + t('Gocker then no longer changes the DNS of your domains there.', 'Gocker artık oradaki alan adlarınızın DNS kayıtlarını değiştirmez.') : ''), t('Forget', 'Unut'), { danger: true })) return;
  await del('/rent/accounts/' + a.id);
  toast(t('Removed', 'Kaldırıldı')); await done();
}

// accounts lists the keys that open servers.
export function accounts(r, changed) {
  const rows = r.accounts.flatMap((a) => { const c = r.companies.find((x) => x.id === a.company); return c && rents(c) ? [[a, c]] : []; });
  return rows.length > 0 && h('section', { class: 'card flush' }, h('h2', null, t('Accounts at companies', 'Şirketlerdeki hesaplar')), h('div', { class: 'list' }, rows.map(([a, c]) => h('div', null, icon('key'),
    h('div', { class: 'grow' }, h('strong', { class: 'break' }, a.name), h('div', { class: 'small muted break' }, [a.name !== c.name && c.name, !a.servers && t('so far only for domains', 'şimdilik yalnızca alan adları için'), t('connected {0}', 'bağlandı: {0}', ago(a.createdAt))].filter(Boolean).join(' · '))),
    btn(t('Rename', 'Yeniden adlandır'), () => rename(a, changed), { kind: 's', aria: t('Rename {0}', '{0} adını değiştir', a.name) }), btn(t('Another key', 'Başka anahtar'), () => newKey(a, c, changed), { kind: 's', aria: t('Another key for {0}', '{0} için başka bir anahtar', a.name) }),
    btn('', () => drop(a, c.name, changed), { kind: 'quiet icon s', icon: 'trash', aria: t('Forget {0}', '{0} hesabını unut', a.name) })))));
}

// word is what an order is called until it has an ID. randomUUID is missing where the panel is opened without https.
const word = () => crypto.randomUUID?.() || Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('');

export default async function rent({ params, signal }) {
  const r = await get('/rent', { signal });
  if (params.id) return order(r, params.id, signal);
  const { items } = await get('/servers', { signal });
  const top = head(t('Open a new server', 'Yeni sunucu aç'), t('Gocker opens it at a company you choose, through your own account there, and sets it up. The company sends you the bill.', 'Gocker onu seçtiğiniz bir şirkette, oradaki kendi hesabınızla açar ve kurar. Faturayı size şirket gönderir.'), null, ['#/servers', t('Servers', 'Sunucular')]);
  const body = h('div', { class: 'stack-l' });
  let company, account, offers, wish, once, signed, sent, step = 0; // sent is an order nobody knows the answer to

  const title = (text) => h('h2', { tabindex: '-1' }, text);
  const turn = (...c) => { step++; fill(body, c); if (body.isConnected) { scrollTo(0, 0); body.querySelector('h2')?.focus({ preventScroll: true }); } };
  const back = (text, fn) => h('div', null, btn(text, fn, { kind: 'quiet s', icon: 'back' }));
  const toStart = () => back(t('Another company', 'Başka bir şirket'), start);

  function start() {
    const open = r.companies.filter(rents), has = (c) => r.accounts.filter((a) => a.company === c.id);
    turn(h('section', { class: 'stack' }, title(t('At which company?', 'Hangi şirkette?')), choices('company', t('At which company?', 'Hangi şirkette?'), [
      ...open.flatMap((c) => has(c).map((a) => ({ value: a.id, icon: 'check', title: c.name, text: t('Connected: {0}', 'Bağlı: {0}', a.name) }))),
      ...open.filter((c) => !has(c).length).map((c) => ({ value: c.id, icon: 'cloud', title: c.name })),
    ], null, (v) => { const a = r.accounts.find((x) => x.id === v); return a ? enter(a) : connect(open.find((c) => c.id === v)); })));
  }

  function connect(c) {
    const key = keyParts(c, 'servers');
    turn(toStart(), h('section', { class: 'card' }, title(t('Connect your account at {0}', '{0} hesabınızı bağlayın', c.name)), tx(c.note) && h('p', { class: 'muted', style: 'margin-bottom:1.1rem' }, tx(c.note)), h('div', { class: 'grid two' }, key.help,
      form({ label: t('Connect', 'Bağla'), names: keyNames(c), onsubmit: async (v) => {
        const mine = step;
        try {
          const got = await post('/rent/accounts', { company: c.id, name: v.name, key: keyOf(c, v) }), { item } = got;
          r.accounts.push(item);
          keyTold(c, 'servers', got, t('Connected to {0}', '{0} bağlandı', c.name));
          if (mine === step) await enter(item);
        } catch (e) {
          if (e.code === 'account_known') r.accounts = (await get('/rent', { signal })).accounts; // it may be from a first try whose answer got lost
          throw e;
        }
      } }, key.fields, r.accounts.some((a) => a.company === c.id) && field('name', t('Name in the panel', 'Paneldeki adı'), { maxlength: 60, help: t('So that you can tell your accounts there apart.', 'Oradaki hesaplarınızı birbirinden ayırabilmeniz için.') }), keyKept(c)))));
  }

  // ask gets what can be opened, and answers false when the person went somewhere else in the meantime.
  async function ask(fresh) {
    const mine = step, x = await get(`/rent/accounts/${account.id}/offers${fresh ? '?fresh=1' : ''}`, { signal });
    if (mine === step) offers = x;
    return mine === step;
  }

  async function enter(a) {
    account = a;
    company = r.companies.find((c) => c.id === a.company);
    wish = { direct: true };
    turn(toStart(), h('section', { class: 'card stack' }, title(company.name), h('p', { class: 'muted' }, t('Asking {0} what can be opened right now…', '{0} şirketine şu anda nelerin açılabildiği soruluyor…', company.name)), skeleton()));
    const mine = step;
    try { if (await ask()) pick(); } catch (e) {
      if (e.name === 'AbortError' || mine !== step) return;
      turn(toStart(), h('section', { class: 'card stack' }, title(company.name), note('bad', e.message), h('div', { class: 'row' }, btn(t('Try again', 'Tekrar dene'), () => enter(a), { icon: 'restart' }), btn(t('Use another key', 'Başka bir anahtar kullan'), () => newKey(a, company, () => enter(a))))));
    }
  }

  // pick asks for everything a server needs. Every question already has an answer, so that nobody has to know them all.
  // problem is an error of the last step; the form shows it at its field, like one of its own.
  function pick(problem) {
    const { currency, sizes, systems } = offers, places = offers.places.filter((p) => sizes.some((s) => s.prices[p.id]?.month));
    if (!places.length || !systems.length) return turn(toStart(), h('section', { class: 'card stack' }, title(company.name), h('p', { class: 'muted' }, t('{0} has nothing at the moment that this account could open.', '{0} şu anda bu hesapla açılabilecek bir şey sunmuyor.', company.name))));
    if (!places.some((p) => p.id === wish.place)) wish.place = near(places).id;
    let least = 0, all = false;
    const big = (s, gb) => s.memory >= gb * GB * 0.95; // some companies count a little less than they write
    const cost = (s) => s.prices[wish.place]?.month, here = () => sizes.filter(cost).sort((a, b) => cost(a) - cost(b) || b.memory - a.memory);
    const filter = h('div'), count = h('p', { class: 'small muted', role: 'status' }), list = h('div', { class: 'stack-s' }), hint = h('div', { role: 'status' });
    const tell = () => fill(hint, sizes.find((s) => s.id === wish.size).arch === 'arm64' && note('', t('This size has an ARM processor. Many apps run on it, but some images only exist for Intel and AMD (amd64) and do not start there.', 'Bu boyutta ARM işlemci var. Birçok uygulama onda çalışır, ama bazı imajlar yalnızca Intel ve AMD (amd64) için vardır ve orada başlamaz.')));
    const draw = () => {
      const fit = here().filter((s) => big(s, least));
      if (!fit.some((s) => s.id === wish.size)) wish.size = (fit.find((s) => big(s, 2) && s.arch !== 'arm64') || fit.find((s) => big(s, 2)) || fit[0]).id;
      count.textContent = t('Sizes here: {0}. The cheapest comes first.', 'Buradaki boyut sayısı: {0}. En ucuzu başta.', num(fit.length));
      const part = all ? fit : fit.filter((s, i) => i < FIRST || s.id === wish.size);
      fill(list, choices('size', t('Size', 'Boyut'), part.map((s) => ({ value: s.id, title: monthly(money(cost(s), currency)), text: [specs(s), h('br'), kind(s)] })), wish.size, (v) => { wish.size = v; tell(); }),
        part.length < fit.length && h('div', null, btn(t('Show all {0}', 'Tümünü göster ({0})', num(fit.length)), () => { all = true; draw(); list.querySelector('[aria-checked=true]').focus(); }, { kind: 's' })));
      tell();
    };
    const redo = () => {
      const now = here(), steps = [];
      for (let gb = 2; now.some((s) => big(s, gb)); gb *= 2) if (!now.every((s) => big(s, gb))) steps.push([gb, t('At least {0}', 'En az {0}', bytes(gb * GB))]);
      if (!steps.some(([gb]) => gb === least)) least = 0;
      fill(filter, now.length > FIRST && steps.length > 0 && field('memory', t('Memory', 'Bellek'), { value: least, options: [[0, t('Any amount', 'Fark etmez')], ...steps], onchange: (e) => { least = Number(e.target.value); all = false; draw(); } }));
      filter.hidden = !filter.firstChild;
      draw();
    };
    const used = (n) => [...items, ...r.orders].some((x) => x.name.toLowerCase() === n.toLowerCase());
    const free = () => { const n = places.find((p) => p.id === wish.place).name.slice(0, 55); let out = n; for (let i = 2; used(out); i++) out = `${n} ${i}`; return out; };
    const name = field('name', t('Name in the panel', 'Paneldeki adı'), { value: wish.name ?? free(), maxlength: 60, required: true, oninput: () => { wish.typed = true; } });
    const byLand = [...places].sort((a, b) => land(a.country).localeCompare(land(b.country), lang()) || a.name.localeCompare(b.name, lang()));
    redo();
    const questions = form({ label: t('Continue', 'Devam'), onsubmit: (v) => {
      if (problem) { const e = problem; problem = null; throw e; }
      const n = v.name.trim(), wrong = (text) => { throw Object.assign(new Error(text), { field: 'name' }); };
      if (!n) wrong(t('Give the server a name of up to 60 characters.', 'Sunucuya en çok 60 karakterlik bir ad verin.'));
      if (used(n)) wrong(t('Another server already has this name.', 'Bu adı başka bir sunucu kullanıyor.'));
      Object.assign(wish, { name: n, system: v.system, direct: v.direct });
      last();
    } }, h('div', { class: 'row small muted' }, h('span', { class: 'break' }, [company.name, account.name !== company.name && account.name].filter(Boolean).join(' · ')), btn(t('Use another account', 'Başka bir hesap kullan'), () => connect(company), { kind: 'quiet s' })),
    field('place', t('Place', 'Yer'), { value: wish.place, options: byLand.map((p) => [p.id, where(p)]), help: t('The nearer to your visitors, the faster your sites open.', 'Ziyaretçilerinize ne kadar yakınsa siteleriniz o kadar hızlı açılır.'), onchange: (e) => { wish.place = e.target.value; if (!wish.typed) name.querySelector('input').value = free(); redo(); } }),
    h('div', { class: 'stack-s' }, h('span', { class: 'legend' }, t('Size', 'Boyut')), company.net && h('p', { class: 'small muted' }, t('These prices are without tax. Tax comes on top.', 'Bu fiyatlara vergi dahil değildir. Vergi ayrıca eklenir.')), filter, count, list, hint),
    field('system', t('System', 'Sistem'), { value: wish.system, options: systems.map((s) => [s.id, s.name]), help: t('If you are not sure, leave it as it is.', 'Emin değilseniz olduğu gibi bırakın.') }), name, direct(wish.direct));
    turn(toStart(), h('section', { class: 'card stack' }, title(t('Choose the server', 'Sunucuyu seçin')), questions));
    if (problem) questions.requestSubmit();
  }

  // last shows once more what is opened and what it costs. Only its button spends money.
  function last(changed) {
    const by = (id) => (x) => x.id === id, place = offers.places.find(by(wish.place)), size = offers.sizes.find(by(wish.size)), system = offers.systems.find(by(wish.system));
    const cost = size.prices[place.id], month = money(cost.month, offers.currency);
    const wanted = { account: account.id, name: wish.name, place: place.id, size: size.id, system: system.id, direct: wish.direct, price: cost, currency: offers.currency };
    // The same wish keeps its word, also after a broken connection: a second try never opens a second server.
    if (signed !== JSON.stringify(wanted)) { signed = JSON.stringify(wanted); once = word(); }
    const row = (name, value, more) => [h('dt', null, name), h('dd', { class: 'break' }, value, more && h('div', { class: 'small muted' }, more))];
    turn(back(t('Change something', 'Bir şeyi değiştir'), pick), h('section', { class: 'card stack' }, title(t('A last look before it costs money', 'Ücret işlemeye başlamadan son bir bakış')), changed && note('warn', changed), h('dl', { class: 'kv' },
      row(t('Name', 'Ad'), wish.name), row(t('Company', 'Şirket'), company.name, account.name !== company.name && account.name), row(t('Place', 'Yer'), where(place)), row(t('Size', 'Boyut'), specs(size), kind(size)), row(t('System', 'Sistem'), system.name),
      row(t('Visitors', 'Ziyaretçiler'), wish.direct ? t('come directly to this server', 'doğrudan bu sunucuya gelir') : t('come through the panel\'s machine', 'panelin makinesinden geçer')),
      row(t('Price', 'Fiyat'), h('strong', null, monthly(month)), [cost.hour && t('{0} an hour', 'saatte {0}', money(cost.hour, offers.currency, 4)), company.net && t('without tax, which comes on top', 'vergi hariç, ayrıca eklenir')].filter(Boolean).join(', '))),
    note('', h('strong', null, t('{0} bills you for this, not Gocker.', 'Bunun faturasını Gocker değil, {0} gönderir.', company.name)), h('p', null, t('From the moment it is opened it costs money until you delete it, also while it is switched off.', 'Açıldığı andan itibaren siz silene kadar ücret işler, sunucu kapalıyken de.')), tx(company.note) && h('p', null, tx(company.note))),
    form({ label: t('Open the server for {0} a month', 'Sunucuyu ayda {0} karşılığında aç', month), onsubmit: async () => {
      const mine = step;
      try {
        // Somebody who changes the wish after a lost answer must not pay for two servers without knowing.
        if (sent && sent.once !== once) {
          const first = (await get('/rent', { signal })).orders.find((o) => o.name === sent.name && o.account === sent.account);
          if (first) { toast(t('Your order for {0} had arrived, only the answer got lost. Nothing else was ordered.', '{0} siparişiniz ulaşmıştı, yalnızca yanıtı kaybolmuştu. Başka bir şey sipariş edilmedi.', first.name)); return go('/servers/rent/' + first.id); }
        }
        sent = { ...wanted, once };
        const { item } = await post('/rent/orders', sent);
        if (!signal.aborted) go('/servers/rent/' + item.id);
      } catch (e) {
        if (e.status === 400 || e.status === 409) sent = null; // a clear no
        if (e.name !== 'AbortError' && (mine !== step || signal.aborted)) return toast(e.message, 'bad'); // the form is not there any more
        await refused(e, month);
      }
    } })));
  }

  async function refused(e, was) {
    e.field ||= { name_taken: 'name', system_gone: 'system' }[e.code];
    if (['price_changed', 'sold_out', 'system_gone'].includes(e.code)) {
      if (!await ask(true)) return;
      const cost = offers.sizes.find((s) => s.id === wish.size)?.prices[wish.place]?.month;
      if (e.code !== 'price_changed') return pick(e);
      if (!cost || !offers.systems.some((s) => s.id === wish.system)) return pick(new Error(t('This can no longer be opened like that. Please choose again.', 'Bu artık böyle açılamıyor. Lütfen yeniden seçin.')));
      const now = money(cost, offers.currency);
      return last(now === was ? e.message : t('The price has changed in the meantime: it was {0} a month and is {1} now. Please decide again.', 'Fiyat bu arada değişti: ayda {0} idi, şimdi {1}. Lütfen yeniden karar verin.', was, now));
    }
    if (['name', 'place', 'size', 'system'].includes(e.field)) return pick(e);
    if (!e.status || e.status >= 500) e.message += ' ' + t('You can press the button again. That never opens a second server.', 'Düğmeye yeniden basabilirsiniz. Bu asla ikinci bir sunucu açmaz.');
    throw e;
  }

  start();
  return [top, body];
}

// steps shows the way of an order: what is done, what is going on right now, and what still comes.
function steps(o, who, now) {
  const at = STEPS.indexOf(o.state), names = [t('Order at {0}', '{0} siparişi', who), t('First start', 'İlk açılış'), t('Check that it is your server', 'Sunucunun sizin olduğunu doğrulama'), t('Install Docker', 'Docker kurulumu'), t('Ready', 'Hazır')];
  return card(t('Opening the server', 'Sunucunun açılışı'), h('ol', { class: 'steps' }, names.map((name, i) => h('li', { class: i < at ? 'done' : '', 'aria-current': i === at ? 'step' : undefined },
    h('div', { class: 'stack-s' }, h('div', { class: 'row' }, h('h3', { class: i > at ? 'muted' : '' }, name), i === at && sign(o)), i === at && now)))),
  moving(o) && h('p', { class: 'muted', style: 'margin-top:1.3rem' }, t('All of this usually takes a few minutes. You can leave this page: it goes on by itself, and you find it again under Servers.', 'Hepsi genellikle birkaç dakika sürer. Bu sayfadan çıkabilirsiniz: iş kendiliğinden devam eder ve onu Sunucular altında yeniden bulursunuz.')));
}

const ready = (o) => card(t('The server is ready', 'Sunucu hazır'), h('p', { class: 'muted', style: 'margin-bottom:1rem' }, t('It is in your list of servers now, and apps can run there.', 'Artık sunucu listenizde ve orada uygulama çalışabilir.')), h('div', { class: 'row' },
  can('apps.create') && btn(t('Put an app online here', 'Burada bir uygulama yayına al'), null, { kind: 'primary', icon: 'plus', href: '#/apps/new?on=' + o.server }), btn(t('To the server', 'Sunucuya git'), null, { href: '#/servers/' + o.server })));

// order is the page of one order: which step it is at or what stopped it, and what was ordered.
function order(r, id, signal) {
  const find = (x) => x.orders.find((o) => o.id === id), first = find(r);
  if (!first) throw Object.assign(new Error(t('This server is not in the list any more.', 'Bu sunucu artık listede yok.')), { status: 404 });
  const body = h('div', { class: 'stack-l' }), said = h('div', { class: 'sr', role: 'status', 'aria-live': 'polite' }); // stays in place: only a change inside it is read out
  watch(signal, r, (x, changed, silent) => {
    const o = find(x);
    if (!o) return go('/servers');
    const who = whose(x, o), account = x.accounts.find((a) => a.id === o.account)?.name, refocus = keepFocus(body);
    const now = [news(o, who), !moving(o) && acts(x, o, who, changed)];
    said.textContent = tx(o.problem) || (unlisted(o) ? t('This server still costs money.', 'Bu sunucu için hâlâ ücret işliyor.') : doing(o, who));
    fill(body, silent && note('warn', t('Gocker is not answering at the moment. This page goes on by itself.', 'Gocker şu anda yanıt vermiyor. Bu sayfa kendiliğinden devam eder.')),
      o.state === 'ready' && !stuck(o) && !unlisted(o) ? ready(o) : o.state !== 'ready' && STEPS.includes(o.state) ? steps(o, who, now) : card(null, h('div', { class: 'stack' }, sign(o), now)),
      card(null, h('dl', { class: 'kv' }, [
        [t('Company', 'Şirket'), [who, account !== who && account].filter(Boolean).join(' · ')], [t('Place', 'Yer'), where(o.place)], [t('Size', 'Boyut'), [specs(o.size), h('div', { class: 'small muted' }, kind(o.size))]], [t('System', 'Sistem'), o.system.name],
        [t('Price', 'Fiyat'), [monthly(price(o)), h('div', { class: 'small muted' }, t('The price on the day you ordered it.', 'Sipariş ettiğiniz günkü fiyat.'))]], o.address && [t('Address', 'Adres'), o.address], [t('Ordered', 'Sipariş zamanı'), ago(o.createdAt)],
      ].filter(Boolean).map(([k, v]) => [h('dt', null, k), h('dd', { class: 'break' }, v)])),
      moving(o) && o.state !== 'leaving' && h('div', { style: 'margin-top:1.1rem' }, btn(t('Stop and delete it', 'Vazgeç ve sil'), () => erase(o, who, changed), { kind: 's danger' }))));
    refocus();
  });
  return [head(first.name, null, null, ['#/servers', t('Servers', 'Sunucular')]), said, body];
}
