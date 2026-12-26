// Everything before the panel: first setup, sign-in, forgotten password, invitations.
import { get, post, upload } from '../api.js';
import { t, tx, lang, setLang, LANGS, bytes, percent } from '../i18n.js';
import { h, fill, btn, form, field, note, status, themeToggle, run } from '../ui.js';
import { possible, use } from '../passkey.js';
import { askStartup } from './startup.js';

export function show(root, kind, token, query, done) {
  const box = h('div', { class: 'gate-box' }), again = () => show(root, kind, token, query, done);
  const swap = (k) => { history.replaceState(null, '', '#/' + k); show(root, k, '', new URLSearchParams(), done); };
  root.classList.remove('menu-open');
  document.title = 'Gocker';
  fill(root, h('div', { class: 'gate' },
    h('div', { class: 'gate-art' }, h('img', { src: '/assets/img/gocker.svg', alt: t('The Gocker gopher standing on its whale', "Balinasının üstünde duran Gocker gopher'ı") }), h('p', null, t('Your apps, on your own machine, without the hard parts.', 'Uygulamalarınız kendi makinenizde, zor kısımları olmadan.'))),
    h('main', { class: 'gate-form' }, h('div', null, h('div', { class: 'gate-top' }, h('strong', null, 'Gocker'), h('div', { class: 'row', style: 'gap:.2rem' }, h('select', { class: 'lang-pick', 'aria-label': t('Language', 'Dil'), onchange: async (e) => { await setLang(e.target.value); again(); root.querySelector('.lang-pick').focus(); } }, LANGS.map(([v, l]) => h('option', { value: v, lang: v, selected: v === lang() }, l))), themeToggle())), box))));
  ({ setup, login, forgot, reset, invite, oidc })[kind](box, { token, query, swap, done }).catch((e) => fill(box, note('bad', e.message), btn(t('Go to sign-in', 'Girişe git'), () => swap('login'))));
}

// The secret of a link must not stay readable in the address bar and in the list of closed tabs.
const hideToken = (kind) => history.replaceState(null, '', '#/' + kind);
const noToken = () => new Error(t('The secret part of the link is missing. Please open the link you received again.', 'Bağlantının gizli bölümü eksik. Lütfen size gelen bağlantıyı yeniden açın.'));

// The commands must open the data of the installed service, and that belongs to the system.
const asAdmin = () => t('If Gocker was installed for the whole machine, put sudo in front; on Windows use PowerShell as administrator.', 'Gocker tüm makine için kurulduysa başına sudo yazın; Windows’ta PowerShell’i yönetici olarak açın.');

const link = (onclick, text) => h('a', { href: '#', onclick: (e) => { e.preventDefault(); onclick(); } }, text);
const title = (a, b) => h('div', null, h('h1', null, a), b && h('p', null, b));

// passwordField shows while typing how strong the password is and what would make it better.
export function passwordField(name, label, person = () => ({})) {
  const bar = h('div', { class: 'meter', 'aria-hidden': 'true' }, h('i', { style: 'width:0' })), tips = h('div', { class: 'small muted', 'aria-live': 'polite' });
  let timer, last = 0;
  const f = field(name, label, { type: 'password', autocomplete: 'new-password', maxlength: 256, help: t('At least 10 characters. Three or four unrelated words work well.', 'En az 10 karakter. Birbiriyle ilgisiz üç dört kelime iyi bir seçimdir.'), oninput: (e) => {
    clearTimeout(timer);
    const password = e.target.value, my = ++last;
    if (!password) { bar.firstChild.style.width = '0'; return fill(tips); }
    timer = setTimeout(async () => {
      const r = await post('/auth/password-check', { password, email: '', name: '', ...person() }).catch(() => null);
      if (!r || my !== last) return;
      bar.className = 'meter ' + (r.ok ? (r.score >= 3 ? 'ok' : 'warn') : 'bad');
      bar.firstChild.style.width = (r.score + 1) * 20 + '%';
      fill(tips, r.problems.length ? r.problems.map((p) => h('div', null, tx(p))) : r.score >= 3 ? t('Strong password.', 'Güçlü bir parola.') : r.tips.slice(0, 1).map((p) => h('div', null, tx(p))));
    }, 250);
  } });
  f.append(bar, tips);
  return f;
}
const same = (v) => { if (v.password !== v.again) throw Object.assign(new Error(t('The two passwords are not the same.', 'İki parola aynı değil.')), { field: 'again' }); };
const againField = () => field('again', t('Password again', 'Parola tekrar'), { type: 'password', autocomplete: 'new-password' });

