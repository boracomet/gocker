// Previews: every open pull request of an app gets a copy of its own, for looking at a change before it goes live.
import { get, put } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, fill, btn, card, note, form, field, check, toast } from '../ui.js';
import { appState } from '../parts.js';
import { can } from '../main.js';

const KEY = /^[A-Za-z_][A-Za-z0-9_]*$/;
const request = (p) => p.url ? h('a', { href: p.url, target: '_blank', rel: 'noopener' }, `#${p.number} ${p.title}`) : `#${p.number} ${p.title}`;

// withoutPreviews splits a list of apps: previews would push the real ones out of sight.
export const withoutPreviews = (items) => [items.filter((a) => !a.preview.of), items.filter((a) => a.preview.of)];

// previewNote stands at the top of a preview.
export const previewNote = (a) => a.preview.of && note('info', h('strong', { class: 'break' }, t('Preview of pull request', 'Şu pull request’in önizlemesi:'), ' ', request(a.preview)),
  h('p', null, t('It follows the branch {0} by itself. When the request is closed, this app is deleted with its data.', '{0} dalını kendiliğinden izler. İstek kapanınca bu uygulama verileriyle birlikte silinir.', a.branch), ' ', h('a', { href: `#/apps/${a.preview.of}` }, t('To the app itself', 'Asıl uygulamaya git'))));

