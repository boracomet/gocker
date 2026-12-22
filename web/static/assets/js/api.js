import { t, tx } from './i18n.js';

export class ApiError extends Error {
  constructor(status, e) { super(tx(e.message) || t('Something went wrong.', 'Bir sorun oldu.')); this.status = status; this.code = e.code || ''; this.field = e.field || ''; }
}

let onSignedOut = () => {};
let askPassword = async () => false;
// main.js says what to do when the session ended and how to ask for the password again.
export function configure(o) { onSignedOut = o.onSignedOut; askPassword = o.askPassword; }

// ensureConfirmed asks for the password before a plain link that needs it (a download cannot show the question itself).
export const ensureConfirmed = () => askPassword();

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
  if (r.ok) return data;
  const err = new ApiError(r.status, data.error || {});
  if (err.code === 'confirm_required' && !opt.retried && await askPassword()) return request(method, path, body, { ...opt, retried: true });
  if (r.status === 401 && !opt.quiet) onSignedOut();
  throw err;
}

export const get = (path, opt) => request('GET', path, undefined, opt);
export const post = (path, body = {}, opt) => request('POST', path, body, opt);
export const put = (path, body, opt) => request('PUT', path, body, opt);
export const patch = (path, body, opt) => request('PATCH', path, body, opt);
export const del = (path, opt) => request('DELETE', path, undefined, opt);

// live opens a server-sent stream and closes it when signal aborts or the server sends "end".
export function live(path, handlers, signal) {
  const es = new EventSource('/api/v1' + path);
  for (const [name, fn] of Object.entries(handlers)) if (name !== 'open') es.addEventListener(name, (e) => fn(JSON.parse(e.data)));
  if (handlers.open) es.addEventListener('open', handlers.open);
  es.addEventListener('end', () => es.close());
  signal?.addEventListener('abort', () => es.close());
  return es;
}
