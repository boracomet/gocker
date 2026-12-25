// Git accounts and connected repositories.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, ago, dateTime } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, choices, command, empty, confirm, toast, dialog, status, skeleton } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';

let back = null; // what GitHub sent along, used once

const mark = (provider) => icon(provider === 'github' || provider === 'ghe' ? 'github' : 'branch');
const hostOf = (url) => (url || '').replace(/^https:\/\//, '');

// The other sites that can list repositories. where is their page for new tokens.
const sites = {
  gitlab: { title: 'GitLab', home: 'https://gitlab.com', where: '/-/user_settings/personal_access_tokens?name=Gocker&scopes=read_api,read_repository', rights: ['read_api', 'read_repository'], hooks: 'api' },
  gitea: { title: 'Gitea / Forgejo', where: '/user/settings/applications', rights: ['read:user', 'read:repository'], hooks: 'write:repository' },
  ghe: { title: 'GitHub Enterprise', where: '/settings/tokens/new?scopes=repo&description=Gocker', rights: ['repo'], hooks: 'admin:repo_hook' },
};
const rights = (s) => t('It needs these permissions: {0}. For instant updates (webhook) also: {1}.', 'Gereken izinler: {0}. Anında güncelleme (webhook) için ayrıca: {1}.', s.rights.join(', '), s.hooks);
const tokenField = (help) => field('token', t('Key (token)', 'Anahtar (token)'), { type: 'password', autocomplete: 'off', help: help || t('Stored encrypted on this machine.', 'Bu makinede şifreli saklanır.') });

export default async function repos({ params, query, signal, refresh }) {
  if (params.id) return one(params.id, signal, refresh);
  if (['code', 'installation_id', 'setup_action'].some((k) => query.has(k))) { back = query; location.replace('#/repos'); return skeleton(); }
  const manage = can('repos.manage'), came = manage ? back : null;
  back = null;
  let problem = '', opened = '';
  if (came?.has('code')) {
    try {
      const { item } = await post('/git/github/finish', { code: came.get('code'), state: came.get('state') || '' });
      location.assign(item.manageUrl);
      return [head(t('Code', 'Kodlar')), h('div', { class: 'card stack' }, h('h2', null, t('One more step', 'Bir adım daha')), h('p', { class: 'muted' }, t('GitHub opens again. Choose there which repositories Gocker may read.', "GitHub yeniden açılıyor. Gocker'ın hangi depoları okuyabileceğini orada seçin.")), h('div', null, btn(t('Continue on GitHub', "GitHub'da devam et"), null, { href: item.manageUrl, kind: 'primary', icon: 'github' })))];
    } catch (e) { problem = e.message; }
  }
  let [list, accounts] = await Promise.all([get('/repos', { signal }), manage ? get('/git/accounts', { signal }) : { items: [] }]);
  if (came && !came.has('code') || accounts.items.some((x) => x.app && (!x.installed || x.lastError))) {
    try {
      opened = (await post('/git/github/refresh', { installationId: came?.get('installation_id') || '' }, { signal })).connected;
      [list, accounts] = await Promise.all([get('/repos', { signal }), get('/git/accounts', { signal })]);
    } catch (e) { if (e.name === 'AbortError') throw e; if (came) problem = e.message; }
  }
  const waiting = came?.get('setup_action') === 'request';

  // GitHub gets the description of the connection as a form, and the person decides there.
  const connect = () => dialog(t('Connect GitHub', "GitHub'ı bağlayın"), (close) => {
    const org = field('organisation', t('Name of the organisation', 'Kuruluşun adı'), { placeholder: 'acme', mono: true, autocomplete: 'off', help: t('As in its address: github.com/name. You must be one of its owners.', 'Adresinde yazdığı gibi: github.com/ad. Kuruluşun sahiplerinden biri olmalısınız.') });
    org.hidden = true;
    return form({ label: t('Continue on GitHub', "GitHub'da devam et"), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const r = await post('/git/github/start', { organisation: v.where === 'org' ? v.organisation : '' });
      const f = h('form', { method: 'post', action: r.action, hidden: true }, h('input', { type: 'hidden', name: 'manifest', value: r.manifest }));
      document.body.append(f);
      f.submit();
    } },
    choices('where', t('Whose code is it?', 'Kod kimin?'), [{ value: 'me', icon: 'github', title: t('My own', 'Benim'), text: t('Repositories of your GitHub account', 'GitHub hesabınızdaki depolar') }, { value: 'org', icon: 'people', title: t('An organisation', 'Bir kuruluşun'), text: t('Repositories of a team or a company', 'Bir ekibin ya da şirketin depoları') }], 'me', (v) => { org.hidden = v !== 'org'; if (v === 'org') org.querySelector('input').focus(); }), org,
    h('ol', { class: 'steps' },
      h('li', null, h('h3', null, t('Confirm the connection', 'Bağlantıyı onaylayın')), h('p', { class: 'muted' }, t('GitHub opens. Press “Create GitHub App” there.', 'GitHub açılır. Orada “Create GitHub App” düğmesine basın.'))),
      h('li', null, h('h3', null, t('Choose the repositories', 'Depoları seçin')), h('p', { class: 'muted' }, t('Press “Install” and choose all of them or only some. Then you come back here by yourself.', '“Install” düğmesine basıp hepsini ya da yalnızca bazılarını seçin. Sonra kendiliğinden buraya dönersiniz.')))),
    h('p', { class: 'small muted' }, t('Gocker may only read the code and its pull requests. The connection belongs to you, and you can end it on GitHub at any time.', 'Gocker kodu ve pull request’leri yalnızca okuyabilir. Bağlantı size aittir, istediğiniz zaman GitHub\'da sonlandırabilirsiniz.')));
  });

  // Accounts from before 0.3 were connected with a key. It can still be renewed.
  const renew = (acc) => dialog(t('New key for {0}', '{0} için yeni anahtar', acc.login), (close) => [
    h('p', { class: 'muted' }, t('Create a key on GitHub that may read the same repositories, and paste it here. Or disconnect this account and connect GitHub again: then you need no key.', "GitHub'da aynı depoları okuyabilen bir anahtar oluşturup buraya yapıştırın. Ya da bu hesabın bağlantısını kesip GitHub'ı yeniden bağlayın: o zaman anahtar gerekmez.")),
    h('div', null, btn(t('Open GitHub', "GitHub'ı aç"), null, { href: 'https://github.com/settings/personal-access-tokens/new', target: '_blank', icon: 'open', kind: 's' })),
    form({ label: t('Renew key', 'Anahtarı yenile'), onsubmit: async (v) => { const r = await post('/git/accounts', { provider: 'github', token: v.token.trim(), accountId: acc.id }); close(); return renewed(r); } }, field('token', t('Key (token)', 'Anahtar (token)'), { type: 'password', autocomplete: 'off', placeholder: 'github_pat_…', help: t('Stored encrypted on this machine.', 'Bu makinede şifreli saklanır.') })),
  ]);

  const renewOther = (acc) => dialog(t('New key for {0}', '{0} için yeni anahtar', acc.login), (close) => [
    h('p', { class: 'muted' }, t('Create a new key on {0} and paste it here.', '{0} üzerinde yeni bir anahtar oluşturup buraya yapıştırın.', hostOf(acc.baseUrl)), sites[acc.provider] && ' ' + rights(sites[acc.provider])),
    sites[acc.provider] && h('div', null, btn(t('Open the page', 'Sayfayı aç'), null, { href: acc.baseUrl + sites[acc.provider].where, target: '_blank', icon: 'open', kind: 's' })),
    form({ label: t('Renew key', 'Anahtarı yenile'), onsubmit: async (v) => { const r = await post('/git/accounts', { provider: acc.provider, token: v.token.trim(), accountId: acc.id }); close(); return renewed(r); } }, tokenField()),
  ]);

  // An account on GitLab, Gitea or a GitHub of one's own.
  const connectOther = () => dialog(t('Connect another Git server', 'Başka bir Git sunucusu bağlayın'), (close) => {
    let site = sites.gitlab;
    const base = field('baseUrl', t('Address of the server', 'Sunucunun adresi'), { mono: true, autocomplete: 'off', placeholder: 'https://git.example.com', oninput: () => show() });
    const help = h('p', { class: 'small muted' }), open = h('div');
    const show = () => {
      const typed = base.querySelector('input').value.trim().replace(/\/+$/, ''), at = typed ? (typed.includes('://') ? typed : 'https://' + typed) : site.home;
      fill(help, rights(site));
      fill(open, at && /^https:\/\/[^\s/]+/.test(at) && btn(t('Create a key there', 'Orada anahtar oluştur'), null, { href: at + site.where, target: '_blank', icon: 'open', kind: 's' }));
      base.querySelector('input').placeholder = site.home || 'https://git.example.com';
      base.querySelector('label').textContent = site.home ? t('Address of the server (empty = {0})', 'Sunucunun adresi (boş = {0})', hostOf(site.home)) : t('Address of the server', 'Sunucunun adresi');
    };
    const f = form({ label: t('Connect', 'Bağla'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const r = await post('/git/accounts', { provider: v.provider, baseUrl: v.baseUrl.trim(), token: v.token.trim() });
      close(); await refresh(); toast(t('Connected as {0}', '{0} olarak bağlandı', r.item.login)); browse({ ...r.item, follow: false });
    } },
    choices('provider', t('Which one?', 'Hangisi?'), [
      { value: 'gitlab', icon: 'branch', title: 'GitLab', text: t('gitlab.com or your own', 'gitlab.com ya da kendi sunucunuz') },
      { value: 'gitea', icon: 'branch', title: 'Gitea / Forgejo', text: t('Your own server, Codeberg', 'Kendi sunucunuz, Codeberg') },
      { value: 'ghe', icon: 'github', title: 'GitHub Enterprise', text: t('GitHub on a server of your company', 'Şirketinizin sunucusundaki GitHub') }], 'gitlab', (v) => { site = sites[v]; show(); }),
    base, help, open, tokenField(),
    h('p', { class: 'small muted' }, t('Any other Git server works too: use “By address” for each repository.', 'Diğer Git sunucuları da çalışır: her depo için “Adresle ekle”yi kullanın.')));
    show();
    return f;
  });

  const renewed = async (r) => {
    toast(t('The new key is in use', 'Yeni anahtar kullanılıyor'));
    if (r.warnings?.length) await dialog(t('About this key', 'Bu anahtar hakkında'), () => r.warnings.map((w) => note('warn', tx(w))));
    refresh();
  };

  const choose = (acc, kind) => btn(t('Choose on GitHub', "GitHub'da seç"), null, { href: acc.manageUrl, icon: 'github', kind });
  // browse lets the person tick repositories, or takes all of them. What is ticked stays so while they search.
  const browse = (acc) => dialog(t('Choose repositories', 'Depo seçin'), (close) => {
    const out = h('div', { class: 'list card flush', style: 'max-height:46vh;overflow:auto' }, h('div', null, skeleton()));
    const picked = new Set(), boxes = new Map(); // full name → its checkbox, as far as it is on the screen
    let timer, page = 1, q = '', turn = 0; // only the newest search may draw
    const some = btn(t('Add selected', 'Seçilenleri ekle'), () => add({ fullNames: [...picked] }), { kind: 'primary', disabled: true });
    const every = btn(t('Add all', 'Hepsini ekle'), async () => {
      if (await confirm(t('Add all repositories?', 'Bütün depolar eklensin mi?'), t('Every repository Gocker may read comes into the list. Nothing is published before you make an app of it.', "Gocker'ın okuyabildiği her depo listeye gelir. Siz uygulama yapmadan hiçbiri yayınlanmaz."), t('Add all', 'Hepsini ekle'))) await add({ all: true });
    });
    const all = h('input', { type: 'checkbox', class: 'pick', 'aria-label': t('Select everything shown', 'Görünenlerin hepsini seç'), onchange: () => { for (const [name, b] of boxes) { b.checked = all.checked; picked[all.checked ? 'add' : 'delete'](name); } count(); } });
    const label = h('span', { class: 'small muted', role: 'status' });
    const count = () => {
      const shown = [...boxes.values()], on = shown.filter((b) => b.checked).length;
      all.checked = on > 0 && on === shown.length;
      all.indeterminate = on > 0 && on < shown.length;
      all.disabled = !shown.length;
      some.disabled = !picked.size;
      label.textContent = picked.size ? t(picked.size === 1 ? '1 selected' : '{0} selected', '{0} depo seçildi', picked.size) : t('Select everything shown', 'Görünenlerin hepsini seç');
    };
    const add = async (what) => {
      const r = await post('/repos/many', { accountId: acc.id, ...what });
      close();
      if (r.added || !r.failed.length) toast(r.added ? t(r.added === 1 ? '1 repository added' : '{0} repositories added', '{0} depo eklendi', r.added) : t('All of them were there already', 'Hepsi zaten ekliydi'));
      if (r.failed.length) await dialog(t('Not everything could be added', 'Hepsi eklenemedi'), () => h('div', { class: 'stack-s' }, r.failed.map((x) => h('p', { class: 'break' }, h('strong', null, x.fullName), ': ', x.error))));
    };
    const load = async (more) => {
      const my = ++turn;
      if (!more) page = 1;
      const r = await get(`/git/accounts/${acc.id}/repos?q=${encodeURIComponent(q)}&page=${page}`).catch((e) => { if (my === turn) fill(out, h('div', null, note('bad', e.message))); });
      if (!r || my !== turn) return;
      if (!more) { fill(out); boxes.clear(); } else out.lastChild.remove();
      out.append(...r.items.map((x) => {
        // A repository whose account was disconnected is still in our list, without an account. Adding it again repairs it.
        const lost = list.items.some((y) => (x.connectedId ? y.id === x.connectedId : y.fullName === x.fullName && y.provider === acc.provider) && !y.accountId && y.level === 'manage'), here = x.connectedId && !lost;
        const about = h('span', { class: 'grow' }, h('strong', { class: 'break' }, x.fullName), ' ', x.private && h('span', { class: 'tag' }, t('private', 'özel')), x.description && h('span', { class: 'small muted break', style: 'display:block' }, x.description));
        if (here) return h('div', null, h('span', { class: 'pick' }), about, status('ok', t('Added', 'Eklendi')));
        const box = h('input', { type: 'checkbox', class: 'pick', checked: picked.has(x.fullName), onchange: () => { picked[box.checked ? 'add' : 'delete'](x.fullName); count(); } });
        boxes.set(x.fullName, box);
        return h('label', { style: 'cursor:pointer' }, box, about, lost && h('span', { class: 'small muted' }, t('connect again', 'yeniden bağla')));
      }));
      if (r.nextPage) out.append(h('div', null, btn(t('Show more', 'Daha fazla'), () => { page = r.nextPage; return load(true); }, { kind: 's quiet' })));
      if (!out.children.length) fill(out, h('div', { class: 'muted' }, acc.provider !== 'github' ? t('Nothing found.', 'Bir şey bulunamadı.') : acc.app ? t('Nothing found. Gocker only sees the repositories you chose on GitHub.', "Bir şey bulunamadı. Gocker yalnızca GitHub'da seçtiğiniz depoları görür.") : t('Nothing found. The key may not include that repository.', 'Bir şey bulunamadı. Anahtar o depoyu içermiyor olabilir.')));
      count();
    };
    const follow = check('follow', t('Add new repositories by itself from now on', 'Bundan sonra açılan depoları kendiliğinden ekle'), acc.follow, acc.app ? t('Works when you allowed “All repositories” on GitHub. Looked for every 10 minutes.', "GitHub'da “All repositories” izni verdiyseniz çalışır. 10 dakikada bir bakılır.") : t('Looked for every 10 minutes.', '10 dakikada bir bakılır.'));
    follow.querySelector('input').addEventListener('change', async (e) => { const on = e.target.checked; e.target.disabled = true; try { await put(`/git/accounts/${acc.id}/follow`, { on }); acc.follow = on; toast(t('Saved', 'Kaydedildi')); } catch (err) { e.target.checked = !on; toast(err.message, 'bad'); } e.target.disabled = false; });
    load();
    return [h('input', { class: 'input', type: 'search', placeholder: t('Search', 'Ara'), 'aria-label': t('Search repositories', 'Depolarda ara'), oninput: (e) => { q = e.target.value; clearTimeout(timer); timer = setTimeout(load, 300); } }),
      h('label', { class: 'pickall' }, all, label), out, follow,
      acc.app && h('div', { class: 'row small muted' }, t('A repository is missing?', 'Bir depo eksik mi?'), choose(acc, 's')),
      h('div', { class: 'dlg-foot' }, every, some)];
  }).then(refresh);

  const disconnect = async (x) => {
    if (!await confirm(t('Disconnect {0}?', '{0} bağlantısı kesilsin mi?', x.login), t('Apps keep running, but private repositories of this account can no longer be published.', 'Uygulamalar çalışmaya devam eder ama bu hesabın özel depoları artık yayınlanamaz.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) return;
    const { left } = await del('/git/accounts/' + x.id);
    refresh();
    if (left) await dialog(t('Disconnected', 'Bağlantı kesildi'), () => [h('p', { class: 'muted' }, t('Gocker can no longer read this code. An empty entry called “{0}” stays in your GitHub settings. You can delete it there.', "Gocker bu kodu artık okuyamaz. GitHub ayarlarınızda “{0}” adlı boş bir kayıt kalır. Onu orada silebilirsiniz.", x.name)), h('div', null, btn(t('Open GitHub', "GitHub'ı aç"), null, { href: left, target: '_blank', icon: 'open', kind: 's' }))]);
  };
  const account = (x) => h('div', null, mark(x.provider), h('div', { class: 'grow' }, h('strong', null, x.login || x.name), x.baseUrl && h('span', { class: 'muted break' }, ' · ' + hostOf(x.baseUrl)), h('div', { class: 'small muted break' }, x.lastError || (x.app && !x.installed ? t('Not finished: choose the repositories on GitHub', "Tamamlanmadı: depoları GitHub'da seçin") : t('Works', 'Çalışıyor')), twice(x) && x.createdAt && ' · ' + t('added {0}', 'eklendi: {0}', dateTime(x.createdAt)))),
    (!x.app || x.installed) && x.provider !== 'git' && btn(t('Repositories', 'Depolar'), () => browse(x), { kind: 's' }), x.app ? choose(x, x.installed ? 's quiet' : 's primary') : btn(t('Renew key', 'Anahtarı yenile'), () => (x.provider === 'github' ? renew : renewOther)(x), { kind: 's quiet' }),
    btn('', () => disconnect(x), { icon: 'trash', kind: 's quiet icon', aria: t('Disconnect', 'Bağlantıyı kes') }));

  // One person can have a key for each organisation. The date tells them apart.
  const twice = (x) => accounts.items.some((y) => y !== x && y.login === x.login);
  const byUrl = () => dialog(t('Add a repository by its address', 'Depoyu adresiyle ekle'), (close) => {
    const ssh = h('div', null, note('info', t('For an SSH address Gocker makes a key that only opens this repository. You add it on the Git server in the next step.', 'SSH adresi için Gocker yalnızca bu depoyu açan bir anahtar oluşturur. Onu sonraki adımda Git sunucusuna eklersiniz.')));
    const secret = h('details', null, h('summary', null, t('Is it private?', 'Depo özel mi?')), h('div', { class: 'stack' },
      h('p', { class: 'small muted' }, t('With a user name and a key (token or app password) of the Git server. Or paste the SSH address above: then you need neither.', 'Git sunucusunun kullanıcı adı ve anahtarıyla (token ya da uygulama parolası). Ya da yukarıya SSH adresini yapıştırın: o zaman ikisi de gerekmez.')),
      field('username', t('User name', 'Kullanıcı adı'), { autocomplete: 'off', required: false }), tokenField()));
    const look = (v) => { const s = /^ssh:\/\//.test(v) || (!v.includes('://') && v.includes('@')); ssh.hidden = !s; secret.hidden = s || /^(https:\/\/)?(www\.)?github\.com\//i.test(v); };
    look('');
    return form({ label: t('Add', 'Ekle'), footClass: 'dlg-foot', onsubmit: async (v) => {
      const { item } = await post('/repos', { cloneUrl: v.cloneUrl.trim(), ...(secret.hidden || !v.token ? {} : { username: v.username.trim(), token: v.token.trim() }) });
      close();
      if (item.ready) refresh(); else location.hash = '#/repos/' + item.id;
    } }, field('cloneUrl', t('Address', 'Adres'), { mono: true, placeholder: 'https://github.com/owner/name', oninput: (e) => look(e.target.value.trim()) }), ssh, secret);
  });

  const ready = accounts.items.filter((x) => (!x.app || x.installed) && x.provider !== 'git'), arrived = ready.find((x) => x.id === opened);
  if (arrived) { toast(t('Connected as {0}', '{0} olarak bağlandı', arrived.login)); setTimeout(() => browse(arrived), 50); }
  return [
    head(t('Code', 'Kodlar'), t('Repositories Gocker can publish. It only reads them and never changes your code.', 'Gocker’ın yayınlayabildiği depolar. Yalnızca okur, kodunuzu asla değiştirmez.'), manage && [btn(t('By address', 'Adresle ekle'), byUrl, { icon: 'globe' }), !accounts.items.length && btn(t('Another Git server', 'Başka Git sunucusu'), connectOther, { icon: 'branch' }), ready[0] ? btn(t('Add a repository', 'Depo ekle'), () => browse(ready[0]), { kind: 'primary', icon: 'plus' }) : btn(t('Connect GitHub', "GitHub'ı bağla"), () => connect(), { kind: 'primary', icon: 'github' })]),
    problem && note('bad', problem),
    waiting && note('info', t('An owner of the organisation still has to allow this on GitHub. Open this page again afterwards.', "Kuruluşun bir sahibinin buna GitHub'da izin vermesi gerekiyor. Sonra bu sayfayı yeniden açın.")),
    list.items.length ? h('div', { class: 'card flush' }, h('div', { class: 'list' }, list.items.map((r) => h('a', { href: '#/repos/' + r.id }, h('span', { class: 'tile' }, mark(r.provider)), h('div', { class: 'grow' }, h('strong', { class: 'break' }, r.fullName), h('div', { class: 'small muted' }, [r.private ? t('private', 'özel') : t('public', 'herkese açık'), t(r.apps === 1 ? '1 app' : '{0} apps', '{0} uygulama', r.apps), r.lastCheckedAt ? t('checked {0}', 'son kontrol {0}', ago(r.lastCheckedAt)) : ''].filter(Boolean).join(' · '))), !r.ready ? status('warn', t('Key missing', 'Anahtar bekliyor')) : r.lastError ? status('bad', t('Problem', 'Sorun var')) : null, icon('next')))))
      : h('div', { class: 'card' }, empty(t('No repositories yet', 'Henüz depo yok'), manage ? t('Connect GitHub, choose a repository, and every new commit can go online by itself.', "GitHub'ı bağlayın, bir depo seçin; her yeni kod kendiliğinden yayına çıkabilsin.") : t('An administrator can give your role access to repositories.', 'Bir yönetici rolünüze depo erişimi verebilir.'), null, true)),
    accounts.items.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Connected accounts', 'Bağlı hesaplar')), h('div', { class: 'row' }, btn(t('Another GitHub account', 'Başka GitHub hesabı'), () => connect(), { kind: 's' }), btn(t('Another Git server', 'Başka Git sunucusu'), connectOther, { kind: 's' }))), h('div', { class: 'list' }, accounts.items.map(account))),
  ];
}

async function one(id, signal, refresh) {
  const [{ item: r, webhook, marks }, apps, all] = await Promise.all([get('/repos/' + id, { signal }), get('/apps', { signal }), get('/repos', { signal })]);
  const mine = apps.items.filter((a) => a.repoId === id), manage = r.level === 'manage';
  const look = async () => {
    const x = await post(`/repos/${id}/check`), names = x.moved.map((m) => m.branch).join(', ');
    // "moved" also names a branch whose newest code somebody published by hand, so this does not claim that it is not online.
    toast(x.deployed ? t(x.deployed === 1 ? 'New code found, publishing 1 app' : 'New code found, publishing {0} apps', 'Yeni kod bulundu, {0} uygulama yayınlanıyor', x.deployed)
      : names ? t('There is new code on {0}. It was not published by itself: if your app does not have it yet, open the app and publish it.', 'Yeni kod var ({0}). Kendiliğinden yayınlanmadı: uygulamanızda henüz yoksa uygulamayı açıp yayınlayın.', names) : t('Nothing new', 'Yeni bir şey yok'));
    refresh();
  };
  const hookOff = async () => {
    try { await del(`/repos/${id}/webhook`); } catch (e) {
      if (e.code !== 'webhook_left_on_github') throw e;
      // It is off here all the same. Only the person can do the rest, so this stays open until it was read.
      await dialog(t('One last step', 'Son bir adım'), () => note('warn', e.message));
    }
    refresh();
  };
  // By hand: for servers where Gocker cannot set it up, or may not.
  const hookByHand = async () => {
    const x = await post(`/repos/${id}/webhook`, { byHand: true });
    await dialog(t('Enter this on the Git server', 'Bunu Git sunucusuna girin'), () => h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('Open the repository there → Settings → Webhooks, and add one for pushes. Content type: JSON.', 'Orada depoyu açın → Settings → Webhooks; gönderimler (push) için bir tane ekleyin. İçerik türü: JSON.')),
      command(x.url, t('Address', 'Adres')), command(x.secret, t('Secret', 'Gizli anahtar')),
      note('warn', t('The secret is shown only now.', 'Gizli anahtar yalnızca şimdi gösterilir.'))));
    refresh();
  };
  return [
    head(r.fullName, null, r.ready && [r.level !== 'view' && btn(t('Check for new code', 'Yeni kod var mı bak'), look, { icon: 'restart' }), r.level !== 'view' && can('apps.create') && btn(t('Publish as an app', 'Uygulama olarak yayınla'), null, { href: '#/apps/new?repo=' + id, kind: 'primary', icon: 'rocket' })].filter(Boolean), ['#/repos', t('Code', 'Kodlar')]),
    r.ready && r.lastError && note('bad', r.lastError),
    r.publicKey && manage && keyCard(r, refresh),
    r.ready && card(t('Finding new code', 'Yeni kodu bulma'), h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('Gocker looks for new code on a timer. This also works when your panel is private.', 'Gocker belirli aralıklarla yeni kod var mı diye bakar. Paneliniz dışarıya kapalıyken de çalışır.')),
      manage ? form({ class: 'narrow', onsubmit: async (v) => { await patch('/repos/' + id, { pollSeconds: Number(v.pollSeconds) }); toast(t('Saved', 'Kaydedildi')); refresh(); } }, field('pollSeconds', t('Look every', 'Bakma aralığı'), { value: r.pollSeconds, options: [[30, t('30 seconds', '30 saniye')], [60, t('minute', '1 dakika')], [300, t('5 minutes', '5 dakika')], [900, t('15 minutes', '15 dakika')], [0, t('never', 'hiç bakma')]] })) : null,
      h('div', { class: 'stack-s' }, h('h3', null, t('Instant (webhook)', 'Anında (webhook)')), h('p', { class: 'muted' }, tx(webhook.help)), manage && (r.webhookOn ? h('div', { class: 'row' }, status('ok', t('On', 'Açık')), btn(t('Turn off', 'Kapat'), hookOff, { kind: 's' })) : webhook.reachable && h('div', { class: 'row' }, webhook.auto && btn(t('Turn on', 'Aç'), async () => { await post(`/repos/${id}/webhook`); refresh(); }, { kind: 's' }), btn(t('Set up by hand', 'Elle kur'), hookByHand, { kind: webhook.auto ? 's quiet' : 's' })))))),
    r.ready && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Apps from this code', 'Bu koddan çıkan uygulamalar'))), mine.length ? h('div', { class: 'list' }, mine.map((a) => h('a', { href: '#/apps/' + a.id }, h('strong', { class: 'grow' }, a.name), h('span', { class: 'muted small' }, a.tagPattern || a.branch), icon('next')))) : h('p', { class: 'muted', style: 'padding:.6rem 1.25rem 1.25rem' }, t('None yet.', 'Henüz yok.'))),
    r.ready && manage && (marks.possible || marks.on) && marksCard(r, marks, refresh),
    r.ready && manage && partsCard(r, all.items.filter((x) => x.id !== id && x.ready && (x.level === 'manage' || (r.mayRead || []).includes(x.id))), refresh),
    manage && card(t('Remove this repository', 'Bu depoyu kaldır'), h('div', { class: 'between' }, h('p', { class: 'muted' }, t('Nothing changes on the Git server.', 'Git sunucusunda hiçbir şey değişmez.')), btn(t('Remove', 'Kaldır'), async () => { if (!await confirm(t('Remove this repository?', 'Bu depo kaldırılsın mı?'), t('You can add it again at any time.', 'İstediğiniz zaman yeniden ekleyebilirsiniz.'), t('Remove', 'Kaldır'), { danger: true })) return; await del('/repos/' + id); location.hash = '#/repos'; }, { kind: 'danger', icon: 'trash' }))),
  ];
}

