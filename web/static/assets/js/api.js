import { t, tx } from './i18n.js';

export class ApiError extends Error {
  constructor(status, e) { super(tx(e.message) || t('Something went wrong.', 'Bir sorun oldu.')); this.status = status; this.code = e.code || ''; this.field = e.field || ''; }
}

let onSignedOut, onTwoFactor, onStale, askPassword;
// main.js says what to do when the session ended, when the panel now asks for two-step sign-in and when live
// updates stop or come back, and how to ask for the password again.
export function configure(o) { ({ onSignedOut, onTwoFactor, onStale, askPassword } = o); }

// ensureConfirmed asks for the password before a plain link that needs it (a download cannot show the question itself).
export const ensureConfirmed = async () => Date.now() < confirmedUntil || askPassword();
let confirmedUntil = 0; // a little shorter than the server's 10 minutes

async function request(method, path, body, opt = {}) {
  let r;
  try {
    r = await fetch('/api/v1' + path, {
      method, signal: opt.signal, credentials: 'same-origin',
      headers: { ...(method === 'GET' ? {} : { 'X-Gocker': '1' }), ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch (e) {
    if (e.name === 'AbortError') throw e;
    throw new ApiError(0, { code: 'offline', message: { en: 'The panel is not answering. Is Gocker still running?', tr: 'Panel yanıt vermiyor. Gocker hâlâ çalışıyor mu?' } });
  }
  const data = await r.json().catch(() => ({}));
  if (r.ok) { if (path === '/auth/confirm') confirmedUntil = Date.now() + 9 * 60000; return data; }
  const err = new ApiError(r.status, data.error || {});
  if (err.code === 'confirm_required' && !opt.retried && await askPassword()) return request(method, path, body, { ...opt, retried: true });
  if (r.status === 401) confirmedUntil = 0;
  if (r.status === 401 && !opt.quiet) onSignedOut();
  if (r.status === 403 && err.code === 'two_factor_required') onTwoFactor();
  throw err;
}

export const get = (path, opt) => request('GET', path, undefined, opt);
export const post = (path, body = {}, opt) => request('POST', path, body, opt);
export const put = (path, body, opt) => request('PUT', path, body, opt);
export const patch = (path, body, opt) => request('PATCH', path, body, opt);
export const del = (path, opt) => request('DELETE', path, undefined, opt);

// live opens a server-sent stream until signal aborts or the server sends "end". Short interruptions are repaired
// by the browser itself. When the server refuses it, "error" is called (without one the page says that it may be
// out of date) and we try again, after pauses that grow to a minute.
export function live(path, handlers, signal) {
  let es = null, over = false, pause = 0, timer;
  const shut = () => { clearTimeout(timer); es?.close(); es = null; };
  // Browsers allow 6 connections per address over all tabs, so a hidden tab gives its own back.
  const open = () => {
    if (es || over || document.hidden || signal?.aborted) return;
    es = new EventSource('/api/v1' + path);
    for (const [name, fn] of Object.entries(handlers)) if (name !== 'open' && name !== 'error') es.addEventListener(name, (e) => fn(JSON.parse(e.data)));
    es.addEventListener('open', () => { pause = 0; if (!handlers.error) onStale(false); handlers.open?.(); });
    es.addEventListener('end', () => { over = true; shut(); });
    es.addEventListener('error', () => { if (es?.readyState === EventSource.CLOSED) refused(); });
  };
  const refused = async () => {
    shut();
    if (handlers.error) handlers.error(); else onStale(true);
    pause = Math.min(60000, pause * 2 || 2000);
    timer = setTimeout(open, pause);
    // A stream does not tell why it was refused. This question does: when the session ended, it leads to the sign-in page.
    const r = await get('/me').catch(() => null);
    if (r?.user.mustEnableTwoFactor) onTwoFactor();
  };
  const close = () => { over = true; shut(); };
  document.addEventListener('visibilitychange', () => (document.hidden ? shut() : open()), { signal });
  signal?.addEventListener('abort', close);
  open();
  return { close };
}
