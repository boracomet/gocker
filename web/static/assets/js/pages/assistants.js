// Claude and other assistants: each gets a key of its own, like an app password, and it can be taken back at any time.
import { get, post, del } from '../api.js';
import { t, ago, dateTime } from '../i18n.js';
import { h, fill, btn, note, form, field, choices, confirm, copy, command, toast } from '../ui.js';
import { icon } from '../icons.js';

export const levels = () => [
  { value: 'look', title: t('Only look', 'Yalnızca baksın'), text: t('Lists, logs and numbers. Changes nothing.', 'Listeler, günlükler ve sayılar. Hiçbir şeyi değiştirmez.') },
  { value: 'work', title: t('Work', 'Çalışsın'), text: t('Publishes, restarts, sets variables and domains. What asks for your password stays closed.', 'Yayınlar, yeniden başlatır, değişken ve alan adı ayarlar. Parolanızı isteyen işler kapalı kalır.') },
  { value: 'full', title: t('Full control', 'Tam yetki'), text: t('Everything you can do, also deleting apps, restoring backups and the firewall. Only accounts, passwords, keys, the terminal and copies of the whole panel stay with you.', 'Sizin yapabildiğiniz her şey: uygulama silmek, yedek geri yüklemek ve güvenlik duvarı dahil. Yalnızca hesaplar, parolalar, anahtarlar, terminal ve bütün panelin kopyaları sizde kalır.') },
];
export const rights = (level) => ({ readOnly: level === 'look', full: level === 'full' });
export const lives = () => [[30, t('30 days', '30 gün')], [90, t('90 days', '90 gün')], [365, t('a year', 'bir yıl')], [0, t('forever', 'süresiz')]];

export function keyList(items, refresh) {
  const drop = async (x) => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', x.name), t('Programs using it stop working.', 'Onu kullanan programlar çalışmaz olur.'), t('Delete', 'Sil'), { danger: true })) { await del('/me/tokens/' + x.id); refresh(); } };
  return h('div', { class: 'list' }, items.map((x) => h('div', null, icon('key'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, x.name), h('div', { class: 'small muted' }, [t('last used {0}', 'son kullanım: {0}', ago(x.lastUsedAt)), x.expiresAt ? t('until {0}', 'bitiş: {0}', dateTime(x.expiresAt)) : t('never expires', 'süresiz')].join(' · ')),
      x.limited && h('div', { class: 'small muted break' }, x.apps.length ? t('only for {0}', 'yalnızca {0} için', x.apps.map((a) => a.name).join(', ')) : t('its apps are gone, so it can do nothing', 'uygulamaları artık yok, bu yüzden bir şey yapamaz'))),
    h('span', { class: 'tag ' + (x.full ? 'warn' : '') }, x.full ? t('full control', 'tam yetki') : x.readOnly ? t('looks only', 'yalnızca bakar') : x.level === 'use' ? t('can publish', 'yayınlayabilir') : t('can change', 'değiştirebilir')), btn('', () => drop(x), { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }))));
}

export default async function assistants({ signal, refresh }) {
  const { items } = await get('/me/tokens', { signal }), url = location.origin + '/api/v1/mcp';
  const here = ['localhost', '127.0.0.1', '[::1]'].includes(location.hostname) || location.hostname.endsWith('.localhost'), open = location.protocol === 'http:' && !here;
  const box = h('section', { class: 'card stack' });
  const start = () => fill(box, h('h2', null, t('Connect Claude', "Claude'u bağla")),
    h('p', { class: 'muted' }, t('Claude gets a key of its own, like an app password. Then you just tell it what you want: “publish the shop again”, “why is the blog slow?”, “close the site for this country”.', 'Claude’a uygulama parolası gibi ona özel bir anahtar verirsiniz. Sonra ne istediğinizi söylemeniz yeter: “mağazayı yeniden yayınla”, “blog neden yavaş?”, “siteyi şu ülkeye kapat”.')),
    form({ label: t('Create key', 'Anahtar oluştur'), onsubmit: async (v) => done(v.name, (await post('/me/tokens', { name: v.name, days: Number(v.days), ...rights(v.level) })).token) },
      choices('level', t('What may it do?', 'Neler yapabilsin?'), levels(), 'work'),
      h('div', { class: 'cols' }, field('name', t('Name', 'Ad'), { value: 'Claude', maxlength: 60, help: t('One key per computer, so you can take back a single one.', 'Her bilgisayara ayrı anahtar verin; böylece yalnızca birini geri alabilirsiniz.') }), field('days', t('Works for', 'Geçerlilik'), { value: 365, options: lives() }))));
  // The key is shown once, already in place in what has to be copied.
  const done = (name, key) => {
    const config = JSON.stringify({ mcpServers: { gocker: { type: 'http', url, headers: { Authorization: 'Bearer ' + key } } } }, null, 2);
    fill(box, h('h2', null, t('Now give it to Claude', "Şimdi Claude'a verin")), note('warn', t('The key is shown only now. Guard it like a password.', 'Anahtar yalnızca şimdi gösterilir. Parola gibi koruyun.')),
      command(`claude mcp add --scope user --transport http gocker ${url} --header "Authorization: Bearer ${key}"`, t('Claude Code: type this in a terminal, then start claude.', 'Claude Code: bunu terminale yazın, sonra claude komutunu başlatın.')),
      h('details', null, h('summary', null, t('Another assistant (Cursor, VS Code, …)', 'Başka bir asistan (Cursor, VS Code, …)')), command(config, t('Put this into its MCP settings:', 'Bunu asistanın MCP ayarlarına ekleyin:'))),
      h('details', null, h('summary', null, t('Only the key', 'Yalnızca anahtar')), command(key)),
      h('p', { class: 'muted' }, t('Then ask, for example: “Which apps run on my Gocker?”', 'Sonra örneğin şunu sorun: “Gocker’ımda hangi uygulamalar çalışıyor?”')),
      h('div', { class: 'row' }, btn(t('Done', 'Bitti'), refresh, { kind: 'primary' })));
    box.scrollIntoView({ block: 'nearest' });
  };
  start();
  return h('div', { class: 'stack-l' },
    here && note('', t('You opened the panel on this machine, so the address works only here. For Claude on another computer, open the panel under its own name or over the private network and create the key there.', 'Paneli bu makinede açtınız, bu yüzden adres yalnızca burada çalışır. Claude başka bir bilgisayardaysa paneli kendi adıyla ya da özel ağ üzerinden açıp anahtarı orada oluşturun.')),
    open && note('warn', t('This connection is not encrypted. Open the panel over https or the private network before you create a key.', 'Bu bağlantı şifreli değil. Anahtar oluşturmadan önce paneli https ya da özel ağ üzerinden açın.')),
    box,
    items.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('Your keys', 'Anahtarlarınız'))), keyList(items, refresh)),
    h('p', { class: 'small muted' }, t('Everything an assistant does stands in the activity log under your name. It works with programs that run on a computer; the Claude website cannot be connected yet.', 'Asistanın yaptığı her şey etkinlik kaydında sizin adınızla görünür. Bilgisayarda çalışan programlarla kullanılır; Claude’un web sitesi henüz bağlanamıyor.')));
}
