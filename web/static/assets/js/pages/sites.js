// Sites: addresses that are checked again and again, and names that lead somewhere else.
import { get, post, put, del } from '../api.js';
import { t, tx, ago, clock, dateTime, duration, num, percent } from '../i18n.js';
import { h, fill, btn, card, head, note, empty, form, field, check, confirm, dialog, status, chart, skeleton, tabs, toast } from '../ui.js';
import { can } from '../main.js';
import { certTerms } from '../parts.js';

const every = () => [[30, t('30 seconds', '30 saniye')], [60, t('1 minute', '1 dakika')], [300, t('5 minutes', '5 dakika')], [900, t('15 minutes', '15 dakika')], [3600, t('1 hour', '1 saat')]];
const ms = (v) => t('{0} ms', '{0} ms', num(v));
const share = (up) => up < 0 ? '–' : percent(Math.floor(up * 10) / 10); // 99.96 is not 100
const mood = (c) => !c.enabled ? status('', t('Paused', 'Duraklatıldı')) : c.status === 'down' ? status('bad', t('Not reachable', 'Açılmıyor')) : c.status === 'new' ? status('', t('Being checked', 'Kontrol ediliyor')) : c.asleep ? status('', t('Sleeping', 'Uyuyor')) : c.failed || c.error ? status('warn', t('Uncertain', 'Belirsiz')) : status('ok', t('Works', 'Çalışıyor'));
const certSoon = (c) => c.certUntil > 0 && c.certUntil - Date.now() < 14 * 864e5;

