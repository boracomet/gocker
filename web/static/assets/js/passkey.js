// Fingerprint, face or security key (WebAuthn). The server sends and gets binary parts as base64url text.
import { t } from './i18n.js';

const text = (buffer) => btoa(String.fromCharCode(...new Uint8Array(buffer))).replaceAll('+', '-').replaceAll('/', '_').replaceAll('=', '');
const bytes = (s) => Uint8Array.from(atob(s.replaceAll('-', '+').replaceAll('_', '/')), (c) => c.charCodeAt(0));
const keys = (ids) => ids.map((id) => ({ type: 'public-key', id: bytes(id) }));

// Browsers do not allow it on an address made of numbers, not even on this machine.
const numbers = () => /^(\[.*\]|[\d.]+)$/.test(location.hostname);
export const possible = () => !!window.PublicKeyCredential && window.isSecureContext && !numbers();

// elsewhere is the same page under a name that allows it, or "" when there is none.
export const elsewhere = () => (location.hostname === '127.0.0.1' || location.hostname === '[::1]' ? location.href.replace(location.host, 'localhost' + (location.port && ':' + location.port)) : '');

function explain(e) {
  if (e.name === 'NotAllowedError') return new Error(t('Nothing was confirmed. Please try again.', 'Onay alınamadı. Lütfen yeniden deneyin.'));
  if (e.name === 'InvalidStateError') return new Error(t('This device is already added.', 'Bu cihaz zaten ekli.'));
  if (e.name === 'AbortError') return e;
  return new Error(t('Your browser could not do this: {0}', 'Tarayıcınız bunu yapamadı: {0}', e.message));
}

// create makes a key on this device. o is the answer of POST /me/passkeys/start.
export async function create(o) {
  const c = await navigator.credentials.create({ publicKey: {
    challenge: bytes(o.challenge), rp: { id: o.host, name: 'Gocker' },
    user: { id: new TextEncoder().encode(o.user.id), name: o.user.name, displayName: o.user.displayName },
    pubKeyCredParams: [-7, -257].map((alg) => ({ type: 'public-key', alg })), excludeCredentials: keys(o.ids),
    authenticatorSelection: { residentKey: 'preferred', userVerification: 'required' }, hints: ['client-device'], attestation: 'none', timeout: 120000,
  } }).catch((e) => { throw explain(e); });
  const publicKey = c.response.getPublicKey?.();
  if (!publicKey) throw new Error(t('Your browser is too old for this. Please update it.', 'Tarayıcınız bunun için çok eski. Lütfen güncelleyin.'));
  return { id: text(c.rawId), clientData: text(c.response.clientDataJSON), authData: text(c.response.getAuthenticatorData()), publicKey: text(publicKey) };
}

// use asks this device to prove that it has one of the keys. o is {challenge, host, ids} from the server. Without ids
// the device offers the keys it knows for this address, and so tells who somebody is.
export async function use(o, signal) {
  const c = await navigator.credentials.get({ signal, publicKey: { challenge: bytes(o.challenge), rpId: o.host, allowCredentials: keys(o.ids), userVerification: 'required', hints: ['client-device'], timeout: 120000 } }).catch((e) => { throw explain(e); });
  return { id: text(c.rawId), clientData: text(c.response.clientDataJSON), authData: text(c.response.authenticatorData), signature: text(c.response.signature) };
}
