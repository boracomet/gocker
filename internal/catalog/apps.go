package catalog

import (
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// privateNets are the addresses containers see our proxy at. No visitor comes from them directly,
// because apps publish their ports on 127.0.0.1 only.
const privateNets = "10.0.0.0/8 172.16.0.0/12 192.168.0.0/16"

// slowStart is for apps that prepare a lot at their first start. Ended in the middle of it, they may not recover.
const slowStart = 10 * time.Minute

var apps = []Template{
	{
		ID: "wordpress", Name: "WordPress", Category: categoryApp, Icon: "globe", Web: true, MemoryMB: 512,
		Description: core.T(
			"Build a website or blog without writing code. It needs a database: start MariaDB or MySQL first, then copy the values from that app's page into the fields here. The first visitor creates the administrator account, so open it right away.",
			"Kod yazmadan web sitesi ya da blog kurun. Bir veritabanına ihtiyaç duyar: önce MariaDB ya da MySQL başlatın, sonra o uygulamanın sayfasındaki değerleri buradaki alanlara kopyalayın. İlk giren kişi yönetici hesabını oluşturur, bu yüzden hemen açın."),
		Fields: []Field{
			{Key: "host", Label: core.T("Database host", "Veritabanı sunucusu"), rule: hostRule,
				Help: core.T("The line “Host” on the page of your database app, for example mariadb.", "Veritabanı uygulamanızın sayfasındaki “Sunucu” satırı, örneğin mariadb.")},
			{Key: "database", Label: core.T("Database name", "Veritabanı adı"), Default: "app", rule: nameRule,
				Help: core.T("The line “Database” on the same page.", "Aynı sayfadaki “Veritabanı” satırı.")},
			{Key: "user", Label: core.T("Database user", "Veritabanı kullanıcısı"), Default: "app", rule: nameRule,
				Help: core.T("The line “User” on the same page.", "Aynı sayfadaki “Kullanıcı” satırı.")},
			{Key: "password", Label: core.T("Database password", "Veritabanı şifresi"), Secret: true,
				Help: core.T("The line “Password” on the same page.", "Aynı sayfadaki “Şifre” satırı.")},
		},
		Image: "wordpress:7.2-php8.4-apache", Port: 80,
		Env: []core.EnvVar{
			plain("WORDPRESS_DB_HOST", "{{host}}"), plain("WORDPRESS_DB_NAME", "{{database}}"),
			plain("WORDPRESS_DB_USER", "{{user}}"), secret("WORDPRESS_DB_PASSWORD", "{{password}}"),
			// WordPress remembers the address it was installed at. Following the visitor's address instead
			// means that a domain can be added later. Only names of this app ever reach it.
			plain("WORDPRESS_CONFIG_EXTRA", `define('WP_HOME', (($_SERVER['HTTPS'] ?? '') === 'on' ? 'https://' : 'http://') . ($_SERVER['HTTP_HOST'] ?? 'localhost')); define('WP_SITEURL', WP_HOME);`),
		},
		Volumes: []core.Volume{volume("site", "/var/www/html")},
	},
	{
		ID: "n8n", Name: "n8n", Category: categoryApp, Icon: "flow", Web: true, MemoryMB: 1024,
		Description: core.T(
			"Let your tools work together: when something happens in one app, n8n does something in another. You draw the steps, no code needed. The first visitor creates the owner account, so open it right away. If you add a domain later, type its https address into the variable N8N_WEBHOOK_URL, or other services cannot reach your steps, and set N8N_SECURE_COOKIE to true.",
			"Araçlarınızı birbirine bağlayın: bir uygulamada bir şey olduğunda n8n başka bir uygulamada iş yapar. Adımları çizersiniz, kod gerekmez. İlk giren kişi sahip hesabını oluşturur, bu yüzden hemen açın. Sonradan alan adı eklerseniz https adresini N8N_WEBHOOK_URL değişkenine yazın, yoksa diğer servisler adımlarınıza ulaşamaz; N8N_SECURE_COOKIE değişkenini de true yapın."),
		Fields: []Field{
			address("http://localhost:5678", "N8N_WEBHOOK_URL"),
			{Key: "zone", Label: core.T("Time zone", "Saat dilimi"), Default: "UTC", rule: zoneRule,
				Help: core.T("Scheduled steps run at this local time, for example Europe/Istanbul.", "Zamanlanmış adımlar bu yerel saate göre çalışır, örneğin Europe/Istanbul.")},
		},
		Image: "n8nio/n8n:2", Port: 5678, HealthPath: "/healthz",
		Env: []core.EnvVar{
			plain("N8N_WEBHOOK_URL", "{{address}}"), plain("GENERIC_TIMEZONE", "{{zone}}"), plain("N8N_PROXY_HOPS", "1"),
			// With "true" n8n refuses to open at its local http address, so only an https name switches it on.
			plain("N8N_SECURE_COOKIE", "{{https}}"),
		},
		Volumes: []core.Volume{volume("data", "/home/node/.n8n")},
	},
	{
		ID: "uptime-kuma", Name: "Uptime Kuma", Category: categoryApp, Icon: "pulse", Web: true, MemoryMB: 512,
		Description: core.T(
			"Watches your websites and tells you when one of them stops working. The first visitor creates the administrator account, so open it right away.",
			"Web sitelerinizi izler ve biri çalışmadığında size haber verir. İlk giren kişi yönetici hesabını oluşturur, bu yüzden hemen açın."),
		Fields: []Field{},
		Image:  "louislam/uptime-kuma:2", Port: 3001,
		Env:     []core.EnvVar{plain("UPTIME_KUMA_DB_TYPE", "sqlite")},
		Volumes: []core.Volume{volume("data", "/app/data")},
	},
	{
		ID: "umami", Name: "Umami", Category: categoryApp, Icon: "chart", Web: true, MemoryMB: 512,
		Description: core.T(
			"Shows how many people visit your website, without cookies and without following them around. It needs a PostgreSQL database: start that first. Sign in with the name “admin” and the password “umami”, and change the password at once.",
			"Web sitenizi kaç kişinin ziyaret ettiğini çerez kullanmadan ve kimseyi takip etmeden gösterir. Bir PostgreSQL veritabanı ister: önce onu başlatın. “admin” adı ve “umami” şifresiyle girin ve şifreyi hemen değiştirin."),
		Fields: []Field{
			{Key: "databaseUrl", Label: core.T("Database address", "Veritabanı adresi"), Secret: true, rule: postgresRule,
				Help: core.T("Copy the line “Full address” from the page of your PostgreSQL app.", "PostgreSQL uygulamanızın sayfasındaki “Tam adres” satırını kopyalayın.")},
			made("appSecret", core.T("Secret key", "Gizli anahtar"), core.T("Protects sign-ins. Leave it empty and we make one.", "Oturumları korur. Boş bırakın, bir tane üretilir.")),
		},
		Image: "umamisoftware/umami:3.5", Port: 3000, HealthPath: "/api/heartbeat",
		Env: []core.EnvVar{secret("DATABASE_URL", "{{databaseUrl}}"), secret("APP_SECRET", "{{appSecret}}")},
	},
	{
		ID: "gitea", Name: "Gitea", Category: categoryApp, Icon: "code", Web: true, MemoryMB: 512,
		Description: core.T(
			"Your own place for code, like a small GitHub. Code is sent and fetched over the web address (https), not over SSH. The first account becomes the administrator, so create yours right away; it then approves everybody else.",
			"Küçük bir GitHub gibi, kodlarınız için size ait bir yer. Kod SSH ile değil web adresi (https) üzerinden gönderilip alınır. İlk hesap yönetici olur, bu yüzden kendinizinkini hemen oluşturun; diğer herkesi siz onaylarsınız."),
		Fields: []Field{
			made("secretKey", core.T("Secret key", "Gizli anahtar"), core.T("Protects stored sign-in data. Leave it empty and we make one. Do not change it later.", "Saklanan giriş bilgilerini korur. Boş bırakın, bir tane üretilir. Sonradan değiştirmeyin.")),
		},
		Image: "gitea/gitea:28-rootless", Port: 3000, HealthPath: "/api/healthz",
		Env: []core.EnvVar{
			plain("GITEA__database__DB_TYPE", "sqlite3"), secret("GITEA__security__SECRET_KEY", "{{secretKey}}"),
			plain("GITEA__security__INSTALL_LOCK", "true"), // skip the technical setup page, which any visitor could fill in
			plain("GITEA__server__DISABLE_SSH", "true"),
			plain("GITEA__service__DISABLE_REGISTRATION", "false"), plain("GITEA__service__REGISTER_MANUAL_CONFIRM", "true"),
		},
		Volumes: []core.Volume{volume("data", "/var/lib/gitea"), volume("config", "/etc/gitea")},
	},
	{
		ID: "vaultwarden", Name: "Vaultwarden", Category: categoryApp, Icon: "lock", Web: true, MemoryMB: 256,
		Description: core.T(
			"Keeps your passwords safe and brings them to all your devices. It works with the Bitwarden apps and needs a domain with https: if you add it later, type its address into the variable DOMAIN. After creating your account, set the variable SIGNUPS_ALLOWED to false so that nobody else can join.",
			"Şifrelerinizi güvenle saklar ve tüm cihazlarınıza getirir. Bitwarden uygulamalarıyla çalışır ve https'li bir alan adı ister: sonradan eklerseniz adresini DOMAIN değişkenine yazın. Hesabınızı oluşturduktan sonra SIGNUPS_ALLOWED değişkenini false yapın ki başka kimse katılamasın."),
		Fields: []Field{
			address("http://localhost", "DOMAIN"),
			made("adminToken", core.T("Password of the settings page", "Ayar sayfasının şifresi"), core.T("Opens the page /admin. Leave it empty and we make a strong one.", "/admin sayfasını açar. Boş bırakın, güçlü bir şifre üretilir.")),
		},
		// Its makers offer exact versions or the newest one, nothing in between. With an exact one, security fixes
		// would never arrive.
		Image: "vaultwarden/server:latest-alpine", Port: 80, HealthPath: "/alive",
		Env:        []core.EnvVar{plain("DOMAIN", "{{address}}"), plain("SIGNUPS_ALLOWED", "true"), secret("ADMIN_TOKEN", "{{adminToken}}")},
		Volumes:    []core.Volume{volume("data", "/data")},
		Connection: []Connection{line(core.T("Settings page", "Ayar sayfası"), "/admin"), hidden(core.T("Password of the settings page", "Ayar sayfasının şifresi"), "{{env:ADMIN_TOKEN}}")},
	},
	{
		ID: "nextcloud", Name: "Nextcloud", Category: categoryApp, Icon: "cloud", Web: true, MemoryMB: 1024,
		Description: core.T(
			"Your own cloud for files, calendars and contacts, for you, your family or a small team. The first start takes a few minutes.",
			"Dosyalar, takvimler ve kişiler için size ait bir bulut; kendiniz, aileniz ya da küçük bir ekip için. İlk açılış birkaç dakika sürer."),
		Fields: []Field{
			{Key: "adminUser", Label: core.T("Your sign-in name", "Giriş adınız"), Default: "admin", rule: nameRule,
				Help: core.T("The first account. It may change everything.", "İlk hesap. Her şeyi değiştirebilir.")},
			made("adminPassword", core.T("Your password", "Şifreniz"), core.T("Leave it empty and we make a strong one. You find it on the app's page afterwards.", "Boş bırakın, güçlü bir şifre üretilir. Sonra uygulamanın sayfasında görebilirsiniz.")),
		},
		Image: "nextcloud:35-apache", Port: 80, HealthPath: "/status.php", StartTime: slowStart,
		// When its first start is interrupted, the image takes the copied files for a finished installation and
		// shows the setup page to every visitor. Nothing was finished as long as both signs of it are missing: then
		// the file that says so and the half-made database go, and the image installs again.
		Command: `cd /var/www/html; grep -qs "'installed' => true" config/config.php || [ -f data/.ncdata ] || ` +
			`rm -f version.php data/nextcloud.db*; exec /entrypoint.sh apache2-foreground`,
		Env: []core.EnvVar{
			plain("SQLITE_DATABASE", "nextcloud"),
			plain("NEXTCLOUD_ADMIN_USER", "{{adminUser}}"), secret("NEXTCLOUD_ADMIN_PASSWORD", "{{adminPassword}}"),
			// Read at the first start only. The proxy already lets through nothing but this app's names, and
			// with a list a domain that is added later would be refused.
			plain("NEXTCLOUD_TRUSTED_DOMAINS", "*"),
			// Nextcloud must see the proxy's own address, or it does not believe that visitors use https.
			plain("TRUSTED_PROXIES", privateNets), plain("APACHE_DISABLE_REWRITE_IP", "1"),
		},
		Volumes:    []core.Volume{volume("data", "/var/www/html")},
		Connection: []Connection{line(core.T("Sign-in name", "Giriş adı"), "{{env:NEXTCLOUD_ADMIN_USER}}"), hidden(core.T("First password", "İlk şifre"), "{{env:NEXTCLOUD_ADMIN_PASSWORD}}")},
	},
	{
		ID: "metabase", Name: "Metabase", Category: categoryApp, Icon: "chart", Web: true, MemoryMB: 2048,
		Description: core.T(
			"Turns the data in your databases into charts that everybody understands. It needs a lot of memory (2 GB) and a minute or two to start. The first visitor sets it up, so open it right away. It keeps its accounts and charts in a simple built-in database, which is fine for trying it out. For lasting work, connect it to a PostgreSQL app of its own first: Metabase's documentation explains the variable MB_DB_CONNECTION_URI.",
			"Veritabanlarınızdaki verileri herkesin anlayacağı grafiklere dönüştürür. Çok bellek (2 GB) ister, açılması bir iki dakika sürer. İlk giren kişi kurulumu yapar, bu yüzden hemen açın. Hesaplarını ve grafiklerini basit bir yerleşik veritabanında tutar; bu, denemek için yeterlidir. Kalıcı işler için onu önce kendine ait bir PostgreSQL uygulamasına bağlayın: MB_DB_CONNECTION_URI değişkenini Metabase'in belgeleri anlatır."),
		Fields: []Field{
			{Key: "encryptionKey", Label: core.T("Secret key", "Gizli anahtar"), Secret: true, Generated: true, rule: longKeyRule, // Metabase refuses a shorter one
				Help: core.T("Protects the database passwords you save in it. Leave it empty and we make one. Do not change it later.", "İçine kaydettiğiniz veritabanı şifrelerini korur. Boş bırakın, bir tane üretilir. Sonradan değiştirmeyin.")},
		},
		Image: "metabase/metabase:v0.64.x", Port: 3000, HealthPath: "/api/health", StartTime: slowStart,
		Env: []core.EnvVar{
			plain("MB_DB_FILE", "/metabase-data/metabase.db"), secret("MB_ENCRYPTION_SECRET_KEY", "{{encryptionKey}}"),
			plain("JAVA_OPTS", "-XX:MaxRAMPercentage=70"), // Java would use only a quarter of the memory it gets
		},
		Volumes: []core.Volume{volume("data", "/metabase-data")},
	},
	{
		ID: "ghost", Name: "Ghost", Category: categoryApp, Icon: "note", Web: true, MemoryMB: 512,
		Description: core.T(
			"A blog or magazine with a calm editor, newsletters and members. It needs a MySQL database (not MariaDB): start that first. Then open the page /ghost right away, because its first visitor creates the owner account.",
			"Sade bir düzenleyicisi, bültenleri ve üyeleri olan bir blog ya da dergi. Bir MySQL veritabanına ihtiyaç duyar (MariaDB değil): önce onu başlatın. Sonra /ghost sayfasını hemen açın, çünkü oraya ilk giren kişi sahip hesabını oluşturur."),
		Fields: []Field{
			{Key: "address", Label: core.T("Web address", "Web adresi"), rule: urlRule,
				Help: core.T("The address your visitors will use. All links lead there, so it has to be right. If it changes later, type the new one into the variable url.", "Ziyaretçilerinizin kullanacağı adres. Tüm bağlantılar oraya gider, bu yüzden doğru olmalıdır. Sonradan değişirse yenisini url değişkenine yazın.")},
			{Key: "host", Label: core.T("Database host", "Veritabanı sunucusu"), rule: hostRule,
				Help: core.T("The line “Host” on the page of your MySQL app, for example mysql.", "MySQL uygulamanızın sayfasındaki “Sunucu” satırı, örneğin mysql.")},
			{Key: "database", Label: core.T("Database name", "Veritabanı adı"), Default: "app", rule: nameRule,
				Help: core.T("The line “Database” on the same page.", "Aynı sayfadaki “Veritabanı” satırı.")},
			{Key: "user", Label: core.T("Database user", "Veritabanı kullanıcısı"), Default: "app", rule: nameRule,
				Help: core.T("The line “User” on the same page.", "Aynı sayfadaki “Kullanıcı” satırı.")},
			{Key: "password", Label: core.T("Database password", "Veritabanı şifresi"), Secret: true,
				Help: core.T("The line “Password” on the same page.", "Aynı sayfadaki “Şifre” satırı.")},
		},
		Image: "ghost:6-alpine", Port: 2368, StartTime: slowStart,
		Env: []core.EnvVar{
			plain("url", "{{address}}"), plain("database__client", "mysql"), plain("database__connection__host", "{{host}}"),
			plain("database__connection__database", "{{database}}"), plain("database__connection__user", "{{user}}"),
			secret("database__connection__password", "{{password}}"),
			// Ghost wants to mail a code to everybody who signs in on a new device. As long as no mail server is set
			// up, that would lock out its owner.
			plain("security__staffDeviceVerification", "false"),
		},
		Volumes:    []core.Volume{volume("content", "/var/lib/ghost/content")},
		Connection: []Connection{line(core.T("Editor page", "Düzenleme sayfası"), "/ghost")},
	},
	{
		ID: "directus", Name: "Directus", Category: categoryApp, Icon: "database", Web: true, MemoryMB: 1024,
		Description: core.T(
			"Manage the content of your websites and apps in a clear panel and fetch it from your own code. It keeps its data in a small built-in database. Its makers offer it for free to organizations below 50 people and 5 million dollars a year; a few functions, such as sign-in through other services, need their license key.",
			"Web sitelerinizin ve uygulamalarınızın içeriğini düzenli bir panelden yönetin, kendi kodunuzdan alın. Verilerini küçük bir yerleşik veritabanında tutar. Yapımcıları onu 50 kişinin ve yılda 5 milyon doların altındaki kuruluşlara ücretsiz sunar; başka hizmetlerle giriş gibi birkaç işlev için lisans anahtarı gerekir."),
		Fields: []Field{
			{Key: "email", Label: core.T("Your e-mail address", "E-posta adresiniz"), rule: emailRule,
				Help: core.T("You sign in with it. The first account may change everything.", "Bununla girersiniz. İlk hesap her şeyi değiştirebilir.")},
			made("adminPassword", core.T("Your password", "Şifreniz"), core.T("Leave it empty and we make a strong one. You find it on the app's page afterwards.", "Boş bırakın, güçlü bir şifre üretilir. Sonra uygulamanın sayfasında görebilirsiniz.")),
			address("http://localhost:8055", "PUBLIC_URL"),
			made("secretKey", core.T("Secret key", "Gizli anahtar"), core.T("Protects sign-ins. Leave it empty and we make one.", "Oturumları korur. Boş bırakın, bir tane üretilir.")),
		},
		Image: "directus/directus:12", Port: 8055, HealthPath: "/server/ping", StartTime: slowStart,
		Env: []core.EnvVar{
			secret("SECRET", "{{secretKey}}"), plain("ADMIN_EMAIL", "{{email}}"), secret("ADMIN_PASSWORD", "{{adminPassword}}"),
			plain("PUBLIC_URL", "{{address}}"), plain("IP_TRUST_PROXY", "true"), // only our proxy reaches its port
		},
		Volumes:    []core.Volume{volume("database", "/directus/database"), volume("uploads", "/directus/uploads"), volume("extensions", "/directus/extensions")},
		Connection: []Connection{line(core.T("Sign-in name", "Giriş adı"), "{{env:ADMIN_EMAIL}}"), hidden(core.T("First password", "İlk şifre"), "{{env:ADMIN_PASSWORD}}")},
	},
	{
		ID: "grafana", Name: "Grafana", Category: categoryApp, Icon: "chart", Web: true, MemoryMB: 512,
		Description: core.T(
			"Draws live charts from your databases and measurements and warns you when a value leaves its range. You add the places it reads from after signing in.",
			"Veritabanlarınızdan ve ölçümlerinizden canlı grafikler çizer, bir değer aralığının dışına çıkınca sizi uyarır. Verileri okuyacağı yerleri giriş yaptıktan sonra eklersiniz."),
		Fields: []Field{
			{Key: "adminUser", Label: core.T("Your sign-in name", "Giriş adınız"), Default: "admin", rule: nameRule,
				Help: core.T("The first account. It may change everything.", "İlk hesap. Her şeyi değiştirebilir.")},
			made("adminPassword", core.T("Your password", "Şifreniz"), core.T("Leave it empty and we make a strong one. You find it on the app's page afterwards.", "Boş bırakın, güçlü bir şifre üretilir. Sonra uygulamanın sayfasında görebilirsiniz.")),
			address("http://localhost:3000", "GF_SERVER_ROOT_URL"),
		},
		Image: "grafana/grafana:13.4", Port: 3000, HealthPath: "/api/health",
		Env: []core.EnvVar{
			plain("GF_SECURITY_ADMIN_USER", "{{adminUser}}"), secret("GF_SECURITY_ADMIN_PASSWORD", "{{adminPassword}}"),
			plain("GF_SERVER_ROOT_URL", "{{address}}"), plain("GF_ANALYTICS_REPORTING_ENABLED", "false"),
		},
		Volumes:    []core.Volume{volume("data", "/var/lib/grafana")},
		Connection: []Connection{line(core.T("Sign-in name", "Giriş adı"), "{{env:GF_SECURITY_ADMIN_USER}}"), hidden(core.T("First password", "İlk şifre"), "{{env:GF_SECURITY_ADMIN_PASSWORD}}")},
	},
	{
		ID: "memos", Name: "Memos", Category: categoryApp, Icon: "note", Web: true, MemoryMB: 256,
		Description: core.T(
			"A quick notebook in your browser for thoughts, lists and links. The first account becomes the administrator, so create yours right away; you can then close sign-ups in its settings.",
			"Düşünceler, listeler ve bağlantılar için tarayıcınızda hızlı bir not defteri. İlk hesap yönetici olur, bu yüzden kendinizinkini hemen oluşturun; sonra ayarlarından yeni kayıtları kapatabilirsiniz."),
		Fields: []Field{},
		Image:  "neosmemo/memos:26.11", Port: 5230, HealthPath: "/healthz",
		Env:     []core.EnvVar{},
		Volumes: []core.Volume{volume("data", "/var/opt/memos")},
	},
	{
		ID: "freshrss", Name: "FreshRSS", Category: categoryApp, Icon: "rss", Web: true, MemoryMB: 256,
		Description: core.T(
			"Collects the news of all the websites you like in one place. The first visitor answers a few questions and becomes the administrator, so open it right away. Choose SQLite when it asks for a database.",
			"Sevdiğiniz tüm sitelerin haberlerini tek yerde toplar. İlk giren kişi birkaç soruyu yanıtlar ve yönetici olur, bu yüzden hemen açın. Veritabanı sorulduğunda SQLite'ı seçin."),
		Fields: []Field{},
		Image:  "freshrss/freshrss:1-alpine", Port: 80,
		Env:     []core.EnvVar{plain("CRON_MIN", "7,37")}, // fetch news twice an hour
		Volumes: []core.Volume{volume("data", "/var/www/FreshRSS/data"), volume("extensions", "/var/www/FreshRSS/extensions")},
	},
	{
		ID: "adminer", Name: "Adminer", Category: categoryApp, Icon: "database", Web: true, MemoryMB: 128,
		Description: core.T(
			"Look into your databases and change them in the browser. It works with PostgreSQL, MySQL and MariaDB. Sign in with the user and password of your database app; for PostgreSQL, first choose PostgreSQL in the field “System”. Give it no public domain: only you should be able to open it.",
			"Veritabanlarınıza tarayıcıdan bakın ve onları değiştirin. PostgreSQL, MySQL ve MariaDB ile çalışır. Veritabanı uygulamanızın kullanıcısı ve şifresiyle girin; PostgreSQL için önce “Sistem” alanında PostgreSQL'i seçin. Ona herkese açık bir alan adı vermeyin: yalnızca siz açabilmelisiniz."),
		Fields: []Field{
			{Key: "server", Label: core.T("Database host", "Veritabanı sunucusu"), rule: hostRule,
				Help: core.T("The line “Host” on the page of your database app. It is only filled in for you, you can use others too.", "Veritabanı uygulamanızın sayfasındaki “Sunucu” satırı. Yalnızca sizin için doldurulur, başkalarını da kullanabilirsiniz.")},
		},
		Image: "adminer:5-standalone", Port: 8080,
		Env: []core.EnvVar{plain("ADMINER_DEFAULT_SERVER", "{{server}}")},
	},
	{
		ID: "static", Name: "Simple page", Category: categoryApp, Icon: "globe", Web: true, MemoryMB: 128,
		Description: core.T(
			"One page with your title and your text, for example “Opening soon”. For a whole website, connect the GitHub repository with its files instead.",
			"Başlığınız ve metninizle tek bir sayfa, örneğin “Yakında açılıyoruz”. Bütün bir web sitesi için bunun yerine dosyalarının bulunduğu GitHub deposunu bağlayın."),
		Fields: []Field{
			{Key: "title", Label: core.T("Title", "Başlık"), Help: core.T("Shown in large letters, for example Opening soon.", "Büyük puntoyla gösterilir, örneğin Yakında açılıyoruz.")},
			{Key: "text", Label: core.T("Text", "Metin"), Help: core.T("One or two sentences for your visitors.", "Ziyaretçileriniz için bir iki cümle.")},
		},
		Image: "nginx:1.30-alpine", Port: 80,
		Command: `e() { printf %s "$1" | sed 's/&/\&amp;/g;s/</\&lt;/g;s/>/\&gt;/g'; }; ` +
			`printf '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>%s</title>` +
			`<style>body{margin:0;min-height:100vh;display:grid;place-content:center;padding:24px;text-align:center;font:18px/1.6 system-ui;color-scheme:light dark}</style>` +
			`<h1>%s</h1><p>%s</p>' "$(e "$PAGE_TITLE")" "$(e "$PAGE_TITLE")" "$(e "$PAGE_TEXT")" > /usr/share/nginx/html/index.html && exec nginx -g 'daemon off;'`,
		Env: []core.EnvVar{plain("PAGE_TITLE", "{{title}}"), plain("PAGE_TEXT", "{{text}}")},
	},
}
