// Visits of one app: how many, how fast and how often something went wrong. Nothing about who came.
import { get } from '../api.js';
import { t, num, bytes, percent, clock, dateTime } from '../i18n.js';
import { h, fill, card, chart, note, skeleton, empty, toast } from '../ui.js';
import { periods } from './sites.js';

export async function visits(a, signal) {
  const box = h('div', { class: 'stack-l' }, skeleton());
  const ms = (v) => t('{0} ms', '{0} ms', num(v));
  const aside = (r) => r.aside && note('info', t('Visitors go straight to the server {0}. Gocker does not see them there, so they are not counted here.', 'Ziyaretçiler doğrudan {0} sunucusuna gider. Gocker onları orada görmez, bu yüzden burada sayılmazlar.', r.aside));
  async function load(range) {
    const r = await get(`/apps/${a.id}/traffic?range=${range}`, { signal }).catch((e) => { if (e.name !== 'AbortError') toast(e.message, 'bad'); });
    if (!r) return;
    const all = r.total, stat = (label, value, sub) => h('div', { class: 'card stat stack-s' }, h('span', { class: 'label' }, label), h('span', { class: 'value' }, value), h('span', { class: 'small muted num' }, sub));
    if (!all.requests && r.aside) return fill(box, aside(r));
    if (!all.requests) return fill(box, periods(range, load), h('div', { class: 'card' }, empty(t('No visits in this time', 'Bu sürede ziyaret yok'), t('As soon as somebody opens the app, its figures show up here.', 'Biri uygulamayı açar açmaz rakamlar burada görünür.'))));
    const o = { stepSeconds: r.stepSeconds, time: range === '1h' || range === '24h' ? clock : dateTime };
    const points = r.points.slice(0, -1); // the newest piece has only just begun and would look like a collapse
    fill(box, aside(r), periods(range, load),
      h('div', { class: 'grid four' },
        stat(t('Requests', 'İstek'), num(all.requests), t('{0} sent', '{0} gönderildi', bytes(all.bytes))),
        stat(t('Half are answered within', 'Yarısının yanıt süresi'), ms(all.p50), t('95 of 100 within {0}', "100'de 95'i {0} içinde", ms(all.p95))),
        stat(t('Errors of the app', 'Uygulama hataları'), percent(100 * all.failed / all.requests), t('{0} requests', '{0} istek', num(all.failed))),
        stat(t('Refused', 'Geri çevrilen'), percent(100 * all.refused / all.requests), t('for example mistyped addresses', 'örneğin yanlış yazılmış adresler'))),
      h('div', { class: 'grid two' },
        card(t('Requests', 'İstek'), chart(points, [{ label: t('all', 'tümü'), get: (p) => p.requests }, { label: t('errors', 'hatalar'), color: 3, get: (p) => p.failed }], { ...o, min: 5, format: (v) => num(v), label: t('Requests over time', 'Zamana göre istekler') })),
        card(t('Answer time', 'Yanıt süresi'), chart(points, [{ label: t('half', 'yarısı'), get: (p) => p.requests ? p.p50 : null }, { label: t('95 of 100', "100'de 95'i"), color: 2, get: (p) => p.requests ? p.p95 : null }], { ...o, min: 20, format: ms, label: t('Answer time over time', 'Zamana göre yanıt süresi') }))),
      r.paths.length > 0 && h('section', { class: 'card flush' }, h('h2', null, t('Slowest pages of the last hours', 'Son saatlerin en yavaş sayfaları')), h('div', { class: 'table-wrap' }, h('table', null, h('thead', null, h('tr', null, h('th', null, t('Page', 'Sayfa')), h('th', { class: 'end' }, t('Requests', 'İstek')), h('th', { class: 'end' }, t('Errors', 'Hata')), h('th', { class: 'end' }, t('95 of 100', "100'de 95'i")))), h('tbody', null, r.paths.map((p) => h('tr', null, h('td', { class: 'break' }, h('code', null, p.path)), h('td', { class: 'end num' }, num(p.requests)), h('td', { class: 'end num' }, num(p.failed)), h('td', { class: 'end num' }, ms(p.p95)))))))));
  }
  load('24h');
  return box;
}
