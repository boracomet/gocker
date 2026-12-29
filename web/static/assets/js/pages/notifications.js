// Outgoing mail (server, queue, DNS check) and where alerts go.
import { get, post, put, del } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, tabs, dialog, confirm, empty, status, command, toast } from '../ui.js';
import { icon } from '../icons.js';
import { state, can } from '../main.js';
import { readOnly } from '../parts.js';

// What a new channel hears about unless somebody chooses: everything but the news that a version went live.
const usual = (events) => events.map((e) => e.id).filter((id) => id !== 'deploy.live');

export default async function notifications({ params, signal, refresh }) {
  const mail = can('mail.manage'), alerts = can('alerts.manage'), tab = params.tab || (mail ? 'mail' : 'channels');
  if (!mail && !alerts) throw new Error(t('Your role does not include this page.', 'Rolünüz bu sayfayı içermiyor.'));
  return [head(t('Mail and alerts', 'E-posta ve bildirimler'), t('How Gocker reaches you and your team.', 'Gocker’ın size ve ekibinize nasıl haber vereceği.')),
    tabs([mail && ['mail', t('Mail account', 'E-posta hesabı'), '#/notifications/mail'], mail && ['outbox', t('Sent mail', 'Giden kutusu'), '#/notifications/outbox'], mail && ['dns', t('Will it reach the inbox?', 'Gelen kutusuna düşer mi?'), '#/notifications/dns'], alerts && ['channels', t('Alerts', 'Uyarılar'), '#/notifications/channels'], alerts && ['messages', t('Last messages', 'Son mesajlar'), '#/notifications/messages']], tab, t('Mail and alerts', 'E-posta ve bildirimler')),
    await ({ mail: account, outbox, dns, channels, messages }[tab] || account)()];

  async function account() {
    const [s, presets, told] = await Promise.all([get('/mail/settings', { signal }), get('/mail/presets', { signal }), alerts && can('*') ? get('/channels', { signal }) : null]);
    const nobody = told && !told.items.length;
    const help = h('div'), tryIt = btn(t('Send a test', 'Deneme gönder'), test, { icon: 'mail' });
    const save = async (v) => { const { preset, tellMe, clearUsername, ...b } = v; await put('/mail/settings', { ...b, username: clearUsername ? '' : b.username.trim() || (s.hasUsername ? null : ''), password: b.password || (s.hasPassword ? null : '') }); if (tellMe) await post('/channels', { kind: 'mail', name: '', config: { to: state.me.email }, events: usual(told.events), enabled: true }); toast(t('Saved', 'Kaydedildi')); refresh(); };
    const saved = t('saved, type to replace', 'kayıtlı, değiştirmek için yazın');
    const fields = [
      field('preset', t('Who sends your mail?', 'E-postalarınızı kim gönderiyor?'), { value: presets.items.find((p) => p.host === s.host)?.id || '', options: [['', t('Choose…', 'Seçin…')], ...presets.items.map((p) => [p.id, p.name])], onchange: (e) => { const p = presets.items.find((x) => x.id === e.target.value); if (!p) return fill(help); if (p.host) f.elements.host.value = p.host; if (p.port) f.elements.port.value = p.port; if (p.security) f.elements.security.value = p.security; fill(help, tx(p.help) && note('info', tx(p.help), p.url && h('div', null, h('a', { href: p.url, target: '_blank', rel: 'noopener' }, p.url)))); } }), help,
      h('div', { class: 'cols' }, field('host', t('Server', 'Sunucu'), { value: s.host, mono: true, placeholder: 'smtp.example.com' }), field('port', t('Port', 'Port'), { type: 'number', value: s.port || 587 }), field('security', t('Encryption', 'Şifreleme'), { value: s.security || 'starttls', options: [['starttls', 'STARTTLS (587)'], ['tls', 'TLS (465)'], ['none', t('None (local only)', 'Yok (yalnızca yerel)')]] })),
      h('div', { class: 'cols' }, field('username', t('User name', 'Kullanıcı adı'), { type: 'password', autocomplete: 'new-password', placeholder: s.hasUsername ? saved : '' }), field('password', t('Password', 'Parola'), { type: 'password', autocomplete: 'new-password', placeholder: s.hasPassword ? saved : '' })),
      s.hasUsername && can('*') && check('clearUsername', t('Clear saved user name', 'Kayıtlı kullanıcı adını sil'), false, null),
      h('div', { class: 'cols' }, field('fromName', t('Sender name', 'Gönderen adı'), { value: s.fromName || 'Gocker' }), field('fromAddress', t('Sender address', 'Gönderen adresi'), { type: 'email', value: s.fromAddress })),
      nobody && check('tellMe', t('Tell me at {0} when something breaks', 'Bir şey bozulduğunda {0} adresine haber ver', state.me.email), true, t('Nobody is told yet. You can change this under Alerts.', 'Henüz kimseye haber verilmiyor. Bunu Uyarılar sekmesinde değiştirebilirsiniz.'))];
    const f = can('*') ? form({ class: 'narrow', extra: tryIt, onsubmit: save }, fields)
      : h('div', { class: 'form narrow' }, note('info', t('Only owners and administrators can change this, because every password link goes through this mail server.', 'Bunu yalnızca sahipler ve yöneticiler değiştirebilir, çünkü tüm parola bağlantıları bu e-posta sunucusundan geçer.')), readOnly(fields), h('div', { class: 'row' }, tryIt));
    async function test() {
      const r = await dialog(t('Send a test', 'Deneme gönder'), (close) => form({ label: t('Send', 'Gönder'), footClass: 'dlg-foot', onsubmit: async (v) => close(await post('/mail/test', v)) }, h('p', { class: 'muted' }, t('Uses the saved settings.', 'Kayıtlı ayarları kullanır.')), field('to', t('To', 'Kime'), { type: 'email', value: state.me.email })));
      if (r) await dialog(r.ok ? t('It works', 'Çalışıyor') : t('It did not work', 'Olmadı'), () => [note(r.ok ? 'ok' : 'bad', tx(r.message)), r.detail && h('details', null, h('summary', null, t('Technical answer', 'Teknik yanıt')), h('code', { class: 'break' }, r.detail))]);
    }
    return h('div', { class: 'stack' }, !s.host && note('info', t('Without mail everything still works. With it, people can reset their password, get invitations and receive alerts.', 'E-posta olmadan da her şey çalışır. E-postayla kişiler parolasını sıfırlayabilir, davet ve uyarı alabilir.')), h('section', { class: 'card' }, f));
  }

  async function outbox() {
    const r = await get('/mail/outbox?limit=50', { signal });
    const st = { queued: ['busy', t('Waiting', 'Bekliyor')], sent: ['ok', t('Sent', 'Gönderildi')], failed: ['bad', t('Failed', 'Gönderilemedi')] };
    if (!r.items.length) return h('div', { class: 'card' }, empty(t('Nothing sent yet', 'Henüz gönderilen yok'), t('Invitations, password links and alerts appear here.', 'Davetler, parola bağlantıları ve uyarılar burada görünür.')));
    return h('section', { class: 'card flush' }, h('div', { class: 'list' }, r.items.map((m) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, m.subject), h('div', { class: 'small muted break' }, `${m.to} · ${ago(m.sentAt || m.createdAt)}`, m.lastError && ' · ' + m.lastError)), status(...st[m.status]), m.status !== 'sent' && btn(t('Try now', 'Şimdi dene'), async () => { await post(`/mail/outbox/${m.id}/retry`); refresh(); }, { kind: 's' }), btn('', async () => { if (m.status !== 'sent' && !await confirm(t('Delete this mail?', 'Bu e-posta silinsin mi?'), t('It was not sent yet, and it will not be sent then.', 'Henüz gönderilmedi ve silerseniz hiç gönderilmez.'), t('Delete', 'Sil'), { danger: true })) return; await del('/mail/outbox/' + m.id); refresh(); }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))));
  }

  async function dns() {
    const out = h('div', { class: 'stack' }), s = await get('/mail/settings', { signal });
    const kinds = { ok: ['ok', t('Good', 'İyi')], warn: ['warn', t('Better to fix', 'Düzeltmek iyi olur')], bad: ['bad', t('Needs fixing', 'Düzeltilmeli')], unknown: ['', t('Could not check', 'Kontrol edilemedi')] };
    return h('div', { class: 'stack' }, h('section', { class: 'card' }, h('p', { class: 'muted', style: 'margin-bottom:1rem' }, t('Mail providers check a few records of your domain before they trust its mail. We look them up and show what to add.', 'E-posta sağlayıcıları, alan adınızdan gelen postaya güvenmeden önce birkaç kayda bakar. Biz bunları kontrol edip ne eklemeniz gerektiğini gösteririz.')), form({ class: 'narrow', label: t('Check', 'Kontrol et'), onsubmit: async (v) => { const r = await get('/mail/dns?domain=' + encodeURIComponent(v.domain.trim()) + (v.selector.trim() && '&selector=' + encodeURIComponent(v.selector.trim())), { signal }); fill(out, r.items.map((i) => card(null, h('div', { class: 'stack-s' }, h('div', { class: 'between' }, h('h3', null, tx(i.title)), h('span', { class: 'tag ' + kinds[i.status][0] }, kinds[i.status][1])), h('p', { class: 'muted' }, tx(i.explain)), i.found.map((x) => h('code', { class: 'break small' }, x)), i.suggestion && [h('p', { class: 'small' }, i.found.length ? t('Replace the existing record with this one: ', 'Var olan kaydı bununla değiştirin: ') : t('Add this record where you manage the domain: ', 'Alan adınızı yönettiğiniz yere şu kaydı ekleyin: '), h('strong', null, `${i.suggestion.type} · ${i.suggestion.name}`)), command(i.suggestion.value)])))); } }, field('domain', t('Domain', 'Alan adı'), { mono: true, value: (s.fromAddress || '').split('@')[1] || '', placeholder: 'example.com' }), field('selector', t('DKIM selector', 'DKIM seçicisi'), { mono: true, help: t('Optional. Only when your provider gave you a name of your own for the DKIM key.', 'İsteğe bağlı. Yalnızca sağlayıcınız DKIM anahtarı için size özel bir ad verdiyse yazın.') }))), out);
  }

  async function channels() {
    const r = await get('/channels', { signal });
    const kinds = { mail: t('E-mail', 'E-posta'), webhook: 'Webhook', slack: 'Slack', discord: 'Discord', telegram: 'Telegram', teams: 'Microsoft Teams', mattermost: 'Mattermost', ntfy: 'ntfy', gotify: 'Gotify', pushover: 'Pushover', pagerduty: 'PagerDuty' };
    const owner = state.me.roleId === 'owner', atHome = ['webhook', 'mattermost', 'ntfy', 'gotify']; // people run these themselves
    const edit = (c) => dialog(c ? c.name : t('Where should alerts go?', 'Uyarılar nereye gitsin?'), (close) => {
      const cfg = h('div', { class: 'form' }), on = new Set(c ? c.events : usual(r.events));
      const key = (name, label, help, saved) => field(name, label, { type: 'password', autocomplete: 'off', placeholder: saved, help });
      const kept = c && t('saved, type to replace', 'kayıtlı, değiştirmek için yazın');
      const address = (help, example = 'https://') => field('url', t('Address (webhook URL)', 'Adres (webhook URL)'), { mono: true, placeholder: c?.target || example, help });
      const forms = {
        mail: () => field('to', t('Address', 'Adres'), { type: 'email', value: c ? '' : state.me.email, placeholder: c?.target }),
        telegram: () => [key('botToken', t('Bot key', 'Bot anahtarı'), t('From @BotFather in Telegram.', "Telegram'da @BotFather verir."), c?.target), field('chatId', t('Chat number', 'Sohbet numarası'), { mono: true })],
        webhook: () => [address(), key('secret', t('Signing secret', 'İmza anahtarı'), t('Optional, at least 16 characters. The receiver can check the header X-Gocker-Signature with it and be sure that the message is from here.', 'İsteğe bağlı, en az 16 karakter. Alıcı, X-Gocker-Signature başlığını bununla denetler ve mesajın buradan geldiğinden emin olur.'), kept)],
        teams: () => address(t('In Teams, add the workflow "Post to a channel when a webhook request is received" to the channel and copy its address.', "Teams'te kanala webhook isteği gelince mesaj gönderen iş akışını ekleyin ve adresini kopyalayın.")),
        mattermost: () => address(t('From an incoming webhook in Mattermost.', "Mattermost'ta bir gelen webhook oluşturunca verilir.")),
        ntfy: () => [address(t('The server with the topic at the end. Whoever knows the name of a topic on ntfy.sh can read it, so choose one nobody guesses.', 'Sunucu adresi, sonunda konu adıyla. ntfy.sh üzerinde konu adını bilen herkes okuyabilir, bu yüzden tahmin edilemeyecek bir ad seçin.'), 'https://ntfy.sh/…'), key('token', t('Access key', 'Erişim anahtarı'), t('Only when the topic needs one. After a change of the address, type it again.', 'Yalnızca konu istiyorsa. Adresi değiştirirseniz yeniden yazın.'))],
        gotify: () => [address(t('The address of your Gotify server.', 'Gotify sunucunuzun adresi.')), key('token', t('Key of the application', 'Uygulamanın anahtarı'), t('Create an application in Gotify and copy its token. After a change of the address, type it again.', "Gotify'da bir uygulama oluşturup token değerini kopyalayın. Adresi değiştirirseniz yeniden yazın."), kept)],
        pushover: () => [key('token', t('Key of the application', 'Uygulamanın anahtarı'), t('Create an application at pushover.net and copy its API token.', 'pushover.net üzerinde bir uygulama oluşturup API token değerini kopyalayın.'), kept), key('user', t('Your user key', 'Kullanıcı anahtarınız'), t('It stands on the first page of pushover.net.', 'pushover.net ana sayfasında yazar.'), c?.target)],
        pagerduty: () => [key('token', t('Integration key', 'Entegrasyon anahtarı'), t('In PagerDuty, add the integration "Events API V2" to a service. Only problems are sent there, and they are closed by themselves when they are over.', "PagerDuty'de bir servise \"Events API V2\" entegrasyonunu ekleyin. Oraya yalnızca sorunlar gönderilir; sorun bitince kayıt kendiliğinden kapanır."), c?.target),
          field('url', t('Region', 'Bölge'), { options: [[c ? '' : 'https://events.pagerduty.com', c ? t('As it is', 'Olduğu gibi') : t('United States', 'ABD')], c && ['https://events.pagerduty.com', t('United States', 'ABD')], ['https://events.eu.pagerduty.com', t('Europe', 'Avrupa')]].filter(Boolean) })],
      };
      const draw = (k) => fill(cfg, (forms[k] || address)(), owner && atHome.includes(k) && check('inside', t('This service is in my own network', 'Bu servis kendi ağımda'), c?.inside, t('Gocker then also sends to private addresses, and there without https too. Only owners can choose this.', 'Gocker bu durumda özel adreslere de gönderir, orada https olmadan da. Bunu yalnızca sahipler seçebilir.')));
      draw(c?.kind || 'mail');
      return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const config = {}; for (const k of ['to', 'url', 'secret', 'botToken', 'chatId', 'token', 'user']) if (v[k]) config[k] = v[k].trim(); if (v.inside !== undefined) config.inside = v.inside; const b = { kind: v.kind || c.kind, name: v.name, config, events: [...on], enabled: v.enabled }; await (c ? put('/channels/' + c.id, b) : post('/channels', b)); close(); refresh(); } },
        !c && field('kind', t('Kind', 'Tür'), { options: Object.entries(kinds), onchange: (e) => draw(e.target.value) }), field('name', t('Name', 'Ad'), { value: c?.name, placeholder: t('My mail', 'Benim e-postam'), maxlength: 60 }), cfg,
        h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0' }, h('legend', { class: 'legend' }, t('Tell me about', 'Şunları haber ver')), r.events.map((e) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: on.has(e.id), onchange: (x) => (x.target.checked ? on.add(e.id) : on.delete(e.id)) }), h('span', null, tx(e.name))))), check('enabled', t('On', 'Açık'), c?.enabled ?? true));
    });
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Alerts go to', 'Uyarılar şuraya gider')), btn(t('Add', 'Ekle'), () => edit(), { icon: 'plus', kind: 's primary' })), r.items.length ? h('div', { class: 'list' }, r.items.map((c) => h('div', null, icon(c.kind === 'mail' ? 'mail' : 'bell'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, c.name), h('div', { class: 'small muted break' }, `${kinds[c.kind]} · ${c.target}`, c.lastError && ' · ' + c.lastError)), !c.enabled ? status('', t('Off', 'Kapalı')) : c.lastError ? status('bad', t('Problem', 'Sorun var')) : null, btn(t('Test', 'Dene'), async () => { const x = await post(`/channels/${c.id}/test`); toast(tx(x.message), x.ok ? '' : 'bad'); }, { kind: 's' }), (owner || !c.inside) && btn(t('Change', 'Değiştir'), () => edit(c), { kind: 's quiet' }), btn('', async () => { if (await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', c.name), t('No more alerts are sent there.', 'Oraya artık uyarı gönderilmez.'), t('Remove', 'Kaldır'), { danger: true })) { await del('/channels/' + c.id); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Remove', 'Kaldır') })))) : empty(t('Nobody is told yet', 'Henüz kimseye haber verilmiyor'), t('Add your e-mail, a chat or your phone to hear when something breaks. Until then the messages only stand under Last messages.', 'Bir şey bozulduğunda haber almak için e-postanızı, bir sohbeti ya da telefonunuzu ekleyin. O zamana kadar mesajlar yalnızca Son mesajlar sekmesinde durur.')));
  }

  async function messages() {
    const box = h('div'), first = 50;
    const draw = async (limit) => fill(box, list(await get('/messages?limit=' + limit, { signal })));
    const look = { critical: ['bad', t('Urgent', 'Acil')], warning: ['warn', t('Warning', 'Uyarı')] };
    const where = (m) => [!m.channels && t('Nobody was told', 'Kimseye haber verilmedi'), m.waits.length > 0 && t('Not delivered yet: {0}', 'Henüz iletilmedi: {0}', m.waits.join(', ')), m.lost.length > 0 && t('Never delivered: {0}', 'İletilemedi: {0}', m.lost.join(', '))].filter(Boolean);
    const list = (r) => !r.items.length ? h('div', { class: 'card' }, empty(t('No messages yet', 'Henüz mesaj yok'), t('Everything Gocker has to tell appears here, also when nobody else is told.', "Gocker'ın haber verdiği her şey burada görünür, başka kimseye gönderilmese bile.")))
      : h('section', { class: 'card flush' }, h('div', { class: 'list' }, r.items.map((m) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, m.title), m.message && h('div', { class: 'small break' }, m.message), h('div', { class: 'small muted break' }, [ago(m.at), ...where(m)].join(' · '))), look[m.severity] && status(...look[m.severity]), m.link && btn(t('Open', 'Aç'), null, { href: '#' + m.link, kind: 's quiet' })))),
        r.items.length === first && h('div', null, btn(t('Show all', 'Tümünü göster'), () => draw(500), { kind: 's' })));
    await draw(first);
    return box;
  }
}
