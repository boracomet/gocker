// The scheduled tasks of an app: commands that run inside its container at chosen times.
import { get, post, put, del } from '../api.js';
import { t, tx, ago, dateTime, duration } from '../i18n.js';
import { h, fill, btn, card, note, empty, form, field, check, confirm, dialog, status, toast } from '../ui.js';

const ended = (r) => status(...({
  ok: ['ok', t('Worked', 'Tamamlandı')], failed: ['bad', t('Failed', 'Başarısız')], timeout: ['bad', t('Took too long', 'Çok uzun sürdü')], running: ['busy', t('Running', 'Çalışıyor')],
  stopped: ['', t('Stopped', 'Durduruldu')], skipped: ['', t('Left out', 'Atlandı')], interrupted: ['warn', t('Interrupted', 'Yarıda kaldı')],
}[r.status] || ['', r.status]));

const two = (n) => String(n).padStart(2, '0');
// 4 January 2026 was a Sunday.
const weekday = (n) => new Intl.DateTimeFormat(document.documentElement.lang, { weekday: 'long' }).format(new Date(2026, 0, 4 + n));

// The usual schedules get plain words; any other is shown as it is.
function words(line) {
  const [min, hour, day, month, wd] = line.split(' '), at = () => two(hour) + ':' + two(min), number = (s) => /^\d+$/.test(s);
  if (month === '*' && day === '*') {
    const every = /^\*\/(\d+)$/.exec(min);
    if (every && hour === '*' && wd === '*') return t('Every {0} minutes', '{0} dakikada bir', every[1]);
    if (min === '*' && hour === '*' && wd === '*') return t('Every minute', 'Her dakika');
    if (number(min) && hour === '*' && wd === '*') return t('Every hour at minute {0}', 'Her saat, {0}. dakikada', min);
    if (number(min) && number(hour) && wd === '*') return t('Every day at {0}', 'Her gün {0}', at());
    if (number(min) && number(hour) && number(wd)) return t('{0} at {1}', '{0} {1}', weekday(wd % 7), at());
  }
  return line;
}

