// The code of a device in the tunnel: shown once, for a new device and for one that gets a new code.
import { post } from '../api.js';
import { t } from '../i18n.js';
import { h, btn, note, form, field, steps, dialog } from '../ui.js';

export const OSES = [['macos', 'Mac'], ['windows', 'Windows'], ['linux', 'Linux'], ['ios', 'iPhone / iPad'], ['android', 'Android'], ['freebsd', 'FreeBSD']];

export function showCode(r) {
  const fine = r.config.length > 600; // a code with many dots needs more room
  const save = () => { const u = URL.createObjectURL(new Blob([r.config], { type: 'text/plain' })); const l = h('a', { href: u, download: r.fileName }); l.click(); setTimeout(() => URL.revokeObjectURL(u), 1000); };
  return dialog(r.item.name, (close) => [note('warn', t('This is shown only once: it holds the private key of the device.', 'Bu yalnızca bir kez gösterilir: cihazın özel anahtarını içerir.')),
    h('div', { class: 'grid two' }, h('div', { class: 'stack-s' },
      r.qr ? h('img', { src: r.qr, alt: t('QR code with the tunnel settings', 'Tünel ayarlarını içeren QR kod'), width: fine ? 360 : 240, height: fine ? 360 : 240, style: 'background:#fff;border-radius:12px;padding:10px;max-width:100%;height:auto' + (fine ? '' : ';image-rendering:pixelated') })
        : note('info', t('There are too many settings for a QR code. Download the file instead.', 'Bir QR kod için çok fazla ayar var. Bunun yerine dosyayı indirin.')),
      btn(t('Download the file', 'Dosyayı indir'), save, { icon: 'copy', kind: 's' })), steps(r.steps)),
    h('div', { class: 'dlg-foot' }, btn(t('Done', 'Bitti'), () => close(), { kind: 'primary' }))], { wide: true, sticky: true });
}

export async function newCode(d, refresh) {
  const r = await dialog(t('A new code for {0}', '{0} için yeni kod', d.name), (close) => form({ label: t('New code', 'Yeni kod'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { const r = await post(`/tunnel/peers/${d.id}/renew`, { os: v.os }); close(r); } },
    h('p', { class: 'muted' }, t('The device gets a new key and a new address. With the old code it reaches no door of your servers from now on, and the panel only until you followed the steps.', 'Cihaz yeni bir anahtar ve yeni bir adres alır. Eski kodla artık sunucularınızın hiçbir kapısına, panele ise yalnızca siz adımları izleyene kadar ulaşır.')),
    field('os', t('Kind', 'Türü'), { options: OSES })));
  if (r) { await showCode(r); refresh(); }
}
