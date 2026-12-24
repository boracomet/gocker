// People, roles (what a role may see and do) and the activity list.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, ago, dateTime, lang } from '../i18n.js';
import { h, fill, btn, head, form, field, tabs, dialog, confirm, copy, note, toast } from '../ui.js';
import { icon } from '../icons.js';
import { state, can, roleName } from '../main.js';

const LEVELS = () => [['none', t('Cannot see', 'Göremez')], ['view', t('Can see', 'Görebilir')], ['use', t('Can use', 'Kullanabilir')], ['manage', t('Can change', 'Değiştirebilir')]];
const about = (r) => ({ owner: t('Everything, including other owners.', 'Diğer sahipler dahil her şey.'), admin: t('Everything except changing owners.', 'Sahipleri değiştirmek dışında her şey.'), developer: t('Creates apps and publishes every app.', 'Uygulama oluşturur, tüm uygulamaları yayınlar.'), viewer: t('Sees every app, repository and the resource use, changes nothing.', 'Tüm uygulamaları, depoları ve kaynak kullanımını görür, hiçbir şeyi değiştirmez.') })[r.id] || r.description;

// away says why a link of a private panel does not open for somebody else, and what to do about it.
function away(link) {
  const host = /^https?:\/\/(\[[^\]]*\]|[^:/]+)/.exec(link || '')?.[1] || '', manage = can('network.manage');
  const go = (href, label) => h('div', { style: 'margin-top:.4rem' }, manage ? h('a', { href }, label) : t('Somebody who manages private access can help you with that.', 'Özel erişimi yöneten biri bu konuda size yardımcı olabilir.'));
  if (host === 'localhost' || host.endsWith('.localhost') || host === '[::1]' || host.startsWith('127.')) return note('warn', t('This panel opens only on this machine, so the link works only here or over SSH. Choose how others reach the panel first, then invite again: the link changes with it.', 'Bu panel yalnızca bu makinede açılıyor; bağlantı da yalnızca burada ya da SSH üzerinden çalışır. Önce başkalarının panele nasıl ulaşacağını seçin, sonra yeniden davet edin: bağlantı da değişir.'), go('#/access', t('Open private access', 'Özel erişimi aç')));
  if (/^(10|192\.168|172\.(1[6-9]|2\d|3[01]))\./.test(host)) return note('warn', t('This panel is private. The link works once this person has a device in your tunnel: add one and give them its settings.', 'Bu panel özel. Bağlantı, bu kişinin tünelinizde bir cihazı olduğunda çalışır: bir cihaz ekleyip ayarlarını ona verin.'), go('#/access/devices', t('Add a device', 'Cihaz ekle')));
  return null;
}

