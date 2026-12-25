// What stands between a version that is ready and the visitors: somebody who agrees, and times when nothing goes live.
import { get, post, patch } from '../api.js';
import { t, dateTime } from '../i18n.js';
import { h, btn, card, note, form, field, check, choices, confirm, toast } from '../ui.js';

const weekday = (n) => new Intl.DateTimeFormat(document.documentElement.lang, { weekday: 'long' }).format(new Date(2026, 0, 4 + n));

const part = (name, ...c) => h('div', { class: 'form', role: 'group', 'aria-label': name }, h('strong', null, name), c);

// hurried asks the server for something that puts a version live. In a time without versions, whoever manages the app may
// go on anyway. It returns nothing when the person thought better of it.
export async function hurried(ask, manage) {
  try { return await ask({}); } catch (e) {
    if (e.code !== 'frozen' || !manage) throw e;
    if (!await confirm(t('Publish anyway?', 'Yine de yayınlansın mı?'), e.message, t('Publish anyway', 'Yine de yayınla'))) return null;
    return ask({ inFreeze: true });
  }
}

// waitingNote tells about the version that is ready, and lets people decide. link: the way to that version, if it is not shown already.
export function waitingNote(a, refresh, link) {
  const { deployment: d, until, mayApprove, own } = a.waiting, asks = d.waitsFor === 'approval', path = `/deployments/${d.id}`;
  const approve = (now) => async () => {
    const r = await post(path + '/approve', { now });
    toast(r.deployment.status === 'waiting' ? t('Approved. It goes live by itself.', 'Onaylandı. Kendiliğinden yayına girecek.') : t('It goes live now', 'Şimdi yayına alınıyor'));
    refresh();
  };
  const drop = async () => {
    if (!await confirm(t('Leave this version out?', 'Bu sürüm atlansın mı?'), t('Version #{0} does not go live. The live version stays as it is.', '#{0} numaralı sürüm yayına girmez. Yayındaki sürüm olduğu gibi kalır.', d.number), t('Leave out', 'Atla'))) return;
    await post(path + '/cancel');
    refresh();
  };
  const why = d.waitsFor === 'switch' ? t('It starts by itself when the data of the old panel is here.', 'Eski panelin verileri gelince kendiliğinden başlar.') : !asks ? t('It goes live by itself on {0}.', '{0} tarihinde kendiliğinden yayına girer.', dateTime(until || Date.now()))
    : mayApprove ? t('It goes live when you agree.', 'Siz onaylayınca yayına girer.')
      : own ? t('You asked for it, so somebody else who manages the app has to agree.', 'Bu sürümü siz istediniz, bu yüzden uygulamayı yöneten başka birinin onaylaması gerekiyor.')
        : t('It goes live when somebody who manages the app agrees.', 'Uygulamayı yöneten biri onaylayınca yayına girer.');
  return note('info', h('strong', null, t('Version #{0} is ready.', '#{0} numaralı sürüm hazır.', d.number)), ' ', why, ' ', asks && !d.createdBy && d.commitAuthor && t('Its newest commit is by {0}.', 'Son commit {0} tarafından yazılmış.', d.commitAuthor), ' ', link && h('a', { href: link }, t('Look at it', 'Sürüme bak')),
    a.level !== 'view' && h('div', { class: 'row', style: 'margin-top:.6rem' },
      mayApprove && asks && btn(until ? t('Approve for {0}', '{0} için onayla', dateTime(until)) : t('Approve and publish', 'Onayla ve yayınla'), approve(false), { kind: 's primary' }),
      mayApprove && until > 0 && btn(t('Publish now', 'Şimdi yayınla'), approve(true), { kind: 's' }),
      btn(t('Leave out', 'Atla'), drop, { kind: 's' })));
}

