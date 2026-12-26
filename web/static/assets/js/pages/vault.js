// The store in which a company keeps its secrets. Shared variables can take their value from it.
import { put, post, del } from '../api.js';
import { t, tx, dateTime } from '../i18n.js';
import { h, fill, btn, card, form, field, dialog, confirm, status, toast, command } from '../ui.js';

const names = { vault: 'HashiCorp Vault / OpenBao', aws: 'AWS Secrets Manager', azure: 'Azure Key Vault', doppler: 'Doppler', google: 'Google Secret Manager', infisical: 'Infisical' };
const policy = '{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"secretsmanager:GetSecretValue","Resource":"arn:aws:secretsmanager:REGION:ACCOUNT:secret:NAME-??????"}]}';

// place says how a secret is named in the connected store.
export function place(kind) {
  const json = t('If the value is JSON, add # and the name of the field.', 'Değer JSON ise # ve alanın adını ekleyin.');
  return {
    aws: { placeholder: 'prod/blog#password', help: [t('The name of the secret, or its ARN.', 'Gizli bilginin adı ya da ARN değeri.'), ' ', json] },
    azure: { placeholder: 'blog-password', help: [t('The name of the secret.', 'Gizli bilginin adı.'), ' ', json] },
    doppler: { placeholder: 'SMTP_PASSWORD', help: [t('The name of the secret.', 'Gizli bilginin adı.'), ' ', json] },
    google: { placeholder: 'blog-password', help: [t('The name of the secret. Gocker reads its latest version.', 'Gizli bilginin adı. Gocker en son sürümünü okur.'), ' ', json] },
    infisical: { placeholder: 'web/SMTP_PASSWORD', help: [t('The folder, if there is one, and the name of the secret.', 'Varsa klasör ve gizli bilginin adı.'), ' ', json] },
  }[kind] || { placeholder: 'secret/blog#password', help: t('The path, then # and the name of the field.', 'Yolu, ardından # ve alanın adı.') };
}

// guide is where people get a key that may read and nothing else.
const guide = {
  vault: () => [t('Write a policy that may only read the paths your apps need, and create a renewable token with it. Gocker makes such a token last longer by itself.', 'Yalnızca uygulamalarınızın gerek duyduğu yolları okuyabilen bir ilke yazın ve onunla yenilenebilir bir anahtar oluşturun. Gocker böyle bir anahtarın süresini kendisi uzatır.')],
  aws: () => [
    [t('Open IAM in AWS and create this policy. Put in your region, the number of your account and the name of the secret.', "AWS'de IAM'i açıp bu ilkeyi oluşturun. Bölgenizi, hesap numaranızı ve gizli bilginin adını yazın."), command(policy, t('It may read this one secret and nothing else', 'Yalnızca bu gizli bilgiyi okuyabilir'))],
    t('Create a user without access to the console, give it this policy, and create an access key for it.', 'Konsola erişimi olmayan bir kullanıcı oluşturun, ona bu ilkeyi verin ve onun için bir erişim anahtarı oluşturun.'),
    t('Is the secret encrypted with a KMS key of your own? Then the user also needs kms:Decrypt for that key.', "Gizli bilgi kendi KMS anahtarınızla mı şifreli? O zaman kullanıcıya o anahtar için kms:Decrypt izni de gerekir.")],
  azure: () => [
    t('In Microsoft Entra ID, open App registrations and create one. Copy its application ID and the directory ID.', "Microsoft Entra ID'de App registrations bölümünü açıp bir kayıt oluşturun. Uygulama kimliğini (application ID) ve dizin kimliğini (directory ID) kopyalayın."),
    t('Under Certificates & secrets create a client secret and copy its value. Note the day it runs out: Gocker cannot see that day.', 'Certificates & secrets altında bir client secret oluşturup değerini kopyalayın. Süresinin dolacağı günü not edin: Gocker o günü göremez.'),
    t('In the key vault, open Access control (IAM) and give this app the role Key Vault Secrets User. It can only read secrets.', 'Anahtar kasasında Access control (IAM) bölümünü açın ve bu uygulamaya Key Vault Secrets User rolünü verin. Bu rol gizli bilgileri yalnızca okuyabilir.')],
  doppler: () => [
    t('Open your project in Doppler, choose the config, then Access, and generate a service token. Do not give it write access.', "Doppler'da projenizi açın, yapılandırmayı (config) seçin, sonra Access altında bir service token oluşturun. Ona yazma izni vermeyin."),
    t('The token opens this one config and no other.', 'Bu anahtar yalnızca bu yapılandırmayı açar.')],
  google: () => [
    t('In Google Cloud, open the project that holds the secrets and create a service account there. Give it no role in the project.', "Google Cloud'da gizli bilgilerin bulunduğu projeyi açıp orada bir hizmet hesabı oluşturun. Ona projede hiçbir rol vermeyin."),
    t('Open the secret in Secret Manager and give the service account the role Secret Manager Secret Accessor under Permissions. Repeat this for every secret your apps need.', "Secret Manager'da gizli bilgiyi açın ve Permissions altında hizmet hesabına Secret Manager Secret Accessor rolünü verin. Bunu uygulamalarınıza gereken her gizli bilgi için yineleyin."),
    t('Create a key of the type JSON for the service account and paste the whole file here.', 'Hizmet hesabı için JSON türünde bir anahtar oluşturun ve dosyanın tamamını buraya yapıştırın.')],
  infisical: () => [
    t('In Infisical, create a machine identity under Access Control with Universal Auth, and add a client secret to it.', "Infisical'da Access Control altında Universal Auth kullanan bir makine kimliği (machine identity) oluşturun ve ona bir client secret ekleyin."),
    t('Add the identity to your project with a role that may only read, such as Viewer.', 'Kimliği projenize yalnızca okuyabilen bir rolle ekleyin, örneğin Viewer.'),
    t('Copy the ID of the project from its settings.', 'Projenin kimliğini (ID) ayarlarından kopyalayın.')],
};

