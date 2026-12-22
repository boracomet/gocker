// GitHub accounts and connected repositories.
import { get, post, patch, del } from '../api.js';
import { t, tx, ago, dateTime } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, empty, confirm, toast, dialog, status, skeleton } from '../ui.js';
import { icon } from '../icons.js';
import { can } from '../main.js';

export default async function repos({ params, signal, refresh }) {
  if (params.id) return one(params.id, signal, refresh);
  const manage = can('repos.manage');
  const [list, accounts] = await Promise.all([get('/repos', { signal }), manage ? get('/git/accounts', { signal }) : { items: [] }]);

  // With an account this puts a new key in the place of its old one, and its repositories go on working.
  const connect = (acc) => dialog(acc ? t(`New key for ${acc.login}`, `${acc.login} için yeni anahtar`) : t('Connect GitHub', "GitHub'ı bağlayın"), (close) => [
    h('ol', { class: 'steps' },
      h('li', null, h('h3', null, t('Open GitHub’s key page', "GitHub'ın anahtar sayfasını açın")), h('p', { class: 'muted' }, t('Choose the repositories Gocker may read. Give "Contents: read" and "Metadata: read". Add "Webhooks: read and write" only if this panel is reachable from the internet.', 'Gocker’ın okuyabileceği depoları seçin. "Contents: read" ve "Metadata: read" izinlerini verin. "Webhooks: read and write" iznini yalnızca bu panele internetten ulaşılabiliyorsa ekleyin.')), h('p', { class: 'muted' }, t('One key covers one owner. For the code of an organisation, choose it there under "Resource owner".', 'Bir anahtar tek bir sahibi kapsar. Bir kuruluşun kodları için orada "Resource owner" altında onu seçin.')), h('div', { style: 'margin-top:.6rem' }, btn(t('Open GitHub', "GitHub'ı aç"), null, { href: 'https://github.com/settings/personal-access-tokens/new', target: '_blank', icon: 'open', kind: 's' }))),
      h('li', null, h('h3', null, t('Paste the key here', 'Anahtarı buraya yapıştırın')), form({ label: acc ? t('Renew key', 'Anahtarı yenile') : t('Connect', 'Bağla'), onsubmit: async (v) => { const r = await post('/git/accounts', { provider: 'github', token: v.token.trim(), accountId: acc?.id }); close(); if (acc) return renewed(r); toast(t(`Connected as ${r.item.login}`, `${r.item.login} olarak bağlandı`)); setTimeout(() => browse(r.item, r.warnings), 50); } }, field('token', t('Key (token)', 'Anahtar (token)'), { type: 'password', autocomplete: 'off', placeholder: 'github_pat_…', help: t('Stored encrypted on this machine.', 'Bu makinede şifreli saklanır.') })))),
  ]);

  const renewed = async (r) => {
    toast(t('The new key is in use', 'Yeni anahtar kullanılıyor'));
    if (r.warnings?.length) await dialog(t('About this key', 'Bu anahtar hakkında'), () => r.warnings.map((w) => note('warn', tx(w))));
    refresh();
  };

  // warnings are about the key that was just added. The server says them only once, so they stay in view here.
  const browse = (acc, warnings = []) => dialog(t('Choose repositories', 'Depo seçin'), () => {
    const out = h('div', { class: 'list card flush', style: 'max-height:50vh;overflow:auto' }, h('div', null, skeleton()));
    let timer, page = 1, q = '', turn = 0; // only the newest search may draw
    const load = async (more) => {
      const my = ++turn;
      if (!more) page = 1;
      const r = await get(`/git/accounts/${acc.id}/repos?q=${encodeURIComponent(q)}&page=${page}`).catch((e) => { if (my === turn) fill(out, h('div', null, note('bad', e.message))); });
      if (!r || my !== turn) return;
      const rows = r.items.map((x) => {
        // A repository whose account was disconnected is still in our list, without an account. Adding it again repairs it.
        const act = h('span'), lost = list.items.find((y) => (x.connectedId ? y.id === x.connectedId : y.fullName === x.fullName) && !y.accountId && y.level === 'manage');
        const done = () => fill(act, status('ok', t('Added', 'Eklendi')));
        if (x.connectedId && !lost) done(); else fill(act, btn(lost ? t('Connect again', 'Yeniden bağla') : t('Add', 'Ekle'), async () => { await post('/repos', { accountId: acc.id, fullName: x.fullName }); if (lost) lost.accountId = acc.id; done(); }, { kind: 's' }));
        return h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, x.fullName), ' ', x.private && h('span', { class: 'tag' }, t('private', 'özel')), x.description && h('div', { class: 'small muted break' }, x.description)), act);
      });
      if (!more) fill(out); else out.lastChild.remove();
      out.append(...rows);
      if (r.nextPage) out.append(h('div', null, btn(t('Show more', 'Daha fazla'), () => { page = r.nextPage; return load(true); }, { kind: 's quiet' })));
      if (!out.children.length) fill(out, h('div', { class: 'muted' }, t('Nothing found. The key may not include that repository.', 'Bir şey bulunamadı. Anahtar o depoyu içermiyor olabilir.')));
    };
    load();
    return [warnings.map((w) => note('warn', tx(w))), h('input', { class: 'input', type: 'search', placeholder: t('Search', 'Ara'), 'aria-label': t('Search repositories', 'Depolarda ara'), oninput: (e) => { q = e.target.value; clearTimeout(timer); timer = setTimeout(load, 300); } }), out];
  }).then(refresh);

  // One person can have a key for each organisation. The date tells them apart.
  const twice = (x) => accounts.items.some((y) => y !== x && y.login === x.login);
  const byUrl = () => dialog(t('Add a public repository', 'Herkese açık depo ekle'), (close) => form({ label: t('Add', 'Ekle'), footClass: 'dlg-foot', onsubmit: async (v) => { await post('/repos', { cloneUrl: v.cloneUrl.trim() }); close(); refresh(); } }, field('cloneUrl', t('Address', 'Adres'), { mono: true, placeholder: 'https://github.com/owner/name' })));

  return [
    head(t('Code', 'Kodlar'), t('Repositories Gocker can publish. It only reads them and never changes your code.', 'Gocker’ın yayınlayabildiği depolar. Yalnızca okur, kodunuzu asla değiştirmez.'), manage && [btn(t('Public address', 'Herkese açık adres'), byUrl, { icon: 'globe' }), accounts.items[0] ? btn(t('Add a repository', 'Depo ekle'), () => browse(accounts.items[0]), { kind: 'primary', icon: 'plus' }) : btn(t('Connect GitHub', "GitHub'ı bağla"), () => connect(), { kind: 'primary', icon: 'github' })]),
    list.items.length ? h('div', { class: 'card flush' }, h('div', { class: 'list' }, list.items.map((r) => h('a', { href: '#/repos/' + r.id }, h('span', { class: 'tile' }, icon('github')), h('div', { class: 'grow' }, h('strong', { class: 'break' }, r.fullName), h('div', { class: 'small muted' }, [r.private ? t('private', 'özel') : t('public', 'herkese açık'), t(r.apps === 1 ? '1 app' : `${r.apps} apps`, `${r.apps} uygulama`), r.lastCheckedAt ? t('checked ', 'son kontrol ') + ago(r.lastCheckedAt) : ''].filter(Boolean).join(' · '))), r.lastError ? status('bad', t('Problem', 'Sorun var')) : null, icon('next')))))
      : h('div', { class: 'card' }, empty(t('No repositories yet', 'Henüz depo yok'), manage ? t('Connect GitHub, choose a repository, and every new commit can go online by itself.', "GitHub'ı bağlayın, bir depo seçin; her yeni kod kendiliğinden yayına çıkabilsin.") : t('An administrator can give your role access to repositories.', 'Bir yönetici rolünüze depo erişimi verebilir.'), null, true)),
    accounts.items.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Connected accounts', 'Bağlı hesaplar')), btn(t('Connect another', 'Başka hesap bağla'), () => connect(), { kind: 's' })), h('div', { class: 'list' }, accounts.items.map((x) => h('div', null, icon('github'), h('div', { class: 'grow' }, h('strong', null, x.login || x.name), h('div', { class: 'small muted break' }, x.lastError || t('Works', 'Çalışıyor'), twice(x) && x.createdAt && ' · ' + t('added ', 'eklendi: ') + dateTime(x.createdAt))), btn(t('Repositories', 'Depolar'), () => browse(x), { kind: 's' }), btn(t('Renew key', 'Anahtarı yenile'), () => connect(x), { kind: 's quiet' }), btn('', async () => { if (await confirm(t(`Disconnect ${x.login}?`, `${x.login} bağlantısı kesilsin mi?`), t('Apps keep running, but private repositories of this account can no longer be published.', 'Uygulamalar çalışmaya devam eder ama bu hesabın özel depoları artık yayınlanamaz.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/git/accounts/' + x.id); refresh(); } }, { icon: 'trash', kind: 's quiet icon', aria: t('Disconnect', 'Bağlantıyı kes') }))))),
  ];
}

async function one(id, signal, refresh) {
  const [{ item: r, webhook }, apps] = await Promise.all([get('/repos/' + id, { signal }), get('/apps', { signal })]);
  const mine = apps.items.filter((a) => a.repoId === id), manage = r.level === 'manage';
  const look = async () => {
    const x = await post(`/repos/${id}/check`), names = x.moved.map((m) => m.branch).join(', ');
    // "moved" also names a branch whose newest code somebody published by hand, so this does not claim that it is not online.
    toast(x.deployed ? t(x.deployed === 1 ? 'New code found, publishing 1 app' : `New code found, publishing ${x.deployed} apps`, `Yeni kod bulundu, ${x.deployed} uygulama yayınlanıyor`)
      : names ? t(`There is new code on ${names}. It was not published by itself: if your app does not have it yet, open the app and publish it.`, `Yeni kod var (${names}). Kendiliğinden yayınlanmadı: uygulamanızda henüz yoksa uygulamayı açıp yayınlayın.`) : t('Nothing new', 'Yeni bir şey yok'));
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
