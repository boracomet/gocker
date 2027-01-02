package catalog

import "strings"

// about says where an app comes from and helps people find it.
type about struct {
	site  string // of its makers
	tags  string // from the list in newapp.js, with spaces between them
	words string // what people also look for, such as the big service it can take the place of
	top   bool   // one of those that stand out at the beginning
	pick  bool   // see Template.Pick
	beta  bool
	plain bool // there is no logo of it in web/static/assets/logos, so its icon is shown
}

var abouts = map[string]about{
	"postgresql": {site: "https://www.postgresql.org", words: "postgres sql"},
	"mysql":      {site: "https://www.mysql.com", words: "sql"},
	"mariadb":    {site: "https://mariadb.org", words: "mysql sql"},
	"valkey":     {site: "https://valkey.io", words: "redis cache"},
	"mongodb":    {site: "https://www.mongodb.com", words: "nosql"},
	"couchdb":    {site: "https://couchdb.apache.org", words: "nosql obsidian"},
	"rabbitmq":   {site: "https://www.rabbitmq.com", words: "queue amqp"},

	"actual":         {site: "https://actualbudget.org", tags: "money home", words: "ynab budget bütçe para"},
	"adminer":        {site: "https://www.adminer.org", tags: "developer", words: "phpmyadmin database veritabanı"},
	"audiobookshelf": {site: "https://www.audiobookshelf.org", tags: "media reading", words: "audible podcast sesli kitap"},
	"beszel":         {site: "https://beszel.dev", tags: "monitoring", words: "netdata server sunucu"},
	"bookstack":      {site: "https://www.bookstackapp.com", tags: "notes team", words: "confluence wiki docs"},
	"code-server":    {site: "https://coder.com", tags: "developer", words: "vscode visual studio editor codespaces"},
	"directus":       {site: "https://directus.io", tags: "cms developer", words: "headless strapi contentful"},
	"docmost":        {site: "https://docmost.com", tags: "notes team", words: "notion confluence wiki"},
	"docuseal":       {site: "https://www.docuseal.com", tags: "team files", words: "docusign signature imza pdf"},
	"drupal":         {site: "https://www.drupal.org", tags: "cms", words: "website site blog"},
	"excalidraw":     {site: "https://excalidraw.com", tags: "team notes", words: "miro whiteboard beyaz tahta"},
	"firefly":        {site: "https://www.firefly-iii.org", tags: "money home", words: "ynab mint budget bütçe para"},
	"forgejo":        {site: "https://forgejo.org", tags: "developer", words: "github gitlab git"},
	"freshrss":       {site: "https://freshrss.org", tags: "reading", words: "feedly news haber"},
	"garage":         {site: "https://garagehq.deuxfleurs.fr", tags: "files developer", words: "s3 minio amazon storage depolama"},
	"ghost":          {site: "https://ghost.org", tags: "cms", words: "substack medium blog newsletter bülten", top: true, plain: true},
	"gitea":          {site: "https://about.gitea.com", tags: "developer", words: "github gitlab git", top: true},
	"glitchtip":      {site: "https://glitchtip.com", tags: "monitoring developer", words: "sentry errors hata"},
	"gotify":         {site: "https://gotify.net", tags: "messages", words: "pushover push notification bildirim"},
	"gockpit":        {site: "https://gockpit.com", tags: "cms", words: "cpanel plesk cyberpanel cloudpanel hosting panel barındırma website", beta: true},
	"grafana":        {site: "https://grafana.com", tags: "analytics monitoring", words: "dashboard gösterge", top: true},
	"homarr":         {site: "https://homarr.dev", tags: "home", words: "dashboard homepage dashy başlangıç"},
	"homebox":        {site: "https://homebox.software", tags: "home", words: "inventory envanter"},
	"immich":         {site: "https://immich.app", tags: "media files", words: "google photos icloud fotoğraf", top: true},
	"it-tools":       {site: "https://it-tools.tech", tags: "developer", words: "converter json base64"},
	"jellyfin":       {site: "https://jellyfin.org", tags: "media", words: "plex netflix emby film", top: true},
	"joomla":         {site: "https://www.joomla.org", tags: "cms", words: "website site blog"},
	"kanboard":       {site: "https://kanboard.org", tags: "team", words: "trello jira kanban görev"},
	"karakeep":       {site: "https://karakeep.app", tags: "reading notes", words: "hoarder pocket bookmarks yer imi"},
	"kavita":         {site: "https://www.kavitareader.com", tags: "reading media", words: "kindle manga comic ebook kitap"},
	"komga":          {site: "https://komga.org", tags: "reading media", words: "manga comic çizgi roman kitap"},
	"linkding":       {site: "https://linkding.link", tags: "reading", words: "pocket bookmarks yer imi"},
	"listmonk":       {site: "https://listmonk.app", tags: "messages", words: "mailchimp newsletter bülten e-posta"},
	"mailpit":        {site: "https://mailpit.axllent.org", tags: "developer messages", words: "mailhog mailtrap smtp e-posta"},
	"matomo":         {site: "https://matomo.org", tags: "analytics", words: "google analytics"},
	"mealie":         {site: "https://mealie.io", tags: "home", words: "recipes yemek tarifi"},
	"meilisearch":    {site: "https://www.meilisearch.com", tags: "search developer", words: "algolia elasticsearch"},
	"memos":          {site: "https://usememos.com", tags: "notes", words: "keep twitter", plain: true},
	"metabase":       {site: "https://www.metabase.com", tags: "analytics", words: "tableau power bi report rapor"},
	"miniflux":       {site: "https://miniflux.app", tags: "reading", words: "feedly rss news haber"},
	"n8n":            {site: "https://n8n.io", tags: "automation ai", words: "zapier make ifttt", top: true},
	"navidrome":      {site: "https://www.navidrome.org", tags: "media", words: "spotify music müzik"},
	"nextcloud":      {site: "https://nextcloud.com", tags: "files team", words: "google drive dropbox onedrive office", top: true},
	"nocodb":         {site: "https://nocodb.com", tags: "team developer", words: "airtable spreadsheet tablo"},
	"ntfy":           {site: "https://ntfy.sh", tags: "messages", words: "pushover push notification bildirim"},
	"odoo":           {site: "https://www.odoo.com", tags: "money team", words: "erp crm sap invoice shop fatura mağaza"},
	"open-webui":     {site: "https://openwebui.com", tags: "ai", words: "chatgpt ollama llm claude", top: true},
	"paperless":      {site: "https://docs.paperless-ngx.com", tags: "files home", words: "scan evernote tarayıcı belge fatura", top: true},
	"pgadmin":        {site: "https://www.pgadmin.org", tags: "developer", words: "postgres database veritabanı"},
	"pocket-id":      {site: "https://pocket-id.org", tags: "security", words: "sso oidc login keycloak authentik passkey giriş"},
	"privatebin":     {site: "https://privatebin.info", tags: "security", words: "pastebin secret gizli"},
	"pursae":         {site: "https://pursae.com", tags: "cms", words: "wordpress woocommerce elementor blog shop mağaza wix website site", top: true, pick: true},
	"qdrant":         {site: "https://qdrant.tech", tags: "ai search developer", words: "pinecone vector vektör"},
	"searxng":        {site: "https://docs.searxng.org", tags: "search security", words: "google search arama"},
	"static":         {tags: "cms", words: "html landing website site", plain: true},
	"stirling-pdf":   {site: "https://www.stirling.com", tags: "files", words: "adobe acrobat", top: true},
	"trilium":        {site: "https://triliumnotes.org", tags: "notes", words: "evernote obsidian onenote"},
	"typesense":      {site: "https://typesense.org", tags: "search developer", words: "algolia elasticsearch"},
	"umami":          {site: "https://umami.is", tags: "analytics", words: "google analytics plausible", top: true},
	"uptime-kuma":    {site: "https://uptimekuma.org", tags: "monitoring", words: "uptimerobot pingdom status", top: true},
	"vaultwarden":    {site: "https://github.com/dani-garcia/vaultwarden", tags: "security", words: "bitwarden 1password lastpass şifre", top: true},
	"vikunja":        {site: "https://vikunja.io", tags: "team home", words: "todoist trello tasks görev yapılacak"},
	"wikijs":         {site: "https://js.wiki", tags: "notes team", words: "confluence docs"},
	"wordpress":      {site: "https://wordpress.org", tags: "cms", words: "blog wix squarespace website site", top: true},
}

// known adds to each app what about says of it.
func known(list []Template) []Template {
	for i := range list {
		a, ok := abouts[list[i].ID]
		t := &list[i]
		t.Site, t.Tags, t.Words, t.Top, t.Logo = a.site, strings.Fields(a.tags), a.words, a.top, ok && !a.plain
		t.Pick, t.Beta = a.pick, a.beta
	}
	return list
}
