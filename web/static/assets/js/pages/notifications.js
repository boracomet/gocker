// Outgoing mail (server, queue, DNS check) and where alerts go.
import { get, post, put, del } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, tabs, dialog, confirm, empty, status, command, toast } from '../ui.js';
import { icon } from '../icons.js';
import { state, can } from '../main.js';
import { readOnly } from '../parts.js';

export default async function notifications({ params, signal, refresh }) {
  const mail = can('mail.manage'), alerts = can('alerts.manage'), tab = params.tab || (mail ? 'mail' : 'channels');
  if (!mail && !alerts) throw new Error(t('Your role does not include this page.', 'Rolünüz bu sayfayı içermiyor.'));
  return [head(t('Mail and alerts', 'E-posta ve bildirimler'), t('How Gocker reaches you and your team.', 'Gocker’ın size ve ekibinize nasıl haber vereceği.')),
    tabs([mail && ['mail', t('Mail account', 'E-posta hesabı'), '#/notifications/mail'], mail && ['outbox', t('Sent mail', 'Giden kutusu'), '#/notifications/outbox'], mail && ['dns', t('Will it reach the inbox?', 'Gelen kutusuna düşer mi?'), '#/notifications/dns'], alerts && ['channels', t('Alerts', 'Uyarılar'), '#/notifications/channels']], tab, t('Mail and alerts', 'E-posta ve bildirimler')),
    await ({ mail: account, outbox, dns, channels }[tab] || account)()];

  async function account() {
    const [s, presets] = await Promise.all([get('/mail/settings', { signal }), get('/mail/presets', { signal })]);
    const help = h('div'), tryIt = btn(t('Send a test', 'Deneme gönder'), test, { icon: 'mail' });
    const save = async (v) => { const { preset, ...b } = v; await put('/mail/settings', { ...b, password: b.password || (s.hasPassword ? null : '') }); toast(t('Saved', 'Kaydedildi')); refresh(); };
    const fields = [
      field('preset', t('Who sends your mail?', 'E-postalarınızı kim gönderiyor?'), { value: presets.items.find((p) => p.host === s.host)?.id || '', options: [['', t('Choose…', 'Seçin…')], ...presets.items.map((p) => [p.id, p.name])], onchange: (e) => { const p = presets.items.find((x) => x.id === e.target.value); if (!p) return fill(help); if (p.host) f.elements.host.value = p.host; if (p.port) f.elements.port.value = p.port; if (p.security) f.elements.security.value = p.security; fill(help, tx(p.help) && note('info', tx(p.help), p.url && h('div', null, h('a', { href: p.url, target: '_blank', rel: 'noopener' }, p.url)))); } }), help,
      h('div', { class: 'cols' }, field('host', t('Server', 'Sunucu'), { value: s.host, mono: true, placeholder: 'smtp.example.com' }), field('port', t('Port', 'Port'), { type: 'number', value: s.port || 587 }), field('security', t('Encryption', 'Şifreleme'), { value: s.security || 'starttls', options: [['starttls', 'STARTTLS (587)'], ['tls', 'TLS (465)'], ['none', t('None (local only)', 'Yok (yalnızca yerel)')]] })),
      h('div', { class: 'cols' }, field('username', t('User name', 'Kullanıcı adı'), { value: s.username, autocomplete: 'off' }), field('password', t('Password', 'Parola'), { type: 'password', autocomplete: 'new-password', placeholder: s.hasPassword ? t('saved, type to replace', 'kayıtlı, değiştirmek için yazın') : '' })),
      h('div', { class: 'cols' }, field('fromName', t('Sender name', 'Gönderen adı'), { value: s.fromName || 'Gocker' }), field('fromAddress', t('Sender address', 'Gönderen adresi'), { type: 'email', value: s.fromAddress }))];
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
    return h('section', { class: 'card flush' }, h('div', { class: 'list' }, r.items.map((m) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, m.subject), h('div', { class: 'small muted break' }, `${m.to} · ${ago(m.sentAt || m.createdAt)}`, m.lastError && ' · ' + m.lastError)), status(...st[m.status]), m.status !== 'sent' && btn(t('Try now', 'Şimdi dene'), async () => { await post(`/mail/outbox/${m.id}/retry`); refresh(); }, { kind: 's' }), btn('', async () => { await del('/mail/outbox/' + m.id); refresh(); }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))));
  }

  async function dns() {
    const out = h('div', { class: 'stack' }), s = await get('/mail/settings', { signal });
    const kinds = { ok: ['ok', t('Good', 'İyi')], warn: ['warn', t('Better to fix', 'Düzeltmek iyi olur')], bad: ['bad', t('Needs fixing', 'Düzeltilmeli')], unknown: ['', t('Could not check', 'Kontrol edilemedi')] };
    return h('div', { class: 'stack' }, h('section', { class: 'card' }, h('p', { class: 'muted', style: 'margin-bottom:1rem' }, t('Mail providers check a few records of your domain before they trust its mail. We look them up and show what to add.', 'E-posta sağlayıcıları, alan adınızdan gelen postaya güvenmeden önce birkaç kayda bakar. Biz bunları kontrol edip ne eklemeniz gerektiğini gösteririz.')), form({ class: 'narrow', label: t('Check', 'Kontrol et'), onsubmit: async (v) => { const r = await get('/mail/dns?domain=' + encodeURIComponent(v.domain.trim()) + (v.selector.trim() && '&selector=' + encodeURIComponent(v.selector.trim())), { signal }); fill(out, r.items.map((i) => card(null, h('div', { class: 'stack-s' }, h('div', { class: 'between' }, h('h3', null, tx(i.title)), h('span', { class: 'tag ' + kinds[i.status][0] }, kinds[i.status][1])), h('p', { class: 'muted' }, tx(i.explain)), i.found.map((x) => h('code', { class: 'break small' }, x)), i.suggestion && [h('p', { class: 'small' }, i.found.length ? t('Replace the existing record with this one: ', 'Var olan kaydı bununla değiştirin: ') : t('Add this record where you manage the domain: ', 'Alan adınızı yönettiğiniz yere şu kaydı ekleyin: '), h('strong', null, `${i.suggestion.type} · ${i.suggestion.name}`)), command(i.suggestion.value)])))); } }, field('domain', t('Domain', 'Alan adı'), { mono: true, value: (s.fromAddress || '').split('@')[1] || '', placeholder: 'example.com' }), field('selector', t('DKIM selector', 'DKIM seçicisi'), { mono: true, help: t('Optional. Only when your provider gave you a name of your own for the DKIM key.', 'İsteğe bağlı. Yalnızca sağlayıcınız DKIM anahtarı için size özel bir ad verdiyse yazın.') }))), out);
  }

  async function channels() {
    const r = await get('/channels', { signal });
    const kinds = { mail: t('E-mail', 'E-posta'), webhook: 'Webhook', slack: 'Slack', discord: 'Discord', telegram: 'Telegram' };
    const edit = (c) => dialog(c ? c.name : t('Where should alerts go?', 'Uyarılar nereye gitsin?'), (close) => {
      const cfg = h('div', { class: 'form' }), on = new Set(c ? c.events : r.events.map((e) => e.id).filter((e) => e !== 'deploy.live'));
      const draw = (k) => fill(cfg, k === 'mail' ? field('to', t('Address', 'Adres'), { type: 'email', value: c ? '' : state.me.email, placeholder: c?.target }) : k === 'telegram' ? [field('botToken', t('Bot key', 'Bot anahtarı'), { type: 'password', autocomplete: 'off', placeholder: c?.target, help: t('From @BotFather in Telegram.', "Telegram'da @BotFather verir.") }), field('chatId', t('Chat number', 'Sohbet numarası'), { mono: true })] : [field('url', t('Address (webhook URL)', 'Adres (webhook URL)'), { mono: true, placeholder: c?.target || 'https://' }),
        k === 'webhook' && field('secret', t('Signing secret', 'İmza anahtarı'), { type: 'password', autocomplete: 'off', placeholder: c ? t('saved, type to replace', 'kayıtlı, değiştirmek için yazın') : '', help: t('Optional, at least 16 characters. The receiver can check the header X-Gocker-Signature with it and be sure that the message is from here.', 'İsteğe bağlı, en az 16 karakter. Alıcı, X-Gocker-Signature başlığını bununla denetler ve mesajın buradan geldiğinden emin olur.') })]);
      draw(c?.kind || 'mail');
      return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const config = {}; for (const k of ['to', 'url', 'secret', 'botToken', 'chatId']) if (v[k]) config[k] = v[k].trim(); const b = { kind: v.kind || c.kind, name: v.name, config, events: [...on], enabled: v.enabled }; await (c ? put('/channels/' + c.id, b) : post('/channels', b)); close(); refresh(); } },
        !c && field('kind', t('Kind', 'Tür'), { options: Object.entries(kinds), onchange: (e) => draw(e.target.value) }), field('name', t('Name', 'Ad'), { value: c?.name, placeholder: t('My mail', 'Benim e-postam'), maxlength: 60 }), cfg,
        h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0' }, h('legend', { class: 'legend' }, t('Tell me about', 'Şunları haber ver')), r.events.map((e) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: on.has(e.id), onchange: (x) => (x.target.checked ? on.add(e.id) : on.delete(e.id)) }), h('span', null, tx(e.name))))), check('enabled', t('On', 'Açık'), c?.enabled ?? true));
    });
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Alerts go to', 'Uyarılar şuraya gider')), btn(t('Add', 'Ekle'), () => edit(), { icon: 'plus', kind: 's primary' })), r.items.length ? h('div', { class: 'list' }, r.items.map((c) => h('div', null, icon(c.kind === 'mail' ? 'mail' : 'bell'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, c.name), h('div', { class: 'small muted break' }, `${kinds[c.kind]} · ${c.target}`, c.lastError && ' · ' + c.lastError)), !c.enabled ? status('', t('Off', 'Kapalı')) : c.lastError ? status('bad', t('Problem', 'Sorun var')) : null, btn(t('Test', 'Dene'), async () => { const x = await post(`/channels/${c.id}/test`); toast(tx(x.message), x.ok ? '' : 'bad'); }, { kind: 's' }), btn(t('Change', 'Değiştir'), () => edit(c), { kind: 's quiet' }), btn('', async () => { if (await confirm(t(`Remove ${c.name}?`, `${c.name} kaldırılsın mı?`), t('No more alerts are sent there.', 'Oraya artık uyarı gönderilmez.'), t('Remove', 'Kaldır'), { danger: true })) { await del('/channels/' + c.id); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Remove', 'Kaldır') })))) : empty(t('Nobody is told yet', 'Henüz kimseye haber verilmiyor'), t('Add your e-mail, Slack, Discord or Telegram to hear when something breaks.', 'Bir şey bozulduğunda haber almak için e-posta, Slack, Discord ya da Telegram ekleyin.')));
  }
}
