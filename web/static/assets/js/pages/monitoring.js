import { get, post, put, del, live } from '../api.js';
import { t, tx, bytes, percent, num, clock, dateTime, ago, duration } from '../i18n.js';
import { h, fill, btn, card, head, note, meter, form, field, check, dialog, confirm, status, chart, skeleton, toast } from '../ui.js';
import { can } from '../main.js';
import { traffic } from '../parts.js';
import { clean } from './servers.js';

export const metricName = (m) => ({ cpu: t('Processor', 'İşlemci'), memory: t('Memory', 'Bellek'), disk: t('Disk', 'Disk'), load: t('Load per core', 'Çekirdek başına yük'), errors: t('Errors for visitors', 'Ziyaretçilere giden hatalar'), slow: t('Answer time', 'Yanıt süresi') })[m] || m;

export default async function monitoring({ signal, refresh }) {
  const [sys, usage, alerts, apps] = await Promise.all([get('/system', { signal }), get('/metrics/apps', { signal }), get('/alerts', { signal }), get('/apps', { signal })]);
  const now = h('div', { class: 'grid four' });
  const stat = (label, value, pct, sub) => h('div', { class: 'card stat stack-s' }, h('span', { class: 'label' }, label), h('span', { class: 'value' }, value), pct !== null && meter(pct, label), h('span', { class: 'small muted num' }, sub));
  // Docker can have a disk of its own, and that one can be the fuller.
  const full = sys.fullTotal ? sys.fullUsed / sys.fullTotal * 100 : 0, second = full > sys.now.diskUsed / sys.diskTotal * 100 + 1;
  const draw = (s) => fill(now,
    stat(t('Processor', 'İşlemci'), percent(s.cpu), s.cpu, t('{0} cores', '{0} çekirdek', sys.cores) + (s.load1 ? ' · ' + t('load {0}', 'yük {0}', num(s.load1, 1)) : '')),
    stat(t('Memory', 'Bellek'), percent(s.memUsed / sys.memoryTotal * 100), s.memUsed / sys.memoryTotal * 100, `${bytes(s.memUsed)} / ${bytes(sys.memoryTotal)}`),
    stat(t('Disk', 'Disk'), percent(s.diskUsed / sys.diskTotal * 100), s.diskUsed / sys.diskTotal * 100, t('{0} free', '{0} boş', bytes(sys.diskTotal - s.diskUsed)) + (second ? ' · ' + t("Docker's disk: {0}", 'Docker diski: {0}', percent(full)) : '')),
    stat(t('Network', 'Ağ'), '↓ ' + bytes(s.netRx) + '/s', null, '↑ ' + bytes(s.netTx) + '/s'));
  draw(sys.now);
  const used = Math.max(full, sys.now.diskUsed / sys.diskTotal * 100 || 0);
  // Only Docker keeps leftovers that the panel cannot show or delete.
  const docker = used >= 85 && (await get('/drivers', { signal }).catch(() => null))?.items.some((d) => d.available && d.engine === 'Docker');
  const almost = used >= 85 && note(used >= 95 ? 'bad' : 'warn', h('strong', null, t('The disk is almost full.', 'Disk neredeyse dolu.')), ' ', t('Apps can stop when nothing fits any more. Delete what you no longer need: ', 'Yer kalmayınca uygulamalar durabilir. Artık gerekmeyenleri silin: '),
    can('backups.manage') && [h('a', { href: '#/backups' }, t('backups', 'yedekler')), ', '], h('a', { href: '#/apps' }, t('apps', 'uygulamalar')), '.',
    docker && can('*') && h('div', { style: 'margin-top:.6rem' }, btn(t('Clean up after builds', 'Hazırlık kalıntılarını temizle'), async () => { await clean(''); refresh(); }, { kind: 's' })));

  // Live numbers only while somebody is looking at this page.
  let es = null;
  const watch = () => { es?.close(); es = document.hidden ? null : live('/metrics/stream', { sample: draw }, signal); };
  watch();
  document.addEventListener('visibilitychange', watch, { signal });

  const charts = h('div', { class: 'grid two' }), ranges = [['1h', t('Hour', 'Saat')], ['24h', t('Day', 'Gün')], ['7d', t('Week', 'Hafta')], ['30d', t('Month', 'Ay')]];
  const picker = h('div', { class: 'row', role: 'group', 'aria-label': t('Period', 'Dönem') });
  const buttons = ranges.map(([r, l]) => h('button', { type: 'button', onclick: () => load(r) }, l));
  fill(picker, buttons);
  let turn = 0; // only the newest choice may draw
  async function load(range) {
    const my = ++turn;
    buttons.forEach((b, i) => { const on = ranges[i][0] === range; b.className = 'btn s ' + (on ? 'primary' : 'quiet'); b.setAttribute('aria-pressed', String(on)); });
    if (!charts.children.length) fill(charts, skeleton(), skeleton());
    const m = await get('/metrics?range=' + range, { signal }).catch((e) => { if (my === turn && e.name !== 'AbortError') toast(e.message, 'bad'); });
    if (!m || my !== turn) return;
    const o = { stepSeconds: m.stepSeconds, time: range === '1h' || range === '24h' ? clock : dateTime };
    fill(charts,
      card(t('Processor', 'İşlemci'), chart(m.points, [{ label: 'CPU', get: (p) => p.cpu }], { ...o, max: 100, format: percent, label: t('Processor use over time', 'Zamana göre işlemci kullanımı') })),
      card(t('Memory', 'Bellek'), chart(m.points, [{ label: 'RAM', color: 2, get: (p) => p.memUsed }], { ...o, max: m.memoryTotal, format: bytes, label: t('Memory use over time', 'Zamana göre bellek kullanımı') })),
      card(t('Disk', 'Disk'), chart(m.points, [{ label: 'Disk', color: 3, get: (p) => p.diskUsed }], { ...o, max: m.diskTotal, format: bytes, label: t('Disk use over time', 'Zamana göre disk kullanımı') })),
      traffic(m.points, o, t('Network', 'Ağ'), t('Disk traffic', 'Disk trafiği')));
  }
  load('1h');

  const manage = can('alerts.manage'), appName = (id) => apps.items.find((a) => a.id === id)?.name || id;
  const sentence = (r) => {
    const what = metricName(r.metric) + (r.appId ? ' · ' + appName(r.appId) : r.servers.length ? ' · ' + t('every machine', 'her makine') : ''), limit = r.metric === 'load' ? num(r.threshold, 1) : r.metric === 'slow' ? t('{0} ms', '{0} ms', num(r.threshold)) : percent(r.threshold), min = num(r.forSeconds / 60);
    return t('{0}: above {1} for {2} min', '{0}: {2} dakika boyunca {1} üstünde', what, limit, min);
  };
  // How a rule stands, on this machine and on every server. Nothing is called fine that was not measured.
  const standing = (r) => {
    const at = [{ name: t('this machine', 'bu makine'), firing: r.firing, value: r.value }, ...r.servers], names = (list) => list.map((m) => m.name).join(', ');
    const firing = at.filter((m) => m.firing), blind = at.filter((m) => m.value === null && !m.firing), many = at.length > 1;
    if (!r.enabled) return [status('', t('Off', 'Kapalı'))];
    return [many && blind.length > 0 && blind.length < at.length && h('span', { class: 'small muted' }, t('Not measured: {0}', 'Ölçülemeyen: {0}', names(blind))),
      firing.length ? status('bad', many ? t('Now: {0}', 'Şu an: {0}', names(firing)) : t('Now', 'Şu an')) : blind.length === at.length ? status('', t('Not measured', 'Ölçülmedi')) : status('ok', t('Fine', 'İyi'))];
  };
  const wholeOnly = (metric) => ['disk', 'load'].includes(metric); // not measured per app
  const oneOnly = (metric) => ['errors', 'slow'].includes(metric); // only an app has visitors
  const start = { load: 2, errors: 5, slow: 2000 }, web = apps.items.filter((a) => a.web);
  const limitLabel = (metric) => metric === 'load' ? t('Warn above (waiting jobs per core)', 'Şunun üstünde uyar (çekirdek başına bekleyen iş)') : metric === 'slow' ? t('Warn above (ms, 95 of 100 answers)', "Şunun üstünde uyar (ms, yanıtların 100'de 95'i)") : t('Warn above (%)', 'Şunun üstünde uyar (%)');
  const edit = (r) => dialog(r ? t('Change warning', 'Uyarıyı değiştir') : t('New warning', 'Yeni uyarı'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const b = { metric: v.metric, threshold: v.threshold, forSeconds: v.minutes * 60, appId: v.appId, enabled: v.enabled }; await (r ? put('/alerts/' + r.id, b) : post('/alerts', b)); close(); refresh(); } },
    field('metric', t('Watch', 'İzle'), { value: r?.metric || 'cpu', options: ['cpu', 'memory', 'disk', 'load', ...(web.length ? ['errors', 'slow'] : [])].map((m) => [m, metricName(m)]), onchange: (e) => { const limit = e.target.form.elements.threshold; limit.labels[0].textContent = limitLabel(e.target.value); limit.value = start[e.target.value] || 90; const of = e.target.form.elements.appId; of.disabled = wholeOnly(e.target.value); if (of.disabled) of.value = ''; else if (oneOnly(e.target.value) && !web.some((a) => a.id === of.value)) of.value = web[0].id; } }), field('appId', t('Of', 'Neyin'), { value: r?.appId || '', disabled: wholeOnly(r?.metric), options: [['', apps.items.some((a) => a.serverId) || alerts.rules.some((x) => x.servers.length) ? t('every machine, each for itself', 'her makinenin, ayrı ayrı') : t('the whole machine', 'tüm makinenin')], ...apps.items.map((a) => [a.id, a.name])] }),
    h('div', { class: 'cols' }, field('threshold', limitLabel(r?.metric), { type: 'number', min: 0.1, step: 'any', value: r?.threshold ?? 90 }), field('minutes', t('For (minutes)', 'Süre (dakika)'), { type: 'number', min: 1, max: 1440, value: r ? r.forSeconds / 60 : 10 })), check('enabled', t('On', 'Açık'), r?.enabled ?? true)));

  const kept = h('div');
  if (can('*')) keptData();
  // keptData shows what deleted apps left on the disks. Counting it takes a moment, so the page does not wait.
  async function keptData() {
    const { items, away } = await get('/kept', { signal }).catch(() => ({ items: [], away: [] }));
    if (!items.length) return fill(kept);
    const targets = apps.items.filter((a) => a.driver !== 'process');
    const use = (k) => dialog(t('Use this data for another app', 'Bu verileri başka bir uygulamada kullan'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), label: t('Copy it there', 'Oraya kopyala'), onsubmit: async (v) => { await post(`/kept/${k.appId}/use`, { serverId: k.serverId, to: v.to }); close(); toast(t('Copied. You can start the app now.', 'Kopyalandı. Uygulamayı artık başlatabilirsiniz.')); } },
      h('p', { class: 'muted' }, t('What the app has stored so far is replaced. It has to be stopped, and it needs storage with the same name: {0}. The kept data stays here until you delete it.', 'Uygulamanın şimdiye kadar sakladıkları değiştirilir. Uygulama durdurulmuş olmalı ve aynı adla depolaması bulunmalı: {0}. Buradaki veriler siz silene kadar kalır.', k.parts.join(', '))),
      field('to', t('App', 'Uygulama'), { options: targets.map((a) => [a.id, a.name]) })));
    const drop = async (k) => {
      if (!await confirm(t('Delete this data for good?', 'Bu veriler kalıcı olarak silinsin mi?'), t('This cannot be undone.', 'Bu geri alınamaz.'), t('Delete', 'Sil'), { danger: true })) return;
      await del(`/kept/${k.appId}?server=${encodeURIComponent(k.serverId)}`); toast(t('Deleted', 'Silindi')); keptData();
    };
    fill(kept, card(t('Data of apps that were deleted', 'Silinen uygulamaların verileri'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('Kept because nobody asked for it to be deleted too.', 'Uygulamayla birlikte silinmesi istenmediği için saklandı.')),
      h('div', { class: 'list' }, items.map((k) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, k.app || k.appId), h('div', { class: 'small muted break' }, [k.parts.join(', '), tx(k.server), k.size >= 0 && bytes(k.size), k.at > 0 && t('deleted {0}', 'silindi: {0}', ago(k.at))].filter(Boolean).join(' · '))),
        targets.length > 0 && btn(t('Use it', 'Kullan'), () => use(k), { kind: 's' }), btn(t('Delete', 'Sil'), () => drop(k), { kind: 's danger' })))),
      away.length > 0 && h('p', { class: 'small muted' }, t('These machines did not answer: {0}', 'Şu makineler yanıt vermedi: {0}', away.map(tx).join(', ')))));
  }

  return [
    head(t('Resources', 'Kaynaklar'), `${sys.hostname} · ${sys.platform || sys.os} · ${t('up for', 'açık kalma süresi:')} ${duration(sys.uptimeSeconds * 1000)}`),
    almost, now, h('div', { class: 'between' }, h('h2', null, t('History', 'Geçmiş')), picker), charts,
    h('section', { class: 'card flush' }, h('div', { class: 'between', style: 'margin-bottom:.6rem' }, h('h2', null, t('What each app uses', 'Uygulamaların kullandığı'))), h('div', { class: 'table-wrap' }, h('table', null, h('thead', null, h('tr', null, h('th', null, t('App', 'Uygulama')), h('th', { class: 'end' }, t('Processor', 'İşlemci')), h('th', { class: 'end' }, t('Memory', 'Bellek')), h('th', { class: 'end' }, t('Network', 'Ağ')), h('th', { class: 'end' }, t('Disk', 'Disk')))), h('tbody', null, usage.items.map((u) => h('tr', null, h('td', null, h('a', { href: '#/apps/' + u.appId }, u.name)), h('td', { class: 'end num' }, percent(u.cpuPercent)), h('td', { class: 'end num' }, bytes(u.memoryBytes), u.memoryLimit > 0 && h('span', { class: 'muted' }, ' / ' + bytes(u.memoryLimit))), u.noTraffic ? [0, 1].map(() => h('td', { class: 'end muted', title: t('Only measured for apps in containers', 'Yalnızca konteynerdeki uygulamalar için ölçülür') }, '–')) : [h('td', { class: 'end num nowrap' }, `↓ ${bytes(u.netRx)}/s ↑ ${bytes(u.netTx)}/s`), h('td', { class: 'end num nowrap' }, t('{0}/s read, {1}/s written', '{0}/s okuma, {1}/s yazma', bytes(u.diskRead), bytes(u.diskWrite)))])), h('tr', null, h('td', { class: 'muted' }, t('Gocker itself', "Gocker'ın kendisi")), h('td', { class: 'end num muted' }, percent(sys.gockerCpu)), h('td', { class: 'end num muted' }, bytes(sys.gockerMemory)), h('td', null), h('td', null)))))),
    h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Warn me when', 'Şu durumda uyar')), manage && btn(t('Add', 'Ekle'), () => edit(), { icon: 'plus', kind: 's' })), h('div', { class: 'list' }, alerts.rules.map((r) => h('div', null, h('div', { class: 'grow' }, sentence(r)), standing(r), manage && btn(t('Change', 'Değiştir'), () => edit(r), { kind: 's quiet' }), manage && btn('', async () => { if (!await confirm(t('Delete this warning?', 'Bu uyarı silinsin mi?'), sentence(r), t('Delete', 'Sil'), { danger: true })) return; await del('/alerts/' + r.id); refresh(); }, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))), can('alerts.manage') && h('p', { class: 'small muted', style: 'padding:.2rem 1.25rem 1.1rem' }, h('a', { href: '#/notifications/channels' }, t('Choose where warnings are sent', 'Uyarıların nereye gideceğini seçin')))),
    alerts.history.length > 0 && h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Past warnings', 'Geçmiş uyarılar'))), h('div', { class: 'list' }, alerts.history.slice(0, 10).map((e) => h('div', null, h('span', { class: 'grow' }, metricName(e.metric) + (e.appId ? ' · ' + appName(e.appId) : e.server ? ' · ' + e.server : '')), h('span', { class: 'small muted' }, ago(e.startedAt) + (e.resolvedAt ? ' · ' + duration(e.resolvedAt - e.startedAt) : '')))))),
    kept,
  ];
}
