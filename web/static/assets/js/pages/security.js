import { get, post, del } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, btn, head, command } from '../ui.js';
import { can } from '../main.js';
import { scanOverview } from './codescan.js';

export default async function security({ signal, refresh }) {
  const [s, code] = await Promise.all([get('/security', { signal }), scanOverview(signal)]);
  const groups = { panel: t('This panel', 'Bu panel'), machine: t('The machine', 'Makine'), network: t('Network', 'Ağ'), apps: t('Your apps', 'Uygulamalarınız') }, servers = s.servers || [], away = servers.filter((x) => !x.checkedAt);
  const order = { bad: 0, warn: 1, unknown: 2, ok: 3, ignored: 4 };
  const label = { bad: ['bad', t('Fix this', 'Düzeltin')], warn: ['warn', t('Better to fix', 'Düzeltmek iyi olur')], unknown: ['', t('Could not check', 'Kontrol edilemedi')], ok: ['ok', t('Good', 'İyi')], ignored: ['', t('Ignored', 'Yok sayıldı')] };
  const n = (k) => s.items.filter((i) => i.status === k).length;
  const item = (c) => h('details', { style: 'display:block' }, h('summary', { style: 'color:inherit;font-weight:400' }, h('span', { class: 'between', style: 'display:inline-flex;width:calc(100% - 1.4rem);vertical-align:middle' }, h('strong', null, tx(c.title)), h('span', { class: 'tag ' + label[c.status][0] }, label[c.status][1]))),
    h('div', { class: 'stack-s', style: 'padding-left:1.1rem' }, h('p', { class: 'muted' }, tx(c.why)), c.status !== 'ok' && h('p', null, tx(c.fix)), c.status !== 'ok' && (c.commands || []).map((x) => command(x.command, tx(x.label))), h('div', { class: 'row' }, c.link && btn(t('Take me there', 'Beni oraya götür'), null, { href: c.link.replace(/^\/?#?\/?/, '#/'), kind: 's' }), can('settings.manage') && (c.status === 'ignored' ? btn(t('Check it again', 'Yeniden kontrol et'), async () => { await del(`/security/${c.id}/ignore`); refresh(); }, { kind: 's quiet' }) : ['bad', 'warn'].includes(c.status) && btn(t('Ignore this', 'Bunu yok say'), async () => { await post(`/security/${c.id}/ignore`); refresh(); }, { kind: 's quiet' })))));
  const list = (g) => s.items.filter((i) => i.group === g).sort((a, b) => order[a.status] - order[b.status]);
  return [
    head(t('Security check', 'Güvenlik kontrolü'), t('Gocker looks and explains. It never changes your machine by itself: you copy the command and run it.', 'Gocker bakar ve açıklar. Makinenizde kendi başına bir şey değiştirmez: komutu kopyalayıp siz çalıştırırsınız.'), btn(t('Check again', 'Yeniden kontrol et'), async () => { await post('/security/run'); refresh(); }, { icon: 'restart' })),
    h('section', { class: 'card stack' }, h('div', { class: 'between' }, h('div', { class: 'stat' }, h('span', { class: 'value', style: 'font-size:2.4rem' }, s.score), h('span', { class: 'muted' }, ' / 100')), h('div', { class: 'row' }, n('bad') > 0 && h('span', { class: 'tag bad' }, t('{0} to fix', '{0} düzeltilmeli', n('bad'))), n('warn') > 0 && h('span', { class: 'tag warn' }, t('{0} could be better', '{0} iyileştirilebilir', n('warn'))), h('span', { class: 'tag ok' }, t('{0} good', '{0} iyi', n('ok'))), n('unknown') > 0 && h('span', { class: 'tag' }, t('{0} not checked', '{0} kontrol edilemedi', n('unknown'))))), h('div', { class: 'meter ' + (s.score >= 80 ? 'ok' : s.score >= 50 ? 'warn' : 'bad') }, h('i', { style: `width:${s.score}%` })), h('p', { class: 'small muted' }, t('Last look: {0}', 'Son bakış: {0}', ago(s.checkedAt))), away.length > 0 && h('p', { class: 'small' }, t('Not checked, and not part of the number above: {0}', 'Kontrol edilmedi ve yukarıdaki sayıya dahil değil: {0}', away.map((x) => x.name).join(', ')))),
    Object.entries(groups).map(([g, name]) => { const found = list(g); return found.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, name)), h('div', { class: 'list' }, found.map(item))); }),
    servers.map((x) => h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', { class: 'break' }, t('Server {0}', '{0} sunucusu', x.name)), h('span', { class: 'small muted' }, x.checkedAt ? ago(x.checkedAt) : t('Not checked', 'Kontrol edilmedi'))),
      h('p', { class: 'small muted', style: 'padding:0 1.25rem .8rem' }, x.checkedAt ? t('Only what can be read over SSH: open ports, sign-in, updates and keys of the company. Run the commands on this server.', 'Yalnızca SSH üzerinden okunabilenler: açık portlar, giriş, güncellemeler ve şirketin anahtarları. Komutları bu sunucuda çalıştırın.') : tx(x.why)),
      h('div', { class: 'list' }, list(x.id).map(item)))),
    code,
  ];
}
