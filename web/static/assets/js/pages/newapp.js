// The "new app" wizard: what → which one → a few details, everything else has a sensible answer.
import { get, post } from '../api.js';
import { t, tx, bytes } from '../i18n.js';
import { h, fill, btn, head, note, form, field, check, choices, empty, skeleton, values } from '../ui.js';
import { icon } from '../icons.js';
import { state, can, go } from '../main.js';
import { envEditor, noPort, publicOnly } from '../parts.js';

export default async function newapp({ query, signal }) {
  const [drivers, repos, catalog, places] = await Promise.all([get('/drivers', { signal }), get('/repos', { signal }), get('/catalog', { signal }), get('/places', { signal }).then((r) => r.items)]);
  const here = drivers.items.find((d) => d.name === 'docker'), far = places.filter((p) => p.ready), docker = here?.available || !far.length ? here : { available: true }, from = state.info.canCreateFrom;
  const usable = repos.items.filter((r) => r.level !== 'view');
  const body = h('div', { class: 'stack-l' });
  const back = (label, fn) => h('div', null, btn(label, fn, { kind: 'quiet s', icon: 'back' }));

  function start() {
    fill(body,
      !docker?.available && h('div', null, note('warn', h('strong', null, tx(docker?.problem) || t('Docker was not found.', 'Docker bulunamadı.')), h('p', null, tx(docker?.fix)), docker?.helpUrl && h('a', { href: docker.helpUrl, target: '_blank', rel: 'noopener' }, t('How to install it', 'Nasıl kurulur')), from.process && h('p', null, t('You can still run your own code directly on this machine.', 'Kendi kodunuzu yine de doğrudan bu makinede çalıştırabilirsiniz.')))),
      choices('what', t('What do you want to put online?', 'Neyi yayına almak istiyorsunuz?'), [
        { value: 'git', icon: 'github', title: t('My own code', 'Kendi kodum'), text: t('From GitHub. New code goes online by itself.', "GitHub'dan. Yeni kod kendiliğinden yayına çıkar."), disabled: !docker?.available && !from.process },
        { value: 'app', icon: 'rocket', title: t('A ready-made app', 'Hazır bir uygulama'), text: t('WordPress, n8n and others, one click.', 'WordPress, n8n ve diğerleri, tek tıkla.'), disabled: !docker?.available },
        { value: 'database', icon: 'database', title: t('A database', 'Bir veritabanı'), text: 'PostgreSQL, MySQL, Redis, MongoDB', disabled: !docker?.available },
        { value: 'image', icon: 'box', title: t('A container image', 'Bir konteyner imajı'), text: t('If you already have one, like nginx:1.29.', 'Elinizde hazır varsa, örneğin nginx:1.29.'), disabled: !docker?.available },
      ], null, (v) => ({ git, image, app: () => shelf('app'), database: () => shelf('database') })[v]()));
  }

  // Where it runs is only a question when there is more than one machine.
  const machine = (value, process) => far.length > 0 && field('serverId', t('Machine', 'Makine'), { value, options: [...(here?.available || process ? [['', t('This machine', 'Bu makine')]] : []), ...far.map((p) => [p.id, p.name])] });
  const at = (v) => v.serverId || '';
  const created = (r) => go(`/apps/${r.item.id}/versions/${r.deployment.id}`);

  function shelf(category) {
    fill(body, back(t('Back', 'Geri'), start), h('div', { class: 'grid' }, catalog.items.filter((x) => x.category === category).map((x) => h('button', { class: 'card stack-s', type: 'button', onclick: () => template(x) }, h('span', { class: 'row', style: 'flex-wrap:nowrap' }, h('span', { class: 'tile warm' }, icon(x.icon)), h('strong', null, x.name)), h('span', { class: 'muted small' }, tx(x.description)), x.memoryMb > 0 && h('span', { class: 'faint small' }, t('needs about {0} of memory', 'yaklaşık {0} bellek ister', bytes(x.memoryMb * 1048576)))))));
  }

  function template(x) {
    const must = x.fields.filter((f) => !f.generated && !f.default), rest = x.fields.filter((f) => f.generated || f.default);
    const draw = (f) => field('v_' + f.key, tx(f.label), { type: f.secret ? 'password' : 'text', autocomplete: 'off', value: f.default || '', help: tx(f.help) || (f.generated ? t('Leave it empty: Gocker makes a strong one.', 'Boş bırakın: Gocker güçlü bir değer üretir.') : ''), placeholder: f.generated ? t('made for you', 'sizin için üretilir') : '' });
    fill(body, back(t('Choose another one', 'Başka birini seç'), () => shelf(x.category)), h('section', { class: 'card' }, h('h2', null, x.name), form({ class: 'narrow', label: t('Start it', 'Başlat'), names: Object.fromEntries(x.fields.map((f) => [f.key, 'v_' + f.key])), onsubmit: async (v) => {
      const env = x.fields.filter((f) => v['v_' + f.key]).map((f) => ({ key: f.key, value: v['v_' + f.key], secret: f.secret }));
      created(await post('/apps', { name: v.name, source: 'template', templateId: x.id, env, serverId: at(v) }));
    } }, h('p', { class: 'muted' }, tx(x.description)), field('name', t('Name', 'Ad'), { value: x.name, maxlength: 60 }), machine(), must.map(draw), rest.length > 0 && h('details', null, h('summary', null, t('More settings', 'Diğer ayarlar')), h('div', { class: 'form' }, rest.map(draw))))));
  }

  function image() {
    const env = envEditor(), [port, web] = portAndWeb(80);
    fill(body, back(t('Back', 'Geri'), start), h('section', { class: 'card' }, h('h2', null, t('A container image', 'Bir konteyner imajı')), form({ class: 'narrow', label: t('Publish', 'Yayınla'), onsubmit: async (v) => created(await post('/apps', { name: v.name, source: 'image', image: v.image.trim(), serverId: at(v), port: v.port, web: v.web, env: env.get() })) },
      field('image', t('Image', 'İmaj'), { mono: true, placeholder: 'nginx:1.29', help: t('From Docker Hub, or a full address like ghcr.io/you/app:1.0. ', "Docker Hub'dan ya da ghcr.io/siz/uygulama:1.0 gibi tam adres. ") + publicOnly() }), field('name', t('Name', 'Ad'), { maxlength: 60 }), machine(), port, web, h('details', null, h('summary', null, t('Variables', 'Değişkenler')), env.el))));
  }

  function git() {
    if (!usable.length) return fill(body, back(t('Back', 'Geri'), start), h('div', { class: 'card' }, empty(t('No code connected yet', 'Henüz bağlı kod yok'), can('repos.manage') ? t('Connect GitHub once, then pick a repository here.', "GitHub'ı bir kez bağlayın, sonra buradan bir depo seçin.") : t('Ask an administrator to give your role a repository.', 'Bir yöneticiden rolünüze bir depo vermesini isteyin.'), can('repos.manage') && btn(t('Connect GitHub', "GitHub'ı bağla"), null, { href: '#/repos', kind: 'primary', icon: 'github' }), true)));
    const wanted = usable.find((r) => r.id === query.get('repo'));
    const details = h('div', { class: 'stack-l' });
    const pick = field('repoId', t('Repository', 'Depo'), { value: wanted?.id, options: [['', t('Choose…', 'Seçin…')], ...usable.map((r) => [r.id, r.fullName])], onchange: (e) => branches(e.target.value) });
    fill(body, back(t('Back', 'Geri'), start), h('section', { class: 'card stack' }, h('div', { style: 'max-width:560px' }, pick), details));
    let turn = 0; // only the newest question may draw
    async function branches(id) {
      const my = ++turn, repo = usable.find((r) => r.id === id);
      if (!repo) return fill(details);
      fill(details, skeleton());
      try {
        const b = await get(`/repos/${id}/branches`, { signal });
        if (my !== turn) return;
        const names = b.items.map((x) => x.name);
        const main = b.defaultBranch || repo.defaultBranch; // the first is what GitHub says now
        inspect(repo, names.includes(main) ? main : names[0], names, '');
      } catch (e) { if (my === turn && e.name !== 'AbortError') fill(details, note('bad', e.message)); }
    }
    // kept: what was already typed, so another branch or folder does not throw it away.
    async function inspect(repo, branch, names, dir, kept = {}) {
      const my = ++turn;
      if (!branch) return fill(details, note('warn', t('This repository has no code yet. Push something first.', 'Bu depoda henüz kod yok. Önce bir şeyler gönderin.')));
      fill(details, h('p', { class: 'muted' }, t('Looking at the code…', 'Koda bakılıyor…')), skeleton());
      let found, problem;
      try { found = await get(`/repos/${repo.id}/inspect?branch=${encodeURIComponent(branch)}&dir=${encodeURIComponent(dir)}`, { signal }); } catch (e) { if (e.name === 'AbortError') return; problem = e.message; found = { notes: [] }; }
      if (my !== turn) return;
      const process = !docker?.available, env = kept.env || envEditor([], false, !process), old = kept.values || {};
      const again = (o) => inspect(repo, o.branch ?? branch, names, o.dir ?? dir, { env, values: values(details.querySelector('form')) });
      const driver = old.driver ?? (process ? 'process' : 'docker'), [port, web] = portAndWeb(found.port || 3000, old), told = h('div');
      // The first note about a Dockerfile only repeats that it is used.
      const notes = found.notes.slice(found.dockerfile ? 1 : 0).map((n) => h('p', { class: 'small' }, tx(n)));
      const how = h('div', { class: 'form' }, // only for containers
        field('buildMethod', t('How it is built', 'Nasıl hazırlansın'), { value: found.dockerfile ? 'dockerfile' : 'auto', options: [['auto', t('Gocker decides', 'Gocker karar versin')], ['dockerfile', t('With my Dockerfile', "Benim Dockerfile'ımla")]] }),
        field('dockerfile', 'Dockerfile', { mono: true, value: 'Dockerfile' }));
      const more = h('details', { open: !found.detected && !found.dockerfile }, h('summary', null, t('Advanced', 'Gelişmiş')), h('div', { class: 'form' },
        field('rootDir', t('Folder', 'Klasör'), { mono: true, value: dir, placeholder: 'apps/web', help: t('Only if the app is not at the top of the repository.', 'Yalnızca uygulama deponun en üstünde değilse.'), onchange: (e) => again({ dir: e.target.value.trim() }) }),
        from.process ? field('driver', t('Where it runs', 'Nerede çalışsın'), { value: driver, options: [...(docker?.available ? [['docker', t('In a container (safer)', 'Konteynerde (daha güvenli)')]] : []), ['process', t('Directly on this machine', 'Doğrudan bu makinede')]], onchange: (e) => tell(e.target.value) }) : h('input', { type: 'hidden', name: 'driver', value: 'docker' }),
        how, field('buildCmd', t('Build command', 'Hazırlama komutu'), { mono: true, value: old.buildCmd, placeholder: found.buildCmd || '', help: t('Empty = we choose it.', 'Boş = biz seçeriz.') }), field('runCmd', t('Start command', 'Başlatma komutu'), { mono: true, value: old.runCmd, placeholder: found.runCmd || '' })));
      const place = machine(old.serverId, process);
      const tell = (where) => {
        how.hidden = where === 'process';
        if (place) place.hidden = where === 'process'; // without a container it runs where the panel is
        const unused = found.dockerfile && where === 'process'; // a Dockerfile only works in a container
        if (unused) more.open = true;
        fill(told, problem ? note('warn', problem)
          : unused ? note('warn', h('strong', null, t('This project has a Dockerfile, and that needs Docker.', 'Bu projenin bir Dockerfile dosyası var ve bunun için Docker gerekir.')), h('p', null, t('To run it directly on this machine, type its start command below, under Advanced.', 'Doğrudan bu makinede çalıştırmak için başlatma komutunu aşağıda, Gelişmiş bölümüne yazın.')), notes)
            : found.detected || found.dockerfile ? note('ok', h('strong', null, found.dockerfile ? t('Found a Dockerfile, we will use it.', 'Bir Dockerfile bulundu, onu kullanacağız.') : t('This looks like {0}. We know how to run it.', 'Bu bir {0} projesine benziyor. Nasıl çalıştıracağımızı biliyoruz.', found.label)), notes)
              : note('warn', t('We could not recognise this code. Add a Dockerfile, or fill in the commands below.', 'Bu kodu tanıyamadık. Bir Dockerfile ekleyin ya da aşağıdaki komutları doldurun.')));
      };
      tell(driver);
      fill(details, told,
        form({ class: 'narrow', label: t('Publish', 'Yayınla'), onsubmit: async (v) => {
          const method = v.driver === 'process' ? 'command' : v.buildMethod;
          created(await post('/apps', { name: v.name, source: 'git', driver: v.driver, serverId: v.driver === 'process' ? '' : at(v), repoId: repo.id, branch, rootDir: dir, buildMethod: method, dockerfile: v.dockerfile, buildCmd: v.buildCmd, runCmd: v.runCmd || (v.driver === 'process' ? found.runCmd : ''), port: v.port, web: v.web, autoDeploy: v.autoDeploy, env: env.get() }));
        } },
        field('name', t('Name', 'Ad'), { value: old.name ?? repo.fullName.split('/').pop(), maxlength: 60 }), place,
        h('div', { class: 'cols' }, field('branch', t('Branch', 'Dal'), { value: branch, options: names.map((n) => [n, n]), onchange: (e) => again({ branch: e.target.value }) }), port),
        check('autoDeploy', t('Publish new code by itself', 'Yeni kodu kendiliğinden yayınla'), old.autoDeploy ?? true, t('Whenever {0} changes on GitHub.', "GitHub'da {0} her değiştiğinde.", branch)),
        web,
        h('details', null, h('summary', null, t('Variables (passwords, keys)', 'Değişkenler (parolalar, anahtarlar)')), env.el), more));
    }
    if (wanted) branches(wanted.id);
  }

  start();
  if (query.get('repo')) git();
  return [head(t('New app', 'Yeni uygulama'), t('Answer one or two questions. You can change everything later.', 'Bir iki soruyu yanıtlayın. Sonradan her şeyi değiştirebilirsiniz.'), null, ['#/apps', t('Apps', 'Uygulamalar')]), body];
}

// portAndWeb makes the port field and the "web page" box. A new version only goes live when its port answers, so the
// port is emptied when the box is unticked; each state remembers what was typed. old: values typed before.
function portAndWeb(suggested, old = {}) {
  const on = old.web ?? true, help = t('The number your program uses to receive visitors. Keep the suggested one unless your project says otherwise (often 3000, 8000 or 8080).', 'Programınızın ziyaretçileri karşılamak için kullandığı numara. Projeniz başka bir şey söylemiyorsa önerileni bırakın (çoğu zaman 3000, 8000 ya da 8080).');
  const port = field('port', t('Port', 'Port'), { type: 'number', min: 0, max: 65535, value: on ? suggested : old.port || '', help: help + ' ' + noPort() }), input = port.querySelector('input');
  const web = check('web', t('It is a web page or API', 'Bu bir web sayfası ya da API'), on, t('Gives it an address people can open.', 'İnsanların açabileceği bir adres verir.'));
  let other = on ? '' : suggested;
  web.addEventListener('change', () => { [input.value, other] = [other, input.value]; });
  return [port, web];
}
