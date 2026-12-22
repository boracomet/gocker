package mail

import (
	"bytes"
	"cmp"
	"html/template"
	"net/url"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
)

// letter is one mail in the reader's language. It is stored sealed until it is sent.
type letter struct {
	Locale  string `json:"locale"`
	Subject string `json:"subject"`
	Heading string `json:"heading"`
	Body    string `json:"body"` // blank lines separate paragraphs
	Button  string `json:"button"`
	Link    string `json:"link"`
	Until   int64  `json:"until,omitempty"` // unix milliseconds: later than this it is not sent; 0 = no end
}

var page = template.Must(template.New("mail").Parse(`<!doctype html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="supported-color-schemes" content="light dark">
<title>{{.Subject}}</title>
<style>
@media (prefers-color-scheme: dark) {
  .bg { background-color: #0f1216 !important; }
  .card { background-color: #191e25 !important; border-color: #2b333d !important; }
  .ink { color: #e8ecf1 !important; }
  .soft { color: #9aa5b1 !important; }
  .link { color: #7cc4ff !important; }
}
</style>
</head>
<body class="bg" style="margin:0;padding:0;background-color:#f4f6f8;">
<table role="presentation" class="bg" width="100%" cellpadding="0" cellspacing="0" style="background-color:#f4f6f8;">
<tr><td align="center" style="padding:32px 16px;">
<table role="presentation" class="card" width="100%" cellpadding="0" cellspacing="0" style="max-width:520px;background-color:#ffffff;border:1px solid #e3e8ee;border-radius:12px;">
<tr><td style="padding:32px;font-family:-apple-system,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;">
<p class="soft" style="margin:0 0 20px;font-size:13px;font-weight:700;letter-spacing:.06em;color:#66727f;">GOCKER</p>
<h1 class="ink" style="margin:0 0 16px;font-size:22px;line-height:1.3;color:#17202a;">{{.Heading}}</h1>
{{range .Paragraphs}}<p class="ink" style="margin:0 0 14px;font-size:15px;line-height:1.6;color:#2b3642;">{{range $i, $line := .}}{{if $i}}<br>{{end}}{{$line}}{{end}}</p>
{{end}}{{if .Link}}<table role="presentation" cellpadding="0" cellspacing="0" style="margin:24px 0 16px;">
<tr><td style="background-color:#0b6bcb;border-radius:8px;"><a href="{{.Link}}" style="display:inline-block;padding:12px 22px;font-size:15px;font-weight:600;color:#ffffff;text-decoration:none;">{{.Button}}</a></td></tr>
</table>
<p class="soft" style="margin:0;font-size:12px;line-height:1.5;color:#66727f;">{{.Fallback}}<br><a class="link" href="{{.Link}}" style="color:#0b6bcb;word-break:break-all;">{{.Link}}</a></p>
{{end}}</td></tr>
</table>
<p class="soft" style="margin:16px 0 0;font-family:-apple-system,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;font-size:12px;color:#66727f;">{{.Footer}}</p>
</td></tr>
</table>
</body>
</html>
`))

// render returns the plain text and the HTML of a letter. Only http and https links are used. The footer
// names the panel and its machine, for people who have more than one.
func render(l letter, panel, machine string) (text, html string, err error) {
	pick := func(en, tr string) string { return core.T(en, tr).In(l.Locale) }
	locale := cmp.Or(lang.Match(l.Locale), "en")
	link := l.Link
	if u, err := url.Parse(link); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		link = ""
	}
	button := l.Button
	if button == "" {
		button = pick("Open", "Aç")
	}
	footer := pick("Sent by your Gocker panel.", "Bu ileti Gocker paneliniz tarafından gönderildi.")
	if machine != "" {
		footer = core.Tf("Sent by your Gocker panel on %s.", "Bu ileti, %s adlı makinedeki Gocker paneliniz tarafından gönderildi.", machine).In(l.Locale)
	}
	if panel != "" && !OnlyHere(panel) {
		footer += " " + panel
	}

	var paragraphs [][]string
	for _, p := range strings.Split(strings.ReplaceAll(l.Body, "\r\n", "\n"), "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			paragraphs = append(paragraphs, strings.Split(p, "\n"))
		}
	}

	var t strings.Builder
	t.WriteString(l.Heading + "\n\n" + strings.TrimSpace(l.Body) + "\n")
	if link != "" {
		t.WriteString("\n" + button + ":\n" + link + "\n")
	}
	t.WriteString("\n-- \n" + footer + "\n")

	var h bytes.Buffer
	err = page.Execute(&h, map[string]any{
		"Lang": lang.Tag(locale), "Subject": l.Subject, "Heading": l.Heading, "Paragraphs": paragraphs,
		"Link": link, "Button": button, "Footer": footer,
		"Fallback": pick("If the button does not work, copy this address into your browser:", "Düğme çalışmazsa bu adresi tarayıcınıza kopyalayın:"),
	})
	return t.String(), h.String(), err
}