async function setup(box, { query, done, swap }) {
  const token = query.get('token');
  if (token) hideToken('setup');
  const code = field('token', t('Setup code', 'Kurulum kodu'), { value: token, mono: true, autocomplete: 'off', help: [t('Gocker printed it in the terminal when it started. To see it again, run this on the machine itself: ', 'Gocker başlarken terminale yazdı. Tekrar görmek için makinenin kendisinde şunu çalıştırın: '), h('code', null, 'gocker setup-token'), '. ', asAdmin()] });
  code.hidden = !!token; // it came with the link; only when that turns out wrong the person needs the field
  const f = form({ label: t('Create my panel', 'Panelimi oluştur'), onsubmit: async (v) => {
    same(v);
    await post('/setup', { token: v.token, name: v.name, email: v.email, password: v.password, locale: lang() }).catch((e) => { if (e.field === 'token') code.hidden = false; throw e; });
    history.replaceState(null, '', '#/');
    const start = await get('/startup', { quiet: true }).catch(() => null);
    if (start?.ask) await askStartup(box, start, title);
    done();
  } },
  code, field('name', t('Your name', 'Adınız'), { autocomplete: 'name', maxlength: 80 }),
  field('email', t('E-mail', 'E-posta'), { type: 'email', autocomplete: 'username', help: t('You sign in with it. Nothing is sent anywhere.', 'Bununla giriş yaparsınız. Hiçbir yere gönderilmez.') }),
  passwordField('password', t('Password', 'Parola'), () => ({ email: f.elements.email.value, name: f.elements.name.value })), againField());
  fill(box, title(t('Welcome aboard', 'Hoş geldiniz, kaptan'), t('Create the owner account of this panel. It takes a minute.', 'Bu panelin sahip hesabını oluşturun. Bir dakika sürer.')), h('p', null, link(() => arrival(box, token, () => setup(box, { query: new URLSearchParams(token ? { token } : {}), done, swap }), swap), t('I am moving from another computer', 'Başka bir bilgisayardan taşınıyorum'))), f);
}

// arrival takes the file of a panel that moves here. It is sent first and stays, so a mistyped password costs nothing.
async function arrival(box, token, back, swap) {
  const here = await get('/setup/move', { quiet: true });
  let waiting = here.waiting;
  const code = () => field('token', t('Setup code', 'Kurulum kodu'), { value: token, mono: true, autocomplete: 'off', help: [t('To see it, run this on the machine itself: ', 'Görmek için makinenin kendisinde şunu çalıştırın: '), h('code', null, 'gocker setup-token'), '. ', asAdmin()] });
  const head = title(t('Moving here', 'Buraya taşınma'), t('Everything from the other computer comes back here: people, settings, apps and their data.', 'Diğer bilgisayardaki her şey burada geri gelir: kişiler, ayarlar, uygulamalar ve verileri.'));
  const foot = h('p', null, link(back, t('Start with an empty panel instead', 'Bunun yerine boş bir panelle başla')));
  const file = () => {
    const bar = h('i'), text = h('span', { class: 'small muted num' }), progress = h('div', { class: 'stack-s', hidden: true }, h('div', { class: 'meter ok' }, bar), text), c = code();
    c.hidden = !!token;
    fill(box, head, here.problem && note('bad', h('strong', null, t('It did not work out.', 'Olmadı.')), h('p', null, tx(here.problem))),
      form({ label: t('Send the file', 'Dosyayı gönder'), onsubmit: async (v, f) => {
        const chosen = f.elements.file.files[0];
        if (!chosen) throw Object.assign(new Error(t('Please choose a file.', 'Lütfen bir dosya seçin.')), { field: 'file' });
        progress.hidden = false;
        try {
          await upload('/setup/move', chosen, { quiet: true, headers: { 'X-Setup-Token': v.token }, onprogress: (part) => { bar.style.width = part * 100 + '%'; fill(text, percent(part * 100)); } });
        } catch (e) { if (e.field === 'token') c.hidden = false; throw e; } finally { progress.hidden = true; }
        token = v.token;
        waiting = chosen.size;
        password();
      } }, c, field('file', t('The file from the other computer', 'Diğer bilgisayardaki dosya'), { type: 'file', accept: '.enc', help: t('In the panel there: Settings, Panel, “Move the panel to another computer”. Its name begins with gocker-move.', 'Oradaki panelde: Ayarlar, Panel, “Paneli başka bir bilgisayara taşı”. Adı gocker-move ile başlar.') }), progress), foot);
  };
  const password = () => {
    const c = code();
    c.hidden = !!token;
    fill(box, head, note('ok', t('The file is here ({0}).', 'Dosya burada ({0}).', bytes(waiting))),
      form({ label: t('Take everything over', 'Her şeyi devral'), extra: link(file, t('Another file', 'Başka dosya')), onsubmit: async (v) => {
        await post('/setup/move/open', { token: v.token, passphrase: v.passphrase }, { quiet: true }).catch((e) => { if (e.field === 'token') c.hidden = false; throw e; });
        wait();
      } }, c, field('passphrase', t('Password of the file', 'Dosyanın parolası'), { type: 'password', autocomplete: 'off', help: t('The one you chose on the other computer for the move.', 'Diğer bilgisayarda taşıma için seçtiğiniz parola.') })), foot);
    box.querySelector('[name=passphrase]').focus();
  };
  const wait = async () => {
    fill(box, head, h('p', { class: 'row', role: 'status' }, status('busy', t('Gocker takes everything over and starts again…', 'Gocker her şeyi devralıp yeniden açılıyor…'))));
    for (let i = 0; ; i++) {
      await new Promise((r) => setTimeout(r, 700));
      if (!box.isConnected) return;
      const s = await get('/setup', { quiet: true }).catch(() => null);
      if (s && !s.needed) break;
      if (s && i > 5) { // it is back, but still as it was
        const now = await get('/setup/move', { quiet: true }).catch(() => null);
        if (now?.problem) { here.problem = now.problem; return file(); }
      }
    }
    fill(box, title(t('Welcome to the new place', 'Yeni yerinize hoş geldiniz'), t('The panel lives here now. Sign in with your old account.', 'Panel artık burada. Eski hesabınızla giriş yapın.')), h('div', { class: 'row' }, btn(t('Go to sign-in', 'Girişe git'), () => { swap('login'); }, { kind: 'primary' })));
  };
  if (waiting > 0) password(); else file();
}

