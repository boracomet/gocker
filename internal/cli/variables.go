package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const maxValue = 32 << 10 // the panel's limit

var variableName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)

type variable struct {
	Key    string  `json:"key"`
	Value  *string `json:"value"` // null keeps the stored value, also of a secret we never see
	Secret bool    `json:"secret"`
	Build  *bool   `json:"build,omitempty"` // without it the panel keeps what is stored

	asked bool // the value was not in the command
}

func (s *session) variables(ctx context.Context, in input) error {
	action, words := "", []string(nil)
	if len(in.words) > 1 {
		action, words = in.words[1], in.words[2:]
	}
	switch {
	case action == "" && in.has("secret"):
		return misused("--secret belongs to “set”.", "--secret yalnızca “set” ile kullanılır.")
	case in.has("build") && (action != "set" || !in.has("secret")):
		return misused("--build belongs to “set … --secret”. Other variables are there while building anyway.", "--build yalnızca “set … --secret” ile kullanılır. Diğer değişkenler hazırlama sırasında zaten vardır.")
	case action != "" && in.has("json"):
		return misused("--json only works when you look at the variables.", "--json yalnızca değişkenlere bakarken kullanılır.")
	case action == "":
		return s.showVariables(ctx, in)
	case action != "set" && action != "unset":
		return misused("After the app comes “set” or “unset”.", "Uygulamadan sonra “set” ya da “unset” gelir.")
	case len(words) == 0:
		return misused("Write the name of a variable after “%s”.", "“%s” kelimesinden sonra bir değişken adı yazın.", action)
	case action == "unset" && in.has("secret"):
		return misused("--secret belongs to “set”.", "--secret yalnızca “set” ile kullanılır.")
	}
	changes, err := s.readChanges(action, words, in.has("secret"))
	if err != nil {
		return err
	}
	if in.has("build") {
		yes := true
		for i := range changes {
			changes[i].Build = &yes
		}
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	items, _, err := s.storedVariables(ctx, app) // also tells who may not do this before they type a value
	if err != nil {
		return err
	}
	if action == "unset" {
		return s.unset(ctx, app, items, changes)
	}
	if err := s.askValues(ctx, app, changes); err != nil {
		return err
	}
	if slices.ContainsFunc(changes, func(v variable) bool { return v.asked }) { // that took a while, and what somebody else added meanwhile must not be lost
		if items, _, err = s.storedVariables(ctx, app); err != nil {
			return err
		}
	}
	return s.set(ctx, app, items, changes)
}

// readChanges checks the words before anything is sent. It repeats no word that is not a proper name:
// it could be a password that lost its KEY=.
func (s *session) readChanges(action string, words []string, secret bool) ([]variable, error) {
	var out []variable
	asked := 0
	for _, w := range words {
		key, value, hasValue := strings.Cut(w, "=")
		if !variableName.MatchString(key) || action == "unset" && hasValue {
			return nil, misused("One of the names is not right. A name has letters, digits and _, and does not start with a digit: DATABASE_URL", "Adlardan biri doğru değil. Bir ad harf, rakam ve _ içerir, rakamla başlamaz: DATABASE_URL")
		}
		if slices.ContainsFunc(out, func(v variable) bool { return v.Key == key }) {
			return nil, misused("%s is there twice.", "%s iki kez yazılmış.", key)
		}
		v := variable{Key: key, Secret: secret}
		if hasValue {
			v.Value = &value
		} else {
			asked++
		}
		out = append(out, v)
	}
	if action == "set" && asked > 1 && !s.keyboard {
		return nil, misused("Standard input can hold the value of one variable only.", "Standart girdi yalnızca bir değişkenin değerini taşıyabilir.")
	}
	return out, nil
}

func (s *session) storedVariables(ctx context.Context, app appView) ([]variable, []byte, error) {
	var list struct {
		Items []variable `json:"items"`
	}
	raw, err := s.panel.get(ctx, appPath(app)+"/env", &list)
	return list.Items, raw, err
}

func (s *session) showVariables(ctx context.Context, in input) error {
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	items, raw, err := s.storedVariables(ctx, app)
	if err != nil {
		return err
	}
	if in.has("json") {
		return s.writeJSON(raw)
	}
	if len(items) == 0 {
		s.say(core.Tf("%s has no variables.", "%s uygulamasının değişkeni yok.", word(app.Name)))
		return nil
	}
	rows := make([][]cell, 0, len(items))
	for _, v := range items {
		c := cell{s.text("(secret, not shown)", "(gizli, gösterilmez)"), faint}
		if v.Build != nil && *v.Build {
			c.text = s.text("(secret, not shown; while building too)", "(gizli, gösterilmez; hazırlanırken de var)")
		}
		if !v.Secret && v.Value != nil {
			c = cell{shownValue(*v.Value), ""}
		}
		rows = append(rows, []cell{{word(v.Key), bold}, c})
	}
	s.exactTable([]string{s.text("NAME", "AD"), s.text("VALUE", "DEĞER")}, rows)
	return nil
}

// shownValue puts a value on one line and keeps its spaces: a stray one is a common reason why a password fails.
func shownValue(v string) string {
	line := strings.NewReplacer("\n", `\n`, "\t", `\t`).Replace(clean(v, false))
	if strings.TrimSpace(v) != v || strings.Contains(v, "\t") {
		return `"` + line + `"`
	}
	return line
}

// askValues fills in the values that were not written into the command.
func (s *session) askValues(ctx context.Context, app appView, changes []variable) error {
	for i, v := range changes {
		if v.Value != nil {
			continue
		}
		value, err := s.secret(ctx, core.Tf("Value of %s (not shown while you type):", "%s değeri (yazarken görünmez):", v.Key), func() (string, error) { return readValue(s.Stdin) })
		again := word(app.Slug) + " set " + v.Key
		switch {
		case errors.Is(err, errSeveralLines):
			if v.Secret {
				again += " --secret"
			}
			return problem(errSeveralLines.Code,
				"What you pasted has several lines, and this terminal does not tell us where it ends. Nothing was changed. Put the value into a file and send it like this: gocker env %s < FILE",
				"Yapıştırdığınız metin birkaç satırdan oluşuyor ve bu terminal nerede bittiğini bize söylemiyor. Hiçbir şey değiştirilmedi. Değeri bir dosyaya koyup şöyle gönderin: gocker env %s < DOSYA", again)
		case err != nil:
			return err
		case value == "": // an empty pipe or a stray Enter must not wipe a value that nobody can read again
			return problem(errNothingTyped.Code,
				"Nothing was entered, so nothing was changed. To store an empty value on purpose: gocker env %s=",
				"Hiçbir şey girilmedi, bu yüzden hiçbir şey değiştirilmedi. Bilerek boş bir değer kaydetmek için: gocker env %s=", again)
		}
		changes[i].Value, changes[i].asked = &value, true
	}
	return nil
}

func (s *session) set(ctx context.Context, app appView, items, changes []variable) error {
	keepValues(items)
	readable := ""
	for _, v := range changes {
		at := slices.IndexFunc(items, func(o variable) bool { return o.Key == v.Key })
		if at >= 0 && items[at].Secret {
			v.Secret = true // a new value for a secret must not become readable by accident
		}
		if v.asked && !v.Secret {
			readable = v.Key
		}
		if at >= 0 {
			items[at] = v
		} else {
			items = append(items, v)
		}
	}
	if err := s.putVariables(ctx, app, items); err != nil {
		return err
	}
	if readable != "" {
		s.note(core.Tf("People who may manage this app can read %s. Add --secret to hide it.", "Bu uygulamayı yönetebilenler %s değerini okuyabilir. Gizlemek için --secret ekleyin.", readable))
	}
	return nil
}

func (s *session) unset(ctx context.Context, app appView, items, names []variable) error {
	keepValues(items)
	for _, n := range names {
		at := slices.IndexFunc(items, func(o variable) bool { return o.Key == n.Key })
		if at < 0 {
			return problem("no_variable", "%s has no variable called %s. Nothing was changed.", "%s uygulamasında %s adında bir değişken yok. Hiçbir şey değiştirilmedi.", word(app.Name), n.Key)
		}
		items = slices.Delete(items, at, at+1)
	}
	return s.putVariables(ctx, app, items)
}

// keepValues makes the panel keep every value as it is stored, even when somebody changes one right now.
func keepValues(items []variable) {
	for i := range items {
		items[i].Value = nil
	}
}

// putVariables replaces the whole list, which is the only way the API knows.
func (s *session) putVariables(ctx context.Context, app appView, items []variable) error {
	if items == nil {
		items = []variable{}
	}
	var answer struct {
		NeedsDeploy bool `json:"needsDeploy"`
	}
	if _, err := s.panel.call(ctx, http.MethodPut, appPath(app)+"/env", map[string]any{"items": items}, &answer); err != nil {
		return err
	}
	if !answer.NeedsDeploy {
		s.say(core.T("Nothing changed: these values were stored already.", "Değişiklik yok: bu değerler zaten kayıtlıydı."))
		return nil
	}
	s.good(core.T("Saved.", "Kaydedildi."))
	s.say(core.Tf("%s uses this after the next deployment. Start one: gocker deploy %s", "%s bunu bir sonraki yayına almadan sonra kullanır. Başlatmak için: gocker deploy %s", word(app.Name), word(app.Slug)))
	return nil
}

// readValue reads a whole value, which may have several lines, without the line break echo adds at the end.
func readValue(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxValue+3))
	if err != nil {
		return "", err
	}
	v := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if len(v) > maxValue {
		return "", errTooLong
	}
	return v, nil
}
