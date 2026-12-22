// Takes the pictures of the README: installs nothing itself, fills a fresh panel with a few real apps through the
// API and photographs it. Runs on a throw-away machine, see .github/workflows/pictures.yml.
//   PANEL=http://127.0.0.1:7878 SETUP=<token> OUT=pictures node docs/img/shoot.mjs
import { execFileSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { mkdirSync, writeFileSync } from 'node:fs';
import { chromium } from 'playwright';

const { PANEL, SETUP, OUT = 'pictures' } = process.env;
const password = randomBytes(12).toString('base64url') + 'a1';
const sleep = (s) => new Promise((r) => setTimeout(r, s * 1000));
mkdirSync(OUT, { recursive: true });

let cookie = '';
async function api(method, path, body) {
  const r = await fetch(PANEL + '/api/v1' + path, { method, headers: { 'X-Gocker': '1', 'Content-Type': 'application/json', cookie }, body: body && JSON.stringify(body) });
  const set = r.headers.getSetCookie().map((c) => c.split(';')[0]).find((c) => !c.endsWith('='));
  if (set) cookie = set;
  const answer = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(`${method} ${path}: ${r.status} ${JSON.stringify(answer)}`);
  return answer;
}

await api('POST', '/setup', { token: SETUP, name: 'Alex Morgan', email: 'alex@example.com', password, locale: 'en' });

const state = async (id) => (await api('GET', '/apps/' + id)).item;
async function live(id, minutes = 8) {
  for (let i = 0; i < minutes * 20; i++, await sleep(3)) {
    const a = await state(id);
    if (['running', 'failed', 'crashed'].includes(a.state)) { console.log(a.name, a.state, a.url); return a; }
  }
  throw new Error('an app did not come up in time');
}
const ready = (name, templateId, env = []) => api('POST', '/apps', { name, source: 'template', templateId, env }).then((r) => r.item.id);
async function fromCode(name, cloneUrl) {
  const repo = (await api('POST', '/repos', { cloneUrl })).item;
  const look = await api('GET', `/repos/${repo.id}/inspect?branch=${encodeURIComponent(repo.defaultBranch || '')}`);
  const r = await api('POST', '/apps', { name, source: 'git', repoId: repo.id, branch: repo.defaultBranch, buildMethod: 'auto', port: look.port || 0, web: true, autoDeploy: true, memoryMb: 512 });
  return { id: r.item.id, first: r.deployment.id };
}

const browser = await chromium.launch({ channel: 'chrome' });
async function open(options = {}) {
  const context = await browser.newContext({ viewport: { width: 1360, height: 850 }, deviceScaleFactor: 2, reducedMotion: 'reduce', ...options });
  const [name, ...value] = cookie.split('=');
  await context.addCookies([{ name, value: value.join('='), url: PANEL }]);
  return context.newPage();
}
const page = await open();
async function shoot(name, hash, { wait = 2, full = false, on = page, before } = {}) {
  await on.goto(PANEL + '/#' + hash);
  await on.reload();
  await on.waitForSelector('main h1, main h2');
  if (before) await before(on);
  await sleep(wait);
  await on.screenshot({ path: `${OUT}/${name}.png`, fullPage: full });
  console.log('picture', name);
}

// Real things: three public example repositories and four ready-made apps.
const portal = await fromCode('Customer portal', 'https://github.com/heroku/nodejs-getting-started');
await sleep(6);
await shoot('deploy', `/apps/${portal.id}/versions/${portal.first}`, { wait: 5 });
await live(portal.id);
const others = [
  (await fromCode('Booking API', 'https://github.com/heroku/go-getting-started')).id,
  (await fromCode('Company website', 'https://github.com/cloudacademy/static-website-example')).id,
  await ready('Team notes', 'memos'),
  await ready('Uptime', 'uptime-kuma'),
  await ready('Main database', 'postgresql'),
  await ready('Opening soon', 'static', [{ key: 'title', value: 'Opening soon' }, { key: 'text', value: 'Fresh bread from 1 May, every morning from seven.' }]),
];
for (const id of others) await live(id);

// Something to see for the people page, the graphs and the scan.
await api('POST', '/auth/confirm', { password });
const apps = (await api('GET', '/apps')).items, repos = (await api('GET', '/repos')).items;
await api('POST', '/roles', { name: 'Web agency', description: 'Looks after the company website, sees nothing else', caps: [],
  grants: [{ kind: 'app', targetId: apps.find((a) => a.name === 'Company website').id, level: 'manage' }, { kind: 'repo', targetId: repos.find((r) => /static-website/.test(r.fullName || r.cloneUrl)).id, level: 'use' }] });
await api('POST', '/tunnel', { endpoint: '203.0.113.10' }); // an address reserved for examples
await api('POST', '/tunnel/peers', { name: 'Phone', os: 'ios' });
await api('POST', '/tunnel/peers', { name: 'Laptop', os: 'macos' });
await api('POST', '/security/run');
await api('POST', '/backups', { kind: 'panel' });
await api('POST', `/apps/${portal.id}/deploy`, {});
await live(portal.id);
for (let i = 0; i < 40; i++) { // some visitors, so the graphs are not flat
  await Promise.all(apps.filter((a) => a.localUrl).map((a) => fetch(a.localUrl).then((r) => r.text()).catch(() => '')));
  await sleep(6);
}

await shoot('overview', '/');
await shoot('new-app', '/apps/new', { before: (p) => p.getByText('A ready-made app').click() });
await shoot('app', `/apps/${portal.id}`);
await shoot('versions', `/apps/${portal.id}/versions`);
await shoot('code-scan', `/apps/${portal.id}/scan`);
await shoot('resources', '/monitoring');
await shoot('security', '/security', { before: (p) => p.evaluate(() => { // one finding open, with the command that fixes it
  const found = [...document.querySelectorAll('main details')].find((d) => d.querySelector('pre, code') && !d.querySelector('.tag.ok'));
  if (!found) throw new Error('no finding with a command');
  found.open = true;
  found.closest('section').scrollIntoView();
}) });
await shoot('private-access', '/access/devices');
await shoot('roles', '/people/roles', { before: (p) => p.getByRole('button', { name: 'Change' }).last().click() });
await shoot('backups', '/backups');
await shoot('mail', '/notifications');
const dark = await open({ colorScheme: 'dark' });
await dark.addInitScript(() => localStorage.setItem('gocker.theme', 'dark'));
await shoot('overview-dark', '/', { on: dark });
const phone = await open({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
await shoot('phone', '/', { on: phone });
for (const locale of ['de', 'ja', 'tr']) {
  await api('PATCH', '/me', { locale });
  await shoot('overview-' + locale, '/');
}
await api('PATCH', '/me', { locale: 'en' });

// The same panel in a terminal: tmux runs it, and this draws what tmux shows.
await api('POST', '/auth/confirm', { password });
const { token } = await api('POST', '/me/tokens', { name: 'Terminal', readOnly: false, days: 1 });
const tmux = (...args) => execFileSync('tmux', args, { encoding: 'utf8', env: { ...process.env, GOCKER_URL: PANEL, GOCKER_TOKEN: token, COLORTERM: 'truecolor', LANG: 'C.UTF-8' } });
const paper = await browser.newPage({ deviceScaleFactor: 2, viewport: { width: 1400, height: 900 } });
async function terminal(name, screen) {
  await paper.setContent(`<body style="margin:0;background:#fff"><pre id="t" style="display:inline-block;margin:0;padding:18px 22px;border-radius:12px;background:#14181f;color:#e6e8ec;font:15px/1.28 'DejaVu Sans Mono',monospace">${colours(screen)}</pre>`);
  await paper.locator('#t').screenshot({ path: `${OUT}/${name}.png`, omitBackground: true });
  console.log('picture', name);
}
tmux('new-session', '-d', '-s', 'g', '-x', '112', '-y', '30', 'gocker tui');
await sleep(5);
await terminal('terminal', tmux('capture-pane', '-e', '-p', '-t', 'g'));
tmux('send-keys', '-t', 'g', 'Enter');
await sleep(4);
await terminal('terminal-app', tmux('capture-pane', '-e', '-p', '-t', 'g'));
tmux('send-keys', '-t', 'g', 'q');
await browser.close();
writeFileSync(`${OUT}/versions.txt`, execFileSync('gocker', ['version'], { encoding: 'utf8' }));

// colours turns the colour codes of a terminal into HTML.
function colours(text) {
  const base = ['#1d2129', '#e5534b', '#57ab5a', '#c69026', '#539bf5', '#b083f0', '#39c5cf', '#d0d4da', '#768390', '#ff938a', '#8ddb8c', '#eac55f', '#96d0ff', '#dcbdfb', '#76e3ea', '#ffffff'];
  const of = (n) => (n < 16 ? base[n] : n > 231 ? `rgb(${Array(3).fill(8 + (n - 232) * 10)})` : `rgb(${[(n - 16) / 36 | 0, ((n - 16) / 6 | 0) % 6, (n - 16) % 6].map((v) => (v ? 55 + v * 40 : 0))})`);
  let s = {}, out = '';
  for (const part of text.trimEnd().split(/(\x1b\[[\d;:]*m)/)) {
    const code = /^\x1b\[([\d;:]*)m$/.exec(part);
    if (!code) {
      const [fg, bg] = s.swap ? [s.bg || '#14181f', s.fg || '#e6e8ec'] : [s.fg, s.bg];
      const safe = part.replace(/[&<>]/g, (c) => `&#${c.charCodeAt(0)};`);
      out += part && `<span style="${fg ? `color:${fg};` : ''}${bg ? `background:${bg};` : ''}${s.bold ? 'font-weight:700;' : ''}${s.under ? 'text-decoration:underline;' : ''}${s.faint ? 'opacity:.6;' : ''}">${safe}</span>`;
      continue;
    }
    const n = (code[1] || '0').split(/[;:]/).map(Number);
    for (let i = 0; i < n.length; i++) {
      const c = n[i];
      if (c === 0) s = {};
      else if (c === 1) s.bold = true; else if (c === 2) s.faint = true; else if (c === 4) s.under = true; else if (c === 7) s.swap = true;
      else if (c === 22) s.bold = s.faint = false; else if (c === 24) s.under = false; else if (c === 27) s.swap = false;
      else if (c === 39) s.fg = ''; else if (c === 49) s.bg = '';
      else if (c === 38 || c === 48) {
        const colour = n[i + 1] === 5 ? of(n[i + 2]) : `rgb(${n.slice(i + 2, i + 5)})`;
        s[c === 38 ? 'fg' : 'bg'] = colour;
        i += n[i + 1] === 5 ? 2 : 4;
      } else if (c >= 30 && c < 38) s.fg = base[c - 30]; else if (c >= 90 && c < 98) s.fg = base[c - 82];
      else if (c >= 40 && c < 48) s.bg = base[c - 40]; else if (c >= 100 && c < 108) s.bg = base[c - 92];
    }
  }
  return out;
}
