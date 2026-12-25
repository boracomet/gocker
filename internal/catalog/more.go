package catalog

import "github.com/boracomet/gocker/internal/core"

// more holds further apps of a single container. A few of their makers offer exact versions or the newest one, nothing
// in between; those have the newest, because with an exact one security fixes would never arrive.
var more = []Template{
	{
		ID: "jellyfin", Name: "Jellyfin", Category: categoryApp, Icon: "play", Web: true, MemoryMB: 2048,
		Description: core.T(
			"Your own films, series and music on the TV, phone and computer. The first visitor sets it up, so open it right away. Put your files into its folder /media, for example on the page Files, and choose that folder when you add a library.",
			"Kendi film, dizi ve müzikleriniz televizyonda, telefonda ve bilgisayarda. İlk giren kişi kurulumu yapar, bu yüzden hemen açın. Dosyalarınızı /media klasörüne koyun, örneğin Dosyalar sayfasından; kitaplık eklerken de bu klasörü seçin."),
		Fields: []Field{},
		Image:  "jellyfin/jellyfin:12", Port: 8096, HealthPath: "/health", StartTime: slowStart,
		Env:     []core.EnvVar{},
		Volumes: []core.Volume{volume("config", "/config"), volume("cache", "/cache"), volume("media", "/media")},
	},
	{
		ID: "audiobookshelf", Name: "Audiobookshelf", Category: categoryApp, Icon: "rss", Web: true, MemoryMB: 512,
		Description: core.T(
			"Audiobooks and podcasts from your own server, and it remembers where you stopped. The first visitor creates the owner account, so open it right away. Put your files into its folders /audiobooks and /podcasts.",
			"Kendi sunucunuzdan sesli kitaplar ve podcast'ler; nerede kaldığınızı hatırlar. İlk giren kişi sahip hesabını oluşturur, bu yüzden hemen açın. Dosyalarınızı /audiobooks ve /podcasts klasörlerine koyun."),
		Fields: []Field{},
		Image:  "ghcr.io/advplyr/audiobookshelf:v3", Port: 80,
		Env:     []core.EnvVar{},
		Volumes: []core.Volume{volume("config", "/config"), volume("metadata", "/metadata"), volume("audiobooks", "/audiobooks"), volume("podcasts", "/podcasts")},
	},
	{
		ID: "navidrome", Name: "Navidrome", Category: categoryApp, Icon: "play", Web: true, MemoryMB: 256,
		Description: core.T(
			"Your music collection in the browser and in many phone apps. The first visitor creates the administrator account, so open it right away. Put your music into its folder /music.",
			"Müzik koleksiyonunuz tarayıcıda ve birçok telefon uygulamasında. İlk giren kişi yönetici hesabını oluşturur, bu yüzden hemen açın. Müziklerinizi /music klasörüne koyun."),
		Fields: []Field{},
		Image:  "deluan/navidrome:latest", Port: 4533,
		Env:     []core.EnvVar{plain("ND_ENABLEINSIGHTSCOLLECTOR", "false")},
		Volumes: []core.Volume{volume("data", "/data"), volume("music", "/music")},
	},
	{
		ID: "actual", Name: "Actual Budget", Category: categoryApp, Icon: "chart", Web: true, MemoryMB: 256,
		Description: core.T(
			"Plan your money: what comes in, what goes out and what is left. It only works at an address with https, so give it a domain. The first visitor chooses the password, so open it right away.",
			"Paranızı planlayın: ne geliyor, ne gidiyor, ne kalıyor. Yalnızca https'li bir adreste çalışır, bu yüzden ona bir alan adı verin. Şifreyi ilk giren kişi belirler, bu yüzden hemen açın."),
		Fields: []Field{},
		Image:  "actualbudget/actual-server:latest", Port: 5006,
		Env:     []core.EnvVar{},
		Volumes: []core.Volume{volume("data", "/data")},
	},
	{
		ID: "mealie", Name: "Mealie", Category: categoryApp, Icon: "note", Web: true, MemoryMB: 1024,
		Description: core.T(
			"A cookbook that takes recipes from any website, plans the week and writes the shopping list. Sign in with changeme@example.com and the password “MyPassword”, and change both at once.",
			"Herhangi bir siteden tarif alan, haftayı planlayan ve alışveriş listesini yazan bir yemek kitabı. changeme@example.com ve “MyPassword” şifresiyle girin, ikisini de hemen değiştirin."),
		Fields: []Field{address("http://localhost:9000", "BASE_URL")},
		// Its makers ask people to name an exact version and to read the notes before they take a newer one.
		Image: "ghcr.io/mealie-recipes/mealie:v3.33.0", Port: 9000, StartTime: slowStart,
		Env:     []core.EnvVar{plain("BASE_URL", "{{address}}"), plain("ALLOW_SIGNUP", "false")},
		Volumes: []core.Volume{volume("data", "/app/data")},
	},
	{
		ID: "stirling-pdf", Name: "Stirling PDF", Category: categoryApp, Icon: "archive", Web: true, MemoryMB: 4096,
		Description: core.T(
			"Joins, splits, signs, converts and reads PDF files in the browser. Your files stay on your server. It needs a lot of memory (4 GB) for large files.",
			"PDF dosyalarını tarayıcıda birleştirir, böler, imzalar, dönüştürür ve okur. Dosyalarınız sunucunuzda kalır. Büyük dosyalar için çok bellek (4 GB) ister."),
		Fields: []Field{adminUser(), adminPassword()},
		Image:  "stirlingtools/stirling-pdf:latest", Port: 8080, HealthPath: "/api/v1/info/status", StartTime: slowStart,
		Env:        []core.EnvVar{plain("SECURITY_INITIALLOGIN_USERNAME", "{{adminUser}}"), secret("SECURITY_INITIALLOGIN_PASSWORD", "{{adminPassword}}")},
		Volumes:    []core.Volume{volume("configs", "/configs"), volume("storage", "/storage")},
		Connection: signIn("SECURITY_INITIALLOGIN_USERNAME", "SECURITY_INITIALLOGIN_PASSWORD"),
	},
	{
		ID: "open-webui", Name: "Open WebUI", Category: categoryApp, Icon: "flow", Web: true, MemoryMB: 2048,
		Description: core.T(
			"Talk to AI models in the browser, also with several people. It brings no model: in its settings you enter the address of an Ollama or the key of a service such as OpenAI.",
			"Yapay zekâ modelleriyle tarayıcıda konuşun, birkaç kişi de kullanabilir. Model içinde gelmez: ayarlarından bir Ollama'nın adresini ya da OpenAI gibi bir hizmetin anahtarını girersiniz."),
		Fields: []Field{adminEmail(), adminPassword(), secretKey()},
		Image:  "ghcr.io/open-webui/open-webui:main", Port: 8080, HealthPath: "/health", StartTime: slowStart,
		Env: []core.EnvVar{
			plain("WEBUI_ADMIN_EMAIL", "{{email}}"), secret("WEBUI_ADMIN_PASSWORD", "{{adminPassword}}"), secret("WEBUI_SECRET_KEY", "{{secretKey}}"),
		},
		Volumes:    []core.Volume{volume("data", "/app/backend/data")},
		Connection: signIn("WEBUI_ADMIN_EMAIL", "WEBUI_ADMIN_PASSWORD"),
	},
	{
		ID: "ntfy", Name: "ntfy", Category: categoryApp, Icon: "bell", Web: true, MemoryMB: 128,
		Description: core.T(
			"Sends messages from your scripts and programs to your phone. Nobody can read or send without an account. If you add a domain later, type its address into the variable NTFY_BASE_URL. iPhones only show messages at once when you also set NTFY_UPSTREAM_BASE_URL to https://ntfy.sh, which then learns that there is a message.",
			"Betiklerinizden ve programlarınızdan telefonunuza ileti gönderir. Hesabı olmayan kimse okuyamaz ve gönderemez. Alan adını sonradan eklerseniz adresini NTFY_BASE_URL değişkenine yazın. iPhone'lar iletileri hemen ancak NTFY_UPSTREAM_BASE_URL değişkenine https://ntfy.sh yazarsanız gösterir; o hizmet o zaman bir ileti olduğunu öğrenir."),
		Fields: []Field{address("http://localhost", "NTFY_BASE_URL"), adminPassword()},
		Image:  "binwiederhier/ntfy:v2", Port: 80, HealthPath: "/v1/health",
		// The first account can only be made with its own command, which refuses when there is one already, or no file yet.
		Command: `touch /var/lib/ntfy/user.db && ntfy user add --role=admin admin || ntfy user change-role admin admin && exec ntfy serve`,
		Env: []core.EnvVar{
			plain("NTFY_BASE_URL", "{{address}}"), secret("NTFY_PASSWORD", "{{adminPassword}}"), plain("NTFY_BEHIND_PROXY", "true"),
			plain("NTFY_AUTH_FILE", "/var/lib/ntfy/user.db"), plain("NTFY_AUTH_DEFAULT_ACCESS", "deny-all"), plain("NTFY_ENABLE_LOGIN", "true"),
			plain("NTFY_CACHE_FILE", "/var/lib/ntfy/cache.db"), plain("NTFY_ATTACHMENT_CACHE_DIR", "/var/lib/ntfy/attachments"),
		},
		Volumes:    []core.Volume{volume("data", "/var/lib/ntfy")},
		Connection: []Connection{line(core.T("Sign-in name", "Giriş adı"), "admin"), hidden(core.T("First password", "İlk şifre"), "{{env:NTFY_PASSWORD}}")},
	},
}