export async function previewsCard(a, signal) {
  const box = h('div'), path = `/apps/${a.id}/previews`;
  draw((await get(path, { signal })).item);
  return box;

  function draw(v) {
    const no = tx(v.refused), title = t('A preview for every pull request', 'Her pull request için bir önizleme');
    if (no) return fill(box, card(title, h('p', { class: 'muted' }, no)));
    const rows = h('div', { class: 'stack' }), readers = [];
    const row = (key, why, saved) => {
      // stored: a value that only the server knows
      const stored = !!saved && !saved.same, how = h('select', { class: 'input', 'aria-label': t('What previews get for {0}', 'Önizlemeler {0} için ne alsın', key) },
        [why && ['', t('Leave it out', 'Verilmesin')], why && ['same', t('The same as the app', 'Uygulamadakiyle aynı')], ['own', t('Another value', 'Başka bir değer')]].filter(Boolean).map(([value, label]) => h('option', { value, selected: value === (saved ? saved.same ? 'same' : 'own' : why ? '' : 'own') }, label)));
      const name = key ? h('code', { class: 'break' }, key) : h('input', { class: 'input mono', placeholder: 'API_URL', 'aria-label': t('Name', 'Ad'), spellcheck: 'false', autocapitalize: 'off' });
      const value = h('input', { class: 'input mono', type: 'password', autocomplete: 'off', placeholder: stored ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : t('value in previews', 'önizlemedeki değer'), 'aria-label': t('Value', 'Değer') });
      const tell = () => { value.hidden = how.value !== 'own'; };
      how.addEventListener('change', tell);
      tell();
      const read = () => {
        const k = key || name.value.trim();
        if (!how.value || !k && !value.value) return null;
        if (!KEY.test(k)) throw new Error(t('"{0}" cannot be a variable name. Use letters, digits and _.', '"{0}" değişken adı olamaz. Harf, rakam ve _ kullanın.', k));
        return { key: k, same: how.value === 'same', ...(how.value === 'own' && (value.value || !stored) && { value: value.value }) };
      };
      readers.push(read);
      const e = h('div', { class: 'env-row' }, h('div', { class: 'stack-s' }, name, why && h('span', { class: 'small muted' }, why)), h('div', { class: 'stack-s' }, why && how, value), h('div'),
        why ? h('span') : btn('', () => { readers.splice(readers.indexOf(read), 1); e.remove(); }, { icon: 'trash', kind: 'quiet icon s', aria: t('Remove', 'Kaldır') }));
      rows.append(e);
      return name;
    };
    const saved = (key) => v.values.find((x) => x.key === key);
    v.left.forEach((l) => row(l.key, l.app ? t('leads to {0}', 'şuraya gidiyor: {0}', l.app) : t('secret', 'gizli'), saved(l.key)));
    v.values.filter((x) => !v.left.some((l) => l.key === x.key)).forEach((x) => row(x.key, '', x));
    const save = async (f) => {
      const values = readers.map((read) => read()).filter(Boolean);
      const r = await put(path, { on: !!f.on, most: Number(f.most) || 0, values, files: v.leftFiles.filter((_, i) => f['file' + i]) });
      toast(f.on ? r.item.items.length ? t('Saved. Previews that are open already use this from their next version on.', 'Kaydedildi. Açık önizlemeler bunu bir sonraki sürümlerinde kullanır.') : t('Saved. New previews appear within a minute.', 'Kaydedildi. Yeni önizlemeler bir dakika içinde görünür.') : t('Saved', 'Kaydedildi'));
      draw(r.item);
    };
    fill(box, card(title,
      h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('Every open pull request into {0} gets a copy of this app, so people can look at a change before it goes live. When the request is closed, the copy is deleted with its data.', '{0} dalına açılan her pull request bu uygulamanın bir kopyasını alır; değişiklik yayına girmeden önce herkes ona bakabilir. İstek kapanınca kopya verileriyle birlikte silinir.', a.branch)),
      v.on && status(v),
      !can('apps.create') ? null : h('details', { open: v.on && !v.items.length }, h('summary', null, v.on ? t('Change the previews', 'Önizlemeleri değiştir') : t('Set up previews', 'Önizlemeleri kur')), form({ class: 'narrow', onsubmit: save },
        check('on', t('Make a preview for every open pull request', 'Açık olan her pull request için önizleme oluştur'), v.on),
        field('most', t('How many at the same time', 'Aynı anda en fazla kaç tane'), { type: 'number', min: 1, max: 20, value: v.most, help: t('Each one runs beside the app and needs memory of its own.', 'Her biri uygulamanın yanında çalışır ve kendi belleğini kullanır.') }),
        h('div', { class: 'form', role: 'group', 'aria-label': t('Variables in previews', 'Önizlemelerdeki değişkenler') }, h('strong', null, t('Variables in previews', 'Önizlemelerdeki değişkenler')),
          h('p', { class: 'small muted' }, v.left.length ? t('Nobody has looked at the code of a pull request yet. So a preview does not get these by itself: secrets, and whatever leads to another app, such as your live database.', 'Bir pull request’in kodunu henüz kimse incelememiştir. Bu yüzden önizleme şunları kendiliğinden almaz: gizli değerler ve canlı veritabanınız gibi başka bir uygulamaya götüren her şey.') : t('Previews get the variables of this app. None of them is secret or leads to another app.', 'Önizlemeler bu uygulamanın değişkenlerini alır. Hiçbiri gizli değil ve başka bir uygulamaya götürmüyor.')),
          h('p', { class: 'small muted' }, v.loose
            ? t('On this computer previews are not kept away from your other apps completely: their code can reach one if it finds its address. On a Linux server it cannot.', 'Bu bilgisayarda önizlemeler diğer uygulamalarınızdan tam olarak ayrılmaz: Kodları, adresini bulursa birine ulaşabilir. Linux sunucuda ulaşamaz.')
            : t('Previews cannot reach your other apps. If you give them a value that leads to one, they can reach all of them.', 'Önizlemeler diğer uygulamalarınıza ulaşamaz. Birine götüren bir değer verirseniz hepsine ulaşabilirler.')),
          rows, h('div', null, btn(t('Another value for a variable', 'Bir değişkene başka değer'), () => row('', '').focus(), { icon: 'plus', kind: 's' }))),
        v.leftFiles.length > 0 && h('div', { class: 'form', role: 'group', 'aria-label': t('Secret files', 'Gizli dosyalar') }, h('strong', null, t('Secret files', 'Gizli dosyalar')), h('p', { class: 'small muted' }, t('Previews get only the ones you choose.', 'Önizlemeler yalnızca seçtiklerinizi alır.')),
          v.leftFiles.map((f, i) => check('file' + i, h('code', { class: 'break' }, f), v.files.includes(f)))),
        h('p', { class: 'small muted' }, t('Requests from forks get no preview, because anybody can open one. A password in front of this app also stands in front of its previews.', 'Çatallanmış depolardan (fork) gelen istekler önizleme almaz, çünkü onları herkes açabilir. Bu uygulamanın önündeki parola, önizlemelerinin de önünde durur.'))))));
  }

  function status(v) {
    const problem = tx(v.problem);
    return h('div', { class: 'stack-s', style: 'margin-bottom:.8rem' },
      problem && note('warn', problem),
      v.straight && a.web && note('info', t('Previews of this app get no address: visitors go straight to its server, and the record for new apps leads to the panel’s machine. Connect Cloudflare, or let visitors of this server come through the panel’s machine.', 'Bu uygulamanın önizlemeleri adres almıyor: ziyaretçiler doğrudan sunucusuna gidiyor, yeni uygulamaların kaydı ise panelin makinesine götürüyor. Cloudflare’i bağlayın ya da bu sunucunun ziyaretçileri panelin makinesinden geçsin.')),
      !v.address && !v.straight && a.web && note('info', t('A new app gets no address by itself yet, so previews only open on the server. ', 'Yeni bir uygulama henüz kendiliğinden adres almıyor, bu yüzden önizlemeler yalnızca sunucuda açılır. '), can('settings.manage') && h('a', { href: '#/settings/panel' }, t('Give new apps an address', 'Yeni uygulamalara adres ver'))),
      v.items.length > 0 ? h('div', { class: 'list' }, v.items.map((p) => h('div', null, h('div', { class: 'grow' }, h('strong', { class: 'break' }, request(p.preview)), h('div', { class: 'small muted break' }, h('a', { href: '#/apps/' + p.id }, p.name), p.url && p.url !== p.localUrl && [' · ', h('a', { href: p.url, target: '_blank', rel: 'noopener' }, p.url.replace(/^https?:\/\//, ''))])), appState(p))))
        : !problem && h('p', { class: 'small muted' }, v.checkedAt ? t('No pull request is open right now.', 'Şu anda açık bir pull request yok.') : t('Gocker is looking for open pull requests.', 'Gocker açık pull request’lere bakıyor.')),
      h('p', { class: 'small muted' }, [v.waiting > 0 && t('Waiting for a free place: {0}.', 'Boş yer bekleyen: {0}.', v.waiting), v.foreign > 0 && t('From forks, without a preview: {0}.', 'Fork’tan gelen, önizlemesiz: {0}.', v.foreign), v.checkedAt > 0 && t('Last look: {0}.', 'Son bakış: {0}.', ago(v.checkedAt))].filter(Boolean).join(' ')));
  }
}