// marksCard shows on the Git server whether a commit went live.
function marksCard(r, m, refresh) {
  const turn = async (on) => {
    try { await patch('/repos/' + r.id, { marks: on }); } catch (e) {
      if (e.code !== 'github_status_right' || !m.allowUrl) throw e;
      await dialog(t('GitHub has to allow this first', "Önce GitHub'da izin verin"), () => h('ol', { class: 'steps' },
        h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Give the permission', 'İzni verin')), h('p', { class: 'muted' }, t('Under Repository permissions, set “Commit statuses” to “Read and write” and save. It lets Gocker put marks on commits. Your code stays read-only.', 'Repository permissions altında “Commit statuses” iznini “Read and write” yapıp kaydedin. Bu izin Gocker’ın commit’lere işaret koymasını sağlar. Kodunuz yine yalnızca okunur.')), h('div', null, btn(t('Open the page', 'Sayfayı aç'), null, { href: m.allowUrl, target: '_blank', icon: 'open', kind: 's' })))),
        h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Confirm it', 'Onaylayın')), h('p', { class: 'muted' }, t('GitHub asks once more whether the new permission is fine. Accept it there.', 'GitHub yeni izin için bir kez daha onay ister. Orada kabul edin.')), h('div', null, btn(t('Open the page', 'Sayfayı aç'), null, { href: m.agreeUrl, target: '_blank', icon: 'open', kind: 's' })))),
        h('li', null, h('p', null, t('Come back here and turn it on again.', 'Buraya dönüp yeniden açın.')))));
      return;
    }
    refresh();
  };
  return card(t('Marks on commits', "Commit'lerde işaret"), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('Your Git server shows beside every commit and on its pull request whether the version went live, with a link to it. Reviewers need no account here, and a rule there can wait for it. Everybody who sees the repository sees this too, also the address of a preview.', "Git sunucunuz her commit'in yanında ve pull request'inde sürümün yayına girip girmediğini, bağlantısıyla birlikte gösterir. İnceleyenlerin burada hesabı olması gerekmez; oradaki bir kural bunu bekleyebilir. Depoyu gören herkes bunu da görür, önizlemenin adresi de buna dahildir.")),
    !m.on && m.need && h('p', { class: 'small muted' }, t('The token needs this permission: {0}.', 'Anahtarın şu izni olmalı: {0}.', m.need)),
    m.on && tx(m.problem) && note('warn', tx(m.problem)),
    h('div', { class: 'row' }, m.on && status('ok', t('On', 'Açık')), btn(m.on ? t('Turn off', 'Kapat') : t('Turn on', 'Aç'), () => turn(!m.on), { kind: 's' }))));
}

