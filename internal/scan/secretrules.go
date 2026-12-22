package scan

import (
	"encoding/base64"
	"regexp"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// secretRule recognises one kind of key by the format its provider documents.
type secretRule struct {
	id       string
	starts   []string       // the texts a match can begin with; they are searched for first, which is fast
	re       *regexp.Regexp // tried where one of starts was found
	open     bool           // letters may follow directly
	severity string
	title    core.Text
	where    core.Text // where a new one is made: "… at GitHub"
	// check looks closer and may change the severity. nil = every match counts.
	check func(m hit) (severity string, ok bool)
}

// hit is one match, with the file around it.
type hit struct {
	rule  *secretRule
	text  []byte // the whole file
	at    int    // where the match starts
	value string // only used while checking, never kept
}

func titled(en, tr string) core.Text {
	return core.T(en+" in the code", "Kodda "+tr+" var")
}

func at(name string) core.Text { return core.T("at "+name, name+" üzerinden") }

var secretRules = []*secretRule{
	{
		id: "private-key", starts: []string{"-----BEGIN "},
		re: regexp.MustCompile(`^-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED |PGP )?PRIVATE KEY(?: BLOCK)?-----`), open: true,
		severity: Critical, title: titled("Private key", "özel anahtar (private key)"),
		where: core.T("in the place where this one is used", "bunun kullanıldığı yerde"), check: checkPrivateKey,
	}, {
		id: "aws", starts: []string{"AKIA", "ASIA"},
		re:       regexp.MustCompile(`^A[KS]IA[A-Z2-7]{16}`),
		severity: Critical, title: titled("AWS access key", "AWS erişim anahtarı"), where: at("AWS"), check: checkAWS,
	}, {
		id: "github", starts: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"},
		re:       regexp.MustCompile(`^(?:gh[pousr]_[A-Za-z0-9_]{36,255}|github_pat_[A-Za-z0-9]{22}_[A-Za-z0-9]{59})`),
		severity: Critical, title: titled("GitHub token", "GitHub erişim anahtarı"), where: at("GitHub"),
	}, {
		id: "gitlab", starts: []string{"glpat-", "gldt-", "glrt-", "glptt-", "gloas-"},
		re:       regexp.MustCompile(`^gl(?:pat|dt|rt|ptt|oas)-[A-Za-z0-9_-]{20,300}`),
		severity: Critical, title: titled("GitLab token", "GitLab erişim anahtarı"), where: at("GitLab"),
	}, {
		id: "slack", starts: []string{"xoxb-", "xoxp-", "xoxa-", "xoxr-", "xoxs-", "xapp-"},
		re:       regexp.MustCompile(`^(?:xox[abprs]-(?:[0-9]+-){1,4}[A-Za-z0-9]{16,}|xapp-[0-9]-[A-Z0-9]+-[0-9]+-[a-f0-9]{32,})`),
		severity: High, title: titled("Slack token", "Slack erişim anahtarı"), where: at("Slack"),
	}, {
		id: "slack-webhook", starts: []string{"https://hooks.slack.com/services/"},
		re:       regexp.MustCompile(`^https://hooks\.slack\.com/services/T[A-Z0-9]{6,}/B[A-Z0-9]{6,}/[A-Za-z0-9]{20,}`),
		severity: Medium, title: titled("Secret Slack webhook address", "gizli Slack webhook adresi"), where: at("Slack"),
	}, {
		id: "stripe", starts: []string{"sk_live_", "rk_live_"},
		re:       regexp.MustCompile(`^[sr]k_live_[A-Za-z0-9]{20,250}`),
		severity: Critical, title: titled("Stripe key for real payments", "gerçek ödemelere açık Stripe anahtarı"), where: at("Stripe"),
	}, {
		id: "google", starts: []string{"AIza"},
		re:       regexp.MustCompile(`^AIza[A-Za-z0-9_-]{35}`),
		severity: Medium, title: titled("Google API key", "Google API anahtarı"), where: at("Google Cloud"), check: checkGoogle,
	}, {
		id: "npm", starts: []string{"npm_"},
		re:       regexp.MustCompile(`^npm_[A-Za-z0-9]{36}`),
		severity: Critical, title: titled("npm token", "npm erişim anahtarı"), where: at("npm"),
	}, {
		id: "pypi", starts: []string{"pypi-AgE"}, // every token starts with the site's name in base64
		re:       regexp.MustCompile(`^pypi-AgE(?:IcHlwaS5vcmc|NdGVzdC5weXBpLm9yZw)[A-Za-z0-9_-]{50,}`),
		severity: Critical, title: titled("PyPI token", "PyPI erişim anahtarı"), where: at("PyPI"),
	}, {
		id: "sendgrid", starts: []string{"SG."},
		re:       regexp.MustCompile(`^SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`),
		severity: High, title: titled("SendGrid key", "SendGrid anahtarı"), where: at("SendGrid"),
	}, {
		id: "openai", starts: []string{"sk-"},
		re:       regexp.MustCompile(`^sk-(?:[A-Za-z]+-)?[A-Za-z0-9_-]{16,}T3BlbkFJ[A-Za-z0-9_-]{16,}`),
		severity: High, title: titled("OpenAI key", "OpenAI anahtarı"), where: at("OpenAI"),
	}, {
		id: "anthropic", starts: []string{"sk-ant-"},
		re:       regexp.MustCompile(`^sk-ant-[a-z]+[0-9]{2}-[A-Za-z0-9_-]{80,}`),
		severity: High, title: titled("Anthropic key", "Anthropic anahtarı"), where: at("Anthropic"),
	},
}

// These three have no fixed beginning, so they are found by a part in the middle.
var (
	telegramRule = &secretRule{
		id: "telegram", re: regexp.MustCompile(`^[0-9]{8,10}:AA[A-Za-z0-9_-]{33}`), severity: High,
		title: titled("Telegram bot token", "Telegram bot anahtarı"), where: core.T("with @BotFather in Telegram", "Telegram'da @BotFather üzerinden"),
	}
	discordRule = &secretRule{
		id: "discord", re: regexp.MustCompile(`^[A-Za-z0-9_-]{23,28}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{27,40}`), severity: High,
		title: titled("Discord bot token", "Discord bot anahtarı"), where: at("Discord"), check: checkDiscord,
	}
	databaseRule = &secretRule{
		id:    "database-url", // databaseURL decides how serious it is
		title: titled("Database address with its password", "parolasıyla birlikte bir veritabanı adresi"),
	}
	envRule = &secretRule{
		id: "env-file", severity: High,
		title: core.T(".env file with real passwords or keys in the code", "Kodda gerçek parola ya da anahtar içeren bir .env dosyası var"),
	}
)

var (
	base64Run  = regexp.MustCompile(`[A-Za-z0-9+/]{40}`)
	awsSecret  = regexp.MustCompile(`(?:^|[^A-Za-z0-9+/])([A-Za-z0-9+/]{40})(?:[^A-Za-z0-9+/=]|$)`)
	onlyHex    = regexp.MustCompile(`^[0-9a-fA-F]+$`)
	keyLocked  = regexp.MustCompile(`ENCRYPTED`)
	onlyDigits = regexp.MustCompile(`^[0-9]{17,20}$`)
)

// checkPrivateKey wants a real body after the first line, because code that reads keys contains that line too.
func checkPrivateKey(m hit) (string, bool) {
	rest := m.text[m.at:min(len(m.text), m.at+600)]
	// In source code the line ends are often written as \n.
	body := strings.NewReplacer(`\r`, "\n", `\n`, "\n").Replace(string(rest[len(m.value):]))
	if end := strings.Index(body, "-----END"); end >= 0 {
		body = body[:end]
	}
	run := base64Run.FindString(body)
	if run == "" || madeUp(run) {
		return "", false
	}
	if keyLocked.MatchString(m.value) || keyLocked.MatchString(body) {
		return Medium, true // it still needs its password
	}
	return Critical, true
}

// checkAWS wants the secret half close to the key ID: the ID alone opens nothing.
func checkAWS(m hit) (string, bool) {
	const near = 300
	around := m.text[max(0, m.at-near):min(len(m.text), m.at+len(m.value)+near)]
	for len(around) > 0 {
		loc := awsSecret.FindSubmatchIndex(around)
		if loc == nil {
			return "", false
		}
		if v := string(around[loc[2]:loc[3]]); !onlyHex.MatchString(v) && !madeUp(v) && mixed(v) {
			if strings.HasPrefix(m.value, "ASIA") {
				return Medium, true // ends by itself after some hours
			}
			return Critical, true
		}
		around = around[loc[3]:]
	}
	return "", false
}

// checkGoogle: a web page that uses Firebase shows its key to every visitor, and that is meant to be so.
func checkGoogle(m hit) (string, bool) {
	around := strings.ToLower(string(m.text[max(0, m.at-600):min(len(m.text), m.at+600)]))
	if strings.Contains(around, "firebase") || strings.Contains(around, "messagingsenderid") || strings.Contains(around, "mobilesdk_app_id") || strings.Contains(around, "gcm_sender_id") {
		return Low, true
	}
	return Medium, true
}

// checkDiscord: the first part is the bot's number in base64.
func checkDiscord(m hit) (string, bool) {
	id, _, _ := strings.Cut(m.value, ".")
	b, err := base64.RawURLEncoding.DecodeString(id)
	return m.rule.severity, err == nil && onlyDigits.Match(b)
}

var keyDetail = core.T(
	"Everyone who can read this repository can use it, also people who get access later.",
	"Bu depoyu okuyabilen herkes, sonradan erişim verilenler de dahil, bunu kullanabilir.")

var (
	lockedDetail = core.T("It is locked with a password of its own, so it is less urgent.", "Kendi parolasıyla kilitli, bu yüzden daha az acil.")
	asideDetail  = core.T("It is in a test, an example or the documentation, so it may be made up. Check whether it is a real one.",
		"Bir testte, örnekte ya da belgede duruyor, bu yüzden uydurma olabilir. Gerçek olup olmadığını kontrol edin.")
)

func secretTexts(r *secretRule) (detail, fix core.Text) {
	detail = keyDetail
	switch r {
	case databaseRule:
		fix = core.T(
			"This password counts as public now. First change it in the database. Then save the new address under Variables in the panel and let your code read it from there. Deleting the line is not enough, because Git's history still contains it.",
			"Bu parola artık herkese açık sayılır. Önce veritabanında parolayı değiştirin. Sonra yeni adresi panelde Değişkenler bölümüne kaydedin ve kodunuz onu oradan okusun. Satırı silmek yetmez, çünkü Git geçmişinde kalmaya devam eder.")
		return detail, fix
	case envRule:
		fix = core.T(
			"The values in this file count as public now. First replace each password and key where it comes from. Then enter the new ones under Variables in the panel, delete the file from the repository and add .env to .gitignore. Deleting it is not enough, because Git's history still contains it.",
			"Bu dosyadaki değerler artık herkese açık sayılır. Önce her parolayı ve anahtarı alındığı yerde yenileyin. Sonra yenilerini panelde Değişkenler bölümüne girin, dosyayı depodan silin ve .gitignore dosyasına .env ekleyin. Dosyayı silmek yetmez, çünkü Git geçmişinde kalmaya devam eder.")
		return detail, fix
	}
	if r.id == "google" {
		detail = core.T(
			"Some Google keys may be seen by everyone, for example the one of a Firebase web page. Others cost you money when somebody else uses them.",
			"Bazı Google anahtarlarını herkes görebilir, örneğin bir Firebase web sayfasınınkini. Diğerleri başkası kullandığında size masraf çıkarır.")
	}
	fix = core.Text{
		EN: "This key counts as public now. First create a new one " + r.where.EN + " and turn the old one off. Then save the new one under Variables in the panel and let your code read it from there. Deleting the line is not enough, because Git's history still contains it.",
		TR: "Bu anahtar artık herkese açık sayılır. Önce " + r.where.TR + " yeni bir anahtar oluşturup eskisini kapatın. Sonra yenisini panelde Değişkenler bölümüne kaydedin ve kodunuz onu oradan okusun. Satırı silmek yetmez, çünkü Git geçmişinde kalmaya devam eder.",
	}
	if r.id == "google" {
		fix = core.T(
			"If the key belongs to a public web page, limit it to your own address in Google Cloud and ignore this finding. Otherwise it counts as public: create a new one in Google Cloud, delete the old one, and save the new one under Variables in the panel. Deleting the line is not enough, because Git's history still contains it.",
			"Anahtar herkese açık bir web sayfasına aitse Google Cloud'da onu kendi adresinizle sınırlayın ve bu bulguyu yok sayın. Değilse artık herkese açık sayılır: Google Cloud'da yeni bir anahtar oluşturun, eskisini silin ve yenisini panelde Değişkenler bölümüne kaydedin. Satırı silmek yetmez, çünkü Git geçmişinde kalmaya devam eder.")
	}
	return detail, fix
}
