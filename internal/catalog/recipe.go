package catalog

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	maxListed    = 500
	maxVariables = 100
	maxDescribed = 1000
	maxValue     = 32 << 10
)

// recipe is a ready-made app that does not come with this program: one of a list, or one that was saved here.
type recipe struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description words  `json:"description"`
	Icon        string `json:"icon,omitempty"`
	Memory      int    `json:"memory,omitempty"`  // MB
	Minutes     int    `json:"minutes,omitempty"` // that its first start may take

	Image   string            `json:"image,omitempty"`
	Command string            `json:"command,omitempty"`
	Before  string            `json:"before,omitempty"`
	Volumes map[string]string `json:"volumes,omitempty"` // folders in the container by name

	Compose string `json:"compose,omitempty"` // in place of these four
	Service string `json:"service,omitempty"`

	Port      int        `json:"port,omitempty"`
	Inside    bool       `json:"inside,omitempty"` // only other apps use the port, as with a database
	Health    string     `json:"health,omitempty"`
	Variables []variable `json:"variables,omitempty"`

	Like string `json:"like,omitempty"` // the ready-made app of ours that a saved one was made from
}

type variable struct {
	Name   string `json:"name"`
	Label  words  `json:"label,omitzero"`
	Help   words  `json:"help,omitzero"`
	Value  scalar `json:"value,omitempty"`
	Secret bool   `json:"secret,omitempty"`
	Ask    bool   `json:"ask,omitempty"`   // the person may change the value
	Make   bool   `json:"make,omitempty"`  // every new app gets a random one
	Lines  bool   `json:"lines,omitempty"` // it has several lines, such as a key file
}

// words are one sentence for everybody, or one in English and one in Turkish.
type words core.Text

func (w *words) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*w = words{EN: one, TR: one}
		return nil
	}
	return json.Unmarshal(b, (*core.Text)(w))
}

func (w words) text() core.Text {
	en, tr := tidy(w.EN), tidy(w.TR)
	t := core.Plain(cmp.Or(en, tr))
	t.TR = cmp.Or(tr, en)
	return t
}

// scalar takes a number or a yes as it is written, because nobody puts them into quotes.
type scalar string

func (s *scalar) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] != '"' && b[0] != '{' && b[0] != '[' && string(b) != "null" {
		*s = scalar(b)
		return nil
	}
	return json.Unmarshal(b, (*string)(s))
}

func tidy(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
}

var (
	listedID     = lazyre.New(`^[a-z0-9][a-z0-9-]{0,39}$`)
	variableName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	icons        = strings.Fields("archive bell box chart check cloud code database flow globe key lock mail note people photo play pulse rss stack")
)

func wrong(why core.Text) *core.Error { return core.Bad("", "bad_recipe", why) }

// template turns the description into what the panel works with. id is the one it gets here.
func (r recipe) template(id, from string) (Template, error) {
	t := Template{
		ID: id, From: from, Name: tidy(r.Name), Category: categoryApp, Description: r.Description.text(), Icon: r.Icon, Fields: []Field{},
		Web: r.Port > 0 && !r.Inside, MemoryMB: max(r.Memory, 0), StartTime: time.Duration(min(max(r.Minutes, 0), 60)) * time.Minute,
		Image: r.Image, Command: r.Command, Before: r.Before, Port: r.Port, HealthPath: r.Health, Compose: r.Compose, Service: r.Service,
	}
	if !slices.Contains(icons, t.Icon) {
		t.Icon = "box"
	}
	if own, ok := Get(r.Like); ok {
		t.Like, t.Category, t.Connection, t.StartTime = own.ID, own.Category, own.Connection, own.StartTime
	}
	if n := utf8.RuneCountInString(t.Name); n == 0 || n > 60 {
		return t, wrong(core.T("Its name must have 1 to 60 characters.", "Adı 1 ile 60 karakter arasında olmalı."))
	}
	if len(t.Description.EN)+len(t.Description.TR) > 2*maxDescribed {
		return t, wrong(core.Tf("Its description may have at most %d characters.", "Açıklaması en fazla %d karakter olabilir.", maxDescribed))
	}
	if (t.Image == "") == (t.Compose == "") || t.Compose != "" && (t.Command != "" || t.Before != "" || len(r.Volumes) > 0) {
		return t, wrong(core.T("It needs either an image or a compose file, not both. A command and volumes only go with an image.",
			"Ya bir imaj ya da bir compose dosyası gerekir, ikisi birden olmaz. Komut ve klasörler yalnızca imajla yazılır."))
	}
	for _, name := range slices.Sorted(maps.Keys(r.Volumes)) {
		t.Volumes = append(t.Volumes, volume(name, r.Volumes[name]))
	}
	return t, r.fill(&t)
}

