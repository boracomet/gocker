package catalog

import "github.com/boracomet/gocker/internal/core"

// insidePassword is for a database that only the app itself uses.
func insidePassword() Field {
	return made("dbPassword", core.T("Password of its database", "Veritabanının şifresi"),
		core.T("Only this app uses it. Leave it empty and we make a strong one.", "Yalnızca bu uygulama kullanır. Boş bırakın, güçlü bir şifre üretilir."))
}

func adminUser() Field {
	return Field{Key: "adminUser", Label: core.T("Your sign-in name", "Giriş adınız"), Default: "admin", rule: nameRule,
		Help: core.T("The first account. It may change everything.", "İlk hesap. Her şeyi değiştirebilir.")}
}

func adminEmail() Field {
	return Field{Key: "email", Label: core.T("Your e-mail address", "E-posta adresiniz"), rule: emailRule,
		Help: core.T("You sign in with it. The first account may change everything.", "Bununla girersiniz. İlk hesap her şeyi değiştirebilir.")}
}

func adminPassword() Field {
	return made("adminPassword", core.T("Your password", "Şifreniz"),
		core.T("Leave it empty and we make a strong one. You find it on the app's page afterwards.", "Boş bırakın, güçlü bir şifre üretilir. Sonra uygulamanın sayfasında görebilirsiniz."))
}

func secretKey() Field {
	return Field{Key: "secretKey", Label: core.T("Secret key", "Gizli anahtar"), Secret: true, Generated: true, rule: longKeyRule,
		Help: core.T("Protects sign-ins. Leave it empty and we make one. Do not change it later.", "Oturumları korur. Boş bırakın, bir tane üretilir. Sonradan değiştirmeyin.")}
}

// signIn tells the first account, which the variables user and password hold.
func signIn(user, password string) []Connection {
	return []Connection{line(core.T("Sign-in name", "Giriş adı"), "{{env:"+user+"}}"), hidden(core.T("First password", "İlk şifre"), "{{env:"+password+"}}")}
}

// Databases in here look themselves whether they are ready, so that the app does not start before. They are asked at
// 127.0.0.1, where they do not answer yet while they still prepare their files.

func postgresPart(user, database string) string {
	return `
  db:
    image: postgres:18-alpine
    restart: unless-stopped
    environment:
      POSTGRES_DB: ` + database + `
      POSTGRES_USER: ` + user + `
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    volumes:
      - database:/var/lib/postgresql
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U ` + user + ` -d ` + database + `"]
      interval: 10s
      timeout: 5s
      retries: 60
`
}

func mariadbPart(name string) string {
	return `
  db:
    image: mariadb:11.8
    restart: unless-stopped
    environment:
      MARIADB_DATABASE: ` + name + `
      MARIADB_USER: ` + name + `
      MARIADB_PASSWORD: ${DB_PASSWORD}
      MARIADB_RANDOM_ROOT_PASSWORD: "1"
    volumes:
      - database:/var/lib/mysql
    healthcheck:
      test: ["CMD", "healthcheck.sh", "--connect", "--innodb_initialized"]
      interval: 10s
      timeout: 5s
      retries: 60
`
}

