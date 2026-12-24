// A new version that runs beside the live one: who gets it, how both of them do, and what becomes of it.
import { get, post, patch, del } from '../api.js';
import { t, num, percent } from '../i18n.js';
import { h, fill, btn, card, note, form, field, confirm, toast, status, command } from '../ui.js';
import { deployTitle } from '../parts.js';
import { hurried } from './release.js';

const SHARES = [0, 5, 25, 50];
const share = (n) => n ? percent(n) : t('Only with the link', 'Yalnızca bağlantıyla');
const sameData = () => t('Both versions use the same variables, so usually the same database. If the new one changes its tables, the live one may stop working.', 'İki sürüm aynı değişkenleri, yani çoğu zaman aynı veritabanını kullanır. Yeni sürüm tabloları değiştirirse yayındaki sürüm bozulabilir.');

// tryFirst starts the newest version beside the live one. It returns the new version, or nothing when the person thought better of it.
export async function tryFirst(a) {
  if (!await confirm(t('Try the newest version first?', 'En yeni sürüm önce denensin mi?'), [
    t('It starts beside the live version, and at first nobody notices. You get a secret link to look at it yourself. Then you decide how many visitors get it, and whether it stays.', 'Yayındaki sürümün yanında başlar, ilk başta kimse fark etmez. Kendiniz bakmanız için gizli bir bağlantı alırsınız. Sonra kaç ziyaretçinin göreceğine ve kalıp kalmayacağına siz karar verirsiniz.'),
    h('span', { style: 'display:block;margin-top:.7rem' }, sameData())], t('Try it', 'Dene'))) return null;
  return (await hurried((more) => post(`/apps/${a.id}/deploy`, { trial: true, ...more }), a.level === 'manage'))?.deployment;
}