// check looks into the compose file as well. That takes longer, so it is done once, before the recipe is kept.
func (r recipe) check(id, from string) (Template, error) {
	t, err := r.template(id, from)
	if err != nil || t.Compose == "" {
		return t, err
	}
	o, err := compose.Peek([]byte(t.Compose))
	if err != nil {
		return t, err
	}
	if (t.Port > 0 || t.Service != "") && !slices.ContainsFunc(o.Services, func(p compose.Part) bool { return p.Name == t.Service }) {
		return t, wrong(core.T("“service” must name the part of the compose file that answers visitors.", "“service”, compose dosyasında ziyaretçilere yanıt veren bölümün adı olmalı."))
	}
	return t, nil
}

// fill takes over the variables: those with a value of their own as they are, all others as questions.
func (r recipe) fill(t *Template) error {
	if len(r.Variables) > maxVariables {
		return wrong(core.Tf("It may have at most %d variables.", "En fazla %d değişkeni olabilir.", maxVariables))
	}
	seen := map[string]bool{}
	for _, v := range r.Variables {
		if !variableName.MatchString(v.Name) || seen[v.Name] || len(v.Value) > maxValue {
			return wrong(core.T("Every variable needs a name of its own, of letters, digits and _, for example DB_PASSWORD.", "Her değişkenin harf, rakam ve _ işaretinden oluşan ayrı bir adı olmalı, örneğin DB_PASSWORD."))
		}
		seen[v.Name] = true
		e := core.EnvVar{Key: v.Name, Value: string(v.Value), Secret: v.Secret || v.Make}
		if v.Value != "" && !v.Ask && !v.Make {
			t.fixed = append(t.fixed, e)
			continue
		}
		f := Field{Key: v.Name, Label: v.Label.text(), Help: v.Help.text(), Secret: e.Secret, Generated: v.Make, Lines: v.Lines}
		if f.Label.EN == "" {
			f.Label = core.Plain(v.Name)
		}
		if !e.Secret {
			f.Default = e.Value // a secret one would stand in everybody's browser
		}
		e.Value = "{{" + v.Name + "}}"
		t.Fields, t.Env = append(t.Fields, f), append(t.Env, e)
	}
	return nil
}

var errListFile = core.Bad("url", "bad_list", core.T(
	"This is not a list of ready-made apps. It must be a YAML or JSON file that begins with “apps:”.",
	"Bu bir hazır uygulama listesi değil. “apps:” ile başlayan bir YAML ya da JSON dosyası olmalı."))

// readList takes a list apart. What is wrong with single apps is told in problems; the others can be used.
func readList(raw []byte) (good []recipe, problems []core.Text, err error) {
	if hasAlias(raw) { // a few lines of them can grow to gigabytes
		return nil, nil, errListFile
	}
	var doc struct {
		Apps []map[string]any `yaml:"apps"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Apps) == 0 {
		return nil, nil, errListFile.With(err)
	}
	if len(doc.Apps) > maxListed {
		return nil, nil, core.Bad("url", "list_too_long", core.Tf("A list may have at most %d apps.", "Bir listede en fazla %d uygulama olabilir.", maxListed))
	}
	seen := map[string]bool{}
	for i, app := range doc.Apps {
		var r recipe
		err := listed(app, &r)
		if err == nil && seen[r.ID] {
			err = wrong(core.T("The list has this id twice.", "Listede bu id iki kez var."))
		}
		if err == nil {
			_, err = r.check(r.ID, "list")
		}
		if err != nil {
			name := tidy(fmt.Sprint(app["id"]))
			if app["id"] == nil || len(name) > 60 {
				name = fmt.Sprintf("%d.", i+1)
			}
			problems = append(problems, core.Tf("%s was left out: %s", "%s alınmadı: %s", name, message(err)))
			continue
		}
		seen[r.ID] = true
		good = append(good, r)
	}
	return good, problems, nil
}

func listed(app map[string]any, r *recipe) error {
	raw, err := json.Marshal(app)
	if err != nil {
		return err
	}
	in := json.NewDecoder(bytes.NewReader(raw))
	in.DisallowUnknownFields() // a typing mistake, or something only a newer Gocker understands
	if err := in.Decode(r); err != nil {
		return wrong(core.Tf("One of its lines is not understood (%s).", "Satırlarından biri anlaşılmadı (%s).", strings.TrimPrefix(err.Error(), "json: "))).With(err)
	}
	if !listedID.MatchString(r.ID) {
		return wrong(core.T("Its id must consist of small letters, digits and -.", "id alanı küçük harf, rakam ve - işaretinden oluşmalı."))
	}
	r.Like = ""
	return nil
}

func message(err error) core.Text {
	if e, ok := err.(*core.Error); ok {
		return e.Message
	}
	return core.T("It is not understood.", "Anlaşılmadı.")
}

type aliases struct{ found bool }

func (a *aliases) Visit(n ast.Node) ast.Visitor {
	if _, ok := n.(*ast.AliasNode); ok {
		a.found = true
	}
	return a
}

func hasAlias(raw []byte) bool {
	f, err := parser.ParseBytes(raw, 0)
	if err != nil {
		return false // reading it fails too, with a reason
	}
	var a aliases
	for _, d := range f.Docs {
		if d.Body != nil {
			ast.Walk(&a, d.Body)
		}
	}
	return a.found
}
