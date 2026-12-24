// What visitors of an app find: who may open it, and the page they read while it is closed for work.
import { get, patch } from '../api.js';
import { t } from '../i18n.js';
import { h, btn, card, note, form, field, check, choices, toast } from '../ui.js';

const lines = (text) => text.split(/[\n,]/).map((x) => x.trim()).filter(Boolean);
const wrong = (name, text) => Object.assign(new Error(text), { field: name });

// addresses is a field for them, with a button for the one the person looks from.
function addresses(name, label, value, mine) {
  const box = field(name, label, { rows: 3, mono: true, value: value.join('\n'), placeholder: '203.0.113.10\n198.51.100.0/24' }), area = box.querySelector('textarea');
  return [box, h('p', { class: 'small muted' }, t('One per line: a single address, or a whole network such as 198.51.100.0/24.', 'Her satıra bir tane: tek bir adres ya da 198.51.100.0/24 gibi bütün bir ağ.')),
    mine && h('div', { class: 'row' }, btn(t('Add my address ({0})', 'Adresimi ekle ({0})', mine), () => { if (!lines(area.value).includes(mine)) area.value = [...lines(area.value), mine].join('\n'); }, { kind: 's' }))];
}

// guardCard draws the card. saved is told whether the app is still open to everybody.
export async function guardCard(id, signal, saved) {
  const box = h('div');
  draw((await get(`/apps/${id}/guard`, { signal })).item);
  return box;

  function draw(g) {
    const now = g.password ? 'password' : g.from.length ? 'from' : '';
    const group = (...c) => h('fieldset', { class: 'bare form' }, c), show = (e, on) => { e.hidden = e.disabled = !on; };
    const word = group(field('password', t('Password', 'Parola'), { type: 'password', autocomplete: 'new-password', maxlength: 72, placeholder: g.password ? t('stays as it is', 'olduğu gibi kalır') : '', help: g.password ? t('Type a new one to change it. Everybody has to enter it again then.', 'Değiştirmek için yenisini yazın. O zaman herkesin parolayı yeniden girmesi gerekir.') : t('At least 6 characters. Write it down: nobody can look it up here later.', 'En az 6 karakter. Bir yere not edin: sonradan buradan bakılamaz.') }));
    const from = addresses('from', ' ', g.from, g.address);
    const both = check('both', t('Ask these addresses for the password too, and keep everybody else out', 'Bu adreslerden de parola iste, diğer herkesi dışarıda bırak'), g.both);
    const places = group(from, both);
    const turn = (who) => {
      show(word, who === 'password');
      show(places, !!who);
      show(both, who === 'password');
      from[0].querySelector('label').textContent = who === 'from' ? t('Addresses that may open it', 'Açabilecek adresler') : t('Addresses that need no password (optional)', 'Parola istenmeyecek adresler (isteğe bağlı)');
    };
    const rules = g.perMinute > 0 || g.blocked.length > 0 || g.open.length > 0;
    const card_ = card(t('Who can open it', 'Kim açabilir'), form({ class: 'narrow', onsubmit: async (v) => {
      if (v.who === 'password' && !g.password && !v.password) throw wrong('password', t('Please choose a password.', 'Lütfen bir parola belirleyin.'));
      const list = lines(v.from || '');
      if (v.who === 'from' && !list.length) throw wrong('from', t('Please write at least one address.', 'Lütfen en az bir adres yazın.'));
      const r = await patch(`/apps/${id}/guard`, { ...(v.who === 'password' ? v.password && { password: v.password } : { password: '' }), from: v.who ? list : [], both: v.who === 'password' && v.both && list.length > 0, blocked: lines(v.blocked), open: lines(v.open), perMinute: v.perMinute });
      toast(t('Saved', 'Kaydedildi'));
      saved?.(r.item.password || r.item.from.length > 0);
      draw(r.item);
    } },
    choices('who', t('Who can open it', 'Kim açabilir'), [
      { value: '', icon: 'globe', title: t('Everybody', 'Herkes'), text: t('Whoever knows the address.', 'Adresi bilen herkes.') },
      { value: 'password', icon: 'key', title: t('Whoever knows the password', 'Parolayı bilenler'), text: t('Visitors type it once; their browser stays in for 30 days.', 'Ziyaretçi bir kez yazar, tarayıcısı 30 gün hatırlar.') },
      { value: 'from', icon: 'shield', title: t('Only certain addresses', 'Yalnızca belirli adresler'), text: t('For example your office or your VPN.', 'Örneğin ofisiniz ya da VPN’iniz.') }], now, turn),
    word, places,
    g.server && now === 'password' && note('info', t('Visitors come directly to {0}. There the browser asks in a window of its own, also for a name: {1}.', 'Ziyaretçiler doğrudan {0} sunucusuna gelir. Orada tarayıcı kendi penceresinde sorar ve bir ad da ister: {1}.', g.server, g.user), ' ', t('If you watch this site under “Sites”, set the expected answer there to 401.', 'Bu siteyi “Siteler” bölümünde izliyorsanız beklenen yanıtı orada 401 yapın.')),
    h('details', { open: rules }, h('summary', null, t('Limit, blocked addresses, open pages', 'Sınır, engellenen adresler, açık sayfalar')), h('div', { class: 'form' },
      field('perMinute', t('Requests per minute from one visitor', 'Bir ziyaretçinin dakikadaki istek sayısı'), { type: 'number', min: 0, max: 100000, value: g.perMinute, help: g.server ? t('Does not work on {0}, because visitors come directly to it.', '{0} üzerinde çalışmaz, çünkü ziyaretçiler doğrudan oraya gelir.', g.server) : t('0 = no limit. A single page with its pictures can already be 50 requests, so 300 is a good start.', '0 = sınırsız. Resimleriyle tek bir sayfa bile 50 istek olabilir; 300 iyi bir başlangıçtır.') }),
      field('blocked', t('Blocked addresses', 'Engellenen adresler'), { rows: 2, mono: true, value: g.blocked.join('\n'), placeholder: '192.0.2.44', help: t('They never get in, not even with the password.', 'Parolayla bile giremezler.') }),
      field('open', t('Pages that stay open to everybody', 'Herkese açık kalacak sayfalar'), { rows: 2, mono: true, value: g.open.join('\n'), placeholder: '/health\n/hooks/*', help: t('For services that cannot type a password, such as a payment provider that calls /hooks/pay.', 'Parola yazamayan hizmetler için; örneğin /hooks/pay sayfasını çağıran bir ödeme sağlayıcısı.') })))));
    turn(now);
    box.replaceChildren(card_);
  }
}