async function login(box, { swap, done }) {
  const f = form({ label: t('Sign in', 'Giriş yap'), extra: h('a', { href: '#/forgot', onclick: (e) => { e.preventDefault(); swap('forgot'); } }, t('I forgot my password', 'Parolamı unuttum')), onsubmit: async (v) => {
    const r = await post('/auth/login', v, { quiet: true });
    if (r.twoFactor) second(box, r, done, swap); else done();
  } }, field('email', t('E-mail', 'E-posta'), { type: 'email', autocomplete: 'username' }), field('password', t('Password', 'Parola'), { type: 'password', autocomplete: 'current-password' }));
  fill(box, title(t('Sign in', 'Giriş yapın')), f);
  box.querySelector('input').focus();
  const { name, only, passkey } = await get('/auth/oidc', { quiet: true }).catch(() => ({}));
  if (passkey && possible()) f.after(h('div', { class: 'gate-or' }, t('or', 'ya da')), btn(t('Sign in with my fingerprint', 'Parmak izimle gir'), async () => {
    const r = await post('/auth/passkey/start', null, { quiet: true });
    await post('/auth/passkey', { ticket: r.ticket, passkey: await use(r) }, { quiet: true });
    done();
  }, { icon: 'finger' }));
  if (!name) return;
  const go = btn(t('Continue with {0}', '{0} ile devam et', name), async () => { location.assign((await post('/auth/oidc/start', null, { quiet: true })).url); }, { icon: 'key', kind: only ? 'primary' : '' });
  if (!only) return box.append(h('div', { class: 'gate-or' }, t('or', 'ya da')), go);
  const own = [...box.children].slice(1); // the form, and the fingerprint when there is one
  fill(box, title(t('Sign in', 'Giriş yapın'), t('Here you sign in with your company account.', 'Buraya şirket hesabınızla girersiniz.')), h('div', null, go), h('details', { open: !!f.elements.email.value }, h('summary', null, t('I am an owner and use my password', 'Sahibim ve parolamı kullanacağım')), own));
}

// oidc is where people land who come back from a sign-in provider. The answer they bring works once, so it is sent once.
async function oidc(box, { token: back, swap, done }) {
  fill(box, title(t('One moment…', 'Bir saniye…')));
  sent ??= post('/auth/oidc/finish', back, { quiet: true });
  const r = await sent;
  if (r.twoFactor) second(box, r, done, swap); else done();
}
let sent;

