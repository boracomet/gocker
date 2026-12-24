// Whether Gocker starts together with its computer: the card in the settings, and the question right after the set-up.
import { get, put } from '../api.js';
import { t, tx } from '../i18n.js';
import { h, fill, btn, card, check, command, confirm, note, status, toast } from '../ui.js';

const together = (v) => v.system === 'darwin' ? t('Start Gocker together with this Mac', 'Gocker’ı bu Mac ile birlikte aç')
  : v.system === 'windows' ? t('Start Gocker together with Windows', 'Gocker’ı Windows ile birlikte aç')
    : t('Start Gocker together with this machine', 'Gocker’ı bu makineyle birlikte aç');
const when = (v) => v.signIn ? t('It opens as soon as you sign in to the computer.', 'Bilgisayarda oturum açtığınız anda açılır.') : t('It opens with the computer, before anybody signs in.', 'Bilgisayar açılınca, kimse oturum açmadan açılır.');
const away = () => t('The panel is away for a few seconds. Apps in containers keep running, apps that run directly on this machine pause for a moment.', 'Panel birkaç saniye kapanır. Konteynerdeki uygulamalar çalışmaya devam eder, doğrudan bu makinede çalışanlar kısa bir an durur.');
const places = (v) => [v.program, v.data].filter(Boolean);
const moving = (v) => places(v).length > 0 && t('Gocker now lies in a folder that is emptied from time to time. It moves to where it can stay: {0}.', 'Gocker şu an ara sıra boşaltılan bir klasörde duruyor. Kalıcı bir yere taşınır: {0}.', places(v).join(', '));

// settled waits until the panel is back, now in the background, or still where it was and with a reason.
async function settled(signal) {
  let gone = false;
  for (const end = Date.now() + 120000; ; ) {
    await new Promise((r) => setTimeout(r, 600));
    if (signal?.aborted) return null;
    const v = await get('/startup', { quiet: true, signal }).catch(() => null);
    gone ||= !v;
    if (v && (v.service || gone || Date.now() > end)) return v;
  }
}

// startupCard draws itself again after every change. first is what GET /startup said.
export function startupCard(first, signal) {
  const box = card(t('Start with the computer', 'Bilgisayarla birlikte açılma')), body = h('div', { class: 'stack' });
  const change = async (v, on) => {
    if (on && !v.service && !await confirm(t('Move Gocker into the background?', 'Gocker arka plana geçsin mi?'), [moving(v), away(), tx(v.busy)].filter(Boolean).join(' '), t('Move it', 'Geçir'))) return draw(v);
    let now;
    try { now = await put('/startup', { on }, { quiet: true }); } catch (e) { draw(v); throw e; }
    if (now.settling) {
      fill(body, h('p', { class: 'row', role: 'status' }, status('busy', t('Gocker moves into the background…', 'Gocker arka plana geçiyor…'))));
      now = await settled(signal);
      if (!now) return;
    }
    draw(now);
    if (now.on === on) toast(t('Saved', 'Kaydedildi'));
  };
  function draw(v) {
    const on = check('on', together(v), v.on, when(v)), input = on.querySelector('input');
    input.addEventListener('change', () => { input.disabled = true; change(v, input.checked).catch((e) => toast(e.message, 'bad')); });
    fill(body,
      tx(v.problem) && !v.service && note('bad', tx(v.problem)),
      h('div', null, v.service ? status('ok', t('Runs in the background', 'Arka planda çalışıyor')) : status('warn', t('Runs in a terminal and ends together with it', 'Bir terminalde çalışıyor ve onunla birlikte kapanır'))),
      v.possible ? on : [h('p', { class: 'muted' }, tx(v.why)), v.command && command(v.command)],
      v.possible && !v.service && h('p', { class: 'small muted' }, t('Turning this on also moves Gocker into the background, so that closing the terminal no longer ends it.', 'Bunu açmak Gocker’ı arka plana da geçirir; terminali kapatmak artık onu kapatmaz.')),
      v.service && !v.on && h('div', { class: 'stack-s' }, h('p', { class: 'small muted' }, t('It runs now, but stays off after the computer was restarted. Then you open it with this command on that computer:', 'Şu an çalışıyor ama bilgisayar yeniden başlayınca kapalı kalır. O zaman o bilgisayarda bu komutla açarsınız:')), command('gocker service start')),
      v.service && v.on && v.linger && h('div', { class: 'stack-s' }, h('p', { class: 'small muted' }, t('To have it open before you sign in, run this once on that computer:', 'Siz oturum açmadan önce de açılması için o bilgisayarda bunu bir kez çalıştırın:')), command(v.linger)));
  }
  draw(first);
  box.append(body);
  return box;
}

// askStartup is the last question of the set-up. It resolves when somebody has answered.
export function askStartup(box, v, title) {
  return new Promise((done) => {
    const problem = h('div');
    const answer = (on) => async () => {
      const now = await put('/startup', { on });
      if (now.settling) {
        fill(box, title(t('One moment…', 'Bir saniye…')), h('p', { class: 'row', role: 'status' }, status('busy', t('Gocker moves into the background…', 'Gocker arka plana geçiyor…'))));
        const then = await settled();
        if (!then.service) return ask(tx(then.problem));
      }
      done();
    };
    const ask = (wrong) => {
      fill(problem, wrong && note('bad', wrong));
      fill(box, title(t('Should Gocker open by itself?', 'Gocker kendiliğinden açılsın mı?'), when(v)), problem,
        h('p', { class: 'muted' }, t('Your apps are only reachable while Gocker runs. You can change this at any time in the settings, under Panel.', 'Uygulamalarınıza yalnızca Gocker çalışırken ulaşılır. Bunu istediğiniz zaman Ayarlar’daki Panel bölümünden değiştirebilirsiniz.')),
        !v.service && moving(v) && h('p', { class: 'small muted break' }, moving(v)),
        h('div', { class: 'row' }, btn(together(v), answer(true), { kind: 'primary' }), btn(wrong ? t('Go on without it', 'Bu olmadan devam et') : t('No, I open it myself', 'Hayır, kendim açarım'), answer(false))));
      box.querySelector('button').focus();
    };
    ask();
  });
}