// releaseCard draws the settings. Nobody needs them to begin with, so they stay folded until somebody uses them.
export async function releaseCard(id, signal) {
  const box = h('div');
  draw((await get(`/apps/${id}/release`, { signal })).item);
  return box;

  function draw(r) {
    const used = r.approval || r.days.length > 0 || r.first;
    box.replaceChildren(card(t('Before a version goes live', 'Bir sürüm yayına girmeden önce'),
      h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, r.until ? t('Nothing goes live before {0}.', '{0} öncesinde hiçbir şey yayına girmez.', dateTime(r.until)) : used ? t('A new version is built at once and then waits as you set it here.', 'Yeni sürüm hemen hazırlanır, sonra burada belirlediğiniz gibi bekler.') : t('Every version goes live as soon as it works. Larger teams can have somebody agree first, or keep evenings and holidays quiet.', 'Her sürüm çalıştığı anda yayına girer. Büyük ekipler önce birinin onaylamasını isteyebilir ya da akşamları ve tatillerde yayını kapatabilir.')),
      h('details', { open: !!used }, h('summary', null, t('Approval and quiet times', 'Onay ve yayına kapalı zamanlar')), form({ class: 'narrow', onsubmit: async (v) => {
        const days = [0, 1, 2, 3, 4, 5, 6].filter((n) => v['day' + n]);
        const next = await patch(`/apps/${id}/release`, { approval: v.approval, days, from: days.length ? v.from : '', to: days.length ? v.to : '', first: v.first, last: v.last });
        toast(t('Saved', 'Kaydedildi'));
        draw(next.item);
      } },
      part(t('Who has to agree', 'Kim onaylasın'), choices('approval', t('Who has to agree', 'Kim onaylasın'), [
        { value: '', icon: 'rocket', title: t('Nobody', 'Kimse'), text: t('A version goes live as soon as it works.', 'Sürüm çalıştığı anda yayına girer.') },
        { value: 'one', icon: 'check', title: t('Somebody who manages the app', 'Uygulamayı yöneten biri'), text: t('New code waits for them. What they publish themselves goes live directly.', 'Yeni kod onları bekler. Kendi yayınladıkları doğrudan yayına girer.') },
        { value: 'two', icon: 'people', title: t('Always a second person', 'Her zaman ikinci bir kişi'), text: t('Nobody approves a version they asked for themselves. After a push Gocker does not know who sent the code, so look at its author. Only an owner or an administrator can switch this off again.', 'Kimse kendi istediği sürümü onaylayamaz. Kod depoya gönderildiğinde Gocker kimin gönderdiğini bilmez, bu yüzden yazarına bakın. Bunu yalnızca bir sahip ya da yönetici yeniden kapatabilir.') }], r.approval)),
      part(t('Quiet every week', 'Her hafta kapalı'),
        h('div', { class: 'row', style: 'gap:.4rem 1.2rem' }, [1, 2, 3, 4, 5, 6, 0].map((n) => check('day' + n, weekday(n), r.days.includes(n)))),
        h('div', { class: 'cols' }, field('from', t('From', 'Başlangıç'), { type: 'time', value: r.from, required: false }), field('to', t('Until', 'Bitiş'), { type: 'time', value: r.to, required: false })),
        h('p', { class: 'small muted' }, t('Without times it is the whole day. An end before the start means the next morning. On the clock of the server, where it is now {0}.', 'Saat vermezseniz bütün gün sayılır. Başlangıçtan önceki bir bitiş, ertesi sabah demektir. Sunucunun saatine göre; orada şu an {0}.', r.clock))),
      part(t('Quiet once, for example over the holidays', 'Bir kez kapalı, örneğin bayramda'),
        h('div', { class: 'cols' }, field('first', t('First day', 'İlk gün'), { type: 'date', value: r.first, required: false }), field('last', t('Last day', 'Son gün'), { type: 'date', value: r.last, required: false }))),
      h('p', { class: 'small muted' }, t('In a quiet time new code is built and goes live by itself at the end. Going back to an earlier version is always possible.', 'Yayına kapalı zamanda yeni kod hazırlanır, süre bitince kendiliğinden yayına girer. Önceki bir sürüme dönmek her zaman mümkündür.'))))));
  }
}