export default async function sites({ params, signal, refresh }) {
  const checks = can('alerts.manage'), names = can('settings.manage');
  if (!checks && !names) throw Object.assign(new Error(t('Your role does not include this page. Ask an administrator if you need it.', 'Rolünüz bu sayfayı içermiyor. Gerekiyorsa bir yöneticiye sorun.')), { status: 403 });
  const tab = params.tab || (checks ? 'checks' : 'redirects');
  if (tab === 'checks' && params.id) return one();
  const strip = tabs([checks && ['checks', t('Checks', 'Kontroller'), '#/sites/checks'], names && ['redirects', t('Redirects', 'Yönlendirmeler'), '#/sites/redirects']], tab, t('Sites', 'Siteler'));
  const top = (action) => [head(t('Sites', 'Siteler'), t('Know before your visitors do when an address stops working.', 'Bir adres açılmaz olduğunda ziyaretçilerinizden önce siz öğrenin.'), action), strip];
  return tab === 'redirects' && names ? redirects() : list();

  function edit(c, done) {
    return dialog(c ? t('Change check', 'Kontrolü değiştir') : t('New check', 'Yeni kontrol'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const b = { name: v.name, url: v.url, method: v.method, every: Number(v.every), timeout: v.timeout, expect: Number(v.expect) || 0, keyword: v.keyword, fails: v.fails, enabled: v.enabled };
      await (c ? put('/checks/' + c.id, b) : post('/checks', b)); close(); done();
    } },
    field('url', t('Address', 'Adres'), { value: c?.url || '', placeholder: 'https://example.com', inputmode: 'url', required: true, help: t('Any address, also of sites that do not run on this machine.', 'Herhangi bir adres; bu makinede çalışmayan siteler de olabilir.') }),
    h('div', { class: 'cols' }, field('name', t('Name', 'Ad'), { value: c?.name || '', maxlength: 80, placeholder: t('Optional', 'İsteğe bağlı') }), field('every', t('Look every', 'Kontrol aralığı'), { value: String(c?.every || 60), options: every().map(([v, l]) => [String(v), l]).concat(c && !every().some(([v]) => v === c.every) ? [[String(c.every), duration(c.every * 1000)]] : []) })),
    field('keyword', t('The page must contain', 'Sayfada bulunmalı'), { value: c?.keyword || '', maxlength: 200, placeholder: t('Optional', 'İsteğe bağlı'), help: t('A word that is only there when everything works.', 'Yalnızca her şey yolundayken görünen bir kelime.') }),
    h('details', null, h('summary', null, t('More', 'Daha fazla')), h('div', { class: 'stack', style: 'margin-top:.8rem' },
      h('div', { class: 'cols' }, field('method', t('Ask with', 'Sorma şekli'), { value: c?.method || 'GET', options: [['GET', 'GET'], ['HEAD', 'HEAD']] }), field('expect', t('Expected status', 'Beklenen durum kodu'), { type: 'number', min: 200, max: 599, required: false, value: c?.expect || '', placeholder: t('any that is not an error', 'hata olmayan herhangi biri') })),
      h('div', { class: 'cols' }, field('timeout', t('Wait at most (seconds)', 'En çok bekle (saniye)'), { type: 'number', min: 1, max: 30, value: c?.timeout || 10 }), field('fails', t('Tell me after failures', 'Kaç hatadan sonra haber ver'), { type: 'number', min: 1, max: 10, value: c?.fails || 2 })))),
    check('enabled', t('On', 'Açık'), c?.enabled ?? true)));
  }

  async function list() {
    const [{ items }, life, page] = await Promise.all([get('/checks', { signal }), get('/heartbeat', { signal }), names && get('/status-page', { signal })]);
    const timer = setInterval(() => { if (!document.hidden && !document.querySelector('dialog[open]')) refresh(); }, 30000);
    signal.addEventListener('abort', () => clearInterval(timer));
    const add = btn(t('New check', 'Yeni kontrol'), () => edit(null, refresh), { kind: 'primary', icon: 'plus' });
    if (!items.length) return [...top(), h('div', { class: 'card' }, empty(t('Nothing is checked yet', 'Henüz kontrol edilen bir şey yok'), t('Gocker opens an address every minute and tells you when it no longer answers, is wrong or its certificate ends soon.', 'Gocker bir adresi her dakika açar; yanıt vermediğinde, yanlış yanıt verdiğinde ya da sertifikası bitmek üzereyken size haber verir.'), add, true)), page?.item.on && pageCard(page, items), lifeCard(life)];
    return [...top(add), h('div', { class: 'card flush' }, h('div', { class: 'list' }, items.map((c) => h('a', { href: '#/sites/checks/' + c.id },
      h('div', { class: 'grow' }, h('strong', { class: 'break' }, c.name), h('div', { class: 'small muted break' }, c.error && c.enabled ? c.error : c.url), certSoon(c) && h('div', { class: 'small', style: 'color:var(--warn)' }, t('The certificate ends {0}', 'Sertifikanın bitişi: {0}', dateTime(c.certUntil)))),
      h('span', { class: 'small muted num', title: t('Last 24 hours', 'Son 24 saat') }, share(c.up)), c.lastAt > 0 && !c.error && h('span', { class: 'small faint num' }, ms(c.lastMs)), mood(c))))), h('p', { class: 'small muted' }, can('mail.manage') || checks ? h('a', { href: '#/notifications/channels' }, t('Choose where warnings are sent', 'Uyarıların nereye gideceğini seçin')) : null), page && pageCard(page, items), lifeCard(life)];
  }

  // The status page is for everybody, so nothing gets on it by itself.
  function pageCard({ item: p, url, problem }, checks) {
    const known = new Map(p.items.map((i) => [i.id, i.name]));
    const rows = [...p.items.map((i) => checks.find((c) => c.id === i.id)).filter(Boolean), ...checks.filter((c) => !known.has(c.id))];
    const save = async (b) => { const r = await put('/status-page', b); if (r.dns && !r.dns.ok && tx(r.dns.message)) toast(tx(r.dns.message), 'bad'); refresh(); };
    const edit = () => dialog(t('Public status page', 'Herkese açık durum sayfası'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      await save({ on: v.on, host: v.host, title: v.title, message: v.message, items: rows.filter((c) => v['show-' + c.id]).map((c) => ({ id: c.id, name: v['name-' + c.id] })) }); close();
    } },
    check('on', t('On', 'Açık'), p.on || !p.host, t('Everybody on the internet can then open the page.', 'Sayfayı o zaman internetteki herkes açabilir.')),
    field('host', t('Name of the page', 'Sayfanın adı'), { value: p.host, placeholder: 'status.example.com', autocapitalize: 'none', inputmode: 'url', help: [t('A name of its own that leads to this machine.', 'Bu makineye götüren, yalnızca bu sayfaya ait bir ad.'), ' ', certTerms()] }),
    field('title', t('Title', 'Başlık'), { value: p.title, maxlength: 80, placeholder: t('Optional', 'İsteğe bağlı') }),
    field('message', t('Message for your visitors', 'Ziyaretçilere mesaj'), { value: p.message, rows: 3, maxlength: 1000, placeholder: t('Optional', 'İsteğe bağlı'), help: t('For example what happened and when it will work again. It stands on top until you remove it.', 'Örneğin ne olduğu ve ne zaman düzeleceği. Siz kaldırana kadar en üstte durur.') }),
    h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0;min-width:0' }, h('legend', { style: 'font-weight:600;padding:0' }, t('What it shows', 'Neler gösterilsin')), h('p', { class: 'small muted' }, t('Visitors read the name you type here, never the address.', 'Ziyaretçiler buraya yazdığınız adı görür, adresi asla görmez.')),
      rows.map((c) => h('div', { class: 'cols', style: 'align-items:center' }, check('show-' + c.id, c.name, known.has(c.id)), h('input', { type: 'text', class: 'input', name: 'name-' + c.id, maxlength: 80, value: known.get(c.id) ?? c.name, 'aria-label': t('Name of {0} on the page', '{0} için sayfadaki ad', c.name) }))))));
    const off = async () => { await save({ ...p, on: false }); };
    return card(t('Public status page', 'Herkese açık durum sayfası'), h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('A page under a name of its own tells your visitors what works, how reliable it was in the last 90 days and what you want to say about it. It shows only what you choose.', 'Kendi adı olan bir sayfa; ziyaretçilerinize nelerin çalıştığını, son 90 günde ne kadar erişilebilir olduğunu ve eklemek istediklerinizi gösterir. Yalnızca sizin seçtikleriniz görünür.')),
      p.on && !p.items.length && note('warn', t('The page is empty, because the checks it showed are gone.', 'Gösterdiği kontroller silindiği için sayfa boş.')),
      p.on && !url && note('warn', tx(problem) || t('The page has no secure connection (https) yet. Gocker gets the certificate by itself as soon as the name leads here.', 'Sayfanın henüz güvenli bağlantısı (https) yok. Ad buraya götürdüğü anda Gocker sertifikayı kendisi alır.')),
      h('div', { class: 'row' }, p.on && h('a', { class: 'grow break', href: url || 'http://' + p.host, target: '_blank', rel: 'noopener' }, p.host),
        btn(p.host ? t('Change', 'Değiştir') : t('Set up', 'Ayarla'), edit, { kind: 's' }), p.on && btn(t('Turn off', 'Kapat'), off, { kind: 's quiet' }))));
  }

  // The panel cannot say that it is gone itself. Somebody else has to miss its sign.
  function lifeCard(l) {
    const edit = () => dialog(t('Sign of life', 'Yaşam işareti'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const r = await put('/heartbeat', { url: v.url }); close(); refresh(); if (r.problem) toast(r.problem, 'bad'); } },
      field('url', t('Address', 'Adres'), { required: true, inputmode: 'url', placeholder: 'https://', help: t('A monitoring service gives you such an address. Set it there to miss the sign after about 15 minutes.', 'Bu adresi bir izleme servisi verir. Orada, işaret yaklaşık 15 dakika gelmezse haber verecek şekilde ayarlayın.') })));
    return card(t('When the panel itself goes down', 'Panelin kendisi kapanırsa'), h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('A panel that is gone cannot warn you. For as long as it works, Gocker can open an address of a monitoring service every 5 minutes. When nothing comes any more, that service tells you.', 'Kapanan bir panel size haber veremez. Gocker, çalıştığı sürece bir izleme servisinin adresini 5 dakikada bir açabilir. İşaret kesilince o servis size haber verir.')),
      l.problem && note('warn', l.problem),
      h('div', { class: 'row' }, l.host && h('span', { class: 'small muted grow break' }, l.host, ' · ', l.lastAt > 0 ? t('last sign {0}', 'son işaret {0}', ago(l.lastAt)) : t('no sign has arrived yet', 'henüz işaret ulaşmadı')),
        btn(l.host ? t('Change', 'Değiştir') : t('Set up', 'Ayarla'), edit, { kind: 's' }), l.host && btn(t('Turn off', 'Kapat'), async () => { await put('/heartbeat', { url: '' }); refresh(); }, { kind: 's quiet' }))));
  }

  async function one() {
    const c = (await get('/checks', { signal })).items.find((x) => x.id === params.id);
    if (!c) throw Object.assign(new Error(t('This page does not exist.', 'Böyle bir sayfa yok.')), { status: 404 });
    const box = h('div', { class: 'stack-l' }, skeleton());
    const remove = async () => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', c.name), t('Its history is deleted too.', 'Geçmişi de silinir.'), t('Delete', 'Sil'), { danger: true })) { await del('/checks/' + c.id); location.hash = '#/sites/checks'; } };
    const now = async () => { const r = await post(`/checks/${c.id}/run`); toast(r.ok ? t('It answered within {0}.', '{0} içinde yanıt verdi.', ms(r.ms)) : r.error, r.ok || r.asleep ? '' : 'bad'); refresh(); };
    history('24h');
    return [head(c.name, null, [btn(t('Check now', 'Şimdi kontrol et'), now, { icon: 'restart' }), btn(t('Change', 'Değiştir'), () => edit(c, refresh)), btn('', remove, { icon: 'trash', kind: 'quiet icon', aria: t('Delete', 'Sil') })], ['#/sites/checks', t('Checks', 'Kontroller')]),
      h('div', { class: 'card' }, h('div', { class: 'between' }, h('a', { href: c.url, target: '_blank', rel: 'noopener', class: 'break' }, c.url), mood(c)), c.error && c.enabled && note(c.status === 'down' ? 'bad' : c.asleep ? 'info' : 'warn', c.error), c.since > 0 && h('p', { class: 'small muted' }, t('since {0}', '{0} tarihinden beri', dateTime(c.since)), c.lastAt > 0 && ' · ' + t('last look {0}', 'son kontrol {0}', ago(c.lastAt))), c.certUntil > 0 && h('p', { class: 'small ' + (certSoon(c) ? '' : 'muted') }, t('Certificate valid until {0}', 'Sertifikanın son günü: {0}', dateTime(c.certUntil)))), box];

    async function history(range) {
      const r = await get(`/checks/${c.id}/history?range=${range}`, { signal }).catch((e) => { if (e.name !== 'AbortError') toast(e.message, 'bad'); });
      if (!r) return;
      const o = { stepSeconds: r.stepSeconds, time: range === '1h' || range === '24h' ? clock : dateTime };
      fill(box, periods(range, history),
        card(t('Answer time', 'Yanıt süresi'), chart(r.points, [{ label: t('on average', 'ortalama'), get: (p) => p.total > p.bad ? p.ms : null }], { ...o, min: 50, format: ms, label: t('Answer time over time', 'Zamana göre yanıt süresi') })),
        card(t('Reachable: {0}', 'Açık kalma: {0}', share(r.up)), h('div', { class: 'updays', role: 'img', 'aria-label': t('Reachable: {0}', 'Açık kalma: {0}', share(r.up)) }, r.points.map((p) => h('i', { class: !p.total ? '' : p.bad === 0 ? 'ok' : p.bad === p.total ? 'bad' : 'warn', title: o.time(p.at) + (p.total ? ' · ' + share(100 * (p.total - p.bad) / p.total) : '') })))),
        h('section', { class: 'card flush' }, h('h2', null, t('Outages', 'Kesintiler')), r.incidents.length ? h('div', { class: 'list' }, r.incidents.map((i) => h('div', null, h('div', { class: 'grow' }, i.error, h('div', { class: 'small muted' }, dateTime(i.startedAt))), i.endedAt ? h('span', { class: 'small muted num' }, duration(i.endedAt - i.startedAt)) : status('bad', t('Now', 'Şu an'))))) : h('p', { class: 'muted', style: 'padding:0 1.25rem 1.1rem' }, t('None so far.', 'Şimdiye kadar yok.'))));
    }
  }

  async function redirects() {
    const { items } = await get('/redirects', { signal });
    const add = () => dialog(t('New redirect', 'Yeni yönlendirme'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const r = await post('/redirects', { host: v.host, target: v.target, https: v.https, keepPath: v.keepPath, permanent: v.permanent }); close(); refresh();
      if (r.dns && !r.dns.ok && r.dns.message) toast(tx(r.dns.message), 'bad');
    } },
    field('host', t('Who opens', 'Şunu açan'), { placeholder: 'www.example.com', required: true, autocapitalize: 'none' }), field('target', t('goes to', 'şuraya gider'), { placeholder: 'https://example.com', required: true, inputmode: 'url' }),
    check('keepPath', t('Keep what stands behind the name', 'Adın arkasındakini koru'), true, 'www.example.com/blog → example.com/blog'),
    check('permanent', t('For good', 'Kalıcı'), true, t('Search engines then remember the new address.', 'Arama motorları böylece yeni adresi hatırlar.')),
    check('https', t('Secure connection (https)', 'Güvenli bağlantı (https)'), true, certTerms())));
    const action = btn(t('New redirect', 'Yeni yönlendirme'), add, { kind: 'primary', icon: 'plus' });
    const remove = async (r) => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', r.host), t('Visitors of this name then see that there is nothing.', 'Bu adı açanlar artık burada bir şey olmadığını görür.'), t('Delete', 'Sil'), { danger: true })) { await del('/redirects/' + r.id); refresh(); } };
    if (!items.length) return [...top(), h('div', { class: 'card' }, empty(t('No redirects yet', 'Henüz yönlendirme yok'), t('Lead one name to another, for example www.example.com to example.com, or an old address to the new one.', 'Bir adı başka birine götürün: örneğin www.example.com adresini example.com adresine ya da eski adresinizi yenisine.'), action, true))];
    return [...top(action), h('div', { class: 'card flush' }, h('div', { class: 'list' }, items.map((r) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, r.host), h('div', { class: 'small muted break' }, '→ ' + r.target), tx(r.problem) && h('div', { class: 'small', style: 'color:var(--bad)' }, tx(r.problem))), h('span', { class: 'small faint' }, r.permanent ? t('for good', 'kalıcı') : t('for now', 'geçici')), btn('', () => remove(r), { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))))];
  }
}

// periods is the choice between hour, day, week and month that pages with a history share.
export function periods(current, choose) {
  return h('div', { class: 'row', role: 'group', 'aria-label': t('Period', 'Dönem') }, [['1h', t('Hour', 'Saat')], ['24h', t('Day', 'Gün')], ['7d', t('Week', 'Hafta')], ['30d', t('Month', 'Ay')]].map(([r, l]) => h('button', { type: 'button', class: 'btn s ' + (r === current ? 'primary' : 'quiet'), 'aria-pressed': String(r === current), onclick: () => choose(r) }, l)));
}