export function vaultCard(v, refresh) {
  const edit = () => dialog(t('Connect a vault', 'Kasa bağla'), (close) => {
    const box = h('div', { class: 'stack' });
    let trying = false, first = true;
    const show = (kind) => {
      const old = v.connected && v.kind === kind ? v : {}, kept = !!old.kind;
      const text = (name, label, o) => field(name, label, { mono: true, required: true, autocomplete: 'off', value: old[name] || '', ...o });
      const key = (label, o) => field('token', label, { mono: true, type: 'password', required: !kept, autocomplete: 'off', placeholder: kept ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : '', help: t('Stored encrypted on this machine.', 'Bu makinede şifreli saklanır.'), ...o });
      const steps = guide[kind]();
      fill(box, h('details', { open: !kept }, h('summary', null, t('Where do I get the key?', 'Anahtarı nereden alırım?')), h('ol', { class: 'steps' }, steps.map((s) => h('li', null, h('div', { class: 'stack-s' }, [s].flat().map((x) => typeof x === 'string' ? h('p', { class: 'muted' }, x) : x)))))),
        {
          vault: () => [text('address', t('Address', 'Adres'), { placeholder: 'https://vault.example.com:8200' }), key(t('Token', 'Anahtar')), text('namespace', t('Namespace, if you use them', 'Ad alanı, kullanıyorsanız'), { required: false })],
          aws: () => [text('region', t('Region', 'Bölge'), { placeholder: 'eu-central-1' }), text('id', t('Access key ID', 'Erişim anahtarı kimliği (access key ID)'), { placeholder: 'AKIA…' }), key(t('Secret access key', 'Gizli erişim anahtarı (secret access key)'))],
          azure: () => [text('address', t('Name of the key vault', 'Anahtar kasasının adı'), { placeholder: 'my-company' }), text('tenant', t('Directory (tenant) ID', 'Dizin (tenant) kimliği')), text('id', t('Application (client) ID', 'Uygulama (client) kimliği')), key(t('Client secret, its value', 'İstemci gizli anahtarının (client secret) değeri'))],
          doppler: () => [key(t('Service token', 'Hizmet anahtarı (service token)'), { placeholder: kept ? t('hidden, type to replace', 'gizli, değiştirmek için yazın') : 'dp.st.…' })],
          google: () => [key(t('Key file of the service account (JSON)', 'Hizmet hesabının anahtar dosyası (JSON)'), { type: undefined, rows: 5 })],
          infisical: () => [text('address', t('Address', 'Adres'), { value: old.address || 'https://app.infisical.com', help: t('Europe: https://eu.infisical.com. Or the address of your own.', 'Avrupa: https://eu.infisical.com. Ya da kendi sunucunuzun adresi.') }), text('project', t('Project ID', 'Proje kimliği')), text('environment', t('Environment', 'Ortam'), { placeholder: 'prod' }), text('id', t('Client ID', 'İstemci kimliği (client ID)')), key(t('Client secret', 'İstemci gizli anahtarı (client secret)'))],
        }[kind](),
        field('source', t('A secret to try, if you like', 'Denemek için bir gizli bilgi, isterseniz'), { mono: true, autocomplete: 'off', ...place(kind) }));
      if (!first) box.querySelector('input,textarea')?.focus();
      first = false;
    };
    const kind = v.kind || 'vault';
    show(kind);
    const f = form({ label: t('Connect', 'Bağla'), footClass: 'dlg-foot', cancel: () => close(),
      extra: btn(t('Try it', 'Dene'), () => { trying = true; f.requestSubmit(); }),
      onsubmit: async (all) => {
        const only = trying;
        trying = false;
        const { source, ...rest } = all;
        if (only || source.trim()) {
          const { read } = await post('/vault/try', all);
          if (only) { toast(read ? t('It works. Gocker may read this secret.', 'Çalışıyor. Gocker bu gizli bilgiyi okuyabiliyor.') : t('The key works. Type a secret to see whether Gocker may read it.', 'Anahtar çalışıyor. Gocker\'ın okuyup okuyamadığını görmek için bir gizli bilgi yazın.')); return; }
        }
        await put('/vault', rest);
        close(); toast(t('Connected', 'Bağlı')); refresh();
      } },
      field('kind', t('Where does your company keep its secrets?', 'Şirketiniz gizli bilgilerini nerede tutuyor?'), { options: Object.entries(names), value: kind, onchange: (e) => show(e.target.value) }), box);
    return f;
  });
  const off = async () => { if (await confirm(t('Disconnect the vault?', 'Kasa bağlantısı kesilsin mi?'), t('Gocker forgets its address and token. Nothing changes in the vault.', 'Gocker adresini ve anahtarını unutur. Kasada hiçbir şey değişmez.'), t('Disconnect', 'Bağlantıyı kes'), { danger: true })) { await del('/vault'); refresh(); } };
  return card(t('Vault', 'Kasa'), h('div', { class: 'stack' }, h('p', { class: 'muted' }, t('Does your company keep its secrets in a store such as HashiCorp Vault, AWS Secrets Manager, Azure Key Vault, Google Secret Manager, Doppler or Infisical? A shared variable can take its value from there. Gocker reads it again for every new version, and keeps the last value in case the store is away. One store can be connected at a time.', 'Şirketiniz gizli bilgilerini HashiCorp Vault, AWS Secrets Manager, Azure Key Vault, Google Secret Manager, Doppler ya da Infisical gibi bir yerde mi tutuyor? Ortak bir değişken değerini oradan alabilir. Gocker onu her yeni sürümde yeniden okur, oraya ulaşılamazsa diye son değeri saklar. Aynı anda tek bir yer bağlanabilir.')),
    v.connected && h('div', { class: 'stack-xs' }, tx(v.problem) ? status('bad', tx(v.problem)) : status('ok', t('Connected', 'Bağlı')), h('div', { class: 'small muted break' }, [names[v.kind], v.address || v.region, v.environment].filter(Boolean).join(' · ')),
      v.runsOutAt > 0 && !v.renewable && h('div', { class: 'small' }, t('The token runs out on {0}. Put in a new one before that.', 'Anahtarın süresi {0} tarihinde doluyor. Ondan önce yenisini girin.', dateTime(v.runsOutAt)))),
    h('div', { class: 'row' }, btn(v.connected ? t('Change', 'Değiştir') : t('Connect', 'Bağla'), edit, { icon: v.connected ? '' : 'key' }), v.connected && btn(t('Disconnect', 'Bağlantıyı kes'), off, { kind: 'quiet' }))));
}