export default async function people({ params, signal, refresh }) {
  const manage = can('users.manage'), audit = can('audit.view'), tab = params.tab || (manage ? 'list' : 'activity');
  if (!manage && !audit) throw new Error(t('Your role does not include this page.', 'Rolünüz bu sayfayı içermiyor.'));
  return [head(t('People and roles', 'Kişiler ve roller'), t('Invite people and decide what each of them sees.', 'Kişileri davet edin, kimin neyi göreceğine karar verin.')),
    tabs([manage && ['list', t('People', 'Kişiler'), '#/people'], manage && ['roles', t('Roles', 'Roller'), '#/people/roles'], audit && ['activity', t('Activity', 'Hareketler'), '#/people/activity']], tab, t('People and roles', 'Kişiler ve roller')),
    await ({ list, roles, activity }[tab] || list)()];

  async function list() {
    const [users, invites, rs] = await Promise.all([get('/users', { signal }), get('/invites', { signal }), get('/roles', { signal })]);
    const roleOptions = rs.items.filter((r) => r.id !== 'owner' || state.me.roleId === 'owner').map((r) => [r.id, roleName(r)]);
    const invite = () => dialog(t('Invite somebody', 'Birini davet et'), (close) => form({ label: t('Create the invitation', 'Daveti oluştur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { close({ ...await post('/invites', v), email: v.email }); } }, field('email', t('E-mail', 'E-posta'), { type: 'email' }), field('roleId', t('Role', 'Rol'), { value: 'developer', options: roleOptions, help: t('What this person may see and do.', 'Bu kişinin görebileceği ve yapabileceği şeyler.') }))).then(async (r) => {
      if (!r) return;
      await dialog(t('Invitation ready', 'Davet hazır'), () => [r.mailed ? note('ok', t('We sent it to {0}.', '{0} adresine gönderdik.', r.email)) : note('info', t('Mail is not set up, so send this link yourself.', 'E-posta ayarlı değil, bu bağlantıyı siz gönderin.')), h('div', { class: 'cmd' }, h('code', null, r.link), btn('', () => copy(r.link), { icon: 'copy', kind: 'quiet icon s', aria: t('Copy', 'Kopyala') })), away(r.link), h('p', { class: 'small muted' }, t('It works once, for 7 days.', 'Bir kez kullanılır, 7 gün geçerlidir.'))]);
      refresh();
    });
    const edit = (u) => dialog(u.name, (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await patch('/users/' + u.id, { name: v.name, roleId: v.roleId, disabled: !v.active }); close(); refresh(); } }, field('name', t('Name', 'Ad'), { value: u.name }), field('roleId', t('Role', 'Rol'), { value: u.roleId, options: roleOptions }), h('label', { class: 'check' }, h('input', { type: 'checkbox', name: 'active', checked: !u.disabled }), h('span', null, t('May sign in', 'Giriş yapabilir'))),
      h('div', { class: 'row' }, u.twoFactor && btn(t('Reset two-step sign-in', 'İki adımlı girişi sıfırla'), async () => { await post(`/users/${u.id}/reset-2fa`); toast(t('Done', 'Tamam')); close(); refresh(); }, { kind: 's' }), btn(t('Remove this person', 'Bu kişiyi kaldır'), async () => { if (await confirm(t('Remove {0}?', '{0} kaldırılsın mı?', u.name), t('They are signed out at once. The apps they made stay.', 'Oturumu hemen kapanır. Oluşturduğu uygulamalar kalır.'), t('Remove', 'Kaldır'), { danger: true })) { await del('/users/' + u.id); close(); refresh(); } }, { kind: 's danger' }))));
    return h('div', { class: 'stack-l' },
      h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t(users.items.length === 1 ? '1 person' : '{0} people', '{0} kişi', users.items.length)), btn(t('Invite', 'Davet et'), invite, { icon: 'plus', kind: 's primary' })), h('div', { class: 'list' }, users.items.map((u) => h('div', null, h('span', { class: 'avatar' }, [...u.name][0]?.toLocaleUpperCase(lang())), h('div', { class: 'grow' }, h('strong', { class: 'break' }, u.name, u.id === state.me.id && h('span', { class: 'muted' }, t(' (you)', ' (siz)'))), h('div', { class: 'small muted break' }, `${u.email} · ${t('last sign-in {0}', 'son giriş {0}', ago(u.lastLoginAt))}`)), u.disabled && h('span', { class: 'tag bad' }, t('blocked', 'engelli')), h('span', { class: 'tag ' + (u.twoFactor ? 'ok' : 'warn') }, u.twoFactor ? t('2 steps', '2 adım') : t('password only', 'yalnız parola')), h('span', { class: 'tag' }, roleName({ id: u.roleId, name: u.roleName })), u.id !== state.me.id && (u.roleId !== 'owner' || state.me.roleId === 'owner') && btn(t('Change', 'Değiştir'), () => edit(u), { kind: 's' }))))),
      invites.items.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Waiting invitations', 'Bekleyen davetler'))), h('div', { class: 'list' }, invites.items.map((i) => h('div', null, icon('mail'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, i.email), h('div', { class: 'small muted' }, `${roleName({ id: i.roleId, name: i.roleName })} · ${t('until', 'son gün')} ${dateTime(i.expiresAt)}`)), btn(t('Take back', 'Geri al'), async () => { await del('/invites/' + i.id); refresh(); }, { kind: 's quiet' }))))));
  }

  async function roles() {
    const [rs, opt] = await Promise.all([get('/roles', { signal }), get('/roles/options', { signal })]);
    const edit = (r) => dialog(r ? r.name : t('New role', 'Yeni rol'), (close) => {
      const grants = new Map((r?.grants || []).map((g) => [g.kind + ':' + g.targetId, g.level]));
      const pick = (kind, id, label, sub) => h('div', { class: 'between', style: 'flex-wrap:nowrap' }, h('div', { class: 'grow break' }, label, sub && h('div', { class: 'small muted' }, sub)), h('select', { class: 'input', style: 'width:auto', 'aria-label': `${label}: ${t('access', 'erişim')}`, onchange: (e) => (e.target.value === 'none' ? grants.delete(kind + ':' + id) : grants.set(kind + ':' + id, e.target.value)) }, LEVELS().map(([v, l]) => h('option', { value: v, selected: v === (grants.get(kind + ':' + id) || 'none') }, l))));
      const caps = new Set(r?.caps || []);
      return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const b = { name: v.name, description: v.description, caps: [...caps], grants: [...grants].map(([k, level]) => { const i = k.indexOf(':'); return { kind: k.slice(0, i), targetId: k.slice(i + 1), level }; }) }; await (r ? put('/roles/' + r.id, b) : post('/roles', b)); close(); refresh(); } },
        field('name', t('Name', 'Ad'), { value: r?.name, maxlength: 40, placeholder: t('Blog team', 'Blog ekibi') }), field('description', t('What is it for?', 'Ne için?'), { value: r?.description, maxlength: 140 }),
        h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0' }, h('legend', { class: 'legend' }, t('Code repositories', 'Kod depoları')), h('p', { class: 'small muted' }, t('A repository also covers every app published from it.', 'Bir depo, ondan yayınlanan tüm uygulamaları da kapsar.')), pick('repo', '*', t('All repositories', 'Tüm depolar')), opt.repos.map((x) => pick('repo', x.id, x.fullName))),
        h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0' }, h('legend', { class: 'legend' }, t('Apps', 'Uygulamalar')), pick('app', '*', t('All apps', 'Tüm uygulamalar')), opt.apps.map((x) => pick('app', x.id, x.name))),
        opt.projects.length > 0 && h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0' }, h('legend', { class: 'legend' }, t('Projects', 'Projeler')), h('p', { class: 'small muted' }, t('A project covers every app in it, also those that come later. “Can change” also opens its variables.', 'Bir proje, sonradan eklenenler dahil içindeki tüm uygulamaları kapsar. “Değiştirebilir” onun değişkenlerini de açar.')), opt.projects.map((p) => [p.id && pick('project', p.id, p.name), p.environments.map((e) => pick('environment', e.id, `${p.name} / ${e.name}`, p.id && t('only this environment', 'yalnızca bu ortam')))])),
        h('fieldset', { class: 'stack-s', style: 'border:0;padding:0;margin:0' }, h('legend', { class: 'legend' }, t('On the panel', 'Panelde')), opt.caps.map((c) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: caps.has(c.id), onchange: (e) => (e.target.checked ? caps.add(c.id) : caps.delete(c.id)) }), h('span', null, tx(c.name), ' ', c.risky && h('span', { class: 'tag warn' }, t('powerful', 'güçlü yetki')), h('span', { class: 'help' }, tx(c.help)))))),
        h('p', { class: 'small muted' }, t('Can see: status and output. Can use: publish, restart, go back. Can change: settings, variables, delete.', 'Görebilir: durum ve çıktı. Kullanabilir: yayınla, yeniden başlat, geri dön. Değiştirebilir: ayarlar, değişkenler, silme.')));
    }, { wide: true });
    const summary = (r) => { if (r.builtin) return about(r); const n = (kind) => { const g = r.grants.filter((x) => x.kind === kind); return g.some((x) => x.targetId === '*') ? t('all', 'tümü') : g.length; }; return [r.description, t('Repositories: {0}, apps: {1}, panel rights: {2}', 'Depolar: {0}, uygulamalar: {1}, panel yetkileri: {2}', n('repo'), n('app'), r.caps.length), (n('project') || n('environment')) && t('Projects: {0}', 'Projeler: {0}', n('project') + n('environment'))].filter(Boolean).join(' · '); };
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Roles', 'Roller')), btn(t('New role', 'Yeni rol'), () => edit(), { icon: 'plus', kind: 's primary' })), h('div', { class: 'list' }, rs.items.map((r) => h('div', null, h('div', { class: 'grow' }, h('strong', null, roleName(r)), h('div', { class: 'small muted' }, summary(r))), h('span', { class: 'small muted nowrap' }, t(r.users === 1 ? '1 person' : '{0} people', '{0} kişi', r.users)), r.builtin ? h('span', { class: 'tag' }, t('built in', 'hazır')) : [btn(t('Change', 'Değiştir'), () => edit(r), { kind: 's' }), btn('', async () => { if (await confirm(t('Delete the role {0}?', '{0} rolü silinsin mi?', r.name), t('Only possible when nobody has it.', 'Yalnızca kimse bu rolde değilse silinebilir.'), t('Delete', 'Sil'), { danger: true })) { await del('/roles/' + r.id); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })]))));
  }

  async function activity() {
    const out = h('div', { class: 'list' }), more = h('div', { style: 'padding:0 1.25rem 1.1rem' });
    // An app may have a new name since then. When it is gone, the entry itself still knows what it was called.
    const apps = await get('/apps', { signal }).catch((e) => { if (e.name === 'AbortError' || e.status === 401) throw e; return { items: [] }; });
    const names = new Map(apps.items.map((a) => [a.id, a.name]));
    const what = (e) => {
      const d = e.detail || {}, name = names.get(e.targetId) || d.name || d.repo || d.login || d.app || (d.kind === 'panel' && t('Panel', 'Panel'));
      return [name || (!d.host && e.targetId), d.host, e.ip].filter(Boolean).join(' · ');
    };
    const load = async (before) => {
      const r = await get('/audit?limit=50' + (before ? '&before=' + before : ''), { signal });
      out.append(...r.items.map((e) => h('div', null, h('div', { class: 'grow' }, h('span', { class: 'break' }, h('strong', null, e.userEmail), ' ', h('code', null, e.action)), h('div', { class: 'small muted break' }, what(e))), h('span', { class: 'small muted nowrap', title: dateTime(e.at) }, ago(e.at)))));
      fill(more, r.items.length === 50 && btn(t('Show older', 'Daha eskiler'), () => load(r.items.at(-1).id), { kind: 's' }));
    };
    await load();
    return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Who did what', 'Kim ne yaptı'))), out, more);
  }
}
