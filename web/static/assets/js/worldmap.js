// The world with the countries that are closed: they are red, crossed out, and carry their name.
import { t } from './i18n.js';
import { h } from './ui.js';

const svg = (tag, props, ...inside) => { const e = document.createElementNS('http://www.w3.org/2000/svg', tag); for (const [k, v] of Object.entries(props || {})) e.setAttribute(k, v); e.append(...inside); return e; };
const WIDE = 10100, TOP = 250, HIGH = 6310; // the part of the drawing that has land in it
const BIG = 480; // countries of this size carry their name in any case

let outlines;
const load = () => (outlines ??= import('../vendor/world/world.js').then((m) => m.WORLD, (e) => { outlines = null; throw e; }));
let pen;
const wide = (text) => { pen ??= document.createElement('canvas').getContext('2d'); pen.font = '600 11px system-ui, sans-serif'; return pen.measureText(text).width; };

// worldMap makes the map. name says how a country is called, pick is called with the code of one that was
// clicked, can tells which ones that helps with.
// show(closed, few) draws it: closed tells for a code whether it is closed, few that most countries are open.
export function worldMap({ name, can, pick }) {
  const land = svg('g'), marks = svg('g', { class: 'marks' }), art = svg('svg', { viewBox: `0 ${TOP} ${WIDE} ${HIGH}`, role: 'img', 'aria-label': t('Map of the closed countries', 'Kapalı ülkelerin haritası') }, land, marks);
  const box = h('figure', { class: 'world', hidden: true }, art, h('figcaption', { class: 'row small muted' }, h('span', { class: 'key closed' }, t('Closed countries', 'Kapalı ülkeler')), h('span', { class: 'key' }, t('Open countries', 'Açık ülkeler')), h('span', null, t('Click a country to change it.', 'Değiştirmek için ülkeye tıklayın.'))));
  let world, shapes, closed, few, width = 0;
  land.addEventListener('click', (e) => e.target.dataset.code && pick(e.target.dataset.code));
  new ResizeObserver(([e]) => { if (Math.abs(e.contentRect.width - width) > 1) { width = e.contentRect.width; draw(); } }).observe(art);

  function draw() {
    if (!world || !width) return;
    const px = WIDE / width, taken = [], crosses = [], names = []; // px is how much of the drawing one pixel shows
    const free = (b, own) => b[0] >= 0 && b[2] <= WIDE && b[1] >= TOP && b[3] <= TOP + HIGH && !taken.some((o) => o !== own && b[0] < o[2] && b[2] > o[0] && b[1] < o[3] && b[3] > o[1]);
    const lands = Object.entries(world).sort((a, b) => b[1][2] - a[1][2]).map(([code, [x, y, size]]) => ({ code, x, y, size, shut: closed(code) }));
    for (const c of lands) {
      shapes[c.code].classList.toggle('closed', c.shut);
      if (!c.shut || !few && c.size < 40) continue; // a cross on every island would hide the sea
      const r = Math.min(Math.max(c.size * .13, (few ? 4 : 2) * px), 9 * px);
      c.cross = [c.x - r, c.y - r, c.x + r, c.y + r];
      crosses.push(`M${c.x - r} ${c.y - r}L${c.x + r} ${c.y + r}M${c.x + r} ${c.y - r}L${c.x - r} ${c.y + r}`);
      if (few || c.size >= BIG) taken.push(c.cross);
    }
    // First the names that matter: of the few that are closed, or of the few that are open.
    for (const c of [...lands.filter((c) => c.shut === few), ...lands.filter((c) => c.shut !== few && c.size >= BIG)]) {
      const text = name(c.code), w = wide(text) * px / 2 + 2 * px, tall = 13 * px, r = c.cross ? c.cross[3] - c.y : 0;
      const spots = c.cross ? [[0, r + tall / 2], [0, -r - tall / 2], [r + w, 0], [-r - w, 0]] : [[0, 0], [0, tall], [0, -tall]];
      const at = spots.map(([dx, dy]) => [c.x + dx, c.y + dy]).find(([x, y]) => free([x - w, y - tall / 2, x + w, y + tall / 2], c.cross));
      if (!at) continue; // the list below the map has it
      taken.push([at[0] - w, at[1] - tall / 2, at[0] + w, at[1] + tall / 2]);
      names.push(svg('text', { x: at[0], y: at[1], class: c.shut ? 'closed' : '' }, text));
    }
    marks.style.fontSize = 11 * px + 'px';
    marks.replaceChildren(svg('path', { d: crosses.join('') || 'M0 0' }), ...names);
  }

  return {
    box,
    async show(isClosed, most) {
      closed = isClosed; few = most;
      try { world = await load(); } catch { return; } // the list does without the map
      if (!shapes) {
        shapes = Object.fromEntries(Object.entries(world).map(([code, c]) => [code, svg('path', { d: c[3], 'data-code': code, class: can(code) ? 'can' : '' }, svg('title', null, name(code)))]));
        land.replaceChildren(...Object.values(shapes));
        box.hidden = false;
      }
      draw();
    },
  };
}
