package catalog

import (
	"regexp"

	"github.com/boracomet/gocker/internal/core"
)

// rule says what a typed value must look like, so a typing mistake shows up in the form and not as an
// app that does not start.
type rule struct {
	fits func(string) bool
	hint core.Text
}

var (
	nameRule = &rule{regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`).MatchString, core.T(
		"Use up to 32 small letters (a-z), digits or _, and start with a letter.",
		"En fazla 32 küçük harf (a-z), rakam ya da _ kullanın ve bir harfle başlayın.")}
	// The images of MySQL and MariaDB make "root" themselves. A second one ends their very first start halfway.
	sqlUserRule = &rule{func(s string) bool { return s != "root" && nameRule.fits(s) }, core.T(
		"Use up to 32 small letters (a-z), digits or _, and start with a letter. “root” already exists for the administrator, so choose another name.",
		"En fazla 32 küçük harf (a-z), rakam ya da _ kullanın ve bir harfle başlayın. “root” yönetici için zaten var, bu yüzden başka bir ad seçin.")}
	// These passwords become part of an address such as postgresql://user:password@host, where other
	// characters have a meaning of their own.
	passwordRule = &rule{regexp.MustCompile(`^[A-Za-z0-9._~-]{12,128}$`).MatchString, core.T(
		"Use at least 12 letters (a-z), digits or the characters . _ ~ - or leave it empty and we make a strong one.",
		"En az 12 karakter kullanın: harf (a-z), rakam ya da . _ ~ - olabilir. Boş bırakırsanız güçlü bir şifre üretilir.")}
	longKeyRule = &rule{regexp.MustCompile(`^[A-Za-z0-9._~-]{16,128}$`).MatchString, core.T(
		"Use at least 16 letters (a-z), digits or the characters . _ ~ - or leave it empty and we make a strong one.",
		"En az 16 karakter kullanın: harf (a-z), rakam ya da . _ ~ - olabilir. Boş bırakırsanız güçlü bir anahtar üretilir.")}
	hostRule = &rule{regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`).MatchString, core.T(
		"Write only the name of the database app, for example mysql. You find it on that app's page.",
		"Yalnızca veritabanı uygulamasının adını yazın, örneğin mysql. Bu adı o uygulamanın sayfasında bulursunuz.")}
	postgresRule = &rule{regexp.MustCompile(`^postgres(ql)?://[^\s:@/]+:[^\s@/]+@[^\s@/]+/[^\s/?]+(\?\S*)?$`).MatchString, core.T(
		"Copy the line “Full address” from the page of your PostgreSQL app. It starts with postgresql://",
		"PostgreSQL uygulamanızın sayfasındaki “Tam adres” satırını kopyalayın. postgresql:// ile başlar.")}
	urlRule = &rule{regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?/?$`).MatchString, core.T(
		"Write the address as you see it in the browser, for example https://app.example.com",
		"Adresi tarayıcıda gördüğünüz gibi yazın, örneğin https://uygulama.example.com")}
	emailRule = &rule{regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`).MatchString, core.T(
		"Write an e-mail address such as you@example.com",
		"siz@example.com gibi bir e-posta adresi yazın.")}
	zoneRule = &rule{regexp.MustCompile(`^[A-Za-z]+(/[A-Za-z0-9_+-]+){0,2}$`).MatchString, core.T(
		"Write a time zone such as Europe/Istanbul or UTC.",
		"Europe/Istanbul ya da UTC gibi bir saat dilimi yazın.")}
)

// made is a secret nobody has to think about.
func made(key string, label, help core.Text) Field {
	return Field{Key: key, Label: label, Help: help, Secret: true, Generated: true, rule: passwordRule}
}

func databaseName(def string) Field {
	return Field{Key: "database", Label: core.T("Database name", "Veritabanı adı"), Default: def, rule: nameRule,
		Help: core.T("The name of the first database. You can leave it as it is.", "İlk veritabanının adı. Olduğu gibi bırakabilirsiniz.")}
}

func databaseUser(def string) Field {
	return Field{Key: "user", Label: core.T("User name", "Kullanıcı adı"), Default: def, rule: nameRule,
		Help: core.T("Your apps sign in to the database with this name.", "Uygulamalarınız veritabanına bu adla bağlanır.")}
}

func sqlUser() Field {
	f := databaseUser("app")
	f.rule = sqlUserRule
	return f
}

func databasePassword() Field {
	return made("password", core.T("Password", "Şifre"),
		core.T("Leave it empty and we make a strong one. You find it on the app's page afterwards.", "Boş bırakın, güçlü bir şifre üretilir. Sonra uygulamanın sayfasında görebilirsiniz."))
}

func rootPassword() Field {
	return made("rootPassword", core.T("Administrator password", "Yönetici şifresi"),
		core.T("For the user “root”, who may do everything. Leave it empty and we make a strong one.", "Her şeyi yapabilen “root” kullanıcısı içindir. Boş bırakın, güçlü bir şifre üretilir."))
}

// address is the public address of an app that writes links to itself. def is what the app assumes on its own.
func address(def, variable string) Field {
	return Field{Key: "address", Label: core.T("Web address", "Web adresi"), Default: def, rule: urlRule,
		Help: core.Tf(
			"If you already have a domain for it, for example https://app.example.com. If you add one later, type its address into the variable %s.",
			"Bunun için bir alan adınız varsa yazın, örneğin https://uygulama.example.com. Sonradan eklerseniz adresini %s değişkenine yazın.", variable)}
}

func line(label core.Text, value string) Connection { return Connection{Label: label, Value: value} }

func hidden(label core.Text, value string) Connection {
	return Connection{Label: label, Value: value, Secret: true}
}

// connect lists what another app needs to use a database. The host is the app's name in the private network.
// The command gocker connect finds the first two lines by their English labels.
func connect(port, database, user, password, full string) []Connection {
	out := []Connection{line(core.T("Host", "Sunucu"), "{{slug}}"), line(core.T("Port number", "Port"), port)}
	if database != "" {
		out = append(out, line(core.T("Database", "Veritabanı"), database))
	}
	if user != "" {
		out = append(out, line(core.T("User", "Kullanıcı"), user))
	}
	return append(out, hidden(core.T("Password", "Şifre"), password), hidden(core.T("Full address", "Tam adres"), full))
}
