// GitHub accounts and connected repositories.
import { get, post, put, patch, del } from '../api.js';
import { t, tx, ago, dateTime } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, choices, empty, confirm, toast, dialog, status, skeleton } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';

let back = null; // what GitHub sent along, used once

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
    h('p', { class: 'small muted' }, t('Gocker may only read the code. The connection belongs to you, and you can end it on GitHub at any time.', 'Gocker kodu yalnızca okuyabilir. Bağlantı size aittir, istediğiniz zaman GitHub\'da sonlandırabilirsiniz.')));
  });

  // Accounts from before 0.3 were connected with a key. It can still be renewed.
  const renew = (acc) => dialog(t('New key for {0}', '{0} için yeni anahtar', acc.login), (close) => [
    h('p', { class: 'muted' }, t('Create a key on GitHub that may read the same repositories, and paste it here. Or disconnect this account and connect GitHub again: then you need no key.', "GitHub'da aynı depoları okuyabilen bir anahtar oluşturup buraya yapıştırın. Ya da bu hesabın bağlantısını kesip GitHub'ı yeniden bağlayın: o zaman anahtar gerekmez.")),
    h('div', null, btn(t('Open GitHub', "GitHub'ı aç"), null, { href: 'https://github.com/settings/personal-access-tokens/new', target: '_blank', icon: 'open', kind: 's' })),
    form({ label: t('Renew key', 'Anahtarı yenile'), onsubmit: async (v) => { const r = await post('/git/accounts', { provider: 'github', token: v.token.trim(), accountId: acc.id }); close(); return renewed(r); } }, field('token', t('Key (token)', 'Anahtar (token)'), { type: 'password', autocomplete: 'off', placeholder: 'github_pat_…', help: t('Stored encrypted on this machine.', 'Bu makinede şifreli saklanır.') })),
  ]);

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
        const lost = list.items.some((y) => (x.connectedId ? y.id === x.connectedId : y.fullName === x.fullName) && !y.accountId && y.level === 'manage'), here = x.connectedId && !lost;
        const about = h('span', { class: 'grow' }, h('strong', { class: 'break' }, x.fullName), ' ', x.private && h('span', { class: 'tag' }, t('private', 'özel')), x.description && h('span', { class: 'small muted break', style: 'display:block' }, x.description));
        if (here) return h('div', null, h('span', { class: 'pick' }), about, status('ok', t('Added', 'Eklendi')));
        const box = h('input', { type: 'checkbox', class: 'pick', checked: picked.has(x.fullName), onchange: () => { picked[box.checked ? 'add' : 'delete'](x.fullName); count(); } });
        boxes.set(x.fullName, box);
        return h('label', { style: 'cursor:pointer' }, box, about, lost && h('span', { class: 'small muted' }, t('connect again', 'yeniden bağla')));
      }));
      if (r.nextPage) out.append(h('div', null, btn(t('Show more', 'Daha fazla'), () => { page = r.nextPage; return load(true); }, { kind: 's quiet' })));
      if (!out.children.length) fill(out, h('div', { class: 'muted' }, acc.app ? t('Nothing found. Gocker only sees the repositories you chose on GitHub.', "Bir şey bulunamadı. Gocker yalnızca GitHub'da seçtiğiniz depoları görür.") : t('Nothing found. The key may not include that repository.', 'Bir şey bulunamadı. Anahtar o depoyu içermiyor olabilir.')));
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
  const account = (x) => h('div', null, icon('github'), h('div', { class: 'grow' }, h('strong', null, x.login || x.name), h('div', { class: 'small muted break' }, x.lastError || (x.app && !x.installed ? t('Not finished: choose the repositories on GitHub', "Tamamlanmadı: depoları GitHub'da seçin") : t('Works', 'Çalışıyor')), twice(x) && x.createdAt && ' · ' + t('added {0}', 'eklendi: {0}', dateTime(x.createdAt)))),
    (!x.app || x.installed) && btn(t('Repositories', 'Depolar'), () => browse(x), { kind: 's' }), x.app ? choose(x, x.installed ? 's quiet' : 's primary') : btn(t('Renew key', 'Anahtarı yenile'), () => renew(x), { kind: 's quiet' }),
    btn('', () => disconnect(x), { icon: 'trash', kind: 's quiet icon', aria: t('Disconnect', 'Bağlantıyı kes') }));

  // One person can have a key for each organisation. The date tells them apart.
  const twice = (x) => accounts.items.some((y) => y !== x && y.login === x.login);
  const byUrl = () => dialog(t('Add a public repository', 'Herkese açık depo ekle'), (close) => form({ label: t('Add', 'Ekle'), footClass: 'dlg-foot', onsubmit: async (v) => { await post('/repos', { cloneUrl: v.cloneUrl.trim() }); close(); refresh(); } }, field('cloneUrl', t('Address', 'Adres'), { mono: true, placeholder: 'https://github.com/owner/name' })));

  const ready = accounts.items.filter((x) => !x.app || x.installed), arrived = ready.find((x) => x.id === opened);
  if (arrived) { toast(t('Connected as {0}', '{0} olarak bağlandı', arrived.login)); setTimeout(() => browse(arrived), 50); }
  return [
    head(t('Code', 'Kodlar'), t('Repositories Gocker can publish. It only reads them and never changes your code.', 'Gocker’ın yayınlayabildiği depolar. Yalnızca okur, kodunuzu asla değiştirmez.'), manage && [btn(t('Public address', 'Herkese açık adres'), byUrl, { icon: 'globe' }), ready[0] ? btn(t('Add a repository', 'Depo ekle'), () => browse(ready[0]), { kind: 'primary', icon: 'plus' }) : btn(t('Connect GitHub', "GitHub'ı bağla"), () => connect(), { kind: 'primary', icon: 'github' })]),
    problem && note('bad', problem),
    waiting && note('info', t('An owner of the organisation still has to allow this on GitHub. Open this page again afterwards.', "Kuruluşun bir sahibinin buna GitHub'da izin vermesi gerekiyor. Sonra bu sayfayı yeniden açın.")),
    list.items.length ? h('div', { class: 'card flush' }, h('div', { class: 'list' }, list.items.map((r) => h('a', { href: '#/repos/' + r.id }, h('span', { class: 'tile' }, icon('github')), h('div', { class: 'grow' }, h('strong', { class: 'break' }, r.fullName), h('div', { class: 'small muted' }, [r.private ? t('private', 'özel') : t('public', 'herkese açık'), t(r.apps === 1 ? '1 app' : '{0} apps', '{0} uygulama', r.apps), r.lastCheckedAt ? t('checked {0}', 'son kontrol {0}', ago(r.lastCheckedAt)) : ''].filter(Boolean).join(' · '))), r.lastError ? status('bad', t('Problem', 'Sorun var')) : null, icon('next')))))
      : h('div', { class: 'card' }, empty(t('No repositories yet', 'Henüz depo yok'), manage ? t('Connect GitHub, choose a repository, and every new commit can go online by itself.', "GitHub'ı bağlayın, bir depo seçin; her yeni kod kendiliğinden yayına çıkabilsin.") : t('An administrator can give your role access to repositories.', 'Bir yönetici rolünüze depo erişimi verebilir.'), null, true)),
    accounts.items.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Connected accounts', 'Bağlı hesaplar')), btn(t('Connect another', 'Başka hesap bağla'), () => connect(), { kind: 's' })), h('div', { class: 'list' }, accounts.items.map(account))),
  ];
}

