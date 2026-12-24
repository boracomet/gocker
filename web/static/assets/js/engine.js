// When nothing runs containers here: buttons that open Docker or OrbStack, or install one of them.
import { get, post, del } from './api.js';
import { t, tx, bytes } from './i18n.js';
import { h, fill, btn, confirm, note, status } from './ui.js';
import { can } from './main.js';

// engineBox shows what helps and looks again by itself, for as long as it is on the page. ready is called as soon as
// containers work.
export function engineBox(docker, signal, ready) {
  const box = h('div', { class: 'stack-s', style: 'margin:.35rem 0' });
  const advice = () => [h('p', null, tx(docker?.fix)), docker?.helpUrl && h('p', null, h('a', { href: docker.helpUrl, target: '_blank', rel: 'noopener' }, t('How to install it', 'Nasıl kurulur')))];
  fill(box, advice());
  if (!can('*')) return box;
  let timer, last;
  const look = (ms) => { clearTimeout(timer); timer = setTimeout(load, ms); };
  signal.addEventListener('abort', () => clearTimeout(timer));
  async function load() {
    try { draw(await get('/engine', { signal })); } catch (e) { if (e.name !== 'AbortError') look(5000); }
    if (last && !box.isConnected) clearTimeout(timer); // the person went on to something else
  }

  const open = async (x) => draw(await post('/engine/open', { id: x.id }));
  const install = async (x) => {
    const text = [tx(x.about), tx(x.terms) && h('span', { style: 'display:block;margin-top:.6rem' }, tx(x.terms), ' ', h('a', { href: x.termsUrl, target: '_blank', rel: 'noopener' }, t('The exact terms', 'Tam şartlar')))];
    if (await confirm(t('Install {0}?', '{0} kurulsun mu?', x.name), text, t('Download and install', 'İndir ve kur'))) draw(await post('/engine/install', { id: x.id }));
  };

  function draw(v) {
    if (v.available) { clearTimeout(timer); return ready(); }
    const now = JSON.stringify(v), j = v.job;
    look(j?.running ? 1000 : 4000);
    if (now === last) return;
    last = now;
    if (j?.running) return fill(box,
      h('p', { role: 'status' }, status('busy', tx(j.step))),
      j.total > 0 && h('div', { class: 'row' }, h('progress', { max: j.total, value: j.done, 'aria-label': tx(j.step), style: 'flex:1;min-width:8rem;max-width:20rem' }), h('span', { class: 'small muted' }, t('{0} of {1}', '{0} / {1}', bytes(j.done), bytes(j.total)))),
      h('div', null, btn(t('Stop', 'Durdur'), () => del('/engine/job').then(load), { kind: 's' })));
    fill(box,
      tx(j?.problem) && note('bad', h('p', null, tx(j.problem)), j.output && h('details', null, h('summary', null, t('What the tools said', 'Araçların söylediği')), h('pre', { class: 'small', style: 'white-space:pre-wrap' }, j.output))),
      v.choices.length === 0 ? advice() : h('div', { class: 'row' }, v.choices.map((x, i) => x.installed
        ? btn(t('Open {0}', '{0} uygulamasını aç', x.name), () => open(x), { kind: i ? 's' : 's primary' })
        : btn(t('Install {0}', '{0} kur', x.name), () => install(x), { kind: i ? 's' : 's primary' }))));
  }
  look(0);
  return box;
}
