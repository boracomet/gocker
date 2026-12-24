// gocker.yaml: the settings an app brings along with its code.
import { get } from '../api.js';
import { t } from '../i18n.js';
import { h, fill, btn, card, copy, dialog } from '../ui.js';

export const fromFile = () => h('div', { class: 'help muted' }, t('Comes from gocker.yaml in the code. Change it there.', 'Koddaki gocker.yaml dosyasından geliyor. Orada değiştirin.'));

// keepFromFile closes the fields of a form that the file decides.
export function keepFromFile(a, form) {
  for (const name of a.fromFile) {
    const e = form.querySelector(`[name="${name}"]`);
    if (!e) continue;
    e.disabled = true;
    if (e.closest('.field')) fill(e.closest('.field').lastChild, fromFile());
    else e.closest('.check').lastChild.append(fromFile());
  }
  return form;
}

export function appFileCard(a) {
  const show = async () => {
    const { text, hidden } = await get(`/apps/${a.id}/file`);
    const empty = text.trim() === '{}';
    dialog('gocker.yaml', () => h('div', { class: 'stack' },
      empty ? h('p', null, t('Everything is set the usual way, so there is nothing to write down yet.', 'Her şey olağan ayarda, bu yüzden şimdilik yazılacak bir şey yok.'))
        : [h('p', { class: 'muted' }, a.rootDir ? t('Save this as gocker.yaml in the folder {0} of your code.', 'Bunu kodunuzdaki {0} klasörüne gocker.yaml adıyla kaydedin.', a.rootDir) : t('Save this as gocker.yaml at the top of your code.', 'Bunu kodunuzun en üst klasörüne gocker.yaml adıyla kaydedin.')),
          h('textarea', { class: 'input mono', rows: Math.min(18, text.split('\n').length + 1), readonly: true, 'aria-label': 'gocker.yaml', value: text }),
          h('div', null, btn(t('Copy', 'Kopyala'), () => copy(text), { icon: 'copy', kind: 's' }))],
      hidden.length > 0 && h('p', { class: 'small muted' }, t('These variables stay in the panel, because they are secret, shared or from the project: {0}', 'Şu değişkenler gizli, ortak ya da projeden geldiği için panelde kalır: {0}', hidden.join(', ')))), { wide: true });
  };
  return card(t('Settings in the code', 'Ayarlar kodun içinde'), h('div', { class: 'between' },
    h('p', { class: 'muted' }, a.fromFile.length > 0
      ? t('The version that is online brings some of its settings along in the file gocker.yaml. They are closed here. When you go back to an older version, it uses the file it was built with.', 'Yayındaki sürüm ayarlarının bir kısmını gocker.yaml dosyasıyla yanında getiriyor. Onlar burada kapalı. Eski bir sürüme dönerseniz o sürüm kendi dosyasını kullanır.')
      : t('Optional. Put a file named gocker.yaml next to your code, and commands, port, variables and storage travel with it. What stands there counts more than this page. Gocker can write it for you from what is set now.', 'İsteğe bağlı. Kodunuzun yanına gocker.yaml adında bir dosya koyarsanız komutlar, port, değişkenler ve depolama kodla birlikte gelir. Orada yazan, bu sayfadakinden önce gelir. Gocker bu dosyayı şimdiki ayarlarınızdan hazırlayabilir.')),
    btn(t('Show the file', 'Dosyayı göster'), show, { kind: 's' })));
}