// noticeCard draws the maintenance page. saved is told whether visitors see it now.
export async function noticeCard(id, signal, saved) {
  const box = h('div');
  draw((await get(`/apps/${id}/notice`, { signal })).item);
  return box;

  function draw(n) {
    box.replaceChildren(card(t('Maintenance page', 'Bakım sayfası'), form({ class: 'narrow', onsubmit: async (v) => {
      const r = await patch(`/apps/${id}/notice`, { on: v.on, title: v.title, text: v.text, from: lines(v.from) });
      toast(r.item.on ? t('Visitors see the maintenance page now', 'Ziyaretçiler artık bakım sayfasını görüyor') : t('Saved', 'Kaydedildi'));
      saved?.(r.item.on);
      draw(r.item);
    } },
    h('p', { class: 'muted' }, t('While you work on the app, visitors read this instead. The app keeps running behind it. They also read it when the app is stopped or does not answer.', 'Siz uygulama üzerinde çalışırken ziyaretçiler bunu okur. Uygulama arkada çalışmaya devam eder. Uygulama durduğunda ya da yanıt vermediğinde de bunu okurlar.')),
    check('on', t('Show the maintenance page now', 'Bakım sayfasını şimdi göster'), n.on),
    field('title', t('Heading', 'Başlık'), { value: n.title, maxlength: 100, required: false, placeholder: t('We will be right back', 'Birazdan döneriz') }),
    field('text', t('Text', 'Yazı'), { rows: 3, value: n.text, maxlength: 1000, required: false, placeholder: t('This site is being worked on. Nothing is wrong with your device or your connection.', 'Bu sitede çalışma var. Cihazınızda ya da bağlantınızda bir sorun yok.') }),
    n.server && note('info', t('Visitors come directly to {0}. The ready-made text is only in English there, and when the app does not answer they see an error instead of this page.', 'Ziyaretçiler doğrudan {0} sunucusuna gelir. Hazır metin orada yalnızca İngilizcedir ve uygulama yanıt vermediğinde bu sayfa yerine bir hata görürler.', n.server)),
    h('details', { open: n.from.length > 0 }, h('summary', null, t('Who still reaches the app', 'Uygulamayı açmaya devam edenler')), h('div', { class: 'form' }, addresses('from', t('Addresses that skip the page (optional)', 'Sayfayı görmeyecek adresler (isteğe bağlı)'), n.from, n.address))))));
  }
}
