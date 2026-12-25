// Certificates people bring along themselves, and who gives out all others.
import { post, put, del } from '../api.js';
import { t, tx, dateTime } from '../i18n.js';
import { h, fill, btn, card, note, form, field, confirm, status, toast } from '../ui.js';
import { icon } from '../icons.js';

export default (c, refresh) => [own(c, refresh), authority(c.authority, refresh)];

function own(c, refresh) {
  const box = h('div');
  const closed = () => fill(box, btn(t('Add a certificate', 'Sertifika ekle'), open, { kind: 's' }));
  const open = () => fill(box, form({ label: t('Add', 'Ekle'), cancel: closed, onsubmit: async (v) => {
    await post('/certificates', { certificate: v.certificate, key: v.key });
    toast(t('Added', 'Eklendi'));
    refresh();
  } },
  field('certificate', t('Certificate', 'Sertifika'), { rows: 6, mono: true, required: true, placeholder: '-----BEGIN CERTIFICATE-----', help: t('The whole text, with every certificate the authority gave you (the chain).', 'Metnin tamamı, kurumun size verdiği bütün sertifikalarla (zincirle) birlikte.') }),
  field('key', t('Private key', 'Özel anahtar'), { rows: 6, mono: true, autocomplete: 'off', placeholder: '-----BEGIN PRIVATE KEY-----', help: t('Kept encrypted. Gocker never shows it again.', 'Şifreli saklanır. Gocker onu bir daha göstermez.') })));
  const remove = async (x) => {
    if (!await confirm(t('Remove this certificate?', 'Bu sertifika kaldırılsın mı?'), t('Gocker then tries to get one by itself for these names: {0}. Until it has one, visitors cannot open them safely.', 'Gocker bundan sonra şu adlar için kendisi sertifika almayı dener: {0}. Alana kadar ziyaretçiler onları güvenli biçimde açamaz.', x.names.join(', ')), t('Remove', 'Kaldır'), { danger: true })) return;
    await del('/certificates/' + x.id);
    refresh();
  };
  closed();
  return card(t('Your own certificates', 'Kendi sertifikalarınız'), h('div', { class: 'stack' },
    h('p', { class: 'muted' }, t('Gocker gets certificates by itself. Add one here only if your company gives you its own, or for names nobody can check from the internet. It is used for every name in it.', 'Gocker sertifikaları kendisi alır. Yalnızca şirketiniz size kendi sertifikasını veriyorsa ya da internetten kontrol edilemeyen adlar için buraya ekleyin. İçindeki her ad için kullanılır.')),
    c.items.length > 0 && h('div', { class: 'list' }, c.items.map((x) => h('div', { style: 'padding-inline:0' }, icon('lock'),
      h('div', { class: 'grow break' }, x.names.join(', '), h('div', { class: 'small muted' }, [x.issuer, x.endsAt > 0 && t('until {0}', 'bitiş: {0}', dateTime(x.endsAt))].filter(Boolean).join(' · ')), tx(x.note) && h('div', { class: 'small muted' }, tx(x.note))),
      tx(x.problem) && status('warn', tx(x.problem)), btn(t('Remove', 'Kaldır'), () => remove(x), { kind: 's quiet' })))),
    c.items.length > 0 && h('p', { class: 'small muted' }, t('To renew one, add the new one. It takes the place of the old one when it has the same names.', 'Yenilemek için yenisini ekleyin. Adları aynıysa eskisinin yerini alır.')),
    box));
}

function authority(a, refresh) {
  const box = h('div');
  const save = async (body) => { await put('/certificates/authority', body); toast(t('Saved', 'Kaydedildi')); refresh(); };
  const back = async () => { if (await confirm(t("Back to Let's Encrypt?", "Let's Encrypt’e dönülsün mü?"), t('Certificates that work stay until they have to be renewed.', 'Çalışan sertifikalar yenilenmeleri gerekene kadar kalır.'), t('Change', 'Değiştir'))) await save({ url: '', keyId: '', key: '', root: '' }); };
  const closed = () => fill(box, h('div', { class: 'row' }, btn(a.url ? t('Change', 'Değiştir') : t('Use another authority', 'Başka bir kurum kullan'), open, { kind: 's' }), a.url && btn(t("Back to Let's Encrypt", "Let's Encrypt’e dön"), back, { kind: 's quiet' })));
  const open = () => fill(box, form({ class: 'narrow', label: t('Try and save', 'Dene ve kaydet'), cancel: closed, onsubmit: (v) => save({ url: v.url, keyId: v.keyId, key: v.key || (v.keyId ? null : ''), root: v.root }) },
    field('url', t('Address of its ACME directory', 'ACME dizininin adresi'), { type: 'url', mono: true, required: true, value: a.url, placeholder: 'https://ca.example.com/acme/directory', help: t('Gocker signs up there, accepts its terms and tells it the e-mail address above.', 'Gocker oraya kaydolur, koşullarını kabul eder ve yukarıdaki e-posta adresini bildirir.') }),
    field('keyId', t('ID of the account key', 'Hesap anahtarının kimliği'), { mono: true, value: a.keyId, autocomplete: 'off', help: t('Only if the authority gave you one. It often says “EAB” or “Key ID”.', 'Yalnızca kurum size verdiyse. Çoğunlukla “EAB” ya da “Key ID” diye geçer.') }),
    field('key', t('Account key', 'Hesap anahtarı'), { type: 'password', autocomplete: 'off', help: a.keyId ? t('Leave it empty to keep the one from before.', 'Öncekini korumak için boş bırakın.') : t('It often says “HMAC key”. Kept encrypted.', 'Çoğunlukla “HMAC key” diye geçer. Şifreli saklanır.') }),
    field('root', t('Root certificate', 'Kök sertifika'), { rows: 4, mono: true, value: a.root, placeholder: '-----BEGIN CERTIFICATE-----', help: t('Only for the authority of your own company, if this machine does not know it.', 'Yalnızca kendi şirketinizin kurumu için, bu makine onu tanımıyorsa.') })));
  closed();
  return card(t('Who gives out the certificates', 'Sertifikaları kim veriyor'), h('div', { class: 'stack' },
    a.url ? h('p', { class: 'mono break' }, a.url) : h('p', { class: 'muted' }, t("Let's Encrypt, free of charge. A company can use its own authority, or another one that speaks ACME.", "Let's Encrypt, ücretsiz. Bir şirket kendi kurumunu ya da ACME konuşan başka bir kurumu kullanabilir.")),
    a.url && note('info', a.root ? t("Servers that receive their visitors themselves do not know this root certificate. They go on with Let's Encrypt.", "Ziyaretçilerini kendileri karşılayan sunucular bu kök sertifikayı tanımaz. Onlar Let's Encrypt ile devam eder.") : t("Servers that receive their visitors themselves ask this authority too. If it refuses them, they go on with Let's Encrypt.", "Ziyaretçilerini kendileri karşılayan sunucular da bu kuruma başvurur. Kurum onları reddederse Let's Encrypt ile devam ederler.")),
    box));
}
