// Places outside this machine that get what the apps write.
import { get, post, put, del } from '../api.js';
import { t, ago } from '../i18n.js';
import { h, btn, note, form, field, check, dialog, confirm, status, toast } from '../ui.js';
import { icon } from '../icons.js';

const kinds = () => ({
  http: [t('Log service (JSON over https)', 'Günlük hizmeti (https üzerinden JSON)'), 'https://logs.example.com/ingest', t('For Better Stack, Axiom and others that take a list of JSON lines. Copy the address from the service.', 'Better Stack, Axiom ve JSON satır listesi kabul eden diğer hizmetler için. Adresi hizmetten kopyalayın.')],
  loki: ['Grafana Loki', 'https://loki.example.com', t('Without a path, Gocker adds /loki/api/v1/push by itself.', 'Yol yazmazsanız Gocker /loki/api/v1/push kısmını kendisi ekler.')],
  syslog: ['Syslog', 'tls://logs.example.com:6514', t('Begin with tls://, tcp:// or udp:// and write the port. Only tls:// is encrypted on its way.', 'tls://, tcp:// ya da udp:// ile başlayın ve portu yazın. Yalnızca tls:// yolda şifrelidir.')],
});

export default async function logTargets({ signal, refresh }) {
  const [{ items }, apps] = await Promise.all([get('/log-targets', { signal }), get('/apps', { signal }).then((r) => r.items)]);
  const nameOf = (id) => apps.find((a) => a.id === id)?.name;

  const edit = (x) => dialog(x ? x.name : t('Send logs somewhere', 'Günlükleri bir yere gönder'), (close) => {
    const all = kinds(), kind = x?.kind || 'http';
    const address = field('address', t('Address', 'Adres'), { required: true, mono: true, value: x?.address || '', placeholder: all[kind][1], help: all[kind][2] });
    const key = field('secret', t('Key', 'Anahtar'), { type: 'password', autocomplete: 'off', placeholder: x?.hasSecret ? '••••••••' : '', help: t('If the service asks for one: the token, or user:password. Kept encrypted.', 'Hizmet istiyorsa: anahtar ya da kullanıcı:parola. Şifreli saklanır.') });
    const show = (k) => { address.querySelector('input').placeholder = all[k][1]; address.querySelector('.help').textContent = all[k][2]; key.hidden = k === 'syslog'; };
    const list = h('div', { class: 'stack-s', hidden: !x?.apps.length, style: 'max-height:14rem;overflow:auto' }, apps.map((a) => check('app:' + a.id, a.name, x?.apps.includes(a.id))));
    show(kind);
    return form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const body = { name: v.name, kind: v.kind, address: v.address, enabled: x ? x.enabled : true, apps: v.which === 'some' ? apps.filter((a) => v['app:' + a.id]).map((a) => a.id) : [] };
      if (v.which === 'some' && !body.apps.length) throw new Error(t('Choose at least one app.', 'En az bir uygulama seçin.'));
      if (v.secret || !x) body.secret = v.secret;
      const { id } = await (x ? put('/log-targets/' + x.id, body) : post('/log-targets', body));
      close(); refresh();
      try { await post(`/log-targets/${id}/test`); toast(t('Saved. The test line arrived.', 'Kaydedildi. Deneme satırı ulaştı.')); } catch (e) { toast(e.message, 'bad'); }
    } },
    field('name', t('Name', 'Ad'), { required: true, maxlength: 80, value: x?.name || '' }),
    field('kind', t('Kind', 'Tür'), { value: kind, options: Object.entries(all).map(([k, v]) => [k, v[0]]), onchange: (e) => show(e.target.value) }), address, key,
    field('which', t('Which apps', 'Hangi uygulamalar'), { value: x?.apps.length ? 'some' : 'all', options: [['all', t('All, also new ones', 'Hepsi, yeni eklenenler de')], ['some', t('Only some', 'Yalnızca bazıları')]], onchange: (e) => { list.hidden = e.target.value === 'all'; } }), list);
  });
  const send = (x, change) => put('/log-targets/' + x.id, { name: x.name, kind: x.kind, address: x.address, apps: x.apps, enabled: x.enabled, ...change });
  const remove = async (x) => { if (await confirm(t('Delete {0}?', '{0} silinsin mi?', x.name), t('New lines are no longer sent there. What has arrived stays.', 'Yeni satırlar artık oraya gönderilmez. Ulaşmış olanlar kalır.'), t('Delete', 'Sil'), { danger: true })) { await del('/log-targets/' + x.id); refresh(); } };
  const state = (x) => !x.enabled ? status('', t('Off', 'Kapalı')) : x.state?.failing ? status('bad', t('Not arriving', 'Ulaşmıyor')) : x.state?.sentAt ? status('ok', t('Works', 'Çalışıyor')) : status('busy', t('Waiting for lines', 'Satır bekleniyor'));
  const about = (x) => [kinds()[x.kind][0], x.apps.length ? x.apps.map(nameOf).filter(Boolean).join(', ') : t('all apps', 'bütün uygulamalar'), x.state?.sentAt > 0 && t('last sent {0}', 'son gönderim: {0}', ago(x.state.sentAt)), x.state?.lost > 0 && t('{0} lines lost', '{0} satır kayboldu', x.state.lost.toLocaleString())].filter(Boolean).join(' · ');
  return h('section', { class: 'card flush' }, h('div', { class: 'between' }, h('h2', null, t('Send logs to another service', 'Günlükleri başka bir hizmete gönder')), btn(t('Add', 'Ekle'), () => edit(), { icon: 'plus', kind: 's' })),
    h('p', { class: 'muted', style: 'padding:0 1.25rem .8rem' }, t('Gocker keeps the newest lines of every app. To search older ones, or to keep them when an app is deleted, let it send every new line to a log service. Values of secret settings are replaced by dots before.', 'Gocker her uygulamanın en yeni satırlarını saklar. Eskilerde arama yapmak ya da uygulama silinince de saklamak için her yeni satırı bir günlük hizmetine göndermesini sağlayın. Gizli ayarların değerleri önce noktalarla değiştirilir.')),
    h('div', { class: 'list' }, items.map((x) => h('div', null, icon('note'), h('div', { class: 'grow' }, h('strong', null, x.name), h('div', { class: 'small muted break' }, about(x)), x.enabled && x.state?.error && h('div', { class: 'small break' }, x.state.error)), state(x),
      btn(x.enabled ? t('Pause', 'Duraklat') : t('Turn on', 'Aç'), async () => { await send(x, { enabled: !x.enabled }); refresh(); }, { kind: 's quiet' }), btn(t('Change', 'Değiştir'), () => edit(x), { kind: 's quiet' }), btn('', () => remove(x), { icon: 'trash', kind: 's quiet icon', aria: t('Delete', 'Sil') })))));
}
