// Package catalog holds the ready-made apps and databases people can start with one click.
package catalog

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Template describes one ready-made app.
type Template struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Category    string    `json:"category"` // "app" or "database"
	Description core.Text `json:"description"`
	Icon        string    `json:"icon"`
	Web         bool      `json:"web"`
	MemoryMB    int       `json:"memoryMb"`
	Fields      []Field   `json:"fields"`
	From        string    `json:"from"`  // "" = comes with Gocker, "own" = saved here, "list" = from the list of the owner
	Site        string    `json:"site"`  // of its makers, "" = none
	Tags        []string  `json:"tags"`  // what it is for
	Words       string    `json:"words"` // what people also look for when they mean it
	Top         bool      `json:"top"`   // stands out at the beginning
	Logo        bool      `json:"logo"`  // assets/logos/<id>.svg is there
	Pick        bool      `json:"pick"`  // made by the maker of Gocker too, who recommends it: first among its kind
	Beta        bool      `json:"beta"`  // its makers say that it is not finished

	Elsewhere *Elsewhere `json:"elsewhere,omitempty"` // set when it cannot run as a container; the page tells how to get it

	Image      string        `json:"-"` // with a version tag, unless its makers offer none that gets their updates
	Command    string        `json:"-"` // becomes App.RunCmd; "" = the image's own
	Port       int           `json:"-"`
	HealthPath string        `json:"-"`
	StartTime  time.Duration `json:"-"` // how long a start may take until it answers; 0 = the usual time
	Env        []core.EnvVar `json:"-"` // values may hold {{field}}, {{slug}} and {{https}}: is the field "address" https?
	Volumes    []core.Volume `json:"-"`
	Connection []Connection  `json:"-"`

	// Several containers: a compose file that reads Env as ${NAME}, and the service in it that answers visitors.
	// Image, Command and Volumes stay empty then.
	Compose string `json:"-"`
	Service string `json:"-"`

	Before string        `json:"-"` // becomes App.BeforeCmd
	Like   string        `json:"-"` // the ID of ours that a saved one goes back to: apps made from it are such apps
	fixed  []core.EnvVar // go into the app as they are, even when {{ stands in one
}

// Elsewhere says how to install something that needs a whole server.
type Elsewhere struct {
	Needs    core.Text `json:"needs"`
	Commands []string  `json:"commands"`
	Guide    string    `json:"guide"`
}

// Field is a value the person may set. Its key can be used as {{key}} in Env and Connection.
type Field struct {
	Key       string    `json:"key"`
	Label     core.Text `json:"label"`
	Help      core.Text `json:"help"`
	Secret    bool      `json:"secret"`
	Generated bool      `json:"generated"` // left empty, Gocker makes a strong random value
	Default   string    `json:"default"`
	Lines     bool      `json:"lines"` // the value may have several lines

	rule *rule // what a typed value must look like; nil = anything
	hex  int   // a generated value consists of so many digits and letters a-f, up to 64
}

// Connection is one line of "how to connect" on the app's page. {{env:KEY}} is the app's current variable.
type Connection struct {
	Label  core.Text `json:"label"`
	Value  string    `json:"value"`
	Secret bool      `json:"secret"`
}

var placeholder = lazyre.New(`\{\{([a-zA-Z0-9_:]+)\}\}`)

// Render returns the variables for a new app. values are the fields the person filled in, by key.
func (t Template) Render(slug string, values map[string]string) ([]core.EnvVar, error) {
	v := map[string]string{"slug": slug}
	known := map[string]bool{}
	for _, f := range t.Fields {
		known[f.Key] = true
		switch {
		case values[f.Key] != "":
			v[f.Key] = values[f.Key]
		case f.Generated:
			v[f.Key] = core.NewSecret(20)
			if f.hex > 0 {
				v[f.Key] = fmt.Sprintf("%x", sha256.Sum256([]byte(v[f.Key])))[:f.hex]
			}
		case f.Default != "":
			v[f.Key] = f.Default
		default:
			return nil, core.Bad(f.Key, "missing_field", core.Tf("Please fill in: %s", "Lütfen doldurun: %s", f.Label))
		}
	}
	for k := range values {
		if !known[k] {
			return nil, core.Bad(k, "unknown_field", core.T("This template has no such field.", "Bu şablonda böyle bir alan yok."))
		}
	}
	for _, f := range t.Fields {
		if f.rule != nil && !f.rule.fits(v[f.Key]) {
			return nil, core.Bad(f.Key, "bad_field", f.rule.hint)
		}
	}
	if t.From == "" { // the fields of others are variables, which stay as they were typed
		v["address"] = strings.TrimSuffix(v["address"], "/") // some apps refuse to start with it
		v["https"] = strconv.FormatBool(strings.HasPrefix(v["address"], "https://"))
	}
	env := make([]core.EnvVar, len(t.Env))
	for i, e := range t.Env {
		var err error
		if e.Value, err = fill(e.Value, v); err != nil {
			return nil, err
		}
		env[i] = e
	}
	return append(env, t.fixed...), nil
}

// Connect returns the connection lines of a running app from its current variables.
func (t Template) Connect(slug string, env []core.EnvVar) []Connection {
	v := map[string]string{"slug": slug}
	for _, e := range env {
		v["env:"+e.Key] = e.Value
	}
	out := make([]Connection, 0, len(t.Connection))
	for _, c := range t.Connection {
		s, err := fill(c.Value, v)
		if err != nil {
			continue // the person removed that variable
		}
		c.Value = s
		out = append(out, c)
	}
	return out
}

func fill(s string, v map[string]string) (string, error) {
	var missing string
	s = placeholder.ReplaceAllStringFunc(s, func(m string) string {
		k := m[2 : len(m)-2]
		if _, ok := v[k]; !ok {
			missing = k
		}
		return v[k]
	})
	if missing != "" {
		return "", fmt.Errorf("catalog: nothing to put into {{%s}}", missing)
	}
	return s, nil
}
