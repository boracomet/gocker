// A second app with the settings of the first, for trying something out.
import { post } from '../api.js';
import { t } from '../i18n.js';
import { h, btn, card, note, form, field, dialog } from '../ui.js';
import { go } from '../main.js';
import { environmentField } from './projects.js';

export function copyCard(a, projects) {
  const make = () => {
    const other = projects.flatMap((p) => p.environments).find((e) => e.projectId === a.projectId && e.id !== a.environmentId && e.level === 'manage');
    return dialog(t('Make a copy of {0}', '{0} için bir kopya', a.name), (close) => form({ label: t('Make the copy', 'Kopyayı oluştur'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
    const r = await post(`/apps/${a.id}/copy`, { name: v.name, environmentId: v.environmentId || '', branch: v.branch || '' });
    close();
    go(`/apps/${r.item.id}/variables`);
  } },
  field('name', t('Name', 'Ad'), { value: `${a.name} ${other?.name || t('test', 'test')}`.slice(0, 60), maxlength: 60 }),
  environmentField(projects, other?.id || ''),
  a.source === 'git' && field('branch', t('Branch', 'Dal'), { value: a.branch, mono: true, help: t('Another branch if you want to try newer code.', 'Daha yeni bir kodu denemek istiyorsanız başka bir dal yazın.') }),
  h('p', { class: 'small muted' }, t('It gets the settings, variables, files and password of this app, but no domains, no scheduled tasks and none of its data. Search engines are asked to leave it out. It does not start by itself.', 'Bu uygulamanın ayarlarını, değişkenlerini, dosyalarını ve parolasını alır; alan adlarını, zamanlanmış görevlerini ve verilerini almaz. Arama motorlarından onu listelememeleri istenir. Kendiliğinden başlamaz.'))));
  };
  return card(t('A copy for tests', 'Denemek için bir kopya'), h('div', { class: 'between' }, h('p', { class: 'muted' }, t('A second app with the same settings. Change whatever you like there; this one stays as it is.', 'Aynı ayarlarla ikinci bir uygulama. Orada istediğinizi değiştirin, bu uygulama olduğu gibi kalır.')), btn(t('Make a copy', 'Kopya oluştur'), make, { kind: 's' })));
}

// copyNote says what to look at before a copy starts for the first time. reaches: the variables that lead to other apps.
export function copyNote(a, reaches) {
  if (a.latest) return null;
  const to = [...new Set(reaches.map((r) => r.app))];
  return note(to.length ? 'warn' : 'info', h('strong', null, t('This app has not started yet.', 'Bu uygulama henüz başlamadı.')),
    to.length ? [h('p', null, t('Some of its variables lead to other apps. If you leave them, it works with the same data as those:', 'Bazı değişkenleri başka uygulamalara gidiyor. Böyle bırakırsanız onlarla aynı verileri kullanır:')), h('ul', { style: 'margin:.3rem 0;padding-left:1.2rem' }, to.map((app) => h('li', null, h('strong', null, app), ': ', h('span', { class: 'mono break' }, reaches.filter((r) => r.app === app).map((r) => r.key).join(', ')))))]
      : h('p', null, t('Look through its variables: a copy still has the addresses and keys of the app it was made from.', 'Değişkenlerine bir göz atın: bir kopyada, alındığı uygulamanın adresleri ve anahtarları durur.')),
    h('p', null, t('When everything is right, publish it with the button above.', 'Her şey doğruysa yukarıdaki düğmeyle yayınlayın.')));
}