// partsCard lets this repository read other private ones that are part of it.
function partsCard(r, others, refresh) {
  const may = r.mayRead || [], shown = others.filter((x) => x.private || x.publicKey || may.includes(x.id));
  return card(t('Private submodules', 'Özel alt modüller'), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('If this code includes other repositories (Git submodules), public ones are downloaded by themselves. Choose the private ones it may read. Everybody who can change this code can then use what is in them.', 'Bu kod başka depoları içeriyorsa (Git alt modülü), herkese açık olanlar kendiliğinden indirilir. Okuyabileceği özel depoları seçin. Bu kodu değiştirebilen herkes o depolardaki kodu da kullanabilir.')),
    shown.length ? h('details', { open: may.length > 0 }, h('summary', null, may.length ? t(may.length === 1 ? '1 chosen' : '{0} chosen', '{0} depo seçildi', may.length) : t('Choose repositories', 'Depo seç')),
      form({ onsubmit: async (v) => { await patch('/repos/' + r.id, { mayRead: shown.filter((x) => v[x.id]).map((x) => x.id) }); toast(t('Saved', 'Kaydedildi')); refresh(); } }, shown.map((x) => check(x.id, x.fullName, may.includes(x.id)))))
      : h('p', { class: 'small muted' }, t('There is no other private repository yet. Connect it on the page “Code” first.', 'Henüz başka özel depo yok. Önce onu “Kodlar” sayfasında bağlayın.'))));
}

