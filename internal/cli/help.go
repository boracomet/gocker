package cli

import (
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

func commands() []command {
	asJSON := option{"json", "", core.T("print the panel's answer as JSON, for scripts", "panelin yanıtını betikler için JSON olarak yazar")}
	noWait := option{"no-wait", "", core.T("do not wait for the end", "bitmesini beklemez")}
	anyway := option{"anyway", "", core.T("also in a time when no version goes live; for people who manage the app", "hiçbir sürümün yayına girmediği zamanlarda da; uygulamayı yönetenler için")}
	return []command{
		{
			name: "login", usage: core.T("login [address]", "login [adres]"), max: 1, run: (*session).login,
			about: core.T("sign in to a panel with an API key", "bir panele API anahtarıyla giriş yapar"),
			more: core.T(
				"The key is asked for and not shown while you type. Scripts can send it through standard input, or use GOCKER_URL and GOCKER_TOKEN instead of signing in.\nWithout an address you sign in to the panel on this machine.",
				"Anahtar sorulur ve yazarken görünmez. Betikler onu standart girdiden verebilir ya da giriş yapmak yerine GOCKER_URL ve GOCKER_TOKEN değişkenlerini kullanabilir.\nAdres yazmazsanız bu makinedeki panele giriş yapılır."),
			example: "gocker login https://panel.example.com",
		},
		{
			name: "logout", usage: core.T("logout", "logout"), run: (*session).logout,
			about:   core.T("forget the saved key", "kayıtlı anahtarı siler"),
			example: "gocker logout",
		},
		{
			name: "status", usage: core.T("status [--json]", "status [--json]"), options: []option{asJSON}, run: (*session).status,
			about:   core.T("your machines, your apps, open warnings and the security score", "makineleriniz, uygulamalarınız, açık uyarılar ve güvenlik puanı"),
			example: "gocker status",
		},
		{
			name: "tui", usage: core.T("tui", "tui"), run: (*session).tui,
			about: core.T("manage everything on one screen, with keys or the mouse", "her şeyi tek ekranda, klavye ya da fareyle yönetir"),
			more: core.T(
				"Shows your apps with their live state and logs, the machine and the security check. Press ? there to see all keys.",
				"Uygulamalarınızı canlı durumları ve günlükleriyle, makineyi ve güvenlik kontrolünü gösterir. Tüm tuşları görmek için orada ? tuşuna basın."),
			example: "gocker tui",
		},
		{
			name: "apps", usage: core.T("apps [--json]", "apps [--json]"), options: []option{asJSON}, run: (*session).apps,
			about:   core.T("list your apps", "uygulamalarınızı listeler"),
			example: "gocker apps",
		},
		{
			name: "create", min: 1, max: 2, run: (*session).create,
			usage: core.T("create <name> [folder] [--dir apps/web] [--template ID] [--on SERVER] [--port 3000] [--memory 512] [--cpu 0.5] [--storage /data,…] [--no-container] [--no-wait]", "create <ad> [klasör] [--dir apps/web] [--template KİMLİK] [--on SUNUCU] [--port 3000] [--memory 512] [--cpu 0.5] [--storage /data,…] [--no-container] [--no-wait]"),
			about: core.T("make a new app from a folder on this computer, or a database", "bu bilgisayardaki bir klasörden yeni uygulama ya da bir veritabanı oluşturur"),
			more: core.T(
				"Takes the folder you are in or the one you name; a .zip or .tar.gz file works too. No Git repository is needed. What .gitignore names, node_modules and .env files are not sent.\nGocker recognises the usual kinds of projects and builds them itself. For everything else, put a Dockerfile into the folder.\nReady-made apps need no folder: gocker create shop-db --template postgres",
				"Bulunduğunuz ya da yazdığınız klasörü alır; .zip veya .tar.gz dosyası da olur. Git deposu gerekmez. .gitignore'da yazanlar, node_modules ve .env dosyaları gönderilmez.\nGocker yaygın proje türlerini tanır ve kendisi hazırlar. Diğerleri için klasöre bir Dockerfile koyun.\nHazır uygulamalar klasör istemez: gocker create shop-db --template postgres"),
			options: []option{
				{"port", "3000", core.T("where your program answers; 0 = it has no web page", "programınızın yanıt verdiği port; 0 = web sayfası yok")},
				{"dir", "apps/web", core.T("the folder of the app inside the project, when there are several; everything is sent, this one is built", "projede birden fazla uygulama varsa bununkinin klasörü; hepsi gönderilir, bu derlenir")},
				{"template", "postgres", core.T("a ready-made app or database instead of a folder", "klasör yerine hazır bir uygulama ya da veritabanı")},
				{"on", "SERVER", core.T("the server it runs on; without it the panel's own machine", "çalışacağı sunucu; yazmazsanız panelin kendi makinesi")},
				{"memory", "512", core.T("the most memory it may use, in megabytes", "kullanabileceği en fazla bellek, megabayt olarak")},
				{"cpu", "0.5", core.T("the most processor cores it may use", "kullanabileceği en fazla işlemci çekirdeği")},
				{"storage", "/data,…", core.T("folders inside the app whose files are kept when a new version comes", "uygulamanın içinde, yeni sürüm gelince dosyaları saklanan klasörler")},
				{"no-container", "", core.T("run it directly on the panel's machine; your role must allow that", "panelin makinesinde doğrudan çalıştırır; rolünüz buna izin vermeli")},
				noWait,
			},
			example: "gocker create blog .",
		},
		{
			name: "deploy", usage: core.T("deploy <app> [folder] [--commit SHA] [--trial] [--anyway] [--no-wait]", "deploy <uygulama> [klasör] [--commit SHA] [--trial] [--anyway] [--no-wait]"), min: 1, max: 2, run: (*session).deploy,
			about: core.T("put the newest code of an app online", "bir uygulamanın en yeni kodunu yayına alır"),
			more: core.T(
				"Shows the log until the end. The exit code is 1 when the version did not go live.\nThe folder, or a .zip or .tar.gz file, is for apps you made from one: it is sent and takes the place of the older code. --commit is only for apps from a Git repository.",
				"Bitene kadar günlüğü gösterir. Sürüm yayına giremezse çıkış kodu 1 olur.\nKlasör ya da .zip, .tar.gz dosyası, bir klasörden oluşturduğunuz uygulamalar içindir: gönderilir ve eski kodun yerini alır. --commit yalnızca bir Git deposundan gelen uygulamalar içindir."),
			options: []option{
				{"commit", "SHA", core.T("this commit instead of the newest one: its full number, 40 characters", "en yenisi yerine bu commit: 40 karakterlik tam numarası")},
				{"trial", "", core.T("start it beside the live version, only for people with its link at first", "yayındaki sürümün yanında başlatır, ilk başta yalnızca bağlantısını bilenler görür")},
				noWait, anyway,
			},
			example: "gocker deploy blog",
		},
		{
			name: "approve", usage: core.T("approve <app> [--anyway] [--no-wait]", "approve <uygulama> [--anyway] [--no-wait]"), min: 1, max: 1, options: []option{anyway, noWait}, run: (*session).approve,
			about:   core.T("let a version go live that waits for approval", "onay bekleyen bir sürümü yayına alır"),
			example: "gocker approve blog",
		},
		{
			name: "trial", usage: core.T("trial <app> [--percent 10 | --open | --end]", "trial <uygulama> [--percent 10 | --open | --end]"), min: 1, max: 1, run: (*session).trial,
			about: core.T("choose who gets the version on trial", "denenen sürümü kimlerin göreceğini seçer"),
			more: core.T(
				"Start one with: gocker deploy <app> --trial. Without an option this shows the version on trial and its link.",
				"Başlatmak için: gocker deploy <uygulama> --trial. Seçenek yazmazsanız denenen sürümü ve bağlantısını gösterir."),
			options: []option{
				{"percent", "10", core.T("this part of all visitors gets it, 0 to 100; 0 = only people with the link", "ziyaretçilerin yüzde kaçının göreceği, 0 ile 100 arası; 0 = yalnızca bağlantısını bilenler")},
				{"open", "", core.T("it takes the place of the live version for everybody", "herkes için yayındaki sürümün yerine geçer")},
				{"end", "", core.T("take it back; everybody gets the live version", "geri çeker; herkes yayındaki sürümü görür")},
			},
			example: "gocker trial blog --percent 10",
		},
		{
			name: "run", usage: core.T("run <app> <command…>", "run <uygulama> <komut…>"), min: 2, max: -1, verbatim: true, run: (*session).runOnce,
			about: core.T("run a command once, in a fresh container of the live version", "bir komutu yayındaki sürümün yeni bir konteynerinde bir kez çalıştırır"),
			more: core.T(
				"For example a database migration. The command has the variables and the storage of the app; visitors do not notice it. Its container is removed afterwards, and gocker ends with the same exit code. An app without a container runs it in the folder of its live version.\nPut the whole line in quotes when it holds signs such as && or $NAME: gocker run blog 'npm run migrate && npm run seed'\nThe command cannot ask you anything; for that there is the terminal on the app's page. It ends when you press Ctrl+C or the connection breaks. Secret values are hidden in what it prints. You need the right to change the app and a key with full control.",
				"Örneğin bir veritabanı geçişi. Komut, uygulamanın değişkenlerini ve depolamasını kullanır; ziyaretçiler fark etmez. Konteyneri sonra kaldırılır ve gocker aynı çıkış koduyla biter. Konteynersiz bir uygulama komutu yayındaki sürümünün klasöründe çalıştırır.\n&& ya da $AD gibi işaretler varsa tüm satırı tırnak içine alın: gocker run blog 'npm run migrate && npm run seed'\nKomut size soru soramaz; bunun için uygulama sayfasında terminal var. Ctrl+C'ye basınca ya da bağlantı kopunca biter. Yazdıklarında gizli değerler görünmez. Uygulamayı değiştirme yetkiniz ve tam yetkili bir anahtarınız olmalı."),
			example: "gocker run blog npm run migrate",
		},
		{
			name: "domain", usage: core.T("domain <app> [name] [--remove NAME] [--json]", "domain <uygulama> [ad] [--remove AD] [--json]"), min: 1, max: 2, run: (*session).domain,
			about: core.T("show, add or remove the domains of an app", "bir uygulamanın alan adlarını gösterir, ekler ya da kaldırır"),
			options: []option{
				{"remove", "www.example.com", core.T("this name does not lead to the app any more", "bu ad artık uygulamaya götürmez")},
				asJSON,
			},
			example: "gocker domain blog www.example.com",
		},
		{
			name: "logs", usage: core.T("logs <app> [-n 300] [--service NAME] [--copy 2] [--on SERVER] [--trial] [--json]", "logs <uygulama> [-n 300] [--service AD] [--copy 2] [--on SUNUCU] [--trial] [--json]"), min: 1, max: 1, run: (*session).logs,
			about: core.T("show what an app writes, live until you press Ctrl+C", "bir uygulamanın yazdıklarını Ctrl+C'ye kadar canlı gösterir"),
			options: []option{
				{"n", "300", core.T("start with this many earlier lines, 1 to 5000", "bu kadar eski satırla başlar, 1 ile 5000 arası")},
				{"service", "worker", core.T("only this service of an app with several containers", "birkaç konteynerli bir uygulamanın yalnızca bu servisi")},
				{"copy", "2", core.T("which copy, when the app runs several times; the first one without this", "uygulama birden çok kez çalışıyorsa hangi kopya; yazmazsanız ilki")},
				{"on", "SERVER", core.T("the copies on this server, when the app runs on several machines", "uygulama birkaç makinede çalışıyorsa bu sunucudaki kopyalar")},
				{"trial", "", core.T("the version on trial instead of the live one", "yayındaki sürüm yerine denenen sürüm")},
				{"json", "", core.T("print one JSON object per line, for scripts", "betikler için her satırı bir JSON nesnesi olarak yazar")},
			},
			example: "gocker logs blog -n 50",
		},
		{
			name: "versions", usage: core.T("versions <app> [--json]", "versions <uygulama> [--json]"), min: 1, max: 1, options: []option{asJSON}, run: (*session).versions,
			about:   core.T("list the versions of an app", "bir uygulamanın sürümlerini listeler"),
			example: "gocker versions blog",
		},
		{
			name: "rollback", usage: core.T("rollback <app> [number] [--no-wait]", "rollback <uygulama> [numara] [--no-wait]"), min: 1, max: 2, options: []option{noWait}, run: (*session).rollback,
			about: core.T("go back to an earlier version", "önceki bir sürüme döner"),
			more: core.T(
				"Without a number it takes the newest earlier version that is still kept. See the numbers with: gocker versions <app>",
				"Numara yazmazsanız hâlâ saklanan en yeni önceki sürüme döner. Numaraları görmek için: gocker versions <uygulama>"),
			example: "gocker rollback blog 12",
		},
		{
			name: "promote", usage: core.T("promote <from app> <to app> [number] [--no-wait]", "promote <alınan uygulama> <hedef uygulama> [numara] [--no-wait]"), min: 2, max: 3, options: []option{noWait}, run: (*session).promote,
			about: core.T("put a version live that was tried in another app, without building it again", "başka bir uygulamada denenmiş bir sürümü yeniden hazırlamadan yayına alır"),
			more: core.T(
				"Both apps use the same repository. Without a number it takes the version that is live in the first one. The second app keeps its variables, addresses and data.",
				"İki uygulama da aynı depoyu kullanır. Numara yazmazsanız ilkinde yayında olan sürümü alır. İkinci uygulamanın değişkenleri, adresleri ve verileri kendisinde kalır."),
			example: "gocker promote shop-test shop",
		},
		{
			name: "start", usage: core.T("start <app>", "start <uygulama>"), min: 1, max: 1, run: (*session).start,
			about:   core.T("start an app that was stopped", "durdurulmuş bir uygulamayı başlatır"),
			example: "gocker start blog",
		},
		{
			name: "stop", usage: core.T("stop <app>", "stop <uygulama>"), min: 1, max: 1, run: (*session).stop,
			about: core.T("stop an app and keep its data", "bir uygulamayı durdurur, verilerini saklar"),
			more: core.T(
				"This stops one app. To stop Gocker itself: gocker service stop",
				"Bu, tek bir uygulamayı durdurur. Gocker'ın kendisini durdurmak için: gocker service stop"),
			example: "gocker stop blog",
		},
		{
			name: "restart", usage: core.T("restart <app>", "restart <uygulama>"), min: 1, max: 1, run: (*session).restart,
			about:   core.T("stop an app and start it again", "bir uygulamayı durdurup yeniden başlatır"),
			example: "gocker restart blog",
		},
		{
			name: "env", min: 1, max: -1, run: (*session).variables,
			usage: core.T("env <app> [set KEY=VALUE … [--secret [--build]] | unset KEY …] [--json]", "env <uygulama> [set AD=DEĞER … [--secret [--build]] | unset AD …] [--json]"),
			about: core.T("show or change the variables of an app", "bir uygulamanın değişkenlerini gösterir ya da değiştirir"),
			more: core.T(
				"“set KEY” without a value asks for it and does not show it while you type, or reads it from standard input. That is the better way for passwords: what you write in a command stays in your terminal's history. A value with several lines can be pasted there, or comes from a file: gocker env blog set CERT --secret < key.pem\nAn empty answer changes nothing; “set KEY=” stores an empty value.\nThe app uses the new values after the next deployment. Secret values are never shown.",
				"“set AD” değer olmadan yazılırsa değeri sorar ve yazarken göstermez ya da standart girdiden okur. Parolalar için doğru yol budur: komuta yazdığınız her şey terminalinizin geçmişinde kalır. Birkaç satırlık bir değeri oraya yapıştırabilir ya da bir dosyadan verebilirsiniz: gocker env blog set CERT --secret < key.pem\nBoş bir yanıt hiçbir şeyi değiştirmez; “set AD=” boş bir değer kaydeder.\nUygulama yeni değerleri bir sonraki yayına almadan sonra kullanır. Gizli değerler hiçbir zaman gösterilmez."),
			options: []option{
				{"secret", "", core.T("never show these values again, not even in the panel", "bu değerleri panelde bile bir daha göstermez")},
				{"build", "", core.T("the build needs the secret too, e.g. a key for private packages", "gizli değer hazırlama sırasında da gerekli, örneğin özel paketlerin anahtarı")},
				asJSON,
			},
			example: "gocker env blog set DATABASE_PASSWORD --secret",
		},
		{
			name: "open", usage: core.T("open <app>", "open <uygulama>"), min: 1, max: 1, run: (*session).open,
			about:   core.T("open an app in the browser, or print its address", "bir uygulamayı tarayıcıda açar ya da adresini yazar"),
			example: "gocker open blog",
		},
		{
			name: "share", usage: core.T("share <app> [--stop | --sslip]", "share <uygulama> [--stop | --sslip]"), min: 1, max: 1, run: (*session).temporary,
			about: core.T("give an app a temporary address on the internet, without a domain", "bir uygulamaya alan adı olmadan internette geçici bir adres verir"),
			more: core.T(
				"Cloudflare gives out a random address that ends in trycloudflare.com. Everybody who knows it can open the app. It ends with --stop or when Gocker restarts, and the next one is different. It is for trying things out, not for a real site. With --sslip the app gets a lasting name from sslip.io that holds the public IP address of the machine; it needs open ports, and you remove it in the panel.",
				"Cloudflare, trycloudflare.com ile biten rastgele bir adres verir. Adresi bilen herkes uygulamayı açabilir. --stop ile ya da Gocker yeniden başlayınca biter, sonraki adres farklı olur. Denemek içindir, gerçek bir site için değil. --sslip ile uygulama, sslip.io üzerinden makinenin dış IP adresini içeren kalıcı bir ad alır; açık port gerektirir ve panelden kaldırılır."),
			options: []option{{"stop", "", core.T("close the temporary address", "geçici adresi kapatır")}, {"sslip", "", core.T("a lasting name from the machine’s IP address instead", "bunun yerine makinenin IP adresinden kalıcı bir ad")}},
			example: "gocker share blog",
		},
		{
			name: "connect", min: 1, max: 1, run: (*session).connectTo,
			usage: core.T("connect <app> [--port 5432] [--password]", "connect <uygulama> [--port 5432] [--password]"),
			about: core.T("reach a database from a program on this computer", "bir veritabanına bu bilgisayardaki bir programla ulaşmayı sağlar"),
			more: core.T(
				"Opens an address on this computer, such as 127.0.0.1:5432, for DBeaver, TablePlus, psql and the like. Everything goes through the panel, so no port has to be opened to the internet, and it ends when you press Ctrl+C. It works for every app that listens on a port. You need the right to change the app.",
				"DBeaver, TablePlus, psql gibi programlar için bu bilgisayarda 127.0.0.1:5432 gibi bir adres açar. Her şey panelin içinden geçer, bu yüzden internete port açmak gerekmez; Ctrl+C ile biter. Bir portu dinleyen her uygulamada çalışır. Uygulamayı değiştirme yetkiniz olmalı."),
			options: []option{
				{"port", "5432", core.T("the port on this computer; without it the usual one of the app, or a free one", "bu bilgisayardaki port; yazmazsanız uygulamanın olağan portu ya da boş bir port")},
				{"password", "", core.T("show the password and the full address too", "şifreyi ve tam adresi de gösterir")},
			},
			example: "gocker connect shop-db",
		},
		{
			name: "access", min: 1, max: 1, run: (*session).access,
			usage: core.T("access <app> [--password] [--people WHO,…] [--from ADDRESS,…] [--both] [--block ADDRESS,…] [--open PAGE,…] [--limit 300] [--everybody] [--json]", "access <uygulama> [--password] [--people KİM,…] [--from ADRES,…] [--both] [--block ADRES,…] [--open SAYFA,…] [--limit 300] [--everybody] [--json]"),
			about: core.T("show or change who can open an app", "bir uygulamayı kimin açabileceğini gösterir ya da değiştirir"),
			more: core.T(
				"Only what you write is changed, and it counts at once. The password is asked for and not shown while you type, or read from standard input. Lists are separated by commas; an empty one, such as --from \"\", takes the entries away.\nPrograms get in with the password too: curl -u guest https://blog.example.com asks for it.",
				"Yalnızca yazdıklarınız değişir ve hemen geçerli olur. Parola sorulur ve yazarken görünmez ya da standart girdiden okunur. Listeler virgülle ayrılır; --from \"\" gibi boş bir liste kayıtları kaldırır.\nProgramlar da parolayla girebilir: curl -u guest https://blog.example.com parolayı sorar."),
			options: []option{
				{"password", "", core.T("only for people who know a password; asks for a new one", "yalnızca parolayı bilenler için; yeni bir parola sorar")},
				{"people", "@example.com,…", core.T("only for people who sign in with their company account: ada@example.com, @example.com for everybody there, the name of a group, or * for everybody at the sign-in provider", "yalnızca şirket hesabıyla giriş yapanlar için: ada@example.com, oradaki herkes için @example.com, bir grubun adı ya da giriş sağlayıcısındaki herkes için *")},
				{"from", "198.51.100.7,…", core.T("these addresses need no password; without a password nobody else gets in", "bu adreslerden parola istenmez; parola yoksa başka kimse giremez")},
				{"both", "", core.T("with --from: ask these addresses for the password too, and keep everybody else out", "--from ile: bu adreslerden de parola ister, diğer herkesi dışarıda bırakır")},
				{"block", "192.0.2.44,…", core.T("these addresses never get in", "bu adresler hiçbir zaman giremez")},
				{"open", "/health,/hooks/*", core.T("pages that stay open to everybody", "herkese açık kalacak sayfalar")},
				{"limit", "300", core.T("requests per minute from one visitor; 0 = no limit", "bir ziyaretçinin dakikadaki istek sayısı; 0 = sınırsız")},
				{"everybody", "", core.T("take away the password, the accounts and the addresses", "parolayı, hesapları ve adresleri kaldırır")},
				asJSON,
			},
			example: "gocker access blog --password",
		},
		{
			name: "maintenance", min: 1, max: 1, run: (*session).maintenance,
			usage: core.T("maintenance <app> [--on] [--off] [--title TEXT] [--text TEXT] [--from ADDRESS,…] [--json]", "maintenance <uygulama> [--on] [--off] [--title METİN] [--text METİN] [--from ADRES,…] [--json]"),
			about: core.T("show visitors your own page while you work on an app", "siz uygulama üzerinde çalışırken ziyaretçilere kendi sayfanızı gösterir"),
			more: core.T(
				"The app keeps running behind the page. Your words stay for the next time, and visitors also read them when the app is stopped or does not answer. An empty text, such as --title \"\", brings back the ready-made one.",
				"Uygulama sayfanın arkasında çalışmaya devam eder. Yazdıklarınız sonraki sefer için kalır; uygulama durduğunda ya da yanıt vermediğinde de ziyaretçiler onları okur. --title \"\" gibi boş bir metin hazır olanı geri getirir."),
			options: []option{
				{"on", "", core.T("show the page instead of the app", "uygulama yerine sayfayı gösterir")},
				{"off", "", core.T("let visitors in again", "ziyaretçileri yeniden içeri alır")},
				{"title", "\"…\"", core.T("the heading", "başlık")},
				{"text", "\"…\"", core.T("what is below it", "altındaki yazı")},
				{"from", "198.51.100.7,…", core.T("visitors from these addresses still reach the app, for example you", "bu adreslerden gelenler uygulamayı açmaya devam eder, örneğin siz")},
				asJSON,
			},
			example: "gocker maintenance blog --on",
		},
		{
			name: "export", max: 1, run: (*session).export,
			usage: core.T("export [project]", "export [proje]"),
			about: core.T("write projects, apps and checks as one file, for Git or a second panel", "projeleri, uygulamaları ve kontrolleri tek dosya olarak yazar; Git ya da ikinci bir panel için"),
			more: core.T(
				"Keep it with: gocker export > panel.yaml\nThe file has the settings, limits, domains, tasks and variables of everything you may manage. Of secrets it has only the names. Compare it or bring it to a panel with: gocker apply FILE",
				"Saklamak için: gocker export > panel.yaml\nDosyada yönetebildiğiniz her şeyin ayarları, sınırları, alan adları, görevleri ve değişkenleri bulunur. Gizli değerlerin yalnızca adları yazılır. Karşılaştırmak ya da bir panele uygulamak için: gocker apply DOSYA"),
			example: "gocker export",
		},
		{
			name: "apply", min: 1, max: 1, run: (*session).apply,
			usage: core.T("apply <file> [--yes] [--delete]", "apply <dosya> [--yes] [--delete]"),
			about: core.T("show how the panel differs from such a file, then change the panel", "panelin böyle bir dosyadan farkını gösterir, sonra paneli değiştirir"),
			more: core.T(
				"First you see the difference, then you are asked. What the file does not name stays as it is. An app, its data and a project are never deleted this way, also not with --delete.\nSecrets the panel does not have yet are asked for and not shown while you type. In a script nothing is asked: without --yes nothing is changed, and the exit code is 1 when there is a difference.",
				"Önce farkı görürsünüz, sonra size sorulur. Dosyada yazmayan her şey olduğu gibi kalır. Bir uygulama, verileri ve bir proje bu yolla asla silinmez, --delete ile de.\nPanelde henüz olmayan gizli değerler sorulur ve yazarken görünmez. Betiklerde soru sorulmaz: --yes yoksa hiçbir şey değişmez ve fark varsa çıkış kodu 1 olur."),
			options: []option{
				{"yes", "", core.T("do not ask, for scripts", "sormaz, betikler için")},
				{"delete", "", core.T("take away domains, tasks, variables, storage and checks that the file does not name", "dosyada yazmayan alan adlarını, görevleri, değişkenleri, depolama alanlarını ve kontrolleri kaldırır")},
			},
			example: "gocker apply panel.yaml",
		},
		{
			name: "mcp", usage: core.T("mcp", "mcp"), run: (*session).mcp,
			about: core.T("connect an AI assistant with the panel (Model Context Protocol)", "bir yapay zekâ asistanını panele bağlar (Model Context Protocol)"),
			more: core.T(
				"The assistant starts this command itself and then does what your key allows: list apps, read logs, publish. Sign in first with a key that may only look, if it should not change anything. With Claude Code: claude mcp add gocker -- gocker mcp",
				"Asistan bu komutu kendisi başlatır ve anahtarınızın izin verdiklerini yapar: uygulamaları listeler, günlükleri okur, yayınlar. Hiçbir şeyi değiştirmesin istiyorsanız önce yalnızca bakabilen bir anahtarla giriş yapın. Claude Code ile: claude mcp add gocker -- gocker mcp"),
			example: "gocker mcp",
		},
		{
			name: "security", usage: core.T("security [--json]", "security [--json]"), options: []option{asJSON}, run: (*session).security,
			about:   core.T("check the machine and show the commands that fix it", "makineyi kontrol eder, düzelten komutları gösterir"),
			example: "gocker security",
		},
		{
			name: "scan", max: 1, run: (*session).scan,
			usage: core.T("scan [folder] [--online] [--json]  |  scan --app <app> [--json]", "scan [klasör] [--online] [--json]  |  scan --app <uygulama> [--json]"),
			about: core.T("look for passwords and packages with known holes in your code", "kodunuzda unutulmuş parolaları ve açığı bilinen paketleri arar"),
			more: core.T(
				"Works without a panel, on the folder you are in or the one you name. The exit code is 1 when something urgent or serious was found, or when nothing could be looked at, so a build can stop there. With --app it is also 1 when the last scan failed.",
				"Panel olmadan, bulunduğunuz ya da yazdığınız klasörde çalışır. Acil ya da ciddi bir şey bulunursa ya da hiçbir şeye bakılamadıysa çıkış kodu 1 olur; böylece otomatik derlemeniz orada durabilir. --app ile son tarama başarısız olduysa da 1 olur."),
			options: []option{
				{"online", "", core.T("compare packages with osv.dev; sends their names and versions, never your code", "paketleri osv.dev ile karşılaştırır; yalnızca ad ve sürümlerini gönderir, kodunuzu asla")},
				{"app", "<app>", core.T("show the panel's last scan of an app instead", "bunun yerine panelin bir uygulama için yaptığı son taramayı gösterir")},
				{"json", "", core.T("print the result as JSON, for scripts", "sonucu betikler için JSON olarak yazar")},
			},
			example: "gocker scan . --online",
		},
	}
}

// help is the text of gocker <command> --help.
func (c command) help(locale string) string {
	var b strings.Builder
	stop := "."
	if locale == "zh" || locale == "ja" {
		stop = "。"
	}
	b.WriteString("gocker " + c.usage.In(locale) + "\n\n" + upperFirst(c.about.In(locale), locale) + stop + "\n")
	if !c.more.IsZero() {
		b.WriteString(c.more.In(locale) + "\n")
	}
	if len(c.options) > 0 {
		b.WriteString("\n")
		rows := make([][]string, 0, len(c.options))
		for _, o := range c.options {
			rows = append(rows, []string{strings.TrimSpace(dashed(o.name) + " " + o.value), o.help.In(locale)})
		}
		b.WriteString(columns(rows, "  "))
	}
	b.WriteString("\n" + core.T("Example:", "Örnek:").In(locale) + "\n  " + c.example)
	return b.String()
}

func summary(locale string) string {
	rows := [][]string{}
	for _, c := range commands() {
		rows = append(rows, []string{"gocker " + c.short(locale), c.about.In(locale)})
	}
	return columns(rows, "  ") + core.T("Every command explains itself with --help.", "Her komut --help ile kendini açıklar.").In(locale) + "\n"
}

// short is the usage without options, which would make the list too wide.
func (c command) short(locale string) string {
	u, _, _ := strings.Cut(c.usage.In(locale), " [--")
	u, _, _ = strings.Cut(u, " [set")
	u, _, _ = strings.Cut(u, " [-n")
	return u
}

func upperFirst(s, locale string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	first := strings.ToUpper(string(r[0]))
	if r[0] == 'i' && locale == "tr" {
		first = "İ"
	}
	return first + string(r[1:])
}
