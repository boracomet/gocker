// A version that was tried in one app goes live in another one of the same code, without being built again.
import { get, post } from '../api.js';
import { t } from '../i18n.js';
import { h, btn, note, form, field, fill, dialog } from '../ui.js';
import { go } from '../main.js';
import { deployTitle } from '../parts.js';

// promoteTo returns what makes the button of a version, or null when no other app could take it over.
export async function promoteTo(a, signal) {
  if (a.source !== 'git' || a.driver !== 'docker' || a.preview.of) return null;
  const { items } = await get(`/apps/${a.id}/targets`, { signal });
  if (!items.length) return null;
  return (d) => btn(t('Put live in another app', 'Başka bir uygulamada yayınla'), () => ask(d, items), { kind: 's' });
}

function ask(d, items) {
  const about = h('div'), look = (id) => {
    const keys = items.find((x) => x.id === id).differs;
    fill(about, keys.length > 0 && note('warn', t('These variables have another value there: {0}. What was written into this version while it was built stays as it is, such as addresses inside web pages. Variables the app reads when it starts are those of the other app.', 'Şu değişkenlerin orada başka bir değeri var: {0}. Bu sürüm hazırlanırken içine yazılanlar, örneğin web sayfalarındaki adresler, olduğu gibi kalır. Uygulamanın başlarken okuduğu değişkenler ise öteki uygulamanınkilerdir.', keys.join(', '))));
  };
  look(items[0].id);
  return dialog(t('Put this version live in another app', 'Bu sürümü başka bir uygulamada yayınla'), (close) => form({ label: t('Put it live', 'Yayına al'), footClass: 'dlg-foot', cancel: () => close(), onsubmit: async (v) => {
    const r = await post(`/apps/${v.to}/promote`, { deploymentId: d.id });
    close();
    go(`/apps/${v.to}/versions/${r.deployment.id}`);
  } },
  h('p', { class: 'muted' }, t('“{0}” is not built again: visitors get exactly what you tried here. The other app keeps its own variables, addresses and data.', '“{0}” yeniden hazırlanmaz: ziyaretçiler tam olarak burada denediğinizi alır. Öteki uygulamanın değişkenleri, adresleri ve verileri kendisinde kalır.', deployTitle(d))),
  field('to', t('App', 'Uygulama'), { options: items.map((x) => [x.id, x.name]), onchange: (e) => look(e.target.value) }),
  about));
}
