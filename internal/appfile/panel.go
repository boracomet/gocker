package appfile

import (
	"errors"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// MaxPanel is how long the file of a panel may be.
const MaxPanel = 4 << 20

// Panel is what gocker export writes and gocker apply reads: projects, apps and checks. What is not there is nil and
// stays as it is. The values of secrets have no place in it, only their names.
type Panel struct {
	Projects map[string]Project  `yaml:"projects,omitzero"`
	Apps     map[string]PanelApp `yaml:"apps,omitzero"` // by the short name
	Checks   []Check             `yaml:"checks,omitzero"`
}

type Project struct {
	Vars         `yaml:",inline"`
	Apart        *bool           `yaml:"apart,omitempty"` // a network of its own
	Limits       *ProjectLimits  `yaml:"limits,omitempty"`
	Environments map[string]Vars `yaml:"environments,omitzero"`
}

// ProjectLimits are for all apps of a project together, 0 = none.
type ProjectLimits struct {
	Memory *int     `yaml:"memory,omitempty"` // megabytes
	CPU    *float64 `yaml:"cpu,omitempty"`    // cores
	Apps   *int     `yaml:"apps,omitempty"`
}

// Vars are variables. Each name stands in one of the four.
type Vars struct {
	Env          map[string]Value  `yaml:"env,omitzero"`
	Secrets      []string          `yaml:"secrets,omitzero"`
	BuildSecrets []string          `yaml:"build-secrets,omitzero"` // the build gets them too
	Shared       map[string]string `yaml:"shared,omitzero"`        // name: the shared variable that gives the value
}

// PanelApp uses the words of gocker.yaml where both know a setting.
type PanelApp struct {
	Name        *string `yaml:"name,omitempty"`
	Project     *string `yaml:"project,omitempty"`
	Environment *string `yaml:"environment,omitempty"`

	Repo     *string `yaml:"repo,omitempty"` // one of these three says where a new app comes from
	Image    *string `yaml:"image,omitempty"`
	Template *string `yaml:"template,omitempty"`

	Branch     *string  `yaml:"branch,omitempty"`
	TagPattern *string  `yaml:"tag,omitempty"`
	Folder     *string  `yaml:"folder,omitempty"`
	Watch      []string `yaml:"watch,omitzero"`
	Compose    *Compose `yaml:"compose,omitempty"`
	Container  *bool    `yaml:"container,omitempty"` // false = directly on the machine
	Auto       *bool    `yaml:"auto,omitempty"`      // new code goes live by itself

	Dockerfile *string `yaml:"dockerfile,omitempty"`
	Build      *string `yaml:"build,omitempty"`
	Before     *string `yaml:"before,omitempty"`
	Start      *string `yaml:"start,omitempty"`
	Port       *int    `yaml:"port,omitempty"`
	Web        *bool   `yaml:"web,omitempty"`
	Health     *string `yaml:"health,omitempty"`

	Memory  *int     `yaml:"memory,omitempty"` // megabytes, 0 = no limit
	CPU     *float64 `yaml:"cpu,omitempty"`    // cores, 0 = no limit
	Copies  *int     `yaml:"copies,omitempty"`
	Most    *int     `yaml:"maxcopies,omitempty"` // more than copies: as many as the load needs, up to this
	Server  *string  `yaml:"server,omitempty"`    // "" = the panel's machine
	Also    []string `yaml:"also,omitzero"`       // other servers it runs on
	Tags    []string `yaml:"tags,omitzero"`
	NoIndex *bool    `yaml:"noindex,omitempty"`
	Sleep   *int     `yaml:"sleep,omitempty"` // minutes without a visitor, 0 = it never sleeps

	Domains []Domain          `yaml:"domains,omitzero"`
	Access  *Access           `yaml:"access,omitempty"`
	Tasks   []Task            `yaml:"tasks,omitzero"`
	Volumes map[string]string `yaml:"volumes,omitzero"`
	Vars    `yaml:",inline"`
}

type Compose struct {
	File    string `yaml:"file,omitempty"`
	Service string `yaml:"service,omitempty"`
	Trusted bool   `yaml:"trusted,omitempty"`
}

// Access is who may open an app. The password itself is a secret.
type Access struct {
	Password *bool    `yaml:"password,omitempty"`
	People   []string `yaml:"people,omitzero"` // who opens it with an account at the sign-in provider
	From     []string `yaml:"from,omitzero"`
	Both     *bool    `yaml:"both,omitempty"`
	Blocked  []string `yaml:"blocked,omitzero"`
	Open     []string `yaml:"open,omitzero"`
	Limit    *int     `yaml:"limit,omitempty"`
}

// Domain is written as its name alone when there is nothing else to say.
type Domain struct {
	Host    string `yaml:"host"`            // with a path when only that part of a name leads to the app
	Strip   bool   `yaml:"strip,omitempty"` // the app does not get to see that path
	HTTPS   *bool  `yaml:"https,omitempty"` // true without it
	Service string `yaml:"service,omitempty"`
	Port    int    `yaml:"port,omitempty"`
	Via     string `yaml:"via,omitempty"`
}

// Secure tells whether visitors come over https.
func (d Domain) Secure() bool { return d.HTTPS == nil || *d.HTTPS }

type bare Domain // without the methods below

// UnmarshalYAML implements yaml.NodeUnmarshaler.
func (d *Domain) UnmarshalYAML(n ast.Node) error {
	if n.Type() == ast.MappingType || n.Type() == ast.MappingValueType {
		return yaml.NodeToValue(n, (*bare)(d), yaml.DisallowUnknownField())
	}
	var host Value
	if err := host.UnmarshalYAML(n); err != nil {
		return panelText(n.GetToken().Position.Line)
	}
	*d = Domain{Host: string(host)}
	return nil
}

// MarshalYAML implements yaml.InterfaceMarshaler.
func (d Domain) MarshalYAML() (any, error) {
	if d == (Domain{Host: d.Host}) {
		return d.Host, nil
	}
	return bare(d), nil
}

type Task struct {
	Name     string `yaml:"name"`
	Schedule string `yaml:"schedule"`
	Command  string `yaml:"command"`
	Service  string `yaml:"service,omitempty"`
	Timeout  int    `yaml:"timeout,omitempty"` // seconds, 0 = DefaultTimeout
	Off      bool   `yaml:"off,omitempty"`
}

// Check looks at an address. What is left out has the value of Filled.
type Check struct {
	Name    string `yaml:"name"`
	URL     string `yaml:"url"`
	Method  string `yaml:"method,omitempty"`
	Every   int    `yaml:"every,omitempty"`
	Timeout int    `yaml:"timeout,omitempty"`
	Expect  int    `yaml:"expect,omitempty"`
	Keyword string `yaml:"keyword,omitempty"`
	Fails   int    `yaml:"fails,omitempty"`
	Off     bool   `yaml:"off,omitempty"`
}

// What the panel takes when nobody says anything.
const DefaultTimeout = 3600

var usualCheck = Check{Method: "GET", Every: 60, Timeout: 10, Fails: 2}

// Filled gives a task the values that were left out.
func (t Task) Filled() Task {
	t.Command, t.Schedule = strings.TrimSpace(t.Command), strings.Join(strings.Fields(t.Schedule), " ")
	or(&t.Timeout, DefaultTimeout)
	return t
}

// Short leaves out what goes without saying.
func (t Task) Short() Task {
	drop(&t.Timeout, DefaultTimeout)
	return t
}

func (c Check) Filled() Check {
	c.Method, c.URL, c.Keyword = strings.ToUpper(c.Method), strings.TrimSpace(c.URL), strings.TrimSpace(c.Keyword)
	or(&c.Method, usualCheck.Method)
	or(&c.Every, usualCheck.Every)
	or(&c.Timeout, usualCheck.Timeout)
	or(&c.Fails, usualCheck.Fails)
	return c
}

func (c Check) Short() Check {
	drop(&c.Method, usualCheck.Method)
	drop(&c.Every, usualCheck.Every)
	drop(&c.Timeout, usualCheck.Timeout)
	drop(&c.Fails, usualCheck.Fails)
	return c
}

func or[T comparable](v *T, usual T) {
	var none T
	if *v == none {
		*v = usual
	}
}

func drop[T comparable](v *T, usual T) {
	var none T
	if *v == usual {
		*v = none
	}
}

// ParsePanel understands the file. A word it does not know is a mistake.
func ParsePanel(text string) (p Panel, err error) {
	err = yaml.NewDecoder(strings.NewReader(text), yaml.DisallowUnknownField()).Decode(&p)
	switch {
	case errors.Is(err, io.EOF): // empty, or only remarks
		return Panel{}, nil
	case err != nil:
		return Panel{}, panelMistake(err)
	}
	return p, p.check()
}

func panelMistake(err error) error {
	var known *core.Error
	if errors.As(err, &known) {
		return known
	}
	why, _, _ := strings.Cut(yaml.FormatError(err, false, false), "\n")
	line := "?"
	if m := place.FindStringSubmatch(why); m != nil {
		line, why = m[1], m[2]
	}
	if m := unknown.FindStringSubmatch(why); m != nil {
		return core.Bad("", "bad_file", core.Tf("Line %s: there is no setting called %s here.", "%s. satır: burada %s adında bir ayar yok.", line, m[1])).With(err)
	}
	if m := misfit.FindStringSubmatch(why); m != nil {
		return core.Bad("", "bad_file", core.Tf("Line %s: %s", "%s. satır: %s", line, wants(m[1]))).With(err)
	}
	return core.Bad("", "bad_file", core.Tf("Line %s could not be read: %s", "%s. satır okunamadı: %s", line, why)).With(err)
}

func panelText(line int) error {
	return core.Bad("", "bad_file", core.Tf("Line %d: %s", "%d. satır: %s", line, wants("")))
}

var (
	appName = lazyre.New(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	varName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// check finds what the panel would only refuse after half of the work is done.
func (p Panel) check() error {
	group := func(where string, v Vars) error {
		if len(v.Shared) > 0 {
			return core.Bad("", "bad_file", core.Tf("%s: shared variables belong to single apps, so write shared there.", "%s: ortak değişkenler tek tek uygulamalara aittir; shared satırını orada yazın.", where))
		}
		return v.check(where)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Projects)) {
		if err := group(name, p.Projects[name].Vars); err != nil {
			return err
		}
		for _, env := range slices.Sorted(maps.Keys(p.Projects[name].Environments)) {
			if err := group(name+" / "+env, p.Projects[name].Environments[env]); err != nil {
				return err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Apps)) {
		if err := p.Apps[name].check(name); err != nil {
			return err
		}
	}
	for _, c := range p.Checks {
		if c.Name == "" || c.URL == "" {
			return core.Bad("", "bad_file", core.T("Every check needs a name and a url.", "Her kontrolün bir adı (name) ve adresi (url) olmalı."))
		}
	}
	return nil
}

func (a PanelApp) check(name string) error {
	if len(name) > 40 || !appName.MatchString(name) {
		return core.Bad("", "bad_file", core.Tf(
			"%q cannot be the short name of an app. Use small letters, digits and single dashes, at most 40. What people read goes under name.",
			"%q bir uygulamanın kısa adı olamaz. Küçük harf, rakam ve tek tire kullanın, en fazla 40 karakter. İnsanların okuyacağı ad name satırına yazılır.", name))
	}
	from := 0
	for _, s := range []*string{a.Repo, a.Image, a.Template} {
		if s != nil {
			from++
		}
	}
	switch {
	case from > 1:
		return core.Bad("", "bad_file", core.Tf("%s: write only one of repo, image and template.", "%s: repo, image ve template satırlarından yalnızca birini yazın.", name))
	case a.Environment != nil && a.Project == nil:
		return core.Bad("", "bad_file", core.Tf("%s: an environment needs its project beside it.", "%s: environment satırının yanında project satırı da olmalı.", name))
	}
	if x := a.Access; x != nil && x.Password != nil && *x.Password && len(x.People) > 0 {
		return core.Bad("", "bad_file", core.Tf("%s: under access write either a password or people, not both.", "%s: access altına ya password ya da people yazın, ikisini birden değil.", name))
	}
	for _, d := range a.Domains {
		if d.Host == "" {
			return core.Bad("", "bad_file", core.Tf("%s: a domain has no name.", "%s: bir alan adının adı yok.", name))
		}
	}
	for _, t := range a.Tasks {
		if t.Name == "" || t.Schedule == "" || t.Command == "" {
			return core.Bad("", "bad_file", core.Tf("%s: every task needs a name, a schedule and a command.", "%s: her görevin adı (name), zamanı (schedule) ve komutu (command) olmalı.", name))
		}
	}
	return a.Vars.check(name)
}

func (v Vars) check(where string) error {
	seen := map[string]bool{}
	all := slices.Concat(slices.Sorted(maps.Keys(v.Env)), v.Secrets, v.BuildSecrets, slices.Sorted(maps.Keys(v.Shared)))
	for _, key := range all {
		if !varName.MatchString(key) { // not repeated: it could be a password that landed there
			return core.Bad("", "bad_file", core.Tf("%s: one of the variables has a wrong name. A name has letters, digits and _, and does not start with a digit. Under secrets only names stand, never values.",
				"%s: değişkenlerden birinin adı yanlış. Bir ad harf, rakam ve _ içerir, rakamla başlamaz. secrets altına yalnızca adlar yazılır, değerler asla.", where))
		}
		if seen[key] {
			return core.Bad("", "bad_file", core.Tf("%s: the variable %s is there twice.", "%s: %s değişkeni iki kez yazılmış.", where, key))
		}
		seen[key] = true
	}
	return nil
}

// Text writes the file.
func (p Panel) Text() (string, error) {
	raw, err := yaml.MarshalWithOptions(p, yaml.CustomMarshaler(quoted), yaml.IndentSequence(true))
	return string(raw), err
}
