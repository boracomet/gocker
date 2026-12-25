// The person's own account, and panel-wide settings.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, ago, around, dateTime, setLang, lang, LANGS } from '../i18n.js';
import { h, fill, btn, card, meter, head, note, form, field, check, choices, tabs, dialog, confirm, copy, status, toast, command } from '../ui.js';
import { icon } from '../icons.js';
import { state, can, reloadMe, roleName, signOut } from '../main.js';
import { engineBox } from '../engine.js';
import { portProblems } from '../parts.js';
import { passwordField } from './gate.js';
import { addressCard, newAddress } from './address.js';
import logTargets from './logtargets.js';
import assistants, { keyList, levels, lives, rights } from './assistants.js';
import { moveCard } from './move.js';
import { standbyCard } from './standby.js';
import { startupCard } from './startup.js';
import { possible, elsewhere, create, use } from '../passkey.js';
import certs from './certs.js';

const RELEASES = 'https://github.com/boracomet/gocker/releases';

export default async function settings({ params, signal, refresh }) {
  const tab = params.tab === 'cloudflare' ? 'domains' : params.tab || 'profile', panel = can('settings.manage');
  return [head(t('Settings', 'Ayarlar')), tabs([['profile', t('My account', 'Hesabım'), '#/settings/profile'], ['sessions', t('Devices and keys', 'Oturumlar ve anahtarlar'), '#/settings/sessions'], ['assistants', t('Connect Claude', "Claude'u bağla"), '#/settings/assistants'], panel && ['panel', t('Panel', 'Panel'), '#/settings/panel'], panel && ['variables', t('Shared variables', 'Ortak değişkenler'), '#/settings/variables'], panel && ['registries', t('Private images', 'Özel imajlar'), '#/settings/registries'], panel && ['domains', t('Domains', 'Alan adları'), '#/settings/domains'], panel && ['logs', t('Logs and numbers', 'Günlükler ve ölçümler'), '#/settings/logs']], tab, t('Settings', 'Ayarlar')),
    await ({ profile, sessions, assistants: () => assistants({ signal, refresh }), panel: panelTab, variables, registries, domains: async () => (await import('./domains.js')).default({ signal, refresh }), logs: () => logTargets({ signal, refresh }) }[tab] || profile)()];

  // Variables that several apps use, such as the address of a mail server.
  async function variables() {
    const [{ items }, vault] = await Promise.all([get('/variables', { signal }), get('/vault', { signal })]);
    // where lets people choose between a value of its own and one that stays in the vault.
    const where = (v, own) => {
      if (!vault.connected && !v?.source) return own;
      const mine = h('div', { class: 'stack' }, own), there = field('source', t('Place in the vault', 'Kasadaki yeri'), { mono: true, value: v?.source || '', autocomplete: 'off', placeholder: 'secret/blog#password', help: t('The path, then # and the name of the field.', 'Yolu, ardından # ve alanın adı.') });
      const show = (at) => { for (const [box, on] of [[mine, at === 'here'], [there, at === 'vault']]) { box.hidden = !on; for (const i of box.querySelectorAll('input')) i.disabled = !on; } };
      const at = v?.source ? 'vault' : 'here';
      show(at);
      return [choices('at', t('Where the value is kept', 'Değer nerede dursun'), [{ value: 'here', icon: 'lock', title: t('In Gocker', "Gocker'da") }, { value: 'vault', icon: 'key', title: t('In the vault', 'Kasada') }], at, show), mine, there];
    };
    const edit = (v) => dialog(v ? v.key : t('Add a shared variable', 'Ortak değişken ekle'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (f) => {
      const key = v?.key || f.key.trim();
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) throw Object.assign(new Error(t('Use letters, digits and _, and do not start with a digit.', 'Harf, rakam ve _ kullanın, rakamla başlamayın.')), { field: 'key' });
      const { item } = await put('/variables/' + key, f.at === 'vault' ? { source: f.source } : { value: v?.secret && !f.value ? null : f.value, secret: v?.secret || f.secret, source: '' });
      close(); await refresh();
      toast(item.used > 0 ? t('Saved. The apps that use it get the new value when they are published again.', 'Kaydedildi. Onu kullanan uygulamalar yeni değeri yeniden yayınlandıklarında alır.') : t('Saved', 'Kaydedildi'));
    } },
      !v && field('key', t('Name', 'Ad'), { required: true, mono: true, placeholder: 'SMTP_HOST', help: t('Letters, digits and _', 'Harf, rakam ve _') }),
      where(v, [field('value', t('Value', 'Değer'), { mono: true, type: v?.secret ? 'password' : 'text', value: v?.value || '', autocomplete: 'off', placeholder: v?.secret ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : '' }),
        !v?.secret && check('secret', t('Secret', 'Gizli'), !v, t('It is never shown again. You can still replace it.', 'Bir daha gösterilmez. Yine de değiştirebilirsiniz.'))])));
    const remove = async (v) => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', v.key), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) { await del('/variables/' + encodeURIComponent(v.key)); refresh(); } };
    return h('div', { class: 'stack-l' }, h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Shared variables', 'Ortak değişkenler')), btn(t('Add', 'Ekle'), () => edit(), { icon: 'plus', kind: 's' })),
      h('p', { class: 'muted', style: 'padding:0 1.25rem .8rem' }, t('Write a value once and use it in several apps, such as the address and password of your mail server. An app only gets it when you add it under its variables.', 'Bir değeri bir kez yazın, birden çok uygulamada kullanın; örneğin posta sunucunuzun adresini ve parolasını. Uygulama onu yalnızca siz değişkenlerine eklediğinizde alır.')),
      h('div', { class: 'list' }, items.map((v) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'mono break' }, v.key), h('div', { class: 'small muted break' }, v.source ? [t('from the vault:', 'kasadan:'), ' ', h('span', { class: 'mono' }, v.source)] : v.secret ? t('hidden', 'gizli') : v.value || t('empty', 'boş')),
        tx(v.problem) && h('div', { class: 'small' }, tx(v.problem), ' ', t('The value read {0} still counts.', '{0} okunan değer hâlâ geçerli.', ago(v.readAt))),
        h('div', { class: 'small muted' }, v.used ? [t('used by', 'kullanan:'), ' ', v.apps.map((a, i) => [i > 0 && ', ', h('a', { href: `#/apps/${a.id}/variables` }, a.name)]), v.used > v.apps.length && ` +${v.used - v.apps.length}`] : t('not used yet', 'henüz kullanılmıyor'))),
        btn(t('Change', 'Değiştir'), () => edit(v), { kind: 's quiet' }), btn('', () => remove(v), { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }))))), vaultCard(vault));
  }

  // A company may keep its secrets in a vault. Everybody else never needs this card.
  function vaultCard(v) {
    const edit = () => dialog(t('Connect a vault', 'Kasa bağla'), (close) => form({ label: t('Connect', 'Bağla'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (f) => { await put('/vault', f); close(); toast(t('Connected', 'Bağlı')); refresh(); } },
      field('address', t('Address', 'Adres'), { mono: true, required: true, value: v.address, placeholder: 'https://vault.example.com:8200' }),
      field('token', t('Token', 'Anahtar'), { mono: true, type: 'password', required: !v.connected, autocomplete: 'off', placeholder: v.connected ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : '', help: t('Give it only the right to read what your apps need.', 'Ona yalnızca uygulamalarınıza gerekenleri okuma izni verin.') }),
      field('namespace', t('Namespace, if you use them', 'Ad alanı, kullanıyorsanız'), { mono: true, value: v.namespace })));
    const off = async () => { if (await confirm(t('Disconnect the vault?', 'Kasa bağlantısı kesilsin mi?'), t('Gocker forgets its address and token. Nothing changes in the vault.', 'Gocker adresini ve anahtarını unutur. Kasada hiçbir şey değişmez.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/vault'); refresh(); } };
    return card(t('Vault', 'Kasa'), h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Does your company keep its secrets in HashiCorp Vault or OpenBao? A shared variable can take its value from there. Gocker reads it again for every new version, and keeps the last value in case the vault is away.', "Şirketiniz gizli bilgilerini HashiCorp Vault'ta ya da OpenBao'da mı tutuyor? Ortak bir değişken değerini oradan alabilir. Gocker onu her yeni sürümde yeniden okur, kasaya ulaşılamazsa diye son değeri saklar.")),
      v.connected && h('div', { class: 'stack-xs' }, tx(v.problem) ? status('bad', tx(v.problem)) : status('ok', t('Connected', 'Bağlı')), h('div', { class: 'small muted break' }, v.address),
        v.runsOutAt > 0 && !v.renewable && h('div', { class: 'small' }, t('The token runs out on {0}. Put in a new one before that.', 'Anahtarın süresi {0} tarihinde doluyor. Ondan önce yenisini girin.', dateTime(v.runsOutAt)))),
      h('div', { class: 'row' }, btn(v.connected ? t('Change', 'Değiştir') : t('Connect', 'Bağla'), edit, { icon: v.connected ? '' : 'key' }), v.connected && btn(t('Disconnect', 'Bağlantıyı kes'), off, { kind: 'quiet' }))));
  }

  // Sign-ins for places with private images. The password only goes in, never out again.
  async function registries() {
    const { items } = await get('/registries', { signal }), name = (host) => host === 'docker.io' ? 'Docker Hub' : host;
    const edit = (r) => dialog(r ? name(r.host) : t('Add a registry', 'Depo ekle'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await put('/registries', { host: r?.host || v.host, username: v.username, password: v.password }); close(); toast(t('Saved. The sign-in works.', 'Kaydedildi. Giriş çalışıyor.')); refresh(); } },
      !r && field('host', t('Address', 'Adres'), { required: true, placeholder: 'ghcr.io', autocapitalize: 'none', help: t('Docker Hub: docker.io · GitHub: ghcr.io · GitLab: registry.gitlab.com', 'Docker Hub: docker.io · GitHub: ghcr.io · GitLab: registry.gitlab.com') }),
      field('username', t('User name', 'Kullanıcı adı'), { required: true, value: r?.username || '', autocomplete: 'off', autocapitalize: 'none' }), field('password', t('Access token or password', 'Erişim anahtarı ya da parola'), { type: 'password', required: true, autocomplete: 'off', help: t('A token that may only read is enough.', 'Yalnızca okuma izni olan bir anahtar yeterlidir.') })));
    const remove = async (r) => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', name(r.host)), t('Apps that run keep running, but their private images can no longer be downloaded.', 'Çalışan uygulamalar çalışmaya devam eder ama özel imajları artık indirilemez.'), t('Delete', 'Sil'), { danger: true })) { await del('/registries/' + r.id); refresh(); } };
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Private images', 'Özel imajlar')), btn(t('Add', 'Ekle'), () => edit(), { icon: 'plus', kind: 's' })), h('p', { class: 'muted', style: 'padding:0 1.25rem .8rem' }, t('Gocker signs in here when an app uses a private image. The password is kept encrypted and only goes to this registry.', 'Bir uygulama özel bir imaj kullandığında Gocker buraya giriş yapar. Parola şifreli saklanır ve yalnızca bu depoya gönderilir.')), h('p', { class: 'muted', style: 'padding:0 1.25rem .8rem' }, t('Everybody who may create apps, or change the code or the image of one, can use every image this sign-in opens. So use a token that may only read what is needed.', 'Uygulama oluşturabilen ya da birinin kodunu veya imajını değiştirebilen herkes, bu girişin açtığı bütün imajları kullanabilir. Bu yüzden yalnızca gerekeni okuyabilen bir anahtar kullanın.')),
      h('div', { class: 'list' }, items.map((r) => h('div', null, icon('box'), h('div', { class: 'grow' }, h('strong', null, name(r.host)), h('div', { class: 'small muted break' }, r.username)), btn(t('Change', 'Değiştir'), () => edit(r), { kind: 's quiet' }), btn('', () => remove(r), { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))));
  }

  async function profile() {
    const me = state.me, [keys, link] = await Promise.all([me.twoFactor ? get('/me/passkeys', { signal }).then((r) => r.items) : [], me.mustEnableTwoFactor ? {} : get('/me/oidc', { signal })]);
    return h('div', { class: 'stack-l' },
      me.mustEnableTwoFactor && note('warn', t('Your panel asks everybody in your role to turn on two-step sign-in. Please do it now to continue.', 'Paneliniz rolünüzdeki herkesten iki adımlı girişi açmasını istiyor. Devam etmek için lütfen şimdi açın.')),
      card(t('Two-step sign-in', 'İki adımlı giriş'), me.twoFactor ? secondOn(me, keys) : secondOff()),
      link.name && card(t('Sign in with {0}', '{0} ile giriş', link.name), linked(link)),
      h('div', { class: 'grid two' },
        card(t('About you', 'Bilgileriniz'), form({ onsubmit: async (v) => { await patch('/me', { name: v.name, locale: v.locale }); window.gockerTheme.set(v.theme); await setLang(v.locale); location.reload(); } }, field('name', t('Name', 'Ad'), { value: me.name, maxlength: 80, autocomplete: 'name' }), h('div', { class: 'cols' }, field('locale', t('Language', 'Dil'), { value: lang(), options: LANGS }), field('theme', t('Look', 'Görünüm'), { value: window.gockerTheme.get(), options: [['light', t('Light', 'Açık')], ['dark', t('Dark', 'Koyu')], ['system', t('Like my device', 'Cihazım gibi')]] })), h('p', { class: 'small muted' }, `${me.email} · ${roleName(me)}`))),
        card(me.hasPassword ? t('Change password', 'Parola değiştir') : t('Choose a password', 'Parola belirle'), !me.hasPassword && h('p', { class: 'muted' }, t('You sign in with your company account and need none. With a password you can also get in when that does not work, unless your panel only allows the company account.', 'Şirket hesabınızla giriyorsunuz, parola gerekmez. Parolanız olursa o çalışmadığında da girebilirsiniz; paneliniz yalnızca şirket hesabına izin veriyorsa bu geçerli değildir.')), form({ onsubmit: async (v, f) => { await post('/me/password', { current: v.current || '', password: v.password }); f.reset(); if (!me.hasPassword) { await reloadMe(); refresh(); } toast(t('Password changed. Your other devices were signed out.', 'Parola değişti. Diğer cihazlarınızdaki oturumlar kapatıldı.')); } }, me.hasPassword && field('current', t('Current password', 'Şimdiki parola'), { type: 'password', autocomplete: 'current-password' }), passwordField('password', t('New password', 'Yeni parola'), () => ({ email: me.email, name: me.name }))))),
      h('div', null, btn(t('Sign out', 'Çıkış yap'), signOut, { icon: 'out' })));
  }

  // The provider takes the place of the password at sign-in. Whoever has a password keeps it, for sensitive steps.
  function linked(l) {
    const off = async () => { if (await confirm(t('Disconnect {0}?', '{0} bağlantısı kesilsin mi?', l.name), t('You then sign in with your password. If {0} knows you by the same e-mail address, its button connects you again.', 'Ardından parolanızla girersiniz. {0} sizi aynı e-posta adresiyle tanıyorsa düğmesi sizi yeniden bağlar.', l.name), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/me/oidc'); refresh(); } };
    return l.connected
      ? h('div', { class: 'stack' }, status('ok', t('Connected', 'Bağlı')), h('p', { class: 'small muted break' }, [l.email, l.lastUsedAt > 0 && t('last used {0}', 'son kullanım: {0}', ago(l.lastUsedAt))].filter(Boolean).join(' · ')), !l.onlyWay && h('div', null, btn(t('Disconnect', 'Bağlantıyı kes'), off, { kind: 's quiet' })))
      : h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Connect your account there, and one click brings you in here. Two-step sign-in stays as it is.', 'Oradaki hesabınızı bağlayın, buraya tek tıkla girin. İki adımlı giriş olduğu gibi kalır.')), h('div', null, btn(t('Connect', 'Bağla'), async () => { location.assign((await post('/me/oidc/start')).url); }, { icon: 'key' })));
  }

  // where says why this page cannot ask for a fingerprint, and leads to the address that can.
  function where() {
    return !possible() && h('p', { class: 'small muted' }, elsewhere()
      ? around(t('Browsers allow fingerprints only under a name, not under a number. Open the panel here instead: {0}', 'Tarayıcılar parmak izine yalnızca adla açılan adreslerde izin verir, rakamla açılanlarda vermez. Paneli buradan açın: {0}'), h('a', { href: elsewhere() }, 'localhost'))
      : t('To use your fingerprint, open the panel on an https address or on localhost.', 'Parmak izinizi kullanmak için paneli https adresinden ya da localhost üzerinden açın.'));
  }

  function secondOff() {
    return h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('After your password you also confirm that it is you: with your fingerprint, your face or a short code from your phone. Somebody who steals your password still cannot get in.', 'Parolanızdan sonra siz olduğunuzu da onaylarsınız: parmak izinizle, yüzünüzle ya da telefonunuzdaki kısa bir kodla. Parolanızı çalan biri yine de giremez.')),
      h('div', { class: 'row' }, possible() && btn(t('Use my fingerprint', 'Parmak izimi kullan'), addKey, { kind: 'primary', icon: 'finger' }), btn(t('Use an authenticator app', 'Doğrulama uygulaması kullan'), enable, { kind: possible() ? '' : 'primary', icon: 'phone' })), where());
  }

  function secondOn(me, keys) {
    const remove = async (k) => { if (await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', k.name), t('You can no longer sign in with it. Your other ways stay.', 'Onunla artık giriş yapamazsınız. Diğer yollarınız kalır.'), t('Remove', 'Kaldır'), { danger: true })) { await del('/me/passkeys/' + k.id); refresh(); } };
    const way = (i, name, about, action) => h('div', { style: 'padding-inline:0' }, icon(i), h('div', { class: 'grow' }, h('strong', null, name), h('div', { class: 'small muted break' }, about)), action);
    return h('div', { class: 'stack' }, status('ok', t('On: your password alone is not enough to get in', 'Açık: yalnızca parolanızla girilemez')),
      h('div', { class: 'list' }, me.twoFactorApp && way('phone', t('Authenticator app', 'Doğrulama uygulaması'), t('A code of 6 digits from your phone', 'Telefonunuzdaki 6 haneli kod')),
        keys.map((k) => way('finger', k.name, [t('works at {0}', 'çalıştığı adres: {0}', k.host), t('added {0}', 'eklendi: {0}', ago(k.createdAt)), k.lastUsedAt > 0 && t('last used {0}', 'son kullanım: {0}', ago(k.lastUsedAt))].filter(Boolean).join(' · '), (keys.length > 1 || me.twoFactorApp) && btn('', () => remove(k), { icon: 'trash', kind: 's quiet icon', aria: t('Remove', 'Kaldır') })))),
      h('div', { class: 'row' }, possible() && btn(t('Add a fingerprint', 'Parmak izi ekle'), addKey, { kind: 's', icon: 'finger' }), !me.twoFactorApp && btn(t('Add an authenticator app', 'Doğrulama uygulaması ekle'), enable, { kind: 's', icon: 'phone' }), btn(t('New recovery codes', 'Yeni kurtarma kodları'), async () => codes((await post('/me/2fa/recovery')).recoveryCodes), { kind: 's' }), btn(t('Turn off', 'Kapat'), turnOff, { kind: 's quiet' })), where());
  }

  async function turnOff() {
    let w = await post('/me/2fa/ask');
    const key = w.passkey && possible();
    return dialog(t('Turn off two-step sign-in?', 'İki adımlı giriş kapatılsın mı?'), (close) => {
      const send = async (proof) => { await post('/me/2fa/disable', proof); close(); await reloadMe(); refresh(); };
      const f = form({ danger: true, label: t('Turn off', 'Kapat'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: (v) => send({ code: v.code.trim() }) }, field('code', w.app ? t('Code from your app', 'Uygulamanızdaki kod') : t('Recovery code', 'Kurtarma kodu'), { autocomplete: 'one-time-code' }));
      if (!key) return f;
      const finger = async () => { const passkey = await use(w.passkey); try { await send({ ticket: w.ticket, passkey }); } catch (e) { w = await post('/me/2fa/ask'); throw e; } }; // a ticket works once
      return h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Confirm that it is you. Then your password alone is enough again.', 'Siz olduğunuzu onaylayın. Sonra yeniden yalnızca parolanız yeterli olur.')), h('div', null, btn(t('Confirm with my fingerprint', 'Parmak izimle onayla'), finger, { kind: 'primary danger', icon: 'finger' })),
        h('details', null, h('summary', null, w.app ? t('Type a code instead', 'Bunun yerine kod yaz') : t('Use a recovery code instead', 'Bunun yerine kurtarma kodu kullan')), f));
    });
  }

  // The question to the server comes before the dialog: browsers want the click right before they ask for the finger.
  async function addKey() {
    let s = await post('/me/passkeys/start');
    const got = await dialog(t('Add your fingerprint', 'Parmak izinizi ekleyin'), (close) => [
      h('p', { class: 'muted' }, t('Your device now asks for your fingerprint, your face or its PIN. They never leave the device: Gocker only gets a key that fits to it.', 'Cihazınız şimdi parmak izinizi, yüzünüzü ya da PIN kodunu isteyecek. Bunlar cihazdan hiç çıkmaz: Gocker yalnızca ona uyan bir anahtar alır.')),
      note('info', t('It works only when you open the panel at {0}. Under another address you need a code.', 'Yalnızca paneli {0} adresinden açtığınızda çalışır. Başka bir adreste kod gerekir.', s.host)),
      h('div', { class: 'dlg-foot' }, btn(t('Cancel', 'Vazgeç'), () => close()), btn(t('Continue', 'Devam'), async () => { const passkey = await create(s); try { close(await post('/me/passkeys', { ticket: s.ticket, passkey })); } catch (e) { s = await post('/me/passkeys/start'); throw e; } }, { kind: 'primary', icon: 'finger' }))]);
    if (got) await added(got.recoveryCodes);
  }

  // Recovery codes come only with the first way.
  async function added(list) {
    if (list.length) await codes(list);
    await reloadMe();
    toast(t('Added', 'Eklendi'));
    refresh();
  }

  async function enable() {
    const s = await post('/me/2fa/start');
    const got = await dialog(state.me.twoFactor ? t('Add an authenticator app', 'Doğrulama uygulaması ekle') : t('Turn on two-step sign-in', 'İki adımlı girişi aç'), (close) => h('ol', { class: 'steps' },
      h('li', null, h('h3', null, t('Get an authenticator app', 'Bir doğrulama uygulaması edinin')), h('p', { class: 'muted' }, t('For example Google Authenticator, Microsoft Authenticator, 1Password or Apple Passwords.', 'Örneğin Google Authenticator, Microsoft Authenticator, 1Password ya da Apple Parolalar.'))),
      h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Scan this code with it', 'Bu kodu onunla okutun')), h('img', { src: s.qr, alt: t('QR code for your authenticator app', 'Doğrulama uygulamanız için QR kod'), width: 200, height: 200, style: 'background:#fff;border-radius:12px;padding:10px;image-rendering:pixelated' }), h('details', null, h('summary', { class: 'small' }, t('I cannot scan it', 'Okutamıyorum')), h('code', { class: 'break' }, s.secret)))),
      h('li', null, h('h3', null, t('Type the 6 digits it shows', 'Gösterdiği 6 rakamı yazın')), form({ label: state.me.twoFactor ? t('Add', 'Ekle') : t('Turn on', 'Aç'), onsubmit: async (v) => close(await post('/me/2fa/enable', { code: v.code.trim() })) }, h('div', { class: 'code-inputs' }, field('code', t('Code', 'Kod'), { inputmode: 'numeric', maxlength: 24, autocomplete: 'one-time-code' }))))));
    if (got) await added(got.recoveryCodes);
  }

  function codes(list) {
    return dialog(t('Keep these recovery codes', 'Bu kurtarma kodlarını saklayın'), (close) => [note('warn', t('When you cannot use your fingerprint or your phone, each of these lets you in once. They are shown only now.', 'Parmak izinizi ya da telefonunuzu kullanamadığınızda her biri bir kez girmenizi sağlar. Yalnızca şimdi gösterilir.')), h('pre', { class: 'log', style: 'min-height:0;columns:2' }, list.join('\n')), h('div', { class: 'dlg-foot' }, btn(t('Copy', 'Kopyala'), () => copy(list.join('\n')), { icon: 'copy' }), btn(t('I saved them', 'Sakladım'), () => close(true), { kind: 'primary' }))], { sticky: true });
  }

  async function sessions() {
    const [s, k] = await Promise.all([get('/me/sessions', { signal }), get('/me/tokens', { signal })]);
    const add = async () => {
      const { items: apps } = await get('/apps', { signal });
      const r = await dialog(t('New key', 'Yeni anahtar'), (close) => {
        const everything = field('may', t('What may it do?', 'Neler yapabilsin?'), { value: 'look', options: levels().map((l) => [l.value, l.title]) });
        const some = h('div', { class: 'stack-s', hidden: true },
          h('div', { class: 'stack-s', style: 'max-height:12rem;overflow:auto' }, apps.map((a) => check('app:' + a.id, a.name))),
          field('level', t('What may it do with them?', 'Bunlarla ne yapabilsin?'), { value: 'use', options: [['view', t('Only look', 'Yalnızca bakma')], ['use', t('Publish, restart and stop', 'Yayınlama, yeniden başlatma ve durdurma')], ['manage', t('Change everything about them', 'Her ayarlarını değiştirme')]] }));
        return form({ label: t('Create', 'Oluştur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
          const body = { name: v.name, days: Number(v.days) };
          if (v.reach !== 'some') Object.assign(body, rights(v.may));
          else {
            Object.assign(body, { readOnly: v.level === 'view', level: v.level, apps: apps.filter((a) => v['app:' + a.id]).map((a) => a.id) });
            if (!body.apps.length) throw new Error(t('Choose at least one app.', 'En az bir uygulama seçin.'));
          }
          close(await post('/me/tokens', body));
        } }, h('p', { class: 'muted' }, t('For scripts and other programs. Guard it like a password, and give it no more than it needs.', 'Betikler ve başka programlar için. Parola gibi koruyun ve gerekenden fazlasını vermeyin.')),
        field('name', t('What is it for?', 'Ne için?'), { maxlength: 60 }), field('days', t('Works for', 'Geçerlilik'), { value: 90, options: lives() }),
        apps.length > 0 && field('reach', t('What may it reach?', 'Nereye erişebilsin?'), { value: 'all', options: [['all', t('Everything that I may', 'Benim erişebildiğim her şeye')], ['some', t('Only some apps', 'Yalnızca bazı uygulamalara')]], onchange: (e) => { some.hidden = e.target.value === 'all'; everything.hidden = !some.hidden; } }), everything, some);
      });
      if (r) { await dialog(t('Copy it now', 'Şimdi kopyalayın'), () => [note('warn', t('It is shown only once.', 'Yalnızca bir kez gösterilir.')), h('div', { class: 'cmd' }, h('code', null, r.token), btn('', () => copy(r.token), { icon: 'copy', kind: 'quiet icon s', aria: t('Copy', 'Kopyala') }))]); refresh(); }
    };
    return h('div', { class: 'stack-l' },
      h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Where you are signed in', 'Oturumunuzun açık olduğu yerler')), s.items.length > 1 && btn(t('Sign out everywhere else', 'Diğerlerinin hepsini kapat'), async () => { await post('/me/sessions/end-others'); refresh(); }, { kind: 's' })), h('div', { class: 'list' }, s.items.map((x) => h('div', null, icon('laptop'), h('div', { class: 'grow' }, h('strong', null, x.device), h('div', { class: 'small muted' }, `${x.ip} · ${ago(x.lastSeenAt)}`)), x.current ? h('span', { class: 'tag ok' }, t('this one', 'burası')) : btn(t('Sign out', 'Kapat'), async () => { await del('/me/sessions/' + x.id); refresh(); }, { kind: 's quiet' }))))),
      h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Keys for programs (API)', 'Programlar için anahtarlar (API)')), btn(t('New key', 'Yeni anahtar'), add, { icon: 'plus', kind: 's' })), k.items.length ? keyList(k.items, refresh) : h('p', { class: 'muted', style: 'padding:0 1.25rem 1.25rem' }, t('None. You only need one to use Gocker from a script.', 'Yok. Yalnızca Gocker’ı bir betikten kullanacaksanız gerekir.')), h('div', { class: 'stack-s', style: 'padding:.4rem 1.25rem 1.25rem' }, h('p', { class: 'muted' }, t('With a key you can also use Gocker from the terminal of your own computer. Install it there, then:', 'Bir anahtarla Gocker’ı kendi bilgisayarınızın terminalinden de kullanabilirsiniz. Oraya kurun, sonra:')), command('gocker login ' + location.origin), h('p', { class: 'small muted' }, t('Then for example: gocker apps, gocker deploy blog, gocker logs blog. All commands: gocker help', 'Ardından örneğin: gocker apps, gocker deploy blog, gocker logs blog. Tüm komutlar: gocker help')),
        h('p', { class: 'muted' }, h('a', { href: '#/settings/assistants' }, t('Connect Claude or another assistant', 'Claude ya da başka bir asistan bağlayın'))))));
  }

  // versionCard shows whether a newer Gocker exists and installs it. While that goes on the panel is away for a moment;
  // the page keeps asking and loads itself again under the new version.
  function versionCard(first) {
    const box = card(t('Version of Gocker', "Gocker'ın sürümü")), body = h('div', { class: 'stack' }), mine = state.info.version;
    let timer;
    signal.addEventListener('abort', () => clearTimeout(timer));
    const again = (ms) => { timer = setTimeout(async () => { try { draw(await get('/update', { signal, quiet: true })); } catch (e) { if (e.name !== 'AbortError') away(); } }, ms); };
    const away = () => { fill(body, h('p', { class: 'row', role: 'status' }, status('busy', t('Gocker starts again…', 'Gocker yeniden açılıyor…')))); again(700); };
    const busy = { download: (u) => t('Downloading… {0}%', 'İndiriliyor… %{0}', Math.round(u.part * 100)), save: () => t('Copying the panel’s data, just in case…', 'Panelin verileri, ne olur ne olmaz diye kopyalanıyor…'), restart: () => t('Gocker starts again…', 'Gocker yeniden açılıyor…') };
    const install = async (u) => {
      const text = [t('The panel is away for a few seconds. Apps in containers keep running, apps that run directly on this machine pause for a moment.', 'Panel birkaç saniye kapanır. Konteynerdeki uygulamalar çalışmaya devam eder, doğrudan bu makinede çalışanlar kısa bir an durur.'), u.busy && tx(u.busy)].filter(Boolean).join(' ');
      if (!await confirm(t('Install {0}?', '{0} kurulsun mu?', u.latest.version), text, t('Install', 'Kur'))) return;
      await post('/update/install');
      again(0);
    };
    function draw(u) {
      clearTimeout(timer);
      if (u.version !== mine) return location.reload();
      if (u.step) { fill(body, h('p', { role: 'status' }, status('busy', busy[u.step](u))), u.step === 'download' && meter(u.part * 100, t('Downloaded', 'İndirilen'))); return again(500); }
      const auto = check('auto', t('Install new versions by itself', 'Yeni sürümleri kendiliğinden kur'), u.auto, t('Gocker looks every 10 minutes. It waits while an app is being published, a backup or a scheduled task runs, somebody uses a terminal or a temporary address is open. When a new version does not come up, the one from before returns with its data.', 'Gocker 10 dakikada bir bakar. Bir uygulama yayınlanırken, yedek alınırken, zamanlanmış bir görev çalışırken, biri terminaldeyken ya da geçici bir adres açıkken bekler. Yeni sürüm açılmazsa önceki sürüm verileriyle birlikte geri gelir.'));
      auto.querySelector('input').addEventListener('change', async (e) => { try { draw(await put('/update', { auto: e.target.checked })); toast(t('Saved', 'Kaydedildi')); } catch (err) { e.target.checked = u.auto; toast(err.message, 'bad'); } });
      fill(body,
        !tx(u.failed) ? null : note('bad', tx(u.failed)),
        u.last && !u.last.ok && note('warn', t('{0} did not come up on this machine, so {1} runs again. It is not tried again by itself.', '{0} bu makinede açılmadı, bu yüzden {1} yeniden çalışıyor. Kendiliğinden bir daha denenmez.', u.last.to, u.last.from)),
        h('div', { class: 'between' }, h('div', null, h('strong', null, u.version), h('div', { class: 'small muted' }, `${state.info.os}/${state.info.arch}`, u.checkedAt > 0 && ' · ' + t('looked {0}', 'son bakış: {0}', ago(u.checkedAt)))), h('div', { class: 'row' }, u.newer ? status('warn', t('{0} is out', '{0} çıktı', u.latest.version)) : u.latest && status('ok', t('Up to date', 'Güncel')), btn(t('Look now', 'Şimdi bak'), async () => draw(await post('/update/check')), { icon: 'restart', kind: 's' }))),
        tx(u.problem) && h('p', { class: 'small muted' }, tx(u.problem)),
        u.newer && u.latest.notes && h('details', null, h('summary', null, t('What is new', 'Yenilikler')), h('p', { class: 'small', style: 'white-space:pre-wrap;overflow-wrap:anywhere' }, u.latest.notes.replace(/^#+ /gm, ''))),
        u.newer && u.possible && h('div', { class: 'row' }, btn(t('Install {0}', '{0} sürümünü kur', u.latest.version), () => install(u), { kind: 'primary' }), u.auto && tx(u.busy) && h('span', { class: 'small muted' }, tx(u.busy))),
        u.possible ? auto : h('p', { class: 'muted' }, tx(u.why)),
        update());
      idle(u);
    }
    // While nothing happens here, a new version may still come by itself.
    const idle = (u) => { timer = setTimeout(async () => { try { const now = await get('/update', { signal, quiet: true }); if (now.version !== u.version || now.step) draw(now); else idle(u); } catch (e) { if (e.name !== 'AbortError') away(); } }, 15000); };
    draw(first);
    box.append(body);
    return box;
  }

  // The way without the panel. Same commands as in the README.
  function update() {
    const windows = state.info.os === 'windows';
    return h('details', null, h('summary', null, t('How to update by hand', 'Elle nasıl güncellenir')), h('div', { class: 'stack-s' },
      h('p', { class: 'muted' }, windows ? t('Open PowerShell as administrator on this machine and run the installer again. Your apps and settings stay.', 'Bu makinede PowerShell’i yönetici olarak açın ve kurulumu yeniden çalıştırın. Uygulamalarınız ve ayarlarınız kalır.')
        : t('Run the installer again on this machine. Your apps and settings stay. If you installed Gocker without sudo, leave it out.', 'Bu makinede kurulumu yeniden çalıştırın. Uygulamalarınız ve ayarlarınız kalır. Gocker’ı sudo olmadan kurduysanız o sözcüğü yazmayın.')),
      command(windows ? `irm ${RELEASES}/latest/download/install.sh | iex` : `curl -fsSL ${RELEASES}/latest/download/install.sh | sudo sh`),
      h('p', null, h('a', { href: RELEASES, target: '_blank', rel: 'noopener' }, t('See what is new', 'Yeniliklere bakın')))));
  }

  function provider(p) {
    const about = h('p', { class: 'muted' }, t('Lets people sign in with Google, Microsoft Entra ID, Keycloak, Authentik or any other provider that speaks OpenID Connect. People you invited get in, and those you welcome below get an account by themselves. Two-step sign-in stays. Your apps can ask for the same account, under “Who can open it”.', 'Kişilerin Google, Microsoft Entra ID, Keycloak, Authentik ya da OpenID Connect konuşan başka bir sağlayıcıyla girmesini sağlar. Davet ettikleriniz girebilir, aşağıda kabul ettiklerinizin hesabı da kendiliğinden açılır. İki adımlı giriş aynen kalır. Uygulamalarınız da “Kim açabilir” bölümünde aynı hesabı sorabilir.'));
    if (state.me.roleId !== 'owner') return h('div', { class: 'stack' }, about, p.on ? status('ok', p.name || p.issuer) : status('', t('Not set up', 'Ayarlı değil')), h('p', { class: 'small muted' }, t('Only an owner can change this.', 'Bunu yalnızca bir sahip değiştirebilir.')));
    const edit = async () => {
      const roles = (await get('/roles', { signal })).items.filter((r) => r.id !== 'owner').map((r) => [r.id, roleName(r)]);
      const row = (g) => { const e = h('div', { class: 'row', style: 'flex-wrap:nowrap' }, h('input', { class: 'input mono grow', value: g.group, maxlength: 200, 'aria-label': t('Group', 'Grup'), placeholder: 'developers' }), h('select', { class: 'input', style: 'width:auto', 'aria-label': t('Role', 'Rol') }, roles.map(([v, l]) => h('option', { value: v, selected: v === g.role }, l))), btn(t('Remove', 'Kaldır'), () => e.remove(), { kind: 'quiet s' })); return e; };
      const groups = h('div', { class: 'stack-s' }, p.groups.map(row));
      const listed = () => [...groups.children].map((e) => ({ group: e.querySelector('input').value.trim(), role: e.querySelector('select').value })).filter((g) => g.group);
      return dialog(t('Sign-in provider', 'Giriş sağlayıcısı'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      await put('/settings/oidc', { issuer: v.issuer, clientId: v.clientId, name: v.name, domains: v.domains.split(/[\s,]+/).filter(Boolean), role: v.role, groups: listed(), trusted: v.trusted, only: v.only, ...(v.clientSecret || !p.hasSecret ? { clientSecret: v.clientSecret } : {}) });
      close(); toast(t('Saved. The sign-in page now has a button for it.', 'Kaydedildi. Giriş sayfasında artık bir düğmesi var.')); refresh();
    } }, h('div', { class: 'stack-s' }, h('p', { class: 'small muted' }, t('First register Gocker at the provider as a web application, with this address to return to (redirect URI):', 'Önce sağlayıcıda Gocker’ı bir web uygulaması olarak kaydedin. Dönüş adresi (redirect URI) şu olsun:')), command(p.callback)),
      field('issuer', t('Address of the provider (issuer)', 'Sağlayıcının adresi (issuer)'), { value: p.issuer, required: true, mono: true, placeholder: 'https://accounts.google.com' }),
      field('clientId', t('Client ID', 'İstemci kimliği (client ID)'), { value: p.clientId, required: true, mono: true, autocomplete: 'off' }),
      field('clientSecret', t('Client secret', 'İstemci sırrı (client secret)'), { type: 'password', autocomplete: 'off', placeholder: p.hasSecret ? t('stored; leave empty to keep it', 'kayıtlı; değiştirmemek için boş bırakın') : '' }),
      field('name', t('Name on the button', 'Düğmedeki ad'), { value: p.name, maxlength: 40, placeholder: 'Google' }),
      h('details', { open: p.on && (p.domains.length > 0 || p.groups.length > 0 || p.trusted || p.only) }, h('summary', null, t('Accounts, roles and passwords', 'Hesaplar, roller ve parolalar')), h('div', { class: 'form' },
        field('domains', t('Open an account by itself for everybody at', 'Şu adreslerdeki herkese kendiliğinden hesap aç'), { rows: 2, mono: true, value: p.domains.join('\n'), placeholder: 'example.com', help: t('What comes after the @, one per line. Leave it empty when only people you invite may get in.', '@ işaretinden sonraki kısım, her satıra bir tane. Yalnızca davet ettikleriniz girebilsin istiyorsanız boş bırakın.') }),
        field('role', t('Role of these new accounts', 'Bu yeni hesapların rolü'), { options: roles, value: p.role || 'viewer' }),
        h('div', { class: 'stack-s' }, h('strong', null, t('Roles by group', 'Gruba göre rol')), h('p', { class: 'small muted' }, t('At every sign-in the first line that fits decides the role. Whoever is in one of these groups gets an account too. Write a group exactly as the provider sends it; Microsoft Entra ID sends its object ID. Owners always stay owners.', 'Her girişte uyan ilk satır rolü belirler. Bu gruplardan birinde olanın hesabı da kendiliğinden açılır. Grubu sağlayıcının gönderdiği gibi yazın; Microsoft Entra ID grubun nesne kimliğini (object ID) gönderir. Sahipler her zaman sahip kalır.')), groups, h('div', null, btn(t('Add a group', 'Grup ekle'), () => { groups.append(row({ group: '', role: 'developer' })); groups.lastChild.querySelector('input').focus(); }, { icon: 'plus', kind: 's' }))),
        check('trusted', t('Everybody’s e-mail address there is right', 'Oradaki herkesin e-posta adresi doğrudur'), p.trusted, t('Only for a provider that does not say whether it checked an address, and only when your company gives out the accounts there. Microsoft Entra ID is one of them.', 'Yalnızca bir adresi denetleyip denetlemediğini söylemeyen sağlayıcılar için ve oradaki hesapları şirketiniz veriyorsa açın. Microsoft Entra ID bunlardan biridir.')),
        check('only', t('Only this way in, no passwords', 'Yalnızca bu yolla girilsin, parola geçmesin'), p.only, t('Owners can still use their password, so that nobody is locked out when the provider does not answer. Everybody else signs in again after 12 hours at the latest.', 'Sağlayıcı yanıt vermezse kimse dışarıda kalmasın diye sahipler parolalarını kullanabilir. Diğer herkes en geç 12 saat sonra yeniden giriş yapar.'))))));
    };
    const directory = async () => {
      if (p.scim && !await confirm(t('Make a new key?', 'Yeni anahtar oluşturulsun mu?'), t('The key the directory uses now stops working at once.', 'Dizinin şu an kullandığı anahtar hemen geçersiz olur.'), t('Make a new key', 'Yeni anahtar oluştur'))) return;
      const { key } = await post('/settings/oidc/scim');
      await dialog(t('Connect the directory', 'Dizini bağla'), () => [h('p', { class: 'muted' }, t('Enter both at the provider, where it sets up accounts by itself (SCIM). Then an account here opens and closes together with the one there, at once and with all keys of that person. Owners are never touched.', 'İkisini de sağlayıcıda, hesapların kendiliğinden kurulduğu yere (SCIM) yazın. Böylece buradaki hesap oradakiyle birlikte açılır ve kapanır; hemen ve o kişinin tüm anahtarlarıyla. Sahiplere hiçbir zaman dokunulmaz.')), command(p.scimUrl, t('Address', 'Adres')), command(key, t('Key; it is shown only now', 'Anahtar; yalnızca şimdi gösterilir')), h('p', { class: 'small muted' }, t('The provider has to reach this address, so a panel that only opens in a private network cannot use it.', 'Sağlayıcının bu adrese ulaşabilmesi gerekir; yalnızca özel bir ağda açılan bir panel bunu kullanamaz.'))]);
      refresh();
    };
    const cut = async () => { if (await confirm(t('Disconnect the directory?', 'Dizin bağlantısı kesilsin mi?'), t('Accounts stay as they are now. You close them by hand again.', 'Hesaplar şu anki halleriyle kalır. Onları yeniden elle kapatırsınız.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/settings/oidc/scim'); refresh(); } };
    const remove = async () => { if (await confirm(t('Remove the sign-in provider?', 'Giriş sağlayıcısı kaldırılsın mı?'), t('Everybody signs in with their password again. Whoever has none chooses one with “I forgot my password”, or you invite them again. Apps that ask for an account stay closed until you change that.', 'Herkes yeniden parolasıyla girer. Parolası olmayan “Parolamı unuttum” ile bir tane belirler ya da onu yeniden davet edersiniz. Hesap soran uygulamalar, siz bunu değiştirene kadar kapalı kalır.'), t('Remove', 'Kaldır'), { danger: true })) { await del('/settings/oidc'); refresh(); } };
    return h('div', { class: 'stack' }, about, p.on && status('ok', [p.name, p.issuer].filter(Boolean).join(' · ')), h('div', { class: 'row' }, btn(p.on ? t('Change', 'Değiştir') : t('Set up', 'Ayarla'), edit), p.on && btn(t('Remove', 'Kaldır'), remove, { kind: 'quiet' })),
      p.on && h('div', { class: 'stack-s' }, h('h3', null, t('When somebody leaves the company', 'Biri şirketten ayrıldığında')), h('p', { class: 'small muted' }, p.scim ? t('The directory of the company closes the account here too.', 'Şirketin dizini buradaki hesabı da kapatır.') : t('Without the directory they can no longer sign in there, but a session here lasts up to 12 hours and their keys for programs go on. Turn the account off under People, or let the directory do it.', 'Dizin bağlı değilse orada artık giriş yapamazlar, ama buradaki oturum 12 saate kadar sürer ve programlar için anahtarları çalışmaya devam eder. Hesabı Kişiler bölümünden kapatın ya da bunu dizine bırakın.')), h('div', { class: 'row' }, btn(p.scim ? t('Make a new key', 'Yeni anahtar oluştur') : t('Connect the directory', 'Dizini bağla'), directory, { kind: 's' }), p.scim && btn(t('Disconnect', 'Bağlantıyı kes'), cut, { kind: 's quiet' }))));
  }

  function engine(d) {
    const box = h('div', null, engineBox(d, signal, () => fill(box, status('ok', t('It runs now.', 'Şimdi çalışıyor.')))));
    return box;
  }

  async function panelTab() {
    const [address, sec, proxy, drivers, oidc, fresh, move, beside, begin, certificates] = await Promise.all([newAddress(signal), get('/settings/security', { signal }), get('/proxy', { signal }), get('/drivers', { signal }), get('/settings/oidc', { signal }), can('*') && get('/update', { signal }), can('*') && get('/backups/move', { signal }), can('*') && get('/backups/standby', { signal }), can('*') && get('/startup', { signal }), get('/certificates', { signal })]);
    const [came, leave] = move?.possible ? moveCard(move, signal) : [];
    return h('div', { class: 'stack-l' },
      came,
      fresh && versionCard(fresh),
      begin && startupCard(begin, signal),
      card(t('Sign-in rules', 'Giriş kuralları'), form({ class: 'narrow', onsubmit: async (v) => { await put('/settings/security', { requireTwoFactor: v.requireTwoFactor, checkBreaches: v.checkBreaches, sessionDays: v.sessionDays }); toast(t('Saved', 'Kaydedildi')); await reloadMe(); refresh(); } }, field('requireTwoFactor', t('Who must use two-step sign-in', 'Kimler iki adımlı giriş kullanmak zorunda'), { value: sec.requireTwoFactor, options: [['off', t('nobody', 'kimse')], ['admins', t('owners and administrators', 'sahipler ve yöneticiler')], ['everyone', t('everybody', 'herkes')]] }), check('checkBreaches', t('Refuse passwords that leaked elsewhere', 'Başka yerlerde sızmış parolaları reddet'), sec.checkBreaches, t('Asks haveibeenpwned.com with only the first 5 characters of a scrambled form. The password itself never leaves this machine.', 'haveibeenpwned.com’a parolanın karıştırılmış halinin yalnızca ilk 5 karakteriyle sorulur. Parolanın kendisi bu makineden çıkmaz.')), field('sessionDays', t('Stay signed in for (days)', 'Oturum kaç gün açık kalsın'), { type: 'number', min: 1, max: 90, value: sec.sessionDays }))),
      card(t('Sign in with another account', 'Başka bir hesapla giriş'), provider(oidc)),
      addressCard(address, refresh, proxy.publicIps),
      card(t('Certificates for https', 'https sertifikaları'), h('div', { class: 'stack' }, portProblems(proxy.httpProblem, proxy.httpsProblem), h('dl', { class: 'kv' }, h('dt', null, 'http'), h('dd', { class: 'mono break' }, proxy.http), h('dt', null, 'https'), h('dd', { class: 'mono break' }, proxy.https)), form({ class: 'narrow', onsubmit: async (v) => { await put('/proxy', v); toast(t('Saved', 'Kaydedildi')); } }, field('email', t('E-mail for the certificate authority', 'Sertifika veren kurum için e-posta'), { type: 'email', value: proxy.email, help: t("Optional. Do not wait for a message when a certificate is about to end: Let's Encrypt no longer sends any. Gocker tells you when it cannot renew one: choose that event under Mail and alerts.", "İsteğe bağlı. Bir sertifikanın süresi dolarken ileti beklemeyin: Let's Encrypt artık göndermiyor. Gocker birini yenileyemezse size bildirir: bu olayı “E-posta ve bildirimler” sayfasında seçin.") })), proxy.certificates?.length > 0 && h('div', { class: 'list' }, proxy.certificates.map((c) => h('div', { style: 'padding-inline:0' }, icon('lock'), h('div', { class: 'grow break' }, c.host, c.own && h('span', { class: 'small muted' }, ' · ', t('your own', 'sizin eklediğiniz')), c.error && h('div', { class: 'small muted' }, c.error)), c.error ? status('bad', t('Problem', 'Sorun var')) : h('span', { class: 'small muted' }, t('until {0}', 'bitiş: {0}', dateTime(c.expiresAt)))))))),
      certs(certificates, refresh),
      card(t('Where apps can run', 'Uygulamalar nerede çalışabilir'), h('div', { class: 'stack' }, drivers.items.filter((d) => d.name !== 'compose').map((d) => h('div', null, h('div', { class: 'between' }, h('strong', null, d.name === 'docker' ? t('In containers', 'Konteynerlerde') : t('Directly on this machine', 'Doğrudan bu makinede')), d.available ? status('ok', [d.name === 'docker' && d.engine, d.version].filter(Boolean).join(' ')) : status('warn', t('Not available', 'Kullanılamıyor'))), !d.available && h('div', { class: 'stack-s small' }, h('p', { class: 'muted' }, tx(d.problem)), d.name === 'docker' && engine(d)))))),
      beside?.possible && standbyCard(beside, signal),
      leave,
      !fresh && h('p', { class: 'small muted' }, `Gocker ${state.info.version} · ${state.info.os}/${state.info.arch}`));
  }
}
