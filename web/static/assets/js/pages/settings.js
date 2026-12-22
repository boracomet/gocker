// The person's own account, and panel-wide settings.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, ago, dateTime, setLang, lang } from '../i18n.js';
import { h, btn, card, head, note, form, field, check, tabs, dialog, confirm, copy, status, toast, command } from '../ui.js';
import { icon } from '../icons.js';
import { state, can, reloadMe, roleName, signOut } from '../main.js';
import { portProblems } from '../parts.js';
import { passwordField } from './gate.js';

const RELEASES = 'https://github.com/boracomet/gocker/releases';

export default async function settings({ params, signal, refresh }) {
  const tab = params.tab || 'profile', panel = can('settings.manage');
  return [head(t('Settings', 'Ayarlar')), tabs([['profile', t('My account', 'Hesabım'), '#/settings/profile'], ['sessions', t('Devices and keys', 'Oturumlar ve anahtarlar'), '#/settings/sessions'], panel && ['panel', t('Panel', 'Panel'), '#/settings/panel']], tab, t('Settings', 'Ayarlar')),
    await ({ profile, sessions, panel: panelTab }[tab] || profile)()];

  async function profile() {
    const me = state.me;
    return h('div', { class: 'stack-l' },
      me.mustEnableTwoFactor && note('warn', t('Your panel asks everybody in your role to turn on two-step sign-in. Please do it now to continue.', 'Paneliniz rolünüzdeki herkesten iki adımlı girişi açmasını istiyor. Devam etmek için lütfen şimdi açın.')),
      card(t('Two-step sign-in', 'İki adımlı giriş'), me.twoFactor
        ? h('div', { class: 'stack' }, status('ok', t('On: your password alone is not enough to get in', 'Açık: yalnızca parolanızla girilemez')), h('div', { class: 'row' }, btn(t('New recovery codes', 'Yeni kurtarma kodları'), async () => codes((await post('/me/2fa/recovery')).recoveryCodes), { kind: 's' }), btn(t('Turn off', 'Kapat'), () => dialog(t('Turn off two-step sign-in?', 'İki adımlı giriş kapatılsın mı?'), (close) => form({ danger: true, label: t('Turn off', 'Kapat'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await post('/me/2fa/disable', { code: v.code.trim() }); close(); await reloadMe(); refresh(); } }, field('code', t('Code from your app', 'Uygulamanızdaki kod'), { inputmode: 'numeric', autocomplete: 'one-time-code' }))), { kind: 's quiet' })))
        : h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('After your password you also type a short code from your phone. Somebody who steals your password still cannot get in.', 'Parolanızdan sonra telefonunuzdaki kısa bir kodu da yazarsınız. Parolanızı çalan biri yine de giremez.')), h('div', null, btn(t('Turn on', 'Aç'), enable, { kind: 'primary', icon: 'phone' })))),
      h('div', { class: 'grid two' },
        card(t('About you', 'Bilgileriniz'), form({ onsubmit: async (v) => { await patch('/me', { name: v.name, locale: v.locale }); window.gockerTheme.set(v.theme); setLang(v.locale); location.reload(); } }, field('name', t('Name', 'Ad'), { value: me.name, maxlength: 80, autocomplete: 'name' }), h('div', { class: 'cols' }, field('locale', t('Language', 'Dil'), { value: lang(), options: [['tr', 'Türkçe'], ['en', 'English']] }), field('theme', t('Look', 'Görünüm'), { value: window.gockerTheme.get(), options: [['light', t('Light', 'Açık')], ['dark', t('Dark', 'Koyu')], ['system', t('Like my device', 'Cihazım gibi')]] })), h('p', { class: 'small muted' }, `${me.email} · ${roleName(me)}`))),
        card(t('Change password', 'Parola değiştir'), form({ onsubmit: async (v, f) => { await post('/me/password', { current: v.current, password: v.password }); f.reset(); toast(t('Password changed. Your other devices were signed out.', 'Parola değişti. Diğer cihazlarınızdaki oturumlar kapatıldı.')); } }, field('current', t('Current password', 'Şimdiki parola'), { type: 'password', autocomplete: 'current-password' }), passwordField('password', t('New password', 'Yeni parola'), () => ({ email: me.email, name: me.name }))))),
      h('div', null, btn(t('Sign out', 'Çıkış yap'), signOut, { icon: 'out' })));
  }

  async function enable() {
    const s = await post('/me/2fa/start');
    const got = await dialog(t('Turn on two-step sign-in', 'İki adımlı girişi aç'), (close) => h('ol', { class: 'steps' },
      h('li', null, h('h3', null, t('Get an authenticator app', 'Bir doğrulama uygulaması edinin')), h('p', { class: 'muted' }, t('For example Google Authenticator, Microsoft Authenticator, 1Password or Apple Passwords.', 'Örneğin Google Authenticator, Microsoft Authenticator, 1Password ya da Apple Parolalar.'))),
      h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Scan this code with it', 'Bu kodu onunla okutun')), h('img', { src: s.qr, alt: t('QR code for your authenticator app', 'Doğrulama uygulamanız için QR kod'), width: 200, height: 200, style: 'background:#fff;border-radius:12px;padding:10px;image-rendering:pixelated' }), h('details', null, h('summary', { class: 'small' }, t('I cannot scan it', 'Okutamıyorum')), h('code', { class: 'break' }, s.secret)))),
      h('li', null, h('h3', null, t('Type the 6 digits it shows', 'Gösterdiği 6 rakamı yazın')), form({ label: t('Turn on', 'Aç'), onsubmit: async (v) => close(await post('/me/2fa/enable', { code: v.code.trim() })) }, h('div', { class: 'code-inputs' }, field('code', t('Code', 'Kod'), { inputmode: 'numeric', maxlength: 24, autocomplete: 'one-time-code' }))))));
    if (!got) return;
    await codes(got.recoveryCodes);
    await reloadMe();
    refresh();
  }
  function codes(list) {
    return dialog(t('Keep these recovery codes', 'Bu kurtarma kodlarını saklayın'), (close) => [note('warn', t('If you lose your phone, each of these lets you in once. They are shown only now.', 'Telefonunuzu kaybederseniz her biri bir kez girmenizi sağlar. Yalnızca şimdi gösterilir.')), h('pre', { class: 'log', style: 'min-height:0;columns:2' }, list.join('\n')), h('div', { class: 'dlg-foot' }, btn(t('Copy', 'Kopyala'), () => copy(list.join('\n')), { icon: 'copy' }), btn(t('I saved them', 'Sakladım'), () => close(true), { kind: 'primary' }))], { sticky: true });
  }

  async function sessions() {
    const [s, k] = await Promise.all([get('/me/sessions', { signal }), get('/me/tokens', { signal })]);
    const add = async () => {
      const r = await dialog(t('New key', 'Yeni anahtar'), (close) => form({ label: t('Create', 'Oluştur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => close(await post('/me/tokens', { name: v.name, readOnly: v.readOnly, days: Number(v.days) })) }, h('p', { class: 'muted' }, t('For scripts and other programs. It can do what you can do, so guard it like a password.', 'Betikler ve başka programlar için. Sizin yapabildiklerinizi yapabilir, bu yüzden parola gibi koruyun.')), field('name', t('What is it for?', 'Ne için?'), { maxlength: 60 }), field('days', t('Works for', 'Geçerlilik'), { value: 90, options: [[30, t('30 days', '30 gün')], [90, t('90 days', '90 gün')], [365, t('a year', 'bir yıl')], [0, t('forever', 'süresiz')]] }), check('readOnly', t('May only look, not change', 'Yalnızca bakabilir, değiştiremez'), true)));
      if (r) { await dialog(t('Copy it now', 'Şimdi kopyalayın'), () => [note('warn', t('It is shown only once.', 'Yalnızca bir kez gösterilir.')), h('div', { class: 'cmd' }, h('code', null, r.token), btn('', () => copy(r.token), { icon: 'copy', kind: 'quiet icon s', aria: t('Copy', 'Kopyala') }))]); refresh(); }
    };
    return h('div', { class: 'stack-l' },
      h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Where you are signed in', 'Oturumunuzun açık olduğu yerler')), s.items.length > 1 && btn(t('Sign out everywhere else', 'Diğerlerinin hepsini kapat'), async () => { await post('/me/sessions/end-others'); refresh(); }, { kind: 's' })), h('div', { class: 'list' }, s.items.map((x) => h('div', null, icon('laptop'), h('div', { class: 'grow' }, h('strong', null, x.device), h('div', { class: 'small muted' }, `${x.ip} · ${ago(x.lastSeenAt)}`)), x.current ? h('span', { class: 'tag ok' }, t('this one', 'burası')) : btn(t('Sign out', 'Kapat'), async () => { await del('/me/sessions/' + x.id); refresh(); }, { kind: 's quiet' }))))),
      h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Keys for programs (API)', 'Programlar için anahtarlar (API)')), btn(t('New key', 'Yeni anahtar'), add, { icon: 'plus', kind: 's' })), k.items.length ? h('div', { class: 'list' }, k.items.map((x) => h('div', null, icon('key'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, x.name), h('div', { class: 'small muted' }, [t('last used ', 'son kullanım: ') + ago(x.lastUsedAt), x.expiresAt ? t('until ', 'bitiş: ') + dateTime(x.expiresAt) : t('never expires', 'süresiz')].join(' · '))), h('span', { class: 'tag' }, x.readOnly ? t('looks only', 'yalnızca bakar') : t('can change', 'değiştirebilir')), btn('', async () => { if (await confirm(t(`Delete ${x.name}?`, `${x.name} silinsin mi?`), t('Programs using it stop working.', 'Onu kullanan programlar çalışmaz olur.'), t('Delete', 'Sil'), { danger: true })) { await del('/me/tokens/' + x.id); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))) : h('p', { class: 'muted', style: 'padding:0 1.25rem 1.25rem' }, t('None. You only need one to use Gocker from a script.', 'Yok. Yalnızca Gocker’ı bir betikten kullanacaksanız gerekir.')), h('div', { class: 'stack-s', style: 'padding:.4rem 1.25rem 1.25rem' }, h('p', { class: 'muted' }, t('With a key you can also use Gocker from the terminal of your own computer. Install it there, then:', 'Bir anahtarla Gocker’ı kendi bilgisayarınızın terminalinden de kullanabilirsiniz. Oraya kurun, sonra:')), command('gocker login ' + location.origin), h('p', { class: 'small muted' }, t('Then for example: gocker apps, gocker deploy blog, gocker logs blog. All commands: gocker help', 'Ardından örneğin: gocker apps, gocker deploy blog, gocker logs blog. Tüm komutlar: gocker help')))));
  }

  // Gocker does not look for new versions by itself, so this says how to get one. Same commands as in the README.
  function update() {
    const windows = state.info.os === 'windows';
    return h('details', null, h('summary', null, t('How to update', 'Nasıl güncellenir')), h('div', { class: 'stack-s' },
      h('p', { class: 'muted' }, windows ? t('Open PowerShell as administrator on this machine and run the installer again. Your apps and settings stay.', 'Bu makinede PowerShell’i yönetici olarak açın ve kurulumu yeniden çalıştırın. Uygulamalarınız ve ayarlarınız kalır.')
        : t('Run the installer again on this machine. Your apps and settings stay. If you installed Gocker without sudo, leave it out.', 'Bu makinede kurulumu yeniden çalıştırın. Uygulamalarınız ve ayarlarınız kalır. Gocker’ı sudo olmadan kurduysanız o sözcüğü yazmayın.')),
      command(windows ? `irm ${RELEASES}/latest/download/install.sh | iex` : `curl -fsSL ${RELEASES}/latest/download/install.sh | sudo sh`),
      h('p', null, h('a', { href: RELEASES, target: '_blank', rel: 'noopener' }, t('See what is new', 'Yeniliklere bakın')))));
  }

  async function panelTab() {
    const [sec, proxy, drivers] = await Promise.all([get('/settings/security', { signal }), get('/proxy', { signal }), get('/drivers', { signal })]);
    return h('div', { class: 'stack-l' },
      card(t('Sign-in rules', 'Giriş kuralları'), form({ class: 'narrow', onsubmit: async (v) => { await put('/settings/security', { requireTwoFactor: v.requireTwoFactor, checkBreaches: v.checkBreaches, sessionDays: v.sessionDays }); toast(t('Saved', 'Kaydedildi')); await reloadMe(); refresh(); } }, field('requireTwoFactor', t('Who must use two-step sign-in', 'Kimler iki adımlı giriş kullanmak zorunda'), { value: sec.requireTwoFactor, options: [['off', t('nobody', 'kimse')], ['admins', t('owners and administrators', 'sahipler ve yöneticiler')], ['everyone', t('everybody', 'herkes')]] }), check('checkBreaches', t('Refuse passwords that leaked elsewhere', 'Başka yerlerde sızmış parolaları reddet'), sec.checkBreaches, t('Asks haveibeenpwned.com with only the first 5 characters of a scrambled form. The password itself never leaves this machine.', 'haveibeenpwned.com’a parolanın karıştırılmış halinin yalnızca ilk 5 karakteriyle sorulur. Parolanın kendisi bu makineden çıkmaz.')), field('sessionDays', t('Stay signed in for (days)', 'Oturum kaç gün açık kalsın'), { type: 'number', min: 1, max: 90, value: sec.sessionDays }))),
      card(t('Certificates for https', 'https sertifikaları'), h('div', { class: 'stack' }, portProblems(proxy.httpProblem, proxy.httpsProblem), h('dl', { class: 'kv' }, h('dt', null, 'http'), h('dd', { class: 'mono break' }, proxy.http), h('dt', null, 'https'), h('dd', { class: 'mono break' }, proxy.https)), form({ class: 'narrow', onsubmit: async (v) => { await put('/proxy', v); toast(t('Saved', 'Kaydedildi')); } }, field('email', t("E-mail for Let's Encrypt", "Let's Encrypt için e-posta"), { type: 'email', value: proxy.email, help: t("Optional. Let's Encrypt no longer writes when a certificate is about to end. Gocker tells you when it cannot renew one: choose that event under Notifications.", "İsteğe bağlı. Let's Encrypt artık süresi dolmak üzere olan sertifikalar için yazmıyor. Gocker birini yenileyemezse size bildirir: bu olayı Bildirimler bölümünde seçin.") })), proxy.certificates?.length > 0 && h('div', { class: 'list' }, proxy.certificates.map((c) => h('div', { style: 'padding-inline:0' }, icon('lock'), h('div', { class: 'grow break' }, c.host, c.error && h('div', { class: 'small muted' }, c.error)), c.error ? status('bad', t('Problem', 'Sorun var')) : h('span', { class: 'small muted' }, t('until ', 'bitiş: ') + dateTime(c.expiresAt))))))),
      card(t('Where apps can run', 'Uygulamalar nerede çalışabilir'), h('div', { class: 'stack' }, drivers.items.map((d) => h('div', null, h('div', { class: 'between' }, h('strong', null, d.name === 'docker' ? t('In containers', 'Konteynerlerde') : t('Directly on this machine', 'Doğrudan bu makinede')), d.available ? status('ok', [d.engine, d.version].filter(Boolean).join(' ')) : status('warn', t('Not available', 'Kullanılamıyor'))), !d.available && h('p', { class: 'small muted' }, tx(d.problem), ' ', tx(d.fix), ' ', d.helpUrl && h('a', { href: d.helpUrl, target: '_blank', rel: 'noopener' }, t('Help', 'Yardım'))))))),
      h('div', { class: 'small stack-s' }, h('p', { class: 'muted' }, `Gocker ${state.info.version} · ${state.info.os}/${state.info.arch}`), update()));
  }
}