// keyCard helps to add the key of a repository with an SSH address on its server.
function keyCard(r, refresh) {
  const [, host, path] = r.cloneUrl.match(/@([^:/]+)(?::\d+)?[:/]+(.+?)(?:\.git)?$/) || [];
  const where = { 'github.com': '/settings/keys/new', 'gitlab.com': '/-/settings/repository#js-deploy-keys-settings', 'bitbucket.org': '/admin/access-keys/' }[host];
  const check = async (trust) => {
    try { await post(`/repos/${r.id}/key/check`, { trust }); } catch (e) {
      if (e.code !== 'git_host_changed' || trust) throw e;
      if (await confirm(t('Trust the new identity?', 'Yeni kimliğe güvenilsin mi?'), t('The server {0} shows another identity than before. That is normal after it was set up again. Otherwise somebody may stand between you and it: ask whoever runs the server first.', '{0} sunucusu eskisinden farklı bir kimlik gösteriyor. Sunucu yeniden kurulduysa bu normaldir. Aksi halde araya biri girmiş olabilir: önce sunucuyu yönetene sorun.', host), t('Trust it', 'Güven'), { danger: true })) await check(true);
      return;
    }
    toast(t('The key works', 'Anahtar çalışıyor'));
    refresh();
  };
  const renew = async () => {
    if (!await confirm(t('Make a new key?', 'Yeni anahtar oluşturulsun mu?'), t('The old key stops working here at once. Until you add the new one on the Git server, new code cannot be published. Running apps are not affected.', 'Eski anahtar burada hemen geçersiz olur. Yenisini Git sunucusuna ekleyene kadar yeni kod yayınlanamaz. Çalışan uygulamalar etkilenmez.'), t('Make a new key', 'Yeni anahtar'), { danger: true })) return;
    await post(`/repos/${r.id}/key`);
    refresh();
  };
  const key = command(r.publicKey, t('Public key', 'Açık anahtar'));
  if (r.ready && !r.lastError) return card(t('Access', 'Erişim'), h('details', null, h('summary', null, t('Key of this repository', 'Bu deponun anahtarı')), h('div', { class: 'stack' }, key, h('p', { class: 'small muted break' }, t('Identity of the server: {0}', 'Sunucunun kimliği: {0}', r.hostKey)), h('div', { class: 'row' }, btn(t('Check', 'Kontrol et'), () => check(false), { kind: 's' }), btn(t('Make a new key', 'Yeni anahtar'), renew, { kind: 's quiet' })))));
  return card(t('Let Gocker read this repository', "Gocker'ın bu depoyu okumasına izin verin"), h('ol', { class: 'steps' },
    h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Copy this key', 'Bu anahtarı kopyalayın')), key)),
    h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Add it to the repository as a deploy key', 'Depoya “deploy key” olarak ekleyin')), h('p', { class: 'muted' }, t('On the Git server: open the repository → Settings → Deploy keys (Bitbucket: Access keys). Reading is enough: do not allow writing.', 'Git sunucusunda depoyu açın → Settings → Deploy keys (Bitbucket: Access keys). Okuma izni yeter, yazma izni vermeyin.')), where && h('div', null, btn(t('Open the page', 'Sayfayı aç'), null, { href: `https://${host}/${path}${where}`, target: '_blank', icon: 'open', kind: 's' })))),
    h('li', null, h('div', { class: 'stack-s' }, h('h3', null, t('Check it', 'Kontrol edin')), h('div', { class: 'row' }, btn(t('Check', 'Kontrol et'), () => check(false), { kind: 'primary' }), r.ready && btn(t('Make a new key', 'Yeni anahtar'), renew, { kind: 'quiet' }))))));
}
