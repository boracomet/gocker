// The card for the standby panel: Gocker on one of the servers, which takes over when this machine fails.
import { get, post, put, del } from '../api.js';
import { t, bytes, ago } from '../i18n.js';
import { h, fill, btn, card, note, form, field, dialog, confirm, command, status, toast } from '../ui.js';

const waits = () => [['2', t('2 minutes', '2 dakika')], ['5', t('5 minutes', '5 dakika')], ['15', t('15 minutes', '15 dakika')], ['60', t('1 hour', '1 saat')], ['0', t('never by itself, only by hand', 'kendiliğinden hiç, yalnızca elle')]];
const after = (v) => field('after', t('Takes over after a silence of', 'Şu kadar sessizlikten sonra devralır'), { value: String(v), options: waits().some(([n]) => n === String(v)) ? waits() : [[String(v), t('{0} minutes', '{0} dakika', v)], ...waits()], help: t('Longer than a restart of this machine takes. When you switch it off on purpose for longer, choose “only by hand” before.', 'Bu makinenin yeniden başlamasından uzun olsun. Makineyi bilerek daha uzun süre kapatacaksanız önce “yalnızca elle” seçin.') });

export function standbyCard(first, signal) {
  const body = h('div', { class: 'stack' }), box = card(t('Standby panel', 'Yedek panel'), body);
  let timer, last = '';
  signal.addEventListener('abort', () => clearTimeout(timer));
  const look = (ms) => { clearTimeout(timer); timer = setTimeout(async () => { try { draw(await get('/backups/standby', { signal, quiet: true })); } catch (e) { if (e.name !== 'AbortError') look(5000); } }, ms); };

  const setUp = async () => {
    const { items } = await get('/servers', { signal });
    if (!items.length) return dialog(t('Standby panel', 'Yedek panel'), (close) => h('div', { class: 'stack' }, h('p', null, t('A standby needs a second machine. Add it under Servers first.', 'Yedek panel için ikinci bir makine gerekir. Önce onu Sunucular bölümünden ekleyin.')), h('div', { class: 'dlg-foot' }, btn(t('To the servers', 'Sunuculara git'), () => { close(); location.hash = '#/servers'; }, { kind: 'primary' }))));
    dialog(t('Set up a standby panel', 'Yedek panel kur'), (close) => {
      const line = h('div'), away = h('div'), code = field('token', t('Setup code', 'Kurulum kodu'), { mono: true, autocomplete: 'off', help: [t('To see it, run this on that server: ', 'Görmek için o sunucuda şunu çalıştırın: '), h('code', null, 'gocker setup-token')] });
      code.hidden = true; // usually the panel gets it itself
      const f = form({ label: t('Set it up', 'Kur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
        try { await post('/backups/standby', { server: v.server, token: v.token, host: v.host, port: Number(v.port), user: v.user, after: Number(v.after) }); } catch (e) { if (e.field === 'token') code.hidden = false; throw e; }
        close(); toast(t('The standby gets its first copy now.', 'Yedek panel ilk kopyasını şimdi alıyor.')); look(1500);
      } },
      h('ol', { class: 'steps' },
        step(t('Install Gocker on the other server', 'Öteki sunucuya Gocker kurun'), h('p', { class: 'muted' }, t('The usual way, but do not create an account there.', 'Her zamanki gibi, ama orada hesap oluşturmayın.')), field('server', t('Server', 'Sunucu'), { options: items.map((s) => [s.id, s.name]), value: items[0].id, onchange: () => seen() }), away, code),
        step(t('Let that server in here', 'O sunucuyu buraya alın'), h('p', { class: 'muted' }, t('After taking over it looks after the apps of this machine from there. For that, run this once on this machine:', 'Devraldıktan sonra bu makinedeki uygulamalara oradan bakar. Bunun için şunu bu makinede bir kez çalıştırın:')), line,
          field('host', t('Address of this machine, as that server reaches it', 'O sunucunun bu makineye ulaştığı adres'), { mono: true, autocomplete: 'off', placeholder: '203.0.113.7' }),
          h('div', { class: 'cols' }, field('user', t('Account', 'Hesap'), { value: 'root', mono: true, autocomplete: 'off' }), field('port', t('SSH port', 'SSH portu'), { type: 'number', min: 1, max: 65535, value: 22 }))),
        step(t('Choose when it takes over', 'Ne zaman devralacağını seçin'), after(5))));
      const seen = async () => {
        const server = f.elements.server.value;
        fill(away);
        try {
          const { host } = await get('/backups/standby/look?server=' + encodeURIComponent(server), { signal, quiet: true });
          if (server === f.elements.server.value && !f.elements.host.value) f.elements.host.value = host;
        } catch (e) { if (e.name !== 'AbortError' && server === f.elements.server.value) fill(away, note('bad', e.message)); }
      };
      get('/backups/standby/look', { signal }).then((r) => fill(line, command(r.command))).catch(() => {});
      seen();
      return f;
    });
  };
  const change = (b) => dialog(t('Standby panel', 'Yedek panel'), (close) => form({ footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => { await put('/backups/standby', { after: Number(v.after) }); close(); toast(t('Saved', 'Kaydedildi')); look(300); } }, after(b.after)));
  const end = async () => {
    if (!await confirm(t('End the standby?', 'Yedek panel kaldırılsın mı?'), t('The copy over there is deleted, and nobody takes over any more when this machine fails.', 'Oradaki kopya silinir ve bu makine çökerse artık kimse devralmaz.'), t('End it', 'Kaldır'), { danger: true })) return;
    try { await del('/backups/standby', { quiet: true }); } catch (e) {
      if (e.code !== 'standby_silent') throw e;
      if (!await confirm(t('It does not answer', 'Yanıt vermiyor'), e.message, t('End it anyway', 'Yine de kaldır'), { danger: true })) return;
      await del('/backups/standby?force=1');
    }
    look(0);
  };

  function draw(b) {
    const now = JSON.stringify(b);
    if (now !== last) {
      last = now;
      const name = h('span', null, '…');
      if (b.on) get('/servers', { signal, quiet: true }).then(({ items }) => fill(name, h('a', { href: '#/servers' }, items.find((s) => s.id === b.server)?.name || b.server))).catch(() => {});
      if (!b.on) fill(body,
        h('p', { class: 'muted' }, t('When this machine fails, Gocker on another one of your servers becomes the panel by itself: people, settings and keys are there within a minute of every change. Apps that run on other servers go on.', 'Bu makine çökerse, başka bir sunucunuzdaki Gocker kendiliğinden panel olur: kişiler, ayarlar ve anahtarlar her değişiklikten sonra bir dakika içinde oradadır. Başka sunuculardaki uygulamalar çalışmaya devam eder.')),
        h('p', { class: 'muted' }, t('The data of apps is not copied. Apps that run only on this machine wait until it is back; give the important ones a second machine on their page.', 'Uygulamaların verileri kopyalanmaz. Yalnızca bu makinede çalışan uygulamalar o geri gelene kadar bekler; önemli olanlara kendi sayfalarından ikinci bir makine verin.')),
        h('div', { class: 'row' }, btn(t('Set up a standby', 'Yedek panel kur'), setUp)));
      else fill(body,
        b.problem ? note('warn', h('strong', null, t('It is not up to date.', 'Güncel değil.')), h('p', null, b.problem)) : b.copied ? status('ok', t('Ready to take over', 'Devralmaya hazır')) : status('busy', t('The first copy is on its way', 'İlk kopya yolda')),
        h('dl', { class: 'kv' },
          h('dt', null, t('Server', 'Sunucu')), h('dd', null, name),
          h('dt', null, t('Last copy', 'Son kopya')), h('dd', null, b.copied ? `${ago(b.copied)} · ${bytes(b.size)}` : '–'),
          h('dt', null, t('Takes over', 'Devralır')), h('dd', null, b.after ? t('after {0} minutes of silence', '{0} dakika sessizlikten sonra', b.after) : t('only by hand', 'yalnızca elle'))),
        h('p', { class: 'small muted' }, t('To make it take over now, run this over there: ', 'Hemen devralması için orada şunu çalıştırın: '), h('code', null, 'gocker takeover')),
        h('div', { class: 'row' }, btn(t('Change', 'Değiştir'), () => change(b)), btn(t('End it', 'Kaldır'), end, { kind: 'quiet' })));
    }
    if (b.on) look(b.copied ? 15000 : 2000);
  }
  draw(first);
  return box;
}

const step = (title, ...rest) => h('li', null, h('div', { class: 'stack-s' }, h('h3', null, title), rest));