async function one(id, signal, refresh) {
  const [{ item: r, webhook }, apps] = await Promise.all([get('/repos/' + id, { signal }), get('/apps', { signal })]);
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
  return [
    head(r.fullName, null, [r.level !== 'view' && btn(t('Check for new code', 'Yeni kod var mı bak'), look, { icon: 'restart' }), r.level !== 'view' && can('apps.create') && btn(t('Publish as an app', 'Uygulama olarak yayınla'), null, { href: '#/apps/new?repo=' + id, kind: 'primary', icon: 'rocket' })].filter(Boolean), ['#/repos', t('Code', 'Kodlar')]),
    r.lastError && note('bad', r.lastError),
    card(t('Finding new code', 'Yeni kodu bulma'), h('div', { class: 'stack' },
      h('p', { class: 'muted' }, t('Gocker looks at GitHub on a timer. This also works when your panel is private.', "Gocker belirli aralıklarla GitHub'a bakar. Paneliniz dışarıya kapalıyken de çalışır.")),
      manage ? form({ class: 'narrow', onsubmit: async (v) => { await patch('/repos/' + id, { pollSeconds: Number(v.pollSeconds) }); toast(t('Saved', 'Kaydedildi')); refresh(); } }, field('pollSeconds', t('Look every', 'Bakma aralığı'), { value: r.pollSeconds, options: [[30, t('30 seconds', '30 saniye')], [60, t('minute', '1 dakika')], [300, t('5 minutes', '5 dakika')], [900, t('15 minutes', '15 dakika')], [0, t('never', 'hiç bakma')]] })) : null,
      h('div', { class: 'stack-s' }, h('h3', null, t('Instant (webhook)', 'Anında (webhook)')), h('p', { class: 'muted' }, tx(webhook.help)), manage && (r.webhookOn ? h('div', { class: 'row' }, status('ok', t('On', 'Açık')), btn(t('Turn off', 'Kapat'), hookOff, { kind: 's' })) : webhook.reachable && r.provider === 'github' && r.accountId && h('div', null, btn(t('Turn on', 'Aç'), async () => { await post(`/repos/${id}/webhook`); refresh(); }, { kind: 's' })))))),
    h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Apps from this code', 'Bu koddan çıkan uygulamalar'))), mine.length ? h('div', { class: 'list' }, mine.map((a) => h('a', { href: '#/apps/' + a.id }, h('strong', { class: 'grow' }, a.name), h('span', { class: 'muted small' }, a.branch), icon('next')))) : h('p', { class: 'muted', style: 'padding:.6rem 1.25rem 1.25rem' }, t('None yet.', 'Henüz yok.'))),
    manage && card(t('Remove this repository', 'Bu depoyu kaldır'), h('div', { class: 'between' }, h('p', { class: 'muted' }, t('Nothing changes on GitHub.', "GitHub'da hiçbir şey değişmez.")), btn(t('Remove', 'Kaldır'), async () => { if (!await confirm(t('Remove this repository?', 'Bu depo kaldırılsın mı?'), t('You can add it again at any time.', 'İstediğiniz zaman yeniden ekleyebilirsiniz.'), t('Remove', 'Kaldır'), { danger: true })) return; await del('/repos/' + id); location.hash = '#/repos'; }, { kind: 'danger', icon: 'trash' }))),
  ];
}
