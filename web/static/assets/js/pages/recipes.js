// Ready-made apps that do not come with Gocker: one saved from an app that runs here, and the list of the owner.
import { get, post, put } from '../api.js';
import { t, tx, ago } from '../i18n.js';
import { h, fill, btn, card, note, form, field, dialog, toast } from '../ui.js';
import { state } from '../main.js';

export function saveCard(a) {
  const save = async () => {
    const vars = (await get(`/apps/${a.id}/env`)).items;
    const pick = (v) => field('how_' + v.key, v.key, {
      value: v.secret ? 'ask' : 'keep',
      options: [!v.secret && !v.shared && ['keep', t('The same in every new app', 'Her yeni uygulamada aynı')], ['ask', t('Ask for it every time', 'Her seferinde sor')], ['make', t('Make a new random value', 'Yeni bir rastgele değer üret')]].filter(Boolean),
    });
    const saved = await dialog(t('Save {0} as a ready-made app', '{0} hazır uygulama olarak kaydedilsin', a.name), (close) => form({ label: t('Save', 'Kaydet'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
      const those = (how) => vars.filter((x) => v['how_' + x.key] === how).map((x) => x.key);
      close(await post('/catalog', { appId: a.id, name: v.name, description: v.description, ask: those('ask'), make: those('make') }));
    } },
    h('p', { class: 'muted' }, t('Everybody who may create apps here can then start one like it. It takes the image or compose file, the settings and the folders, but no data, no domain and no secret value.', 'Burada uygulama oluşturabilen herkes sonra bunun gibi bir tane başlatabilir. İmajı ya da compose dosyasını, ayarları ve klasörleri alır; verileri, alan adlarını ve gizli değerleri almaz.')),
    (a.driver === 'compose' || a.runCmd || a.beforeCmd) && note('warn', t('Passwords that stand in the compose file or in a command go along. Move them into variables first.', 'Doğrudan compose dosyasında ya da bir komutta yazan şifreler de alınır. Önce onları değişkenlere taşıyın.')),
    field('name', t('Name', 'Ad'), { value: a.name, maxlength: 60 }),
    field('description', t('What it is for', 'Ne işe yarar'), { rows: 2, maxlength: 1000 }),
    vars.length > 0 && h('details', { open: vars.some((v) => v.secret) }, h('summary', null, t('Variables', 'Değişkenler')), h('div', { class: 'form' }, vars.map(pick)))));
    if (saved) toast(t('Saved. You find it under New app.', 'Kaydedildi. Yeni uygulama sayfasında bulabilirsiniz.'));
  };
  return card(t('As a ready-made app', 'Hazır uygulama olarak'), h('div', { class: 'between' }, h('p', { class: 'muted' }, t('Offer this app to everybody here, to be started with one click.', 'Bu uygulamayı buradaki herkese tek tıkla başlatılacak şekilde sunun.')), btn(t('Save as ready-made app', 'Hazır uygulama olarak kaydet'), save)));
}

// listCard is for the people who look after this panel. changed is called when other apps are on offer now.
export function listCard(signal, changed) {
  const box = h('div', { class: 'stack' }), owner = state.me.roleId === 'owner';
  const draw = (l) => fill(box,
    h('p', { class: 'muted' }, t('A list of your own, for example the apps your company approved. It is a file at an https address that everybody can open. Gocker reads it when somebody opens this page, at most once an hour.', 'Size ait bir liste, örneğin şirketinizin onayladığı uygulamalar. Herkesin açabildiği bir https adresinde duran bir dosyadır. Gocker onu biri bu sayfayı açınca okur, en fazla saatte bir.')),
    l.url && h('p', { class: 'small break' }, l.url, ' · ', l.readAt ? t('last read {0}', 'son okuma: {0}', ago(l.readAt)) : t('not read yet', 'henüz okunmadı')),
    l.problem && note('bad', tx(l.problem), l.readAt > 0 && h('p', { class: 'small' }, t('What was read before is still on offer.', 'Daha önce okunanlar hâlâ sunuluyor.'))),
    l.problems.length > 0 && note('warn', l.problems.map((p) => h('p', { class: 'small break' }, tx(p)))),
    owner ? form({ class: 'narrow', label: t('Save', 'Kaydet'), onsubmit: async (v) => { draw(await put('/catalog/list', { url: v.url })); changed(); },
      extra: l.url && btn(t('Read it now', 'Şimdi oku'), async () => { draw(await post('/catalog/list/read')); changed(); }) },
    field('url', t('Address of the list', 'Listenin adresi'), { value: l.url, mono: true, placeholder: 'https://example.com/apps.yaml', help: t('Only enter one you trust: everybody here can start what is in it. Its apps never get access to the machine itself. Empty = no list.', 'Yalnızca güvendiğiniz bir adres yazın: içindekileri buradaki herkes başlatabilir. Uygulamaları makinenin kendisine hiçbir zaman erişemez. Boş = liste yok.') }))
      : h('p', { class: 'small muted' }, t('Only an owner can change the address.', 'Adresi yalnızca bir sahip değiştirebilir.')));
  get('/catalog/list', { signal }).then(draw, () => {});
  return h('details', { class: 'card' }, h('summary', null, t('Ready-made apps from a list of your own', 'Kendi listenizden hazır uygulamalar')), box);
}
