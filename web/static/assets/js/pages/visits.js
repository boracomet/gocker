// Visits of one app: how many, how fast and how often something went wrong. Nothing about who came.
import { get } from '../api.js';
import { t, num, bytes, percent, clock, dateTime } from '../i18n.js';
import { h, fill, card, chart, note, skeleton, empty, toast } from '../ui.js';
import { periods } from './sites.js';

export async function visits(a, signal) {
  const box = h('div', { class: 'stack-l' }, skeleton());
  const ms = (v) => t('{0} ms', '{0} ms', num(v));
  // A server with visitors of its own counts them there and tells the panel.
  const late = (r) => Date.now() - r.asOf > 3 * 60e3;
  const aside = (r) => r.aside && note(late(r) ? 'warn' : 'info', !r.asOf ? t('Visitors go straight to the server {0}. It has not sent any figures yet. This can take some minutes; if it stays like this, look at the page Servers.', 'Ziyaretçiler doğrudan {0} sunucusuna gider. Sunucu henüz rakam göndermedi. Bu birkaç dakika sürebilir; böyle kalırsa Sunucular sayfasına bakın.', r.aside)
    : late(r) ? t('Visitors go straight to the server {0}. Its last figures are from {1}. When it can be reached again, it sends what it counted meanwhile.', 'Ziyaretçiler doğrudan {0} sunucusuna gider. Son rakamlar {1} tarihli. Sunucuya yeniden ulaşılınca bu arada saydıklarını gönderir.', r.aside, dateTime(r.asOf))
      : t('Visitors go straight to the server {0}, which counts them itself. The figures are complete up to {1}; new ones arrive about every minute, and sooner when somebody visits.', 'Ziyaretçiler doğrudan {0} sunucusuna gider, onları sunucu kendisi sayar. Rakamlar {1} anına kadar tamdır; yenileri yaklaşık dakikada bir, ziyaret olunca daha erken gelir.', r.aside, clock(r.asOf)));
  const holes = (r) => r.missingSeconds >= 60 && h('p', { class: 'small muted' }, t('For {0} minutes of this time nobody counted. The curves have a gap there, and the sums leave it out.', 'Bu sürenin {0} dakikasında kimse saymadı. Eğrilerde orası boştur, toplamlara da girmez.', num(Math.round(r.missingSeconds / 60))));
  async function load(range) {
    const r = await get(`/apps/${a.id}/traffic?range=${range}`, { signal }).catch((e) => { if (e.name !== 'AbortError') toast(e.message, 'bad'); });
    if (!r) return;
    const all = r.total, stat = (label, value, sub) => h('div', { class: 'card stat stack-s' }, h('span', { class: 'label' }, label), h('span', { class: 'value' }, value), h('span', { class: 'small muted num' }, sub));
    if (!all.requests) return fill(box, aside(r), periods(range, load), holes(r), h('div', { class: 'card' }, empty(r.missingSeconds >= 60 ? t('No visits were counted in this time', 'Bu sürede sayılan ziyaret yok') : t('No visits in this time', 'Bu sürede ziyaret yok'), t('As soon as somebody opens the app, its figures show up here.', 'Biri uygulamayı açar açmaz rakamlar burada görünür.'))));
    const o = { stepSeconds: r.stepSeconds, none: (p) => p.missing ? t('not measured', 'ölçülmedi') : t('no visits', 'ziyaret yok'), time: range === '1h' || range === '24h' ? clock : dateTime };
    const points = r.points.slice(0, -1); // the newest piece has only just begun and would look like a collapse
    fill(box, aside(r), periods(range, load), holes(r),
      h('div', { class: 'grid four' },
        stat(t('Requests', 'İstek'), num(all.requests), t('{0} sent', '{0} gönderildi', bytes(all.bytes))),
        stat(t('Half are answered within', 'Yarısının yanıt süresi'), ms(all.p50), t('95 of 100 within {0}', "100'de 95'i {0} içinde", ms(all.p95))),
        stat(t('Errors of the app', 'Uygulama hataları'), percent(100 * all.failed / all.requests), t('{0} requests', '{0} istek', num(all.failed))),
        stat(t('Refused', 'Geri çevrilen'), percent(100 * all.refused / all.requests), t('for example mistyped addresses', 'örneğin yanlış yazılmış adresler'))),
      h('div', { class: 'grid two' },
        card(t('Requests', 'İstek'), chart(points, [{ label: t('all', 'tümü'), get: (p) => p.missing ? null : p.requests }, { label: t('errors', 'hatalar'), color: 3, get: (p) => p.missing ? null : p.failed }], { ...o, min: 5, format: (v) => num(v), label: t('Requests over time', 'Zamana göre istekler') })),
        card(t('Answer time', 'Yanıt süresi'), chart(points, [{ label: t('half', 'yarısı'), get: (p) => p.requests && !p.missing ? p.p50 : null }, { label: t('95 of 100', "100'de 95'i"), color: 2, get: (p) => p.requests && !p.missing ? p.p95 : null }], { ...o, min: 20, format: ms, label: t('Answer time over time', 'Zamana göre yanıt süresi') }))),
      r.paths.length > 0 && h('section', { class: 'card flush' }, h('h2', null, t('Slowest pages of the last hours', 'Son saatlerin en yavaş sayfaları')), h('div', { class: 'table-wrap' }, h('table', null, h('thead', null, h('tr', null, h('th', null, t('Page', 'Sayfa')), h('th', { class: 'end' }, t('Requests', 'İstek')), h('th', { class: 'end' }, t('Errors', 'Hata')), h('th', { class: 'end' }, t('95 of 100', "100'de 95'i")))), h('tbody', null, r.paths.map((p) => h('tr', null, h('td', { class: 'break' }, h('code', null, p.path)), h('td', { class: 'end num' }, num(p.requests)), h('td', { class: 'end num' }, num(p.failed)), h('td', { class: 'end num' }, ms(p.p95)))))))));
  }
  load('24h');
  return box;
}