// trialCard is drawn on the overview while two versions run. you is the person's own address, "" when it says nothing.
export function trialCard(a, you, signal, refresh) {
  const use = a.level !== 'view', box = h('div', { class: 'stack' }), figures = h('div'), path = `/apps/${a.id}/trial`;
  const save = async (change) => { const r = await hurried((more) => patch(path, { ...change, ...more }), a.level === 'manage'); if (r) a.trial = r.trial; draw(); };
  const link = (key) => a.url.replace(/\/$/, '') + '/?gocker-try=' + key;

  const open = async () => {
    if (!await confirm(t('Open it for everybody?', 'Herkese açılsın mı?'), t('Version #{0} takes the place of the live one at once. You can still go back to the old one under Versions.', '#{0} numaralı sürüm hemen yayındakinin yerine geçer. Eskisine Sürümler bölümünden yine dönebilirsiniz.', a.trial.version.number), t('Open for everybody', 'Herkese aç'))) return;
    if (!await hurried((more) => post(path + '/open', more), a.level === 'manage')) return;
    toast(t('Everybody gets the new version now', 'Artık herkes yeni sürümü görüyor'));
    refresh();
  };
  const back = async () => {
    if (!await confirm(t('Take it back?', 'Geri alınsın mı?'), t('Everybody gets the live version again, also people with the link. Version #{0} is stopped and removed.', 'Bağlantıyı kullananlar da dahil herkes yeniden yayındaki sürümü görür. #{0} numaralı sürüm durdurulup kaldırılır.', a.trial.version.number), t('Take back', 'Geri al'))) return;
    await del(path);
    toast(t('Taken back. Everybody gets the live version.', 'Geri alındı. Herkes yayındaki sürümü görüyor.'));
    refresh();
  };

  function draw() {
    const x = a.trial, shares = SHARES.includes(x.percent) ? SHARES : [...SHARES, x.percent].sort((p, q) => p - q);
    const from = field('from', t('Always for these IP addresses', 'Şu IP adreslerine her zaman'), { mono: true, value: x.from.join(', '), placeholder: '203.0.113.10, 198.51.100.0/24', required: false, help: t('For example your office. A phone changes its address often; use the link there.', 'Örneğin ofisiniz. Telefonun adresi sık değişir, orada bağlantıyı kullanın.') });
    fill(box,
      h('p', { class: 'muted' }, t('Every visitor gets one of the two versions and keeps it.', 'Her ziyaretçi iki sürümden birini görür ve hep onda kalır.')),
      !x.running && note('warn', a.desired === 'running' ? t('The new version does not run at the moment, so everybody gets the live one. Gocker is starting it again.', 'Yeni sürüm şu anda çalışmıyor, bu yüzden herkes yayındakini görüyor. Gocker onu yeniden başlatıyor.') : t('The app is stopped. Both versions come back when you start it.', 'Uygulama durdurulmuş. Başlattığınızda iki sürüm de geri gelir.')),
      figures,
      x.key && a.url && h('div', { class: 'stack-s' }, command(link(x.key), t('Look at it yourself. Whoever opens this link gets the new version:', 'Önce siz bakın. Bu bağlantıyı açan yeni sürümü görür:')),
        h('p', { class: 'small muted' }, h('a', { href: link('off'), target: '_blank', rel: 'noopener' }, t('Back to the live version', 'Yayındaki sürüme dön')))),
      use ? h('div', { class: 'stack-s' }, h('span', { class: 'label' }, t('How many visitors get it?', 'Kaç ziyaretçi görsün?')),
        h('div', { class: 'row', role: 'group', 'aria-label': t('How many visitors get it?', 'Kaç ziyaretçi görsün?') }, shares.map((n) => h('button', { type: 'button', class: 'btn s ' + (n === x.percent ? 'primary' : ''), 'aria-pressed': String(n === x.percent), onclick: (e) => { e.currentTarget.disabled = true; save({ percent: n }).catch((err) => { toast(err.message, 'bad'); draw(); }); } }, share(n)))))
        : h('p', null, t('How many visitors get it?', 'Kaç ziyaretçi görsün?'), ' ', h('strong', null, share(x.percent))),
      use && h('details', { class: 'small', open: x.from.length > 0 }, h('summary', null, t('Choose IP addresses', 'IP adresi seç')), form({ class: 'narrow', onsubmit: async (v) => { await save({ from: v.from.split(/[\s,;]+/).filter(Boolean) }); toast(t('Saved', 'Kaydedildi')); },
        extra: you && !x.from.includes(you) && btn(t('Add mine ({0})', 'Benimkini ekle ({0})', you), () => save({ from: [...x.from, you] }), { kind: 's' }) }, from)),
      use && h('p', { class: 'small muted' }, sameData()),
      use && h('div', { class: 'row' }, btn(t('Open for everybody', 'Herkese aç'), open, { kind: 'primary', disabled: !x.running }), btn(t('Take back', 'Geri al'), back, { icon: 'undo' })));
  }

  // The figures of both, side by side. Few visits say little, so a warning waits for twenty.
  async function count() {
    const age = Date.now() - a.trial.startedAt, range = age < 864e5 ? '24h' : age < 7 * 864e5 ? '7d' : '30d';
    const r = await get(`/apps/${a.id}/traffic?range=${range}&since=${a.trial.startedAt}`, { signal }).catch(() => null);
    if (r) compare(r.versions);
  }
  function compare(versions) {
    const of = (id) => versions.find((v) => v.deployment === id) || { requests: 0, failed: 0 }, fails = (v) => v.requests ? 100 * v.failed / v.requests : 0;
    const both = [[t('on trial', 'deneniyor'), a.trial.version, of(a.trial.version.id)], [t('live', 'yayında'), a.current, of(a.current?.id)]].filter((x) => x[1]), [now, before] = both.map((x) => fails(x[2]));
    fill(figures, both[0][2].requests >= 20 && now > 1 + 2 * (before || 0) && note('bad', t('The new version answers with errors more often than the live one.', 'Yeni sürüm yayındakinden daha sık hata veriyor.')),
      h('div', { class: 'table-wrap' }, h('table', null, h('thead', null, h('tr', null, h('th', null, t('Version', 'Sürüm')), h('th', { class: 'end' }, t('Requests', 'İstek')), h('th', { class: 'end' }, t('Errors', 'Hata')), h('th', { class: 'end' }, t('Answer time', 'Yanıt süresi')))),
        h('tbody', null, both.map(([label, d, v]) => h('tr', null, h('td', null, h('a', { href: `#/apps/${a.id}/versions/${d.id}`, class: 'break' }, deployTitle(d)), h('div', { class: 'small muted' }, `#${d.number} · ${label}`)), h('td', { class: 'end num' }, num(v.requests)), h('td', { class: 'end num' }, v.requests ? percent(fails(v)) : '–'), h('td', { class: 'end num' }, v.requests ? t('{0} ms', '{0} ms', num(v.p50)) : '–')))))));
  }

  draw();
  compare([]);
  count();
  const timer = setInterval(() => { if (!document.hidden) count(); }, 10000);
  signal.addEventListener('abort', () => clearInterval(timer));
  return card(h('span', { class: 'row' }, t('Two versions side by side', 'İki sürüm yan yana'), status(a.trial.running ? 'ok' : 'warn', t('On trial', 'Deneniyor'))), box);
}