export async function tasks(a, id, signal, refresh) {
  const path = `/apps/${a.id}/tasks`, base = `#/apps/${a.id}/tasks`, multi = a.driver === 'compose', where = (x) => multi && ' · ' + (x.service || a.compose.service);
  // Something that runs is looked at again soon.
  const again = (soon) => { const timer = setTimeout(() => { if (!document.hidden && !document.querySelector('dialog[open]')) refresh(); else again(soon); }, soon ? 2000 : 30000); signal.addEventListener('abort', () => clearTimeout(timer), { once: true }); };
  const start = (x) => async () => { await post(`${path}/${x.id}/run`); toast(t('Started', 'Başlatıldı')); refresh(); };
  return id ? one() : list();

  async function edit(x, zone) {
    const { items: found } = multi ? await get(`/apps/${a.id}/services`, { signal }).catch(() => ({ items: [] })) : { items: [] };
    const now = x?.service || a.compose?.service || '', names = [...new Set([...found.map((p) => p.service), now])].filter(Boolean);
    return dialog(x ? t('Change task', 'Görevi değiştir') : t('New task', 'Yeni görev'), (close) => {
      const [min, hour, , , wd] = (x?.schedule || '0 3 * * *').split(' '), known = !x || words(x.schedule) !== x.schedule;
      const kind = !x ? 'day' : !known ? 'own' : hour === '*' ? (min.startsWith('*') ? 'minutes' : 'hour') : wd === '*' ? 'day' : 'week';
      const clock = /^\d+$/.test(hour) && /^\d+$/.test(min) ? two(hour) + ':' + two(min) : '03:00';
      const parts = {
        minutes: field('minutes', t('Minutes in between', 'Kaç dakikada bir'), { value: min.startsWith('*/') ? min.slice(2) : min === '*' ? '1' : '5', options: [1, 2, 5, 10, 15, 20, 30].concat(min.startsWith('*/') && ![2, 5, 10, 15, 20, 30].includes(Number(min.slice(2))) ? [Number(min.slice(2))] : []).map((n) => [String(n), String(n)]) }),
        week: field('weekday', t('Day', 'Gün'), { value: /^\d$/.test(wd) ? String(wd % 7) : '1', options: [1, 2, 3, 4, 5, 6, 0].map((n) => [String(n), weekday(n)]) }),
        time: field('time', t('Time', 'Saat'), { type: 'time', value: clock, help: zone && t('On the clock of the server, where it is now {0}.', 'Sunucunun saatine göre; orada şu an {0}.', zone) }),
        own: field('schedule', t('Schedule', 'Zamanlama'), { mono: true, value: x?.schedule || '0 3 * * *', help: t('As in cron: minute, hour, day, month, day of the week. 0 9 * * 1-5 is every working day at 9:00.', 'cron biçiminde: dakika, saat, gün, ay, haftanın günü. 0 9 * * 1-5, hafta içi her gün 9:00 demektir.') }),
      };
      const show = (k) => { parts.minutes.hidden = k !== 'minutes'; parts.week.hidden = k !== 'week'; parts.time.hidden = k !== 'day' && k !== 'week'; parts.own.hidden = k !== 'own'; };
      show(kind);
      return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
        const [hh, mm] = (v.time || '03:00').split(':').map(Number);
        const schedule = { minutes: v.minutes === '1' ? '* * * * *' : `*/${v.minutes} * * * *`, hour: `${kind === 'hour' ? min : 0} * * * *`, day: `${mm} ${hh} * * *`, week: `${mm} ${hh} * * ${v.weekday}`, own: v.schedule }[v.kind];
        const b = { name: v.name, command: v.command, service: v.service, schedule, timeout: v.timeout * 60, enabled: v.enabled };
        await (x ? put(`${path}/${x.id}`, b) : post(path, b));
        close(); refresh();
      } },
      field('command', t('Command', 'Komut'), { mono: true, rows: 3, required: true, value: x?.command, placeholder: 'npm run cleanup', help: t('It runs inside the container of this app, with the same variables.', 'Bu uygulamanın konteynerinin içinde, aynı değişkenlerle çalışır.') }),
      multi && field('service', t('Service', 'Servis'), names.length ? { value: now || names[0], options: names.map((n) => [n, n]), help: t('The command runs in this one.', 'Komut bunun içinde çalışır.') } : { mono: true, required: true, help: t('The command runs in this one.', 'Komut bunun içinde çalışır.') }),
      field('name', t('Name', 'Ad'), { value: x?.name, maxlength: 60, placeholder: t('Optional', 'İsteğe bağlı') }),
      field('kind', t('When', 'Ne zaman'), { value: kind, onchange: (e) => show(e.target.value), options: [['minutes', t('Every few minutes', 'Birkaç dakikada bir')], ['hour', t('Every hour', 'Her saat')], ['day', t('Every day', 'Her gün')], ['week', t('Every week', 'Her hafta')], ['own', t('Own schedule (cron)', 'Kendi zamanlamam (cron)')]] }),
      parts.minutes, parts.week, parts.time, parts.own,
      field('timeout', t('End it after (minutes)', 'Şu kadar dakika sonra sonlandır'), { type: 'number', min: 1, max: 1440, value: Math.max(1, Math.round((x?.timeout || 3600) / 60)) }),
      check('enabled', t('On', 'Açık'), x?.enabled ?? true));
    });
  }

  async function list() {
    const { items, possible, time } = await get(path, { signal });
    if (!possible) return note('info', t('Scheduled tasks are only there for apps in a container.', 'Zamanlanmış görevler yalnızca konteynerdeki uygulamalar içindir.'));
    again(items.some((x) => x.last?.status === 'running'));
    const add = btn(t('New task', 'Yeni görev'), () => edit(null, time), { kind: 'primary', icon: 'plus' });
    if (!items.length) return h('div', { class: 'card' }, empty(t('No tasks yet', 'Henüz görev yok'), t('Let a command run by itself, for example every night: clean up, send reports, fetch new data. You are told when it fails.', 'Bir komut kendiliğinden çalışsın, örneğin her gece: temizlik yapsın, rapor göndersin, yeni veri çeksin. Başarısız olursa size haber verilir.'), add));
    return h('div', { class: 'stack' }, h('div', { class: 'between' }, h('p', { class: 'muted' }, t('Commands that run inside this app at the times you choose.', 'Seçtiğiniz zamanlarda bu uygulamanın içinde çalışan komutlar.')), add),
      h('div', { class: 'card flush' }, h('div', { class: 'list' }, items.map((x) => h('a', { href: `${base}/${x.id}` }, h('div', { class: 'grow' }, h('strong', { class: 'break' }, x.name), h('div', { class: 'small muted' }, words(x.schedule), where(x), x.last && ' · ' + ago(x.last.startedAt))), x.last && ended(x.last), !x.enabled && status('', t('Off', 'Kapalı')))))));
  }

  async function one() {
    const { item: x, runs } = await get(`${path}/${id}/runs`, { signal }), running = runs[0]?.status === 'running';
    again(running);
    const { time } = await get(path, { signal });
    const remove = async () => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', x.name), t('Its history is deleted too.', 'Geçmişi de silinir.'), t('Delete', 'Sil'), { danger: true })) { await del(`${path}/${x.id}`); location.hash = base; } };
    const stop = async () => { await post(`${path}/${x.id}/stop`); refresh(); };
    const row = (r) => {
      const box = h('div'), d = h('details', { ontoggle: async () => {
        if (!d.open || box.childElementCount) return;
        try { const { output } = await get(`${path}/${x.id}/runs/${r.id}`, { signal }); fill(box, output ? h('pre', { class: 'log', style: 'min-height:0', tabindex: '0', 'aria-label': t('Output', 'Çıktı') }, output) : h('p', { class: 'small muted' }, t('It printed nothing.', 'Hiçbir şey yazmadı.'))); } catch (e) { if (e.name !== 'AbortError') fill(box, note('bad', e.message)); }
      } }, h('summary', null, dateTime(r.startedAt), h('span', { class: 'small muted' }, r.endedAt > r.startedAt && ' · ' + duration(r.endedAt - r.startedAt), r.byHand && ' · ' + t('by hand', 'elle'))), tx(r.problem) && h('p', { class: 'small', style: 'margin:.5rem 0' }, tx(r.problem)), box);
      return h('div', null, h('div', { class: 'grow', style: 'min-width:0' }, r.status === 'running' ? h('span', null, dateTime(r.startedAt)) : d), ended(r));
    };
    return h('div', { class: 'stack' },
      h('section', { class: 'card stack-s' }, h('div', { class: 'between' }, h('h2', { class: 'break' }, x.name), h('div', { class: 'row' }, running ? btn(t('Stop', 'Durdur'), stop, { kind: 's' }) : btn(t('Run now', 'Şimdi çalıştır'), start(x), { kind: 's primary' }), btn(t('Change', 'Değiştir'), () => edit(x, time), { kind: 's' }), btn('', remove, { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') }))),
        h('pre', { class: 'log', style: 'min-height:0', tabindex: '0', 'aria-label': t('Command', 'Komut') }, x.command),
        h('p', { class: 'small muted' }, words(x.schedule), where(x), ' · ', x.nextAt ? t('next time {0}', 'sıradaki: {0}', dateTime(x.nextAt)) : t('switched off', 'kapalı'))),
      card(t('History', 'Geçmiş'), runs.length ? h('div', { class: 'list' }, runs.map(row)) : h('p', { class: 'muted' }, t('It has not run yet.', 'Henüz çalışmadı.'))));
  }
}