// several holds the apps that bring their database along.
var several = []Template{
	{
		ID: "pursae", Name: "Pursae", Category: categoryApp, Icon: "globe", Web: true, MemoryMB: 768,
		Description: core.T(
			"From the maker of Gocker: WordPress written anew in Go, with the same admin pages, a page builder and a shop built in. It brings its own database. The first page asks for the setup code, which stands on the app's page here. Once a day it tells pursae.com its address, its version and what is installed; you can turn the statistics off in its settings.",
			"Gocker'ı yapandan: Go ile yeniden yazılmış WordPress; yönetim sayfaları aynı, sayfa oluşturucu ve mağaza içinde. Veritabanı içinde gelir. İlk sayfa kurulum kodunu sorar, kod buradaki uygulama sayfasında yazar. Günde bir kez adresini, sürümünü ve kurulu olanları pursae.com'a bildirir; istatistikleri ayarlarından kapatabilirsiniz."),
		Fields: []Field{made("setupCode", core.T("Setup code", "Kurulum kodu"),
			core.T("Only who knows it can set up the website. Leave it empty and we make one. You find it on the app's page afterwards.", "Web sitesini yalnızca bunu bilen kurabilir. Boş bırakın, bir tane üretilir. Sonra uygulamanın sayfasında görebilirsiniz.")), insidePassword()},
		Service: "pursae", Port: 8080, StartTime: slowStart,
		Env:        []core.EnvVar{secret("SETUP_TOKEN", "{{setupCode}}"), secret("DB_PASSWORD", "{{dbPassword}}")},
		Connection: []Connection{hidden(core.T("Setup code", "Kurulum kodu"), "{{env:SETUP_TOKEN}}")},
		// It knows PostgreSQL 16 and 17, so it does not get the one the others have. Its address is the one it is set up at.
		Compose: `services:
  pursae:
    image: ghcr.io/pursae/pursae:0.9
    restart: unless-stopped
    stop_grace_period: 35s
    depends_on:
      db: {condition: service_healthy}
    environment:
      DATABASE_URL: postgres://pursae:${DB_PASSWORD}@db:5432/pursae?sslmode=disable
      PURSAE_UPLOADS_DIR: /data/uploads
      PURSAE_SETUP_TOKEN: ${SETUP_TOKEN}
      PURSAE_TRUST_DEV_KEY: "0"
    volumes:
      - data:/data

  db:
    image: postgres:17-alpine
    restart: unless-stopped
    environment:
      POSTGRES_DB: pursae
      POSTGRES_USER: pursae
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    volumes:
      - database:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U pursae -d pursae"]
      interval: 10s
      timeout: 5s
      retries: 60

volumes:
  data:
  database:
`,
	},
	{
		ID: "wordpress", Name: "WordPress", Category: categoryApp, Icon: "globe", Web: true, MemoryMB: 768,
		Description: core.T(
			"Build a website or blog without writing code. It brings its own database. The first visitor creates the administrator account, so open it right away.",
			"Kod yazmadan web sitesi ya da blog kurun. Veritabanı içinde gelir. İlk giren kişi yönetici hesabını oluşturur, bu yüzden hemen açın."),
		Fields:  []Field{insidePassword()},
		Service: "wordpress", Port: 80, StartTime: slowStart,
		Env: []core.EnvVar{secret("DB_PASSWORD", "{{dbPassword}}")},
		// WordPress remembers the address it was installed at. Following the visitor's address instead means that a
		// domain can be added later. Only names of this app ever reach it.
		Compose: `services:
  wordpress:
    image: wordpress:7.2-php8.4-apache
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
    environment:
      WORDPRESS_DB_HOST: db
      WORDPRESS_DB_NAME: wordpress
      WORDPRESS_DB_USER: wordpress
      WORDPRESS_DB_PASSWORD: ${DB_PASSWORD}
      WORDPRESS_CONFIG_EXTRA: >-
        define('WP_HOME', (($$_SERVER['HTTPS'] ?? '') === 'on' ? 'https://' : 'http://') . ($$_SERVER['HTTP_HOST'] ?? 'localhost')); define('WP_SITEURL', WP_HOME);
    volumes:
      - site:/var/www/html
` + mariadbPart("wordpress") + `
volumes:
  site:
  database:
`,
	},
	{
		ID: "ghost", Name: "Ghost", Category: categoryApp, Icon: "note", Web: true, MemoryMB: 1536,
		Description: core.T(
			"A blog or magazine with a calm editor, newsletters and members. It brings its own database. Open the page /ghost right away, because its first visitor creates the owner account.",
			"Sade bir düzenleyicisi, bültenleri ve üyeleri olan bir blog ya da dergi. Veritabanı içinde gelir. /ghost sayfasını hemen açın, çünkü oraya ilk giren kişi sahip hesabını oluşturur."),
		Fields:  []Field{mainAddress(), insidePassword()},
		Service: "ghost", Port: 2368, StartTime: slowStart,
		Env:        []core.EnvVar{plain("ADDRESS", "{{address}}"), secret("DB_PASSWORD", "{{dbPassword}}")},
		Connection: []Connection{line(core.T("Editor page", "Düzenleme sayfası"), "/ghost")},
		// Its makers support MySQL 8 only. Ghost wants to mail a code to everybody who signs in on a new device. As
		// long as no mail server is set up, that would lock out its owner.
		Compose: `services:
  ghost:
    image: ghost:6-alpine
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
    environment:
      url: ${ADDRESS}
      database__client: mysql
      database__connection__host: db
      database__connection__database: ghost
      database__connection__user: ghost
      database__connection__password: ${DB_PASSWORD}
      security__staffDeviceVerification: "false"
    volumes:
      - content:/var/lib/ghost/content

  db:
    image: mysql:8.4
    restart: unless-stopped
    environment:
      MYSQL_DATABASE: ghost
      MYSQL_USER: ghost
      MYSQL_PASSWORD: ${DB_PASSWORD}
      MYSQL_RANDOM_ROOT_PASSWORD: "1"
    volumes:
      - database:/var/lib/mysql
    healthcheck:
      test: ["CMD-SHELL", "mysqladmin ping -h 127.0.0.1 -u ghost -p\"$$MYSQL_PASSWORD\""]
      interval: 10s
      timeout: 5s
      retries: 60

volumes:
  content:
  database:
`,
	},
	{
		ID: "umami", Name: "Umami", Category: categoryApp, Icon: "chart", Web: true, MemoryMB: 768,
		Description: core.T(
			"Shows how many people visit your website, without cookies and without following them around. It brings its own database. Sign in with the name “admin” and the password “umami”, and change the password at once.",
			"Web sitenizi kaç kişinin ziyaret ettiğini çerez kullanmadan ve kimseyi takip etmeden gösterir. Veritabanı içinde gelir. “admin” adı ve “umami” şifresiyle girin ve şifreyi hemen değiştirin."),
		Fields:  []Field{secretKey(), insidePassword()},
		Service: "umami", Port: 3000, HealthPath: "/api/heartbeat", StartTime: slowStart,
		Env: []core.EnvVar{secret("APP_SECRET", "{{secretKey}}"), secret("DB_PASSWORD", "{{dbPassword}}")},
		Compose: `services:
  umami:
    image: umamisoftware/umami:3.5
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
    environment:
      DATABASE_URL: postgresql://umami:${DB_PASSWORD}@db:5432/umami
      APP_SECRET: ${APP_SECRET}
` + postgresPart("umami", "umami") + `
volumes:
  database:
`,
	},
	{
		ID: "immich", Name: "Immich", Category: categoryApp, Icon: "photo", Web: true, MemoryMB: 6144,
		Description: core.T(
			"Your own place for photos and videos, with an app for the phone that brings them in by itself and a search that understands what is in a picture. It needs a lot of memory (6 GB) and room on the disk. The first visitor creates the administrator account, so open it right away.",
			"Fotoğraf ve videolarınız için size ait bir yer. Telefondaki uygulaması onları kendiliğinden yükler, araması da resimde ne olduğunu anlar. Çok bellek (6 GB) ve disk alanı ister. İlk giren kişi yönetici hesabını oluşturur, bu yüzden hemen açın."),
		Fields:  []Field{insidePassword()},
		Service: "server", Port: 2283, StartTime: slowStart,
		Env: []core.EnvVar{secret("DB_PASSWORD", "{{dbPassword}}")},
		// Its database is a PostgreSQL with an addition for the search in pictures, so it has to be this image.
		Compose: `services:
  server:
    image: ghcr.io/immich-app/immich-server:v4
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
      redis: {condition: service_started}
    environment:
      DB_HOSTNAME: db
      DB_USERNAME: immich
      DB_PASSWORD: ${DB_PASSWORD}
      DB_DATABASE_NAME: immich
      REDIS_HOSTNAME: redis
      IMMICH_MACHINE_LEARNING_URL: http://immich-machine-learning:3003
    volumes:
      - photos:/data
      - cache:/cache

  immich-machine-learning:
    image: ghcr.io/immich-app/immich-machine-learning:v4
    restart: unless-stopped
    volumes:
      - models:/cache

  redis:
    image: valkey/valkey:9-alpine
    restart: unless-stopped

  db:
    image: ghcr.io/immich-app/postgres:19-vectorchord1.5.0
    restart: unless-stopped
    shm_size: 128mb
    environment:
      POSTGRES_DB: immich
      POSTGRES_USER: immich
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_INITDB_ARGS: --data-checksums
    volumes:
      - database:/var/lib/postgresql
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U immich -d immich"]
      interval: 10s
      timeout: 5s
      retries: 60

volumes:
  photos:
  cache:
  models:
  database:
`,
	},
	{
		ID: "paperless", Name: "Paperless-ngx", Category: categoryApp, Icon: "archive", Web: true, MemoryMB: 2048,
		Description: core.T(
			"Turns letters, invoices and other papers into documents you can search. It reads scans in English, German, French, Italian and Spanish; for another language, add it to the compose file as its makers describe, for example PAPERLESS_OCR_LANGUAGES: tur.",
			"Mektupları, faturaları ve diğer kâğıtları içinde arama yapılabilen belgelere dönüştürür. Taranmış sayfaları İngilizce, Almanca, Fransızca, İtalyanca ve İspanyolca okur; Türkçe için compose dosyasındaki paperless bölümüne PAPERLESS_OCR_LANGUAGES: tur ve PAPERLESS_OCR_LANGUAGE: tur satırlarını ekleyin."),
		Fields:  []Field{adminUser(), adminPassword(), secretKey(), insidePassword()},
		Service: "paperless", Port: 8000, StartTime: slowStart,
		Env: []core.EnvVar{
			plain("ADMIN_USER", "{{adminUser}}"), secret("ADMIN_PASSWORD", "{{adminPassword}}"),
			secret("SECRET_KEY", "{{secretKey}}"), secret("DB_PASSWORD", "{{dbPassword}}"),
		},
		Connection: signIn("ADMIN_USER", "ADMIN_PASSWORD"),
		// The header tells it that visitors use https. Without it, it takes a sign-in for one from another site.
		Compose: `services:
  paperless:
    image: ghcr.io/paperless-ngx/paperless-ngx:3.6
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
      redis: {condition: service_started}
    environment:
      PAPERLESS_REDIS: redis://redis:6379
      PAPERLESS_DBENGINE: postgresql
      PAPERLESS_DBHOST: db
      PAPERLESS_DBNAME: paperless
      PAPERLESS_DBUSER: paperless
      PAPERLESS_DBPASS: ${DB_PASSWORD}
      PAPERLESS_SECRET_KEY: ${SECRET_KEY}
      PAPERLESS_ADMIN_USER: ${ADMIN_USER}
      PAPERLESS_ADMIN_PASSWORD: ${ADMIN_PASSWORD}
      PAPERLESS_PROXY_SSL_HEADER: '["HTTP_X_FORWARDED_PROTO", "https"]'
    volumes:
      - data:/usr/src/paperless/data
      - media:/usr/src/paperless/media
      - consume:/usr/src/paperless/consume
      - export:/usr/src/paperless/export

  redis:
    image: valkey/valkey:9-alpine
    restart: unless-stopped
    volumes:
      - redis:/data
` + postgresPart("paperless", "paperless") + `
volumes:
  data:
  media:
  consume:
  export:
  redis:
  database:
`,
	},
	{
		ID: "matomo", Name: "Matomo", Category: categoryApp, Icon: "chart", Web: true, MemoryMB: 1024,
		Description: core.T(
			"Detailed statistics about the visitors of your websites, kept on your own server. It brings its own database. The first visitor answers a few questions and becomes the administrator, so open it right away, at the address you want to keep.",
			"Web sitelerinizin ziyaretçileri hakkında ayrıntılı istatistikler; hepsi kendi sunucunuzda kalır. Veritabanı içinde gelir. İlk giren kişi birkaç soruyu yanıtlar ve yönetici olur, bu yüzden kullanmak istediğiniz adresten hemen açın."),
		Fields:  []Field{insidePassword()},
		Service: "matomo", Port: 80, StartTime: slowStart,
		Env: []core.EnvVar{secret("DB_PASSWORD", "{{dbPassword}}")},
		Compose: `services:
  matomo:
    image: matomo:6-apache
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
    environment:
      MATOMO_DATABASE_HOST: db
      MATOMO_DATABASE_DBNAME: matomo
      MATOMO_DATABASE_USERNAME: matomo
      MATOMO_DATABASE_PASSWORD: ${DB_PASSWORD}
      MATOMO_DATABASE_TABLES_PREFIX: matomo_
    volumes:
      - site:/var/www/html
` + mariadbPart("matomo") + `
volumes:
  site:
  database:
`,
	},
	{
		ID: "odoo", Name: "Odoo", Category: categoryApp, Icon: "stack", Web: true, MemoryMB: 2048,
		Description: core.T(
			"Runs a business: customers, offers, invoices, stock, a shop and more, each switched on when you need it. The first visitor chooses the master password and creates the company, so open it right away.",
			"Bir işletmeyi yönetir: müşteriler, teklifler, faturalar, stok, mağaza ve daha fazlası; her birini gerektiğinde açarsınız. İlk giren kişi ana şifreyi belirler ve şirketi oluşturur, bu yüzden hemen açın."),
		Fields: []Field{insidePassword()},
		// It makes its database itself. An empty one called like its user counts as a broken one.
		Service: "odoo", Port: 8069, StartTime: slowStart,
		Env: []core.EnvVar{secret("DB_PASSWORD", "{{dbPassword}}")},
		Compose: `services:
  odoo:
    image: odoo:20
    restart: unless-stopped
    command: odoo --proxy-mode
    depends_on:
      db: {condition: service_healthy}
    environment:
      HOST: db
      USER: odoo
      PASSWORD: ${DB_PASSWORD}
    volumes:
      - data:/var/lib/odoo
      - addons:/mnt/extra-addons
` + postgresPart("odoo", "postgres") + `
volumes:
  data:
  addons:
  database:
`,
	},
	{
		ID: "glitchtip", Name: "GlitchTip", Category: categoryApp, Icon: "bell", Web: true, MemoryMB: 768,
		Description: core.T(
			"Collects the errors of your own programs and tells you about them. It understands what the libraries of Sentry send. The first visitor creates the first account, so open it right away; nobody else can sign up after that.",
			"Kendi programlarınızdaki hataları toplar ve size bildirir. Sentry kütüphanelerinin gönderdiklerini anlar. İlk giren kişi ilk hesabı oluşturur, bu yüzden hemen açın; ondan sonra başka kimse kaydolamaz."),
		Fields:  []Field{address("http://localhost:8000", "ADDRESS"), secretKey(), insidePassword()},
		Service: "glitchtip", Port: 8000, StartTime: slowStart,
		Env: []core.EnvVar{plain("ADDRESS", "{{address}}"), secret("SECRET_KEY", "{{secretKey}}"), secret("DB_PASSWORD", "{{dbPassword}}")},
		// Its many small tables need more locks than PostgreSQL allows by itself. Without Valkey it uses the database.
		Compose: `services:
  glitchtip:
    image: glitchtip/glitchtip:7
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
    environment:
      DATABASE_URL: postgres://glitchtip:${DB_PASSWORD}@db:5432/glitchtip
      VALKEY_URL: ""
      SECRET_KEY: ${SECRET_KEY}
      EMAIL_URL: consolemail://
      GLITCHTIP_DOMAIN: ${ADDRESS}
      ENABLE_USER_REGISTRATION: "False"
      SERVER_ROLE: all_in_one
    volumes:
      - uploads:/code/uploads

  db:
    image: postgres:18-alpine
    restart: unless-stopped
    command: -c max_locks_per_transaction=512
    environment:
      POSTGRES_DB: glitchtip
      POSTGRES_USER: glitchtip
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    volumes:
      - database:/var/lib/postgresql
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U glitchtip -d glitchtip"]
      interval: 10s
      timeout: 5s
      retries: 60

volumes:
  uploads:
  database:
`,
	},
	{
		ID: "wikijs", Name: "Wiki.js", Category: categoryApp, Icon: "note", Web: true, MemoryMB: 1024,
		Description: core.T(
			"A wiki for a team, a club or a family: write pages together and find them again. It brings its own database.",
			"Bir ekip, dernek ya da aile için wiki: sayfaları birlikte yazın ve kolayca bulun. Veritabanı içinde gelir."),
		Fields:  []Field{adminEmail(), adminPassword(), insidePassword()},
		Service: "wiki", Port: 3000, StartTime: slowStart,
		Env: []core.EnvVar{
			plain("ADMIN_EMAIL", "{{email}}"), secret("ADMIN_PASSWORD", "{{adminPassword}}"), secret("DB_PASSWORD", "{{dbPassword}}"),
		},
		Connection: signIn("ADMIN_EMAIL", "ADMIN_PASSWORD"),
		Compose: `services:
  wiki:
    image: ghcr.io/requarks/wiki:3
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
    environment:
      ADMIN_EMAIL: ${ADMIN_EMAIL}
      ADMIN_PASS: ${ADMIN_PASSWORD}
      DB_HOST: db
      DB_NAME: wiki
      DB_USER: wiki
      DB_PASS: ${DB_PASSWORD}
    volumes:
      - content:/wiki/data/content
      - repo:/wiki/data/repo
` + postgresPart("wiki", "wiki") + `
volumes:
  content:
  repo:
  database:
`,
	},
	{
		ID: "listmonk", Name: "listmonk", Category: categoryApp, Icon: "mail", Web: true, MemoryMB: 512,
		Description: core.T(
			"Sends newsletters to your subscribers through your own mail server or a mail service, which you enter in its settings. It brings its own database.",
			"Abonelerinize kendi posta sunucunuz ya da bir posta hizmeti üzerinden bülten gönderir; onu ayarlarından girersiniz. Veritabanı içinde gelir."),
		Fields:  []Field{adminUser(), adminPassword(), insidePassword()},
		Service: "listmonk", Port: 9000, StartTime: slowStart,
		Env: []core.EnvVar{
			plain("ADMIN_USER", "{{adminUser}}"), secret("ADMIN_PASSWORD", "{{adminPassword}}"), secret("DB_PASSWORD", "{{dbPassword}}"),
		},
		Connection: signIn("ADMIN_USER", "ADMIN_PASSWORD"),
		// The command sets up the database at the first start and brings it up to date at the others, as its makers
		// write it. They offer no tag for a main version.
		Compose: `services:
  listmonk:
    image: listmonk/listmonk:latest
    restart: unless-stopped
    command: [sh, -c, "./listmonk --install --idempotent --yes --config '' && ./listmonk --upgrade --yes --config '' && ./listmonk --config ''"]
    depends_on:
      db: {condition: service_healthy}
    environment:
      LISTMONK_app__address: 0.0.0.0:9000
      LISTMONK_db__host: db
      LISTMONK_db__port: "5432"
      LISTMONK_db__user: listmonk
      LISTMONK_db__password: ${DB_PASSWORD}
      LISTMONK_db__database: listmonk
      LISTMONK_db__ssl_mode: disable
      LISTMONK_ADMIN_USER: ${ADMIN_USER}
      LISTMONK_ADMIN_PASSWORD: ${ADMIN_PASSWORD}
    volumes:
      - uploads:/listmonk/uploads
` + postgresPart("listmonk", "listmonk") + `
volumes:
  uploads:
  database:
`,
	},
	{
		ID: "vikunja", Name: "Vikunja", Category: categoryApp, Icon: "check", Web: true, MemoryMB: 256,
		Description: core.T(
			"To-do lists and projects, for one person or a team, with reminders and boards. Everybody who opens it can sign up. After you made your accounts, set the variable SIGN_UP to false so that nobody else can join.",
			"Tek kişi ya da bir ekip için yapılacaklar listeleri ve projeler; hatırlatıcılar ve panolarla. Açan herkes kaydolabilir. Hesaplarınızı oluşturduktan sonra SIGN_UP değişkenini false yapın ki başka kimse katılamasın."),
		Fields:  []Field{address("http://localhost:3456", "ADDRESS"), secretKey()},
		Service: "vikunja", Port: 3456,
		Env: []core.EnvVar{plain("ADDRESS", "{{address}}"), secret("SECRET_KEY", "{{secretKey}}"), plain("SIGN_UP", "true")},
		// It runs as a user who may not write into new storage; "0:0" is what its makers suggest for that.
		Compose: `services:
  vikunja:
    image: vikunja/vikunja:2
    restart: unless-stopped
    user: "0:0"
    environment:
      VIKUNJA_SERVICE_PUBLICURL: ${ADDRESS}
      VIKUNJA_SERVICE_SECRET: ${SECRET_KEY}
      VIKUNJA_SERVICE_ENABLEREGISTRATION: ${SIGN_UP}
      VIKUNJA_SERVICE_IPEXTRACTIONMETHOD: xff
      VIKUNJA_DATABASE_TYPE: sqlite
      VIKUNJA_DATABASE_PATH: /db/vikunja.db
    volumes:
      - database:/db
      - files:/app/vikunja/files

volumes:
  database:
  files:
`,
	},
	{
		ID: "garage", Name: "Garage (S3)", Category: categoryApp, Icon: "cloud", Web: true, MemoryMB: 256,
		Description: core.T(
			"Storage for the files of your apps that speaks the language of Amazon S3: pictures, uploads, backups. It needs very little memory. It has no page to look at; your apps use it with the lines on its page. A first bucket is there already. Choose “path style” addresses where an app asks.",
			"Uygulamalarınızın dosyaları için Amazon S3'ün dilini konuşan bir depo: resimler, yüklemeler, yedekler. Çok az bellek ister. Bakılacak bir sayfası yoktur; uygulamalarınız onu sayfasındaki satırlarla kullanır. İlk bucket hazır gelir. Bir uygulama sorarsa “path style” adresleri seçin."),
		Fields: []Field{
			{Key: "bucket", Label: core.T("First bucket", "İlk bucket"), Default: "files", rule: bucketRule,
				Help: core.T("A bucket is a folder with a name of its own. You can leave it as it is.", "Bucket, kendi adı olan bir klasördür. Olduğu gibi bırakabilirsiniz.")},
			hexKey("accessKey", 32, core.T("Access key", "Erişim anahtarı")),
			hexKey("secretAccessKey", 64, core.T("Secret access key", "Gizli erişim anahtarı")),
			hexKey("inside", 64, core.T("Key between its own parts", "Kendi parçaları arasındaki anahtar")),
		},
		Service: "garage", Port: 3900,
		Env: []core.EnvVar{
			plain("BUCKET", "{{bucket}}"), secret("ACCESS_KEY", "GK{{accessKey}}"), secret("SECRET_KEY", "{{secretAccessKey}}"), secret("RPC_SECRET", "{{inside}}"),
		},
		Connection: []Connection{
			line(core.T("Address for your other apps", "Diğer uygulamalarınız için adres"), "http://{{slug}}:3900"), line(core.T("Region", "Bölge"), "us-east-1"),
			line(core.T("Bucket", "Bucket"), "{{env:BUCKET}}"),
			hidden(core.T("Access key", "Erişim anahtarı"), "{{env:ACCESS_KEY}}"), hidden(core.T("Secret access key", "Gizli erişim anahtarı"), "{{env:SECRET_KEY}}"),
		},
		// Port 3901 is for further servers of the same storage and stays inside the container.
		Compose: `services:
  garage:
    image: dxflrs/garage:v2.6.0
    restart: unless-stopped
    command: ["/garage", "server", "--single-node", "--default-bucket"]
    environment:
      GARAGE_RPC_SECRET: ${RPC_SECRET}
      GARAGE_DEFAULT_BUCKET: ${BUCKET}
      GARAGE_DEFAULT_ACCESS_KEY: ${ACCESS_KEY}
      GARAGE_DEFAULT_SECRET_KEY: ${SECRET_KEY}
    configs:
      - source: garage
        target: /etc/garage.toml
    volumes:
      - meta:/var/lib/garage/meta
      - data:/var/lib/garage/data

configs:
  garage:
    content: |
      metadata_dir = "/var/lib/garage/meta"
      data_dir = "/var/lib/garage/data"
      db_engine = "sqlite"
      replication_factor = 1
      rpc_bind_addr = "127.0.0.1:3901"
      rpc_public_addr = "127.0.0.1:3901"

      [s3_api]
      s3_region = "us-east-1"
      api_bind_addr = "0.0.0.0:3900"

volumes:
  meta:
  data:
`,
	},
	{
		ID: "docmost", Name: "Docmost", Category: categoryApp, Icon: "note", Web: true, MemoryMB: 1024,
		Description: core.T(
			"A shared notebook and handbook for a team: several people write on one page at the same time, with spaces, comments and drawings. The first visitor creates the owner's account, so open it right away.",
			"Bir ekip için ortak defter ve el kitabı: birkaç kişi aynı sayfaya aynı anda yazar; alanlar, yorumlar ve çizimler vardır. İlk giren kişi sahip hesabını oluşturur, bu yüzden hemen açın."),
		Fields:  []Field{address("http://localhost:3000", "ADDRESS"), secretKey(), insidePassword()},
		Service: "docmost", Port: 3000, HealthPath: "/api/health", StartTime: slowStart,
		Env: []core.EnvVar{plain("ADDRESS", "{{address}}"), secret("SECRET_KEY", "{{secretKey}}"), secret("DB_PASSWORD", "{{dbPassword}}")},
		// It refuses a key below 32 characters, and one that somebody typed may be shorter.
		Compose: `services:
  docmost:
    image: docmost/docmost:0.98
    restart: unless-stopped
    depends_on:
      db: {condition: service_healthy}
      redis: {condition: service_started}
    environment:
      APP_URL: ${ADDRESS}
      APP_SECRET: docmost-app-secret-${SECRET_KEY}
      DATABASE_URL: postgresql://docmost:${DB_PASSWORD}@db:5432/docmost?schema=public
      REDIS_URL: redis://redis:6379
    volumes:
      - storage:/app/data/storage

  redis:
    image: valkey/valkey:9-alpine
    restart: unless-stopped
    volumes:
      - redis:/data
` + postgresPart("docmost", "docmost") + `
volumes:
  storage:
  redis:
  database:
`,
	},
}
