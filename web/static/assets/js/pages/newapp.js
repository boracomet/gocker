// The "new app" wizard: what → which one → a few details, everything else has a sensible answer.
import { get, post, del } from '../api.js';
import { t, tx, bytes } from '../i18n.js';
import { h, fill, btn, card, head, note, form, field, check, choices, confirm, dialog, empty, skeleton, values, command as toRun } from '../ui.js';
import { icon } from '../icons.js';
import { state, can, go } from '../main.js';
import { engineBox } from '../engine.js';
import { envEditor, envFrom, noPort, publicOnly, serviceFields, trustBox, foldersFrom } from '../parts.js';
import { coded } from '../code.js';
import { sender, codeNotes } from '../send.js';
import { newAddress } from './address.js';
import { allProjects, environmentField, limitFields, takesField } from './projects.js';
import { listCard } from './recipes.js';
import { logo, marks, seek, site, some, tagsOf } from '../shelf.js';

export default async function newapp({ query, signal, refresh }) {
  const [address, drivers, repos, catalog, places, projects] = await Promise.all([newAddress(signal), get('/drivers', { signal }), get('/repos', { signal }), get('/catalog', { signal }), get('/places', { signal }).then((r) => r.items), allProjects(signal)]);
  const here = drivers.items.find((d) => d.name === 'docker'), far = places.filter((p) => p.ready), docker = here?.available || !far.length ? here : { available: true }, from = state.info.canCreateFrom;
  const usable = repos.items.filter((r) => r.level !== 'view' && r.ready);
  const body = h('div', { class: 'stack-l' });
  const back = (label, fn) => h('div', null, btn(label, fn, { kind: 'quiet s', icon: 'back' }));

  function start() {
    fill(body,
      !docker?.available && h('div', null, note('warn', h('strong', null, tx(docker?.problem) || t('Docker was not found.', 'Docker bulunamadı.')), engineBox(docker, signal, refresh), from.process && h('p', null, t('You can still run your own code directly on this machine.', 'Kendi kodunuzu yine de doğrudan bu makinede çalıştırabilirsiniz.')))),
      choices('what', t('What do you want to put online?', 'Neyi yayına almak istiyorsunuz?'), [
        { value: 'git', icon: 'github', title: t('My own code', 'Kendi kodum'), text: t('From GitHub, GitLab or another Git server. New code goes online by itself.', "GitHub, GitLab ya da başka bir Git sunucusundan. Yeni kod kendiliğinden yayına çıkar."), disabled: !docker?.available && !from.process },
        { value: 'folder', icon: 'folder', title: t('A folder on this computer', 'Bu bilgisayardaki bir klasör'), text: t('Drop it here or send a zip file. No GitHub needed.', 'Buraya bırakın ya da zip gönderin. GitHub gerekmez.'), disabled: !docker?.available && !from.process },
        { value: 'app', icon: 'rocket', title: t('A ready-made app', 'Hazır bir uygulama'), text: t('WordPress, Nextcloud, Immich and others, one click.', 'WordPress, Nextcloud, Immich ve diğerleri, tek tıkla.'), disabled: !docker?.available },
        { value: 'database', icon: 'database', title: t('A database', 'Bir veritabanı'), text: 'PostgreSQL, MySQL, Redis, MongoDB', disabled: !docker?.available },
        { value: 'image', icon: 'box', title: t('A container image', 'Bir konteyner imajı'), text: t('If you have one, like nginx:1.29, or a docker run command.', 'Elinizde nginx:1.29 gibi bir imaj ya da bir docker run komutu varsa.'), disabled: !docker?.available },
        { value: 'compose', icon: 'stack', title: t('A compose file', 'Bir compose dosyası'), text: from.process ? t('Several containers that belong together, new or already running.', 'Birbirine ait birkaç konteyner; yeni ya da zaten çalışan.') : t('Several containers that belong together.', 'Birbirine ait birkaç konteyner.'), disabled: !docker?.available },
      ], null, (v) => ({ git, folder, image, compose, app: () => shelf('app'), database: () => shelf('database') })[v]()),
      can('settings.manage') && h('p', { class: 'muted' }, t('Your apps are in Coolify or Dokploy, or came with Kamal?', 'Uygulamalarınız Coolify ya da Dokploy’da mı, yoksa Kamal ile mi yayınlandı?'), ' ', h('a', { href: '#/apps/movein' }, t('Bring them over', 'Buraya getirin'))));
  }

  // Where it runs is only a question when there is more than one machine.
  let place = '', onPanel = false, showAddress = () => {};
  const machine = (value, process) => {
    place = value ?? query.get('on') ?? ''; place ||= (here?.available || process || !far.length ? '' : far[0].id); onPanel = false;
    return machineField(value, process);
  };
  const machineField = (value, process) => far.length > 0 && field('serverId', t('Machine', 'Makine'), { value: value ?? query.get('on'), onchange: (e) => { place = e.target.value; showAddress(); }, options: [...(here?.available || process ? [['', t('This machine', 'Bu makine')]] : []), ...far.map((p) => [p.id, p.name])] });
  const at = (v) => v.serverId || '';
  let into = query.get('in') || '', named = true;
  const room = h('div', { class: 'stack' }); // the limits that the chosen project asks for
  const showRoom = () => { const all = limitFields(projects.find((p) => p.environments.some((e) => e.id === into))); fill(room, all); room.hidden = !all.length; };
  // The variables of the chosen project: all of them, or only some.
  const given = h('div', { class: 'stack-s' });
  let picks = null;
  const showGiven = async () => {
    const place = into;
    fill(given); given.hidden = true; picks = null;
    const r = place && await get(`/environments/${place}/env`, { signal }).catch(() => null);
    if (!r || place !== into) return;
    const vars = [...r.items, ...r.given.filter((v) => !r.items.some((i) => i.key === v.key))].sort((x, y) => (x.key < y.key ? -1 : 1));
    if (!vars.length) return;
    picks = takesField(vars, ['*']);
    fill(given, picks.el); given.hidden = false;
  };
  const limitsOf = () => {
    const n = (name) => Number(room.querySelector(`[name=${name}]`)?.value) || 0, memoryMb = n('memoryMb'), cpuMilli = n('cpuMilli');
    return { ...memoryMb && { memoryMb }, ...cpuMilli && { cpuMilli } };
  };
  const projectField = (web = true) => [environmentField(projects, into, { onchange: (e) => { into = e.target.value; showRoom(); showGiven(); } }), (showGiven(), given), (showRoom(), room), address.host && web && addressField()];
  const addressField = () => {
    const box = check('named', t('Give it an address under {0}', '{0} altında bir adres ver', address.host), named, t('Everybody who knows the address can then open the app. A database or a worker gets none.', 'Adresi bilen herkes uygulamayı açabilir. Veritabanına ya da arka plan işine adres verilmez.'));
    box.querySelector('input').onchange = (e) => { named = e.target.checked; };
    const why = h('p', { class: 'small muted' });
    showAddress = () => { // a record made by hand leads to the panel's machine
      const at = !address.via && !onPanel && far.find((p) => p.id === place && p.direct);
      box.hidden = !!at; why.hidden = !at;
      why.textContent = at ? t('It gets no address by itself: visitors go straight to {0}, and the record for {1} leads to the panel’s machine. Add a domain to the app afterwards.', 'Kendiliğinden adres almaz: ziyaretçiler doğrudan {0} sunucusuna gider, {1} kaydı ise panelin makinesine götürür. Uygulamaya sonradan bir alan adı ekleyin.', at.name, '*.' + address.host) : '';
    };
    showAddress();
    return h('div', null, box, why);
  };
  const publish = (app) => post('/apps', { ...app, ...limitsOf(), environmentId: into, ...picks && { takes: picks.pick() }, address: named });
  const created = (r) => go(`/apps/${r.item.id}/versions/${r.deployment.id}`);

  // What was typed and chosen stays when somebody comes back from an app. Which ones stand out changes with every visit.
  const looking = { text: '', tag: '' }, standOut = some(catalog.items.filter((x) => x.top), 6);
  function shelf(category) {
    const many = category === 'app', list = h('div', { class: 'stack-l' }), chips = h('div', { class: 'chips', role: 'group', 'aria-label': t('What is it for?', 'Ne için?') });
    const tile = (x) => h('div', { class: 'card app-tile' }, h('div', { class: 'row' }, logo(x), h('div', null, h('button', { type: 'button', onclick: () => (x.elsewhere ? elsewhere(x) : template(x)) }, x.name), site(x))), marks(x), h('p', { class: 'muted small app-about' }, tx(x.description)),
      h('p', { class: 'app-foot faint small' }, x.from === 'own' ? t('saved here', 'burada kaydedildi') : x.from ? t('from your list', 'listenizden') : x.memoryMb > 0 && t('needs about {0} of memory', 'yaklaşık {0} bellek ister', bytes(x.memoryMb * 1048576))));
    const part = (title, items) => items.length > 0 && h('section', { class: 'stack' }, title && h('h2', null, title), h('div', { class: 'grid' }, items.map(tile)));
    const draw = () => {
      // Databases keep their order: the one for most people comes first.
      const all = catalog.items.filter((x) => x.category === category).sort((x, y) => (many ? x.name.localeCompare(y.name) : 0)), own = all.filter((x) => x.from), { text } = looking;
      // Within its kind the one the maker recommends comes first.
      const inTag = () => seek(looking.tag ? all.filter((x) => x.tags.includes(looking.tag)).sort((x, y) => !!y.pick - !!x.pick) : all, text);
      let found = many ? inTag() : all;
      if (!found.length && looking.tag) { looking.tag = ''; found = inTag(); } // what they type is somewhere else
      if (many) fill(chips, [['', t('All', 'Tümü')], ...tagsOf(all)].map(([id, name]) => h('button', { type: 'button', class: 'btn s ' + (id === looking.tag ? 'primary' : 'quiet'), 'aria-pressed': String(id === looking.tag), 'data-tag': id, onclick: () => { looking.tag = id; draw(); chips.querySelector(`[data-tag="${id}"]`).focus(); } }, name)));
      fill(list, !found.length ? h('p', { class: 'muted' }, t('There is no such app here. With its image or compose file you can still start it: go back and choose one of those.', 'Burada böyle bir uygulama yok. İmajı ya da compose dosyası varsa yine de başlatabilirsiniz: geri dönüp onlardan birini seçin.'))
        : !many || looking.tag || text.trim() ? part('', found)
          : [part(t('Your own', 'Size ait olanlar'), own), part(t('A few to begin with', 'Öne çıkanlar'), standOut), part(t('All apps', 'Bütün uygulamalar'), all.filter((x) => !x.from))]);
    };
    const search = many && field('find', t('Search', 'Ara'), { type: 'search', autocomplete: 'off', value: looking.text, placeholder: t('such as Google Photos, notes or Trello', 'örneğin Google Fotoğraflar, not ya da Trello'), oninput: (e) => { looking.text = e.target.value; draw(); } });
    draw();
    fill(body, back(t('Back', 'Geri'), start), many && h('div', { class: 'stack' }, h('div', { style: 'max-width:420px' }, search), chips), list,
      many && can('settings.manage') && listCard(signal, async () => { catalog.items = (await get('/catalog', { signal })).items; draw(); }));
  }

  // elsewhere tells how to get what needs a whole server of its own.
  function elsewhere(x) {
    const e = x.elsewhere;
    fill(body, back(t('Choose another one', 'Başka birini seç'), () => shelf(x.category)), h('section', { class: 'card stack' }, h('div', { class: 'row app-head' }, logo(x), h('div', null, h('h2', null, x.name), site(x), marks(x))),
      h('p', { class: 'muted' }, tx(x.description)), note('info', tx(e.needs)), h('div', { class: 'stack-s' }, h('p', null, t('As root on that server:', 'O sunucuda, root olarak:')), e.commands.map((c) => toRun(c))),
      h('p', null, h('a', { href: e.guide, target: '_blank', rel: 'noopener noreferrer' }, t('The guide of {0}', '{0} kılavuzu', x.name)))));
  }

  function template(x) {
    const must = x.fields.filter((f) => !f.generated && !f.default), rest = x.fields.filter((f) => f.generated || f.default);
    const draw = (f) => field('v_' + f.key, tx(f.label), { type: f.secret ? 'password' : 'text', autocomplete: 'off', rows: f.lines && 5, value: f.default || '', help: tx(f.help) || (f.generated ? t('Leave it empty: Gocker makes a strong one.', 'Boş bırakın: Gocker güçlü bir değer üretir.') : ''), placeholder: f.generated ? t('made for you', 'sizin için üretilir') : '' });
    fill(body, back(t('Choose another one', 'Başka birini seç'), () => shelf(x.category)), h('section', { class: 'card' }, h('div', { class: 'row app-head' }, logo(x), h('div', null, h('h2', null, x.name), site(x), marks(x))), form({ class: 'narrow', label: t('Start it', 'Başlat'), names: Object.fromEntries(x.fields.map((f) => [f.key, 'v_' + f.key])), onsubmit: async (v) => {
      const env = x.fields.filter((f) => v['v_' + f.key]).map((f) => ({ key: f.key, value: v['v_' + f.key], secret: f.secret }));
      created(await publish({ name: v.name, source: 'template', templateId: x.id, env, serverId: at(v) }));
    } }, h('p', { class: 'muted' }, tx(x.description)), field('name', t('Name', 'Ad'), { value: x.name, maxlength: 60 }), machine(), projectField(x.category !== 'database'), must.map(draw), rest.length > 0 && h('details', null, h('summary', null, t('More settings', 'Diğer ayarlar')), h('div', { class: 'form' }, rest.map(draw)))), x.from === 'own' && can('settings.manage') && h('p', { class: 'small' }, btn(t('Take it off the list', 'Listeden çıkar'), async () => {
      if (!await confirm(t('Take {0} off the list?', '{0} listeden çıkarılsın mı?', x.name), t('Apps that were made from it go on as they are.', 'Ondan oluşturulan uygulamalar olduğu gibi çalışmaya devam eder.'), t('Take it off', 'Çıkar'))) return;
      await del('/catalog/' + x.id);
      catalog.items = catalog.items.filter((y) => y !== x);
      shelf(x.category);
    }, { kind: 'quiet s' }))));
  }

  function image(run) {
    const env = envEditor(secrets(run?.env)), [port, web] = portAndWeb(run?.port || 80, run && { web: !!run.port }), { volumes = [], memoryMb, cpuMilli } = run || {};
    const keep = field('keep', t('Folders that stay', 'Saklanacak klasörler'), { rows: 2, mono: true, value: volumes.map((v) => `${v.name}:${v.path}`).join('\n'), placeholder: '/data', help: t('Everything else an app writes is gone with the next version. One folder per line, such as data:/app/data.', 'Uygulamanın başka yere yazdığı her şey bir sonraki sürümde silinir. Her satıra bir klasör, örneğin data:/app/data.') });
    fill(body, back(t('Back', 'Geri'), start), h('section', { class: 'card' }, h('h2', null, t('A container image', 'Bir konteyner imajı')), form({ class: 'narrow', label: t('Publish', 'Yayınla'), names: { volumes: 'keep' }, onsubmit: async (v) => created(await publish({ name: v.name, source: 'image', image: v.image.trim(), serverId: at(v), port: v.port, web: v.web, env: env.get(), volumes: foldersFrom(v.keep), memoryMb, cpuMilli })) },
      run ? readFrom({ ...run, volumes: [] }) : h('div', null, btn(t('I have a docker run command', 'Elimde bir docker run komutu var'), command, { kind: 's' })),
      field('image', t('Image', 'İmaj'), { value: run?.image, mono: true, placeholder: 'nginx:1.29', help: t('From Docker Hub, or a full address like ghcr.io/you/app:1.0. ', "Docker Hub'dan ya da ghcr.io/siz/uygulama:1.0 gibi tam adres. ") + publicOnly() }), field('name', t('Name', 'Ad'), { value: run?.name, maxlength: 60 }), machine(), projectField(), port, web, keep, h('details', { open: run?.env.length > 0 }, h('summary', null, t('Variables', 'Değişkenler')), env.el))));
  }
  const secrets = (env = []) => env.map((v) => ({ ...v, secret: /PASS|SECRET|TOKEN|KEY/i.test(v.key) }));

  // Many programs tell people to start them with "docker run …". The command fills the form; nothing starts before they look at it.
  async function command() {
    const run = await dialog(t('Paste a docker run command', 'docker run komutunu yapıştırın'), (close) => form({ footClass: 'dlg-foot', label: t('Next', 'İleri'), cancel: () => close(), onsubmit: async (v) => close(await post('/command/read', { command: v.command })) },
      h('p', { class: 'muted' }, t('Gocker reads it and fills in the form. You can look at everything before it starts.', 'Gocker komutu okuyup formu doldurur. Başlamadan önce her şeye bakabilirsiniz.')),
      field('command', t('Command', 'Komut'), { rows: 8, mono: true, placeholder: 'docker run -d -p 8080:80 -v data:/data nginx:1.29' })));
    if (!run) return;
    if (run.compose) describe(run.compose, await post('/compose/read', { text: run.compose }), { run });
    else image(run);
  }
  const readFrom = (run) => (run.notes.length > 0 || run.volumes.length > 0) && note('info', run.volumes.length > 0 && h('p', null, t('Gocker keeps what the app stores in {0}.', 'Uygulamanın {0} içinde sakladıklarını Gocker korur.', run.volumes.map((v) => v.path).join(', '))), run.notes.map((n) => h('p', null, tx(n))));

  // A project of several containers: from a pasted file, or one that runs already.
  function compose(kept = {}) {
    const found = h('div');
    fill(body, back(t('Back', 'Geri'), start), h('section', { class: 'card' }, h('h2', null, t('A compose file', 'Bir compose dosyası')), form({ label: t('Next', 'İleri'), onsubmit: async (v) => describe(v.composeText, await post('/compose/read', { text: v.composeText }), v) },
      h('p', { class: 'muted' }, t('Paste the content of your compose.yaml or docker-compose.yml. If it lies in a repository, choose “My own code” instead; then new code goes online by itself.', 'compose.yaml ya da docker-compose.yml dosyanızın içeriğini yapıştırın. Dosya bir depodaysa bunun yerine “Kendi kodum”u seçin; o zaman yeni kod kendiliğinden yayına çıkar.')),
      coded(field('composeText', 'compose.yaml', { rows: 14, mono: true, value: kept.composeText, placeholder: 'services:\n  web:\n    image: nginx:1.29\n    ports: ["80:80"]' }), 'yaml'), machine(kept.serverId))), found);
    const place = body.querySelector('[name=serverId]');
    if (!from.process) return;
    const look = async () => {
      fill(found);
      const server = place?.value || '';
      const { items } = await get('/compose/found?serverId=' + encodeURIComponent(server), { signal }).catch(() => ({ items: [] }));
      if (!items.length || server !== (place?.value || '')) return;
      fill(found, card(t('Already running on this machine', 'Bu makinede zaten çalışanlar'), h('p', { class: 'muted', style: 'margin-bottom:.8rem' }, t('Projects somebody started with docker compose. Gocker can take care of them from now on; their files and data stay where they are.', 'Birinin docker compose ile başlattığı projeler. Bundan sonra onlarla Gocker ilgilenebilir; dosyaları ve verileri yerinde kalır.')),
        h('div', { class: 'list' }, items.map((p) => h('div', null, icon('stack'), h('div', { class: 'grow' }, h('strong', { class: 'break' }, p.project), h('div', { class: 'small muted break' }, p.services.map((s) => s.name).join(', ') + ' · ' + p.folder)), btn(t('Take over', 'Devral'), () => describe('', p, { serverId: server }, p), { kind: 's' }))))));
    };
    place?.addEventListener('change', look);
    look();
  }
  function describe(text, outline, kept, project) {
    const env = envEditor((outline.variables || []).map((key) => ({ key, value: '', secret: /PASS|SECRET|TOKEN|KEY/i.test(key), ...secrets(kept.run?.env).find((v) => v.key === key) })));
    fill(body, back(t('Back', 'Geri'), () => kept.run ? image() : compose(kept)), h('section', { class: 'card' }, h('h2', null, project ? t('Take over {0}', '{0} devralınsın', project.project) : t('A few details', 'Birkaç ayrıntı')), form({ class: 'narrow', label: project ? t('Take over', 'Devral') : t('Publish', 'Yayınla'), onsubmit: async (v) => {
      const service = v.composeService;
      created(await publish({ name: v.name, source: 'compose', serverId: kept.serverId || at(v), port: service ? v.port : 0, web: !!service, env: env.get(), compose: project ? { project: project.project, service } : { text, service, trusted: !!v.trusted } }));
    } },
      project ? note('info', h('strong', null, t('Its containers are started anew once, which takes some seconds.', 'Konteynerleri bir kez yeniden başlatılır, bu birkaç saniye sürer.')), h('p', null, t('Gocker keeps its own copy of the compose file; change it here from now on. Deleting the app later only makes Gocker forget it: the containers go on.', 'Gocker compose dosyasının kendi kopyasını saklar; bundan sonra onu burada değiştirin. Uygulamayı ileride silerseniz Gocker onu yalnızca unutur, konteynerler çalışmaya devam eder.')))
        : h('p', { class: 'muted' }, t('Found: {0}', 'Bulunanlar: {0}', outline.services.map((s) => s.name).join(', '))),
      kept.run && [readFrom(kept.run), h('details', null, h('summary', null, t('The same as a compose file', 'Compose dosyası olarak')), h('pre', { class: 'log', style: 'min-height:0' }, text)), machine()],
      field('name', t('Name', 'Ad'), { value: project?.project || kept.run?.name, maxlength: 60 }), serviceFields(outline.services, outline.service, outline.port), projectField(),
      h('details', { open: outline.variables?.length > 0 }, h('summary', null, t('Variables (passwords, keys)', 'Değişkenler (parolalar, anahtarlar)')), h('p', { class: 'small muted' }, t('The compose file reads them as ${NAME}.', 'Compose dosyası bunları ${AD} biçiminde okur.')), env.el),
      !project && from.process && h('details', null, h('summary', null, t('Advanced', 'Gelişmiş')), trustBox(false)))));
  }

  // Code from this computer: send it first, then the same questions as for a repository.
  function folder() {
    const details = h('div', { class: 'stack-l' });
    const ask = () => fill(details, sender({ signal, done: (sent) => describeCode(sent) }));
    const describeCode = (sent) => settings({
      into: details, found: sent.found, problem: tx(sent.problem), dir: '', name: sent.item.name.replace(/\.(zip|tar|tgz|tar\.gz)$/i, ''),
      kept: { env: sent.env ? envEditor(envFrom(sent.env), false, docker?.available) : undefined }, from: { source: 'upload', uploadId: sent.item.id },
      folderHelp: t('Only if the app is not at the top of the folder.', 'Yalnızca uygulama klasörün en üstünde değilse.'),
      above: [h('div', { class: 'between' }, h('div', null, h('strong', { class: 'break' }, sent.item.name), h('div', { class: 'small muted' }, t('{0} files, {1}', '{0} dosya, {1}', sent.item.files, bytes(sent.item.size)))), btn(t('Send another one', 'Başka birini gönder'), ask, { kind: 's' })), codeNotes(sent, t('We filled its values in for you, under Variables below.', 'Değerlerini sizin için aşağıdaki Değişkenler bölümüne yazdık.'))],
      look: (dir) => get(`/uploads/${sent.item.id}/inspect?dir=${encodeURIComponent(dir)}`, { signal }),
    });
    fill(body, back(t('Back', 'Geri'), start), h('section', { class: 'card stack' }, h('h2', null, t('A folder on this computer', 'Bu bilgisayardaki bir klasör')), details));
    ask();
  }

  // Somebody pressed “Deploy on Gocker” in a README. Such a link can come from anybody, so it only fills in what the person
  // can read here; nothing is fetched or started before they agree.
  let brought = null;
  function bring() {
    let url;
    try { url = new URL(query.get('from')); } catch { /* told below */ }
    if (url?.protocol !== 'https:' || url.username || url.password || url.pathname.length < 2) return fill(body, back(t('Back', 'Geri'), start), note('warn', t('The link that brought you here has no address of a repository that Gocker can use.', 'Sizi buraya getiren bağlantıda Gocker’ın kullanabileceği bir depo adresi yok.')));
    const plain = (x) => x.toLowerCase().replace(/\/+$/, '').replace(/\.git$/, ''), address = url.origin + url.pathname;
    const mine = usable.find((r) => plain(r.cloneUrl) === plain(address));
    const next = (r) => { brought = { id: r.id, fresh: r !== mine, branch: query.get('branch') || '', dir: query.get('dir') || '' }; git(); };
    const may = mine || can('repos.manage');
    fill(body, back(t('Back', 'Geri'), start), h('section', { class: 'card stack' }, h('h2', null, t('Put this code online?', 'Bu kod yayına alınsın mı?')),
      h('p', { class: 'mono break' }, address),
      note('warn', h('p', null, t('A link brought you here. This code will run on your server, so go on only if you trust the people who write it.', 'Buraya bir bağlantıyla geldiniz. Bu kod sunucunuzda çalışacak; yalnızca yazanlara güveniyorsanız devam edin.'))),
      may ? h('p', { class: 'muted' }, t('Gocker looks at the code and asks you a few questions. Nothing starts before you press “Publish”.', 'Gocker koda bakar ve birkaç soru sorar. Siz “Yayınla”ya basmadan hiçbir şey başlamaz.')) : h('p', null, t('Ask an administrator to give your role a repository.', 'Bir yöneticiden rolünüze bir depo vermesini isteyin.')),
      may && h('div', { class: 'row' }, btn(t('Continue', 'Devam et'), async () => {
        if (mine) return next(mine);
        const { item } = await post('/repos', { cloneUrl: address });
        if (!usable.some((r) => r.id === item.id)) usable.push(item);
        next(item);
      }, { kind: 'primary' }), btn(t('Cancel', 'Vazgeç'), null, { href: '#/apps', kind: 'quiet' }))));
  }

  function git() {
    if (!usable.length) return fill(body, back(t('Back', 'Geri'), start), h('div', { class: 'card' }, empty(t('No code connected yet', 'Henüz bağlı kod yok'), can('repos.manage') ? t('Connect GitHub once, then pick a repository here.', "GitHub'ı bir kez bağlayın, sonra buradan bir depo seçin.") : t('Ask an administrator to give your role a repository.', 'Bir yöneticiden rolünüze bir depo vermesini isteyin.'), can('repos.manage') && btn(t('Connect GitHub', "GitHub'ı bağla"), null, { href: '#/repos', kind: 'primary', icon: 'github' }), true)));
    const wanted = usable.find((r) => r.id === (brought?.id || query.get('repo')));
    const details = h('div', { class: 'stack-l' });
    const pick = field('repoId', t('Repository', 'Depo'), { value: wanted?.id, options: [['', t('Choose…', 'Seçin…')], ...usable.map((r) => [r.id, r.fullName])], onchange: (e) => branches(e.target.value), help: can('repos.manage') && [t('Is it not in the list?', 'Listede yok mu?'), ' ', h('a', { href: '#/repos' }, t('Add a repository', 'Depo ekleyin'))] });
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
        const link = brought?.id === id ? brought : {};
        inspect(repo, names.includes(link.branch) ? link.branch : names.includes(main) ? main : names[0], names, link.dir || '');
      } catch (e) { if (my === turn && e.name !== 'AbortError') fill(details, note('bad', e.message)); }
    }
    // kept: what was already typed, so another branch or folder does not throw it away.
    async function inspect(repo, branch, names, dir, kept = {}) {
      const my = ++turn;
      if (!branch) return fill(details, note('warn', t('This repository has no code yet. Push something first.', 'Bu depoda henüz kod yok. Önce bir şeyler gönderin.')));
      fill(details, h('p', { class: 'muted' }, t('Looking at the code…', 'Koda bakılıyor…')), skeleton());
      let found, problem;
      try { found = await get(`/repos/${repo.id}/inspect?branch=${encodeURIComponent(branch)}&dir=${encodeURIComponent(dir)}`, { signal }); } catch (e) { if (e.name === 'AbortError') return; problem = e.message; }
      if (my !== turn) return;
      const again = (o) => inspect(repo, o.branch ?? branch, names, o.dir ?? dir, now());
      const now = settings({
        into: details, found, problem, dir, kept, name: repo.fullName.split('/').pop(), from: { source: 'git', repoId: repo.id, branch }, again: (d) => again({ dir: d }),
        folderHelp: t('Only if the app is not at the top of the repository.', 'Yalnızca uygulama deponun en üstünde değilse.'),
        place: h('div', { class: 'cols' }, field('branch', t('Branch', 'Dal'), { value: branch, options: names.map((n) => [n, n]), onchange: (e) => again({ branch: e.target.value }) }), field('tagPattern', t('Only new Git tags', 'Yalnızca yeni Git etiketleri'), { value: kept.values?.tagPattern, mono: true, placeholder: 'v*', help: t('Leave it empty to follow the branch. With v*, the tag with the highest number is published, such as v1.4.0, and later every new one.', 'Dalı izlemek için boş bırakın. v* yazarsanız v1.4.0 gibi en yüksek numaralı etiket yayınlanır, sonra da her yeni etiket.') })),
        auto: check('autoDeploy', t('Publish new code by itself', 'Yeni kodu kendiliğinden yayınla'), kept.values?.autoDeploy ?? !(brought?.fresh && brought.id === repo.id), t('Whenever there is new code on {0}, or a new tag if you follow tags.', '{0} dalına her yeni kod geldiğinde; etiketleri izliyorsanız her yeni etikette.', branch)),
      });
    }
    if (wanted) branches(wanted.id);
  }

  // settings asks the rest about an app that is made from code. o: into (the element to fill), found and problem (what
  // was recognised), dir, kept (what was already typed), name, from (goes into the request), again(dir) or look(dir) for
  // another folder, folderHelp, and above, place, auto: more to show. It returns a function that gives out what is typed.
  function settings(o) {
    const { dir, problem, kept } = o, found = o.found || { notes: [] };
    const process = !docker?.available, several = found.compose, env = kept.env || envEditor([], false, !process && !several), old = kept.values || {};
    const now = () => ({ env, values: values(o.into.querySelector('form')) });
    const again = o.again || (async (d) => {
      const typed = now();
      fill(o.into, h('p', { class: 'muted' }, t('Looking at the code…', 'Koda bakılıyor…')), skeleton());
      const r = await o.look(d).catch((e) => ({ found: null, problem: { en: e.message, tr: e.message } }));
      if (!signal.aborted) settings({ ...o, dir: d, kept: typed, found: r.found, problem: tx(r.problem) });
    });
    const driver = old.driver ?? (process ? 'process' : several && (several.services.length > 1 || (!found.detected && !found.dockerfile)) ? 'compose' : 'docker'), [port, web] = portAndWeb(found.port || 3000, old), told = h('div');
    // The first note about a Dockerfile only repeats that it is used.
    const notes = found.notes.slice(found.dockerfile ? 1 : 0).map((n) => h('p', { class: 'small' }, tx(n)));
    const how = h('div', { class: 'form' }, // only for containers
      field('buildMethod', t('How it is built', 'Nasıl hazırlansın'), { value: found.dockerfile ? 'dockerfile' : 'auto', options: [['auto', t('Gocker decides', 'Gocker karar versin')], ['dockerfile', t('With my Dockerfile', "Benim Dockerfile'ımla")]] }),
      field('dockerfile', 'Dockerfile', { mono: true, value: 'Dockerfile' }));
    const commands = h('div', { class: 'form' }, field('buildCmd', t('Build command', 'Hazırlama komutu'), { mono: true, value: old.buildCmd, placeholder: found.buildCmd || '', help: t('Empty = we choose it.', 'Boş = biz seçeriz.') }), field('runCmd', t('Start command', 'Başlatma komutu'), { mono: true, value: old.runCmd, placeholder: found.runCmd || '' }), field('beforeCmd', t('Command before a new version', 'Yeni sürümden önceki komut'), { mono: true, value: old.beforeCmd, help: t('Optional. Runs once inside each new version before visitors get it, for example to update the database. If it fails, the version that is online stays. That one keeps running meanwhile, so it must cope with the changes.', 'İsteğe bağlı. Her yeni sürümün içinde, ziyaretçiler onu görmeden önce bir kez çalışır; örneğin veritabanını günceller. Hata verirse yayındaki sürüm yerinde kalır. O sürüm bu sırada çalışmayı sürdürür, bu yüzden yapılan değişikliklerle de çalışabilmelidir.') }));
    const file = h('div', { class: 'form' }, field('composeFile', t('Compose file', 'Compose dosyası'), { mono: true, value: old.composeFile, placeholder: several?.file || 'compose.yaml', help: t('Only when it has another name, such as docker-compose.prod.yml.', 'Yalnızca adı farklıysa, örneğin docker-compose.prod.yml.') }), from.process && trustBox(old.trusted, true));
    // One set of questions about ports for a single program, another for several; a hidden one is switched off, so it is not sent.
    const single = h('fieldset', { class: 'form bare' }, port, web), many = h('fieldset', { class: 'form bare' }, serviceFields(several?.services, old.composeService ?? several?.service, old.port || several?.port));
    const folders = field('keep', t('Folders that stay', 'Saklanacak klasörler'), { rows: 2, mono: true, value: old.keep, help: h('span') }), keepHelp = folders.querySelector('.help');
    const more = h('details', { open: !found.detected && !found.dockerfile }, h('summary', null, t('Advanced', 'Gelişmiş')), h('div', { class: 'form' },
      field('rootDir', t('Folder', 'Klasör'), { mono: true, value: dir, placeholder: 'apps/web', help: o.folderHelp, onchange: (e) => again(e.target.value.trim()) }),
      field('driver', t('How it runs', 'Nasıl çalışsın'), { value: driver, options: [...(docker?.available ? [['docker', from.process ? t('In a container (safer)', 'Konteynerde (daha güvenli)') : t('In a container', 'Konteynerde')], ['compose', t('In several containers, as its compose file says', 'Birkaç konteynerde, compose dosyasında yazdığı gibi')]] : []), ...(from.process ? [['process', t('Directly on this machine', 'Doğrudan bu makinede')]] : [])], onchange: (e) => tell(e.target.value) }),
      how, commands, file));
    const where = machine(old.serverId, process);
    const tell = (driver) => {
      const multi = driver === 'compose';
      how.hidden = driver !== 'docker';
      commands.hidden = single.hidden = single.disabled = multi;
      file.hidden = many.hidden = many.disabled = !multi;
      onPanel = driver === 'process'; // without a container it runs where the panel is
      folders.hidden = multi; // its compose file says what is kept
      folders.querySelector('textarea').placeholder = onPanel ? 'data' : '/app/uploads';
      fill(keepHelp, onPanel ? t('Everything else the app writes is gone with the next version, also an SQLite file or uploads. One name per line. Gocker makes the folder, and the app finds its place in a variable: GOCKER_VOLUME_DATA for data.', 'Uygulamanın başka yere yazdığı her şey, SQLite dosyası ve yüklenen dosyalar da, bir sonraki sürümde silinir. Her satıra bir ad. Klasörü Gocker oluşturur, uygulama yerini bir değişkenden okur: data için GOCKER_VOLUME_DATA.')
        : t('Everything else the app writes is gone with the next version, also an SQLite file or uploads. One folder per line. Your code lies in /app. Do not name the folder of the code itself, or new code would not arrive.', 'Uygulamanın başka yere yazdığı her şey, SQLite dosyası ve yüklenen dosyalar da, bir sonraki sürümde silinir. Her satıra bir klasör. Kodunuz /app içindedir. Kodun kendi klasörünü yazmayın, yoksa yeni kod yerine ulaşmaz.'));
      if (where) where.hidden = onPanel;
      showAddress();
      const unused = found.dockerfile && onPanel; // a Dockerfile only works in a container
      if (unused) more.open = true;
      fill(told, problem ? note('warn', problem)
        : multi ? (several ? note('ok', h('strong', null, t('Found a compose file, we will use it.', 'Bir compose dosyası bulundu, onu kullanacağız.')), h('p', { class: 'small' }, several.services.map((s) => s.name).join(', ')), several.variables.length > 0 && h('p', { class: 'small' }, t('It asks for these variables: {0}', 'Şu değişkenleri istiyor: {0}', several.variables.join(', ')))) : note('warn', t('There is no compose file with a usual name in this folder. Type its name below, under Advanced.', 'Bu klasörde alışılmış adla bir compose dosyası yok. Adını aşağıda, Gelişmiş bölümüne yazın.')))
        : unused ? note('warn', h('strong', null, t('This project has a Dockerfile, and that needs Docker.', 'Bu projenin bir Dockerfile dosyası var ve bunun için Docker gerekir.')), h('p', null, t('To run it directly on this machine, type its start command below, under Advanced.', 'Doğrudan bu makinede çalıştırmak için başlatma komutunu aşağıda, Gelişmiş bölümüne yazın.')), notes)
          : found.detected || found.dockerfile ? note('ok', h('strong', null, found.dockerfile ? t('Found a Dockerfile, we will use it.', 'Bir Dockerfile bulundu, onu kullanacağız.') : t('This looks like {0}. We know how to run it.', 'Bu bir {0} projesine benziyor. Nasıl çalıştıracağımızı biliyoruz.', found.label)), notes)
            : note('warn', t('We could not recognise this code. Add a Dockerfile, or fill in the commands below.', 'Bu kodu tanıyamadık. Bir Dockerfile ekleyin ya da aşağıdaki komutları doldurun.')));
    };
    tell(driver);
    fill(o.into, o.above, told,
      form({ class: 'narrow', label: t('Publish', 'Yayınla'), names: { volumes: 'keep' }, onsubmit: async (v) => {
        const method = v.driver === 'process' ? 'command' : v.buildMethod;
        if (v.driver === 'compose') return created(await publish({ ...o.from, name: v.name, driver: 'compose', serverId: at(v), rootDir: dir, port: v.composeService ? v.port : 0, web: !!v.composeService, tagPattern: v.tagPattern, autoDeploy: v.autoDeploy, env: env.get(), compose: { file: v.composeFile, service: v.composeService, trusted: !!v.trusted } }));
        created(await publish({ ...o.from, name: v.name, driver: v.driver, serverId: v.driver === 'process' ? '' : at(v), rootDir: dir, buildMethod: method, dockerfile: v.dockerfile, buildCmd: v.buildCmd, runCmd: v.runCmd || (v.driver === 'process' ? found.runCmd : ''), beforeCmd: v.beforeCmd, port: v.port, web: v.web, tagPattern: v.tagPattern, autoDeploy: v.autoDeploy, env: env.get(), volumes: foldersFrom(v.keep, v.driver === 'process') }));
      } },
      field('name', t('Name', 'Ad'), { value: old.name ?? o.name, maxlength: 60 }), where, projectField(), o.place, single, many, o.auto, folders,
      h('details', { open: env.get().length > 0 }, h('summary', null, t('Variables (passwords, keys)', 'Değişkenler (parolalar, anahtarlar)')), env.el), more));
    return now;
  }

  start();
  if (query.has('from')) bring(); else if (query.get('repo')) git();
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
