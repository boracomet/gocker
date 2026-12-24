import { get, post, put, del } from '../api.js';
import { t, bytes, dateTime } from '../i18n.js';
import { h, fill, btn, card, note, form, field, choices, dialog, confirm, status, toast } from '../ui.js';

// What a field for a date and a time wants, by the clock of this device.
const local = (ms) => new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 19);
const second = 1000, first = (s) => Math.ceil(s.from / second) * second, last = (s) => Math.floor(s.until / second) * second;
const spanText = (s) => t('{0} to {1}', '{0} ile {1} arası', dateTime(s.from), dateTime(s.until));

const days = (a, done) => dialog(a.on ? t('How far back', 'Ne kadar geriye') : t('Keep every moment of {0}', '{0} için her anı sakla', a.name), (close) => form({ label: a.on ? t('Save', 'Kaydet') : t('Turn on', 'Aç'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
  await put('/backups/moments/' + a.id, { days: Number(v.days) });
  close(); toast(a.on ? t('Saved', 'Kaydedildi') : t('On. The first full copy is being made.', 'Açıldı. İlk tam kopya alınıyor.')); done();
} }, !a.on && h('p', { class: 'muted' }, t('Gocker makes a full copy now and stores every change from then on, about once a minute. The database goes on working and is not restarted.', 'Gocker şimdi tam bir kopya alır, sonra her değişikliği yaklaşık dakikada bir saklar. Veritabanı çalışmaya devam eder, yeniden başlatılmaz.')),
field('days', t('You can go back', 'Geri dönebileceğiniz süre'), { value: a.days, options: [...new Set([1, 3, 7, 14, 30, a.days])].sort((x, y) => x - y).map((n) => [n, n === 1 ? t('1 day', '1 gün') : t('{0} days', '{0} gün', n)]), help: t('It needs room on this machine for one or two copies of the database and for everything that is written in this time.', 'Bu makinede veritabanının bir iki kopyası ve bu sürede yazılan her şey kadar yer ister.') })));

const goBack = (a, done) => dialog(t('Take {0} back in time', '{0} geri dönsün', a.name), (close) => {
  const newest = a.spans[a.spans.length - 1];
  return form({ label: t('Start', 'Başlat'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
    const at = new Date(v.at).getTime();
    if (!at) throw Object.assign(new Error(t('Please choose a day and a time.', 'Lütfen bir gün ve saat seçin.')), { field: 'at' });
    await post('/backups/moments/' + a.id, { at, back: v.what === 'back' });
    close(); toast(t('Started. You see in the list below how it goes.', 'Başladı. Nasıl gittiğini aşağıdaki listede görürsünüz.')); done();
  } },
  field('at', t('To which moment', 'Hangi ana'), { type: 'datetime-local', step: 1, min: local(first(a.spans[0])), max: local(last(newest)), value: local(last(newest)), help: a.spans.map((s) => h('span', { style: 'display:block' }, spanText(s))) }),
  choices('what', t('What to do', 'Ne yapılsın'), [
    { value: 'back', title: t('Put it back now', 'Şimdi geri yükle'), text: t('The data of that moment replaces what is there. We save that first.', 'O anın verileri şimdikilerin yerine geçer. Önce şimdikileri yedekleriz.') },
    { value: 'copy', title: t('Only make a backup of it', 'Yalnızca yedeğini al'), text: t('Nothing changes. You can try, download or restore it from the list.', 'Hiçbir şey değişmez. Listeden deneyebilir, indirebilir ya da geri yükleyebilirsiniz.') },
  ], 'back'),
  h('p', { class: 'small muted' }, t('The moment is set up in a copy first, away from the database in use. With a lot of data that takes a while.', 'O an önce, kullanılan veritabanından uzakta bir kopyada kurulur. Veri çoksa bu biraz sürer.')));
});

export async function momentsCard({ signal, reload }) {
  const list = h('div', { class: 'list' });
  let timer;
  const off = async (a) => {
    if (!(await confirm(t('Forget the moments of {0}?', '{0} için saklanan anlar silinsin mi?', a.name), t('You can no longer go back to them. Backups you made stay.', 'Artık o anlara dönemezsiniz. Aldığınız yedekler kalır.'), t('Turn off', 'Kapat'), { danger: true }))) return;
    await del('/backups/moments/' + a.id); draw();
  };
  const row = (a) => {
    const ready = a.spans.length > 0;
    const about = !a.on ? [t('Off', 'Kapalı')] : [...a.spans.map(spanText), !ready && !a.problem && t('The first full copy is being made.', 'İlk tam kopya alınıyor.'), a.size > 0 && t('{0} on this machine', 'Bu makinede {0}', bytes(a.size))];
    return h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, a.name), about.filter(Boolean).map((line) => h('div', { class: 'small muted break' }, line)), a.on && a.problem && h('div', { class: 'small break', style: 'color:var(--bad)' }, a.problem)),
      a.on && status(...(a.problem ? ['bad', t('Needs attention', 'İlgi bekliyor')] : ready ? ['ok', t('On', 'Açık')] : ['busy', t('Preparing', 'Hazırlanıyor')])),
      ready && btn(t('Go back…', 'Geri dön…'), () => goBack(a, reload), { kind: 's' }),
      btn(a.on ? t('Days', 'Süre') : t('Turn on', 'Aç'), () => days(a, draw), { kind: 's' }),
      a.on && btn(t('Turn off', 'Kapat'), () => off(a), { kind: 's quiet' }));
  };
  async function draw() {
    clearTimeout(timer);
    const r = document.hidden ? null : await get('/backups/moments', { signal }).catch(() => null);
    if (signal.aborted) return 0;
    if (r) fill(list, r.items.map(row));
    timer = setTimeout(draw, r && !r.items.some((a) => a.on && !a.spans.length) ? 60000 : 5000);
    return r ? r.items.length : 0;
  }
  signal.addEventListener('abort', () => clearTimeout(timer));
  const n = await draw();
  if (!n) { clearTimeout(timer); return null; }
  return card(t('Back to any moment', 'İstenen ana dönüş'), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('Somebody deleted the wrong rows at 14:33? Take a PostgreSQL database back to 14:32, not to last night.', 'Biri 14.33’te yanlış satırları mı sildi? PostgreSQL veritabanınız dün geceye değil, 14.32’ye dönsün.')), list,
    note('info', t('These moments are on this machine only. The daily backups are what helps when its disk breaks.', 'Bu anlar yalnızca bu makinede durur. Disk bozulursa işe yarayacak olan günlük yedeklerdir.'))));
}