// second asks for the other half of two-step sign-in. w tells which ways this person has here.
function second(box, w, done, swap) {
  const key = w.passkey && possible() && w.passkey;
  let stop = new AbortController();
  const over = () => btn(t('Start over', 'Baştan başla'), () => { stop.abort(); swap('login'); }, { kind: 'quiet' });
  const f = form({ label: t('Continue', 'Devam'), extra: !key && over(), onsubmit: async (v) => { stop.abort(); await post('/auth/login/2fa', { ticket: w.ticket, code: v.code.trim() }, { quiet: true }); done(); } },
    h('div', { class: 'code-inputs' }, field('code', w.app ? t('Code', 'Kod') : t('Recovery code', 'Kurtarma kodu'), { autocomplete: 'one-time-code', inputmode: 'text', maxlength: 24, help: w.app && t('Lost your phone? Type one of your recovery codes instead.', 'Telefonunuz yanınızda değil mi? Kurtarma kodlarınızdan birini yazın.'), oninput: (e) => { if (/^\d{6}$/.test(e.target.value)) f.requestSubmit(); } })));
  const away = !key && w.elsewhere?.length > 0 && note('info', t('Your fingerprint only works where you added it: {0}', 'Parmak iziniz yalnızca eklediğiniz adreste çalışır: {0}', w.elsewhere.join(', ')));
  if (!key) {
    fill(box, title(t('One more step', 'Bir adım daha'), w.app ? t('Open your authenticator app and type the 6-digit code.', 'Doğrulama uygulamanızı açıp 6 haneli kodu yazın.') : t('Type one of your recovery codes.', 'Kurtarma kodlarınızdan birini yazın.')), away, f);
    box.querySelector('input').focus();
    return;
  }
  const enter = async () => { stop.abort(); stop = new AbortController(); await post('/auth/login/2fa', { ticket: w.ticket, passkey: await use(key, stop.signal) }, { quiet: true }); done(); };
  const b = btn(t('Use my fingerprint', 'Parmak izimi kullan'), enter, { kind: 'primary', icon: 'finger' });
  fill(box, title(t('One more step', 'Bir adım daha'), t('Confirm with your fingerprint, your face or your security key.', 'Parmak iziniz, yüzünüz ya da güvenlik anahtarınızla onaylayın.')), h('div', { class: 'row' }, b, over()),
    h('details', null, h('summary', null, w.app ? t('Type a code instead', 'Bunun yerine kod yaz') : t('Use a recovery code instead', 'Bunun yerine kurtarma kodu kullan')), f));
  b.focus();
  run(b, () => enter().catch((e) => { if (e.status) throw e; })); // asked right away; when the browser does not want that, the button is there
}

async function forgot(box, { swap }) {
  fill(box, title(t('Forgot your password?', 'Parolanızı mı unuttunuz?'), t('We will send a link to your e-mail address.', 'E-posta adresinize bir bağlantı göndeririz.')), form({ label: t('Send the link', 'Bağlantıyı gönder'), extra: btn(t('Back to sign-in', 'Girişe dön'), () => swap('login'), { kind: 'quiet' }), onsubmit: async (v) => {
    await post('/auth/forgot', v, { quiet: true });
    fill(box, title(t('Check your mail', 'E-postanıza bakın'), t('If this address belongs to somebody here, a link is on its way. It works for one hour.', 'Bu adres buradaki birine aitse bağlantı yolda. Bir saat geçerlidir.')), btn(t('Back to sign-in', 'Girişe dön'), () => swap('login')));
  } }, field('email', t('E-mail', 'E-posta'), { type: 'email', autocomplete: 'username' })),
  h('p', { class: 'small muted' }, t('No mail set up on this panel? Run this on the machine itself: ', 'Bu panelde e-posta ayarlı değil mi? Makinenin kendisinde şunu çalıştırın: '), h('code', { class: 'break' }, t('gocker reset-password you@example.com', 'gocker reset-password siz@example.com')), '. ', asAdmin()));
}

async function reset(box, { token, swap }) {
  if (!token) throw noToken();
  hideToken('reset');
  fill(box, title(t('Choose a new password', 'Yeni parola seçin'), t('You will be signed out everywhere else, and your keys for programs (API) will be deleted.', 'Diğer tüm oturumlarınız kapatılır ve programlar için anahtarlarınız (API) silinir.')), form({ label: t('Save password', 'Parolayı kaydet'), extra: btn(t('Back to sign-in', 'Girişe dön'), () => swap('login'), { kind: 'quiet' }), onsubmit: async (v) => {
    same(v);
    await post('/auth/reset', { token, password: v.password }, { quiet: true });
    fill(box, title(t('Your password is changed', 'Parolanız değişti')), btn(t('Sign in', 'Giriş yap'), () => swap('login'), { kind: 'primary' }));
  } }, passwordField('password', t('New password', 'Yeni parola')), againField()));
}

async function invite(box, { token, done }) {
  if (!token) throw noToken();
  hideToken('invite');
  const i = await get('/auth/invite/' + encodeURIComponent(token), { quiet: true });
  const f = form({ label: t('Join', 'Katıl'), onsubmit: async (v) => { same(v); await post('/auth/invite/' + encodeURIComponent(token), { name: v.name, password: v.password, locale: lang() }, { quiet: true }); history.replaceState(null, '', '#/'); done(); } },
    field('name', t('Your name', 'Adınız'), { autocomplete: 'name', maxlength: 80 }), passwordField('password', t('Password', 'Parola'), () => ({ email: i.email, name: f.elements.name.value })), againField());
  fill(box, title(t('You are invited', 'Davet edildiniz'), t('Create your account for {0}.', '{0} için hesabınızı oluşturun.', i.email)), f);
}
