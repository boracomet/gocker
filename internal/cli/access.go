package cli

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// guardState is who may open an app.
type guardState struct {
	Password  bool     `json:"password"`
	People    []string `json:"people"`
	Company   string   `json:"company"`
	From      []string `json:"from"`
	Both      bool     `json:"both"`
	Blocked   []string `json:"blocked"`
	Open      []string `json:"open"`
	PerMinute int      `json:"perMinute"`
	Server    string   `json:"server"`
	User      string   `json:"user"`
}

// access shows who may open an app, or changes what was written as options and leaves the rest.
func (s *session) access(ctx context.Context, in input) error {
	change := map[string]any{}
	list := func(option, field string) {
		if text, ok := in.options[option]; ok {
			change[field] = addressList(text)
		}
	}
	list("from", "from")
	list("block", "blocked")
	list("open", "open")
	if text, ok := in.options["people"]; ok { // the name of a group may have a space in it
		people := []string{}
		for _, who := range strings.Split(text, ",") {
			if who = strings.TrimSpace(who); who != "" {
				people = append(people, who)
			}
		}
		if len(people) > 0 && in.has("password") {
			return misused("An app asks for a password or for an account, not for both. Leave out --password or --people.", "Bir uygulama ya parola ya da hesap sorar, ikisini birden değil. --password ya da --people seçeneğini çıkarın.")
		}
		change["people"] = people
	}
	if _, ok := change["from"]; ok {
		change["both"] = in.has("both")
	} else if in.has("both") {
		return misused("--both belongs to --from.", "--both yalnızca --from ile kullanılır.")
	}
	if text, ok := in.options["limit"]; ok {
		n, err := strconv.Atoi(text)
		if err != nil || n < 0 {
			return misused("After --limit comes a number, such as 300. 0 = no limit.", "--limit seçeneğinden sonra bir sayı gelir, örneğin 300. 0 = sınırsız.")
		}
		change["perMinute"] = n
	}
	if in.has("everybody") {
		if in.has("password") || in.has("from") || in.has("people") {
			return misused("--everybody takes away the password, the accounts and the addresses, so it does not go together with them.", "--everybody parolayı, hesapları ve adresleri kaldırır, bu yüzden onlarla birlikte kullanılmaz.")
		}
		change["password"], change["people"], change["from"], change["both"] = "", []string{}, []string{}, false
	}
	if in.has("json") && (len(change) > 0 || in.has("password")) {
		return misused("--json only works when nothing is changed.", "--json yalnızca bir şey değiştirmeden bakarken kullanılır.")
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if in.has("password") {
		word, err := s.secret(ctx, core.T("New password for visitors (not shown while you type):", "Ziyaretçiler için yeni parola (yazarken görünmez):"), func() (string, error) { return readLine(s.Stdin, 4<<10) })
		if err != nil {
			return err
		}
		if word == "" {
			return problem(errNothingTyped.Code, "Nothing was entered, so nothing was changed.", "Hiçbir şey girilmedi, bu yüzden hiçbir şey değiştirilmedi.")
		}
		change["password"] = word
	}
	var now struct {
		Item guardState `json:"item"`
	}
	path := appPath(app) + "/guard"
	if len(change) == 0 {
		raw, err := s.panel.get(ctx, path, &now)
		if err != nil {
			return err
		}
		if in.has("json") {
			return s.writeJSON(raw)
		}
	} else {
		if _, err := s.panel.call(ctx, http.MethodPatch, path, change, &now); err != nil {
			return err
		}
		s.good(core.T("Saved.", "Kaydedildi."))
	}
	s.showAccess(now.Item)
	return nil
}

func (s *session) showAccess(g guardState) {
	who := s.text("everybody", "herkes")
	places, people := strings.Join(g.From, ", "), strings.Join(g.People, ", ")
	if len(g.People) == 1 && people == core.AnyAccount {
		people = s.text("everybody there", "oradaki herkes")
	}
	switch {
	case people != "" && places == "":
		who = s.textf("whoever signs in with %s: %s", "%s ile giriş yapanlar: %s", g.Company, people)
	case people != "" && g.Both:
		who = s.textf("whoever signs in with %s (%s) and comes from %s", "%s ile giriş yapan (%s) ve şu adreslerden gelenler: %s", g.Company, people, places)
	case people != "":
		who = s.textf("whoever signs in with %s (%s), and %s without it", "%s ile giriş yapanlar (%s) ve hesap sorulmadan %s", g.Company, people, places)
	case g.Password && places == "":
		who = s.text("whoever knows the password", "parolayı bilenler")
	case g.Password && g.Both:
		who = s.textf("whoever knows the password and comes from %s", "parolayı bilen ve şu adreslerden gelenler: %s", places)
	case g.Password:
		who = s.textf("whoever knows the password, and %s without it", "parolayı bilenler ve parolasız olarak %s", places)
	case places != "":
		who = s.textf("only %s", "yalnızca %s", places)
	}
	rows := [][]cell{{{s.text("Who can open it", "Kim açabilir"), bold}, {who, ""}}}
	add := func(name, value string) { rows = append(rows, []cell{{name, bold}, {value, ""}}) }
	if len(g.Blocked) > 0 {
		add(s.text("Blocked", "Engellenen"), strings.Join(g.Blocked, ", "))
	}
	if len(g.Open) > 0 {
		add(s.text("Open pages", "Açık sayfalar"), strings.Join(g.Open, ", "))
	}
	if g.PerMinute > 0 {
		add(s.text("Limit", "Sınır"), s.textf("%d requests per minute from one visitor", "bir ziyaretçiden dakikada %d istek", g.PerMinute))
	}
	s.table([]string{"", ""}, rows)
	if g.Server != "" && g.Password {
		s.note(core.Tf("Visitors come directly to %s. There the browser also asks for a name: %s", "Ziyaretçiler doğrudan %s sunucusuna gelir. Orada tarayıcı bir ad da sorar: %s", word(g.Server), word(g.User)))
	}
	if g.Server != "" && g.PerMinute > 0 {
		s.note(core.Tf("On %s the limit takes effect after some seconds, so a few more requests get through at first.", "%s üzerinde sınır birkaç saniye sonra devreye girer, bu yüzden başta birkaç istek daha geçer.", word(g.Server)))
	}
}

// addressList reads what is separated by commas. It is empty, not missing, when nothing is there.
func addressList(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' })
}
