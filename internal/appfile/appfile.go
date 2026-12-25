// Package appfile reads gocker.yaml, the settings an app brings along with its code.
package appfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Names are where it is looked for, in the folder of the app.
var Names = []string{"gocker.yaml", "gocker.yml"}

const maxSize = 64 << 10

// File holds what can be written there. Everything may be left out; what is there wins over the panel. Secrets, limits
// and rights are missing on purpose: who may push code must not be able to change them.
type File struct {
	Dockerfile *string           `yaml:"dockerfile,omitempty"`
	Build      *string           `yaml:"build,omitempty"`
	Before     *string           `yaml:"before,omitempty"` // once in a new version, before it starts
	Start      *string           `yaml:"start,omitempty"`
	Port       *int              `yaml:"port,omitempty"`
	Web        *bool             `yaml:"web,omitempty"`
	Health     *string           `yaml:"health,omitempty"`
	Env        map[string]Value  `yaml:"env,omitempty"`
	Volumes    map[string]string `yaml:"volumes,omitempty"` // name: folder
	Watch      []string          `yaml:"watch,omitempty"`   // what else in the repository it is built from
}

// Value is what stands there, letter by letter: 1.10 is a version and must not become 1.1.
type Value string

// UnmarshalYAML implements yaml.NodeUnmarshaler.
func (v *Value) UnmarshalYAML(n ast.Node) error {
	switch n := n.(type) {
	case *ast.NullNode:
		*v = ""
	case *ast.StringNode:
		*v = Value(n.Value)
	case *ast.LiteralNode:
		*v = Value(n.Value.Value)
	case *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode, *ast.InfinityNode, *ast.NanNode:
		*v = Value(n.GetToken().Value)
	case *ast.TagNode:
		return v.UnmarshalYAML(n.Value)
	default:
		return core.Bad("", "bad_app_file", core.Tf(
			"Line %d of gocker.yaml: a variable is one value, not a list or a group.",
			"gocker.yaml, %d. satır: Bir değişken tek bir değerdir, liste ya da grup olamaz.", n.GetToken().Position.Line))
	}
	return nil
}

// MarshalYAML implements yaml.BytesMarshaler.
func (v Value) MarshalYAML() ([]byte, error) { return quoted(string(v)) }

// quoted puts a text in quotes unless it means the same without them.
func quoted(text string) ([]byte, error) {
	raw, err := yaml.Marshal(text)
	var back any
	if err != nil || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) || yaml.Unmarshal(raw, &back) != nil || back != any(text) {
		return []byte(strconv.Quote(text)), nil // such a string is YAML too
	}
	return bytes.TrimSpace(raw), nil
}

// Read returns the text of the file in folder, "" when there is none. Links do not lead out of the code.
func Read(code, folder string) (string, error) {
	root, err := os.OpenRoot(code)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, name := range Names {
		f, err := root.Open(filepath.Join(filepath.FromSlash(folder), name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", unreadable("-: " + err.Error()).With(err)
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
		if err != nil {
			return "", unreadable("-: " + err.Error()).With(err)
		}
		if len(raw) > maxSize {
			return "", unreadable("-: > 64 KB")
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return "", nil
		}
		return string(raw), nil
	}
	return "", nil
}

// Parse understands the text. A word it does not know is a mistake, so that a typing error does not go unnoticed.
func Parse(text string) (f File, err error) {
	if compose.Grows([]byte(text)) { // it comes with the code, from whoever may push
		return f, core.Bad("", "bad_app_file", core.T(
			"gocker.yaml repeats parts of itself (with * and &) so often that it would become far too long. Write it without that.",
			"gocker.yaml kendi bölümlerini (* ve & ile) o kadar çok yineliyor ki aşırı uzun olurdu. Dosyayı bunlar olmadan yazın."))
	}
	err = yaml.NewDecoder(strings.NewReader(text), yaml.DisallowUnknownField()).Decode(&f)
	if err == nil || errors.Is(err, io.EOF) { // only remarks
		return f, nil
	}
	var known *core.Error
	if errors.As(err, &known) {
		return File{}, known
	}
	why, _, _ := strings.Cut(yaml.FormatError(err, false, false), "\n")
	line := "?"
	if m := place.FindStringSubmatch(why); m != nil {
		line, why = m[1], m[2]
	}
	if m := unknown.FindStringSubmatch(why); m != nil {
		return File{}, core.Bad("", "bad_app_file", core.Tf(
			"Line %s of gocker.yaml names a setting that does not exist: %s. These can be there: %s.",
			"gocker.yaml dosyasının %s. satırında olmayan bir ayar yazıyor: %s. Şunlar yazılabilir: %s.", line, m[1], words)).With(err)
	}
	if m := misfit.FindStringSubmatch(why); m != nil {
		return File{}, core.Bad("", "bad_app_file", core.Tf("Line %s of gocker.yaml: %s", "gocker.yaml, %s. satır: %s", line, wants(m[1]))).With(err)
	}
	return File{}, unreadable(line + ": " + why).With(err)
}

func wants(kind string) core.Text {
	switch kind {
	case "int":
		return core.T("a number belongs here.", "Burada bir sayı olmalı.")
	case "bool":
		return core.T("write true or false here.", "Buraya true (evet) ya da false (hayır) yazın.")
	default:
		return core.T("one line of text belongs here.", "Burada tek satır metin olmalı.")
	}
}

const words = "before, build, dockerfile, env, health, port, start, volumes, watch, web"

var (
	place   = lazyre.New(`^\[(\d+):\d+\] (.*)$`)
	misfit  = lazyre.New(`^cannot unmarshal .+ into Go .*of type (\w+)$`)
	unknown = lazyre.New(`^unknown field "([^"]*)"$`)
)

func unreadable(why string) *core.Error {
	return core.Bad("", "bad_app_file", core.Tf(
		"The file gocker.yaml in the code could not be read (line and reason): %s",
		"Koddaki gocker.yaml dosyası okunamadı (satır ve neden): %s", why))
}

// cells are the settings of an app that the file can decide, as the API calls them.
func cells(a *core.App) map[string]any {
	return map[string]any{
		"beforeCmd": &a.BeforeCmd, "buildCmd": &a.BuildCmd, "buildMethod": &a.BuildMethod, "dockerfile": &a.Dockerfile,
		"healthPath": &a.HealthPath, "port": &a.Port, "runCmd": &a.RunCmd, "watch": &a.Watch, "web": &a.Web,
	}
}

// says lists what the file decides for an app of this driver.
func (f File) says(driver string) map[string]any {
	out := map[string]any{}
	put(out, "beforeCmd", f.Before)
	put(out, "buildCmd", f.Build)
	put(out, "healthPath", f.Health)
	put(out, "port", f.Port)
	put(out, "runCmd", f.Start)
	put(out, "web", f.Web)
	if f.Dockerfile != nil && driver != core.DriverProcess { // the same code may run without containers elsewhere
		out["buildMethod"], out["dockerfile"] = core.BuildDockerfile, *f.Dockerfile
	}
	if f.Watch != nil {
		out["watch"] = f.Watch
	}
	if f.Env != nil {
		out["env"] = nil
	}
	if f.Volumes != nil {
		vols := make([]core.Volume, 0, len(f.Volumes))
		for _, name := range slices.Sorted(maps.Keys(f.Volumes)) {
			vols = append(vols, core.Volume{Name: name, Path: f.Volumes[name]})
		}
		out["volumes"] = vols
	}
	return out
}

func put[T any](out map[string]any, name string, v *T) {
	if v != nil {
		out[name] = *v
	}
}

// Apply gives an app and its storage what the file says, and what the panel says where the file is silent. The values
// of the panel are kept in a. The variables are not part of it: see Env.
func (f File) Apply(a *core.App, vols []core.Volume) ([]core.Volume, error) {
	own := map[string]json.RawMessage{}
	if a.FromFile != "" {
		if err := json.Unmarshal([]byte(a.FromFile), &own); err != nil {
			return nil, err
		}
	}
	all := cells(a)
	vols = slices.Clone(vols) // reading into it would change the list of the caller
	all["volumes"] = &vols
	for name, value := range own {
		if cell, there := all[name]; there {
			if err := json.Unmarshal(value, cell); err != nil {
				return nil, err
			}
		}
	}
	a.FromFile = ""
	says, under := f.says(a.Driver), map[string]any{}
	for name, value := range says {
		under[name] = nil
		cell, there := all[name]
		if !there {
			continue
		}
		before, err := json.Marshal(cell)
		if err != nil {
			return nil, err
		}
		under[name] = json.RawMessage(before)
		now, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(now, cell); err != nil {
			return nil, err
		}
	}
	if len(under) > 0 {
		raw, err := json.Marshal(under)
		if err != nil {
			return nil, err
		}
		a.FromFile = core.Covered(raw)
	}
	return vols, nil
}

// WithEnv adds the variables of the file. One from the panel wins: there it can be a secret.
func (f File) WithEnv(env []core.EnvVar) []core.EnvVar {
	env = slices.Clone(env)
	for _, key := range slices.Sorted(maps.Keys(f.Env)) {
		if !slices.ContainsFunc(env, func(v core.EnvVar) bool { return v.Key == key }) {
			env = append(env, core.EnvVar{Key: key, Value: string(f.Env[key])})
		}
	}
	return env
}

// Write returns the file that says what an app is set to now. Secrets have no place in it: hidden names the variables
// that stay in the panel, like those that come from a shared one.
func Write(a core.App, env []core.EnvVar, vols []core.Volume) (text string, hidden []string, err error) {
	f := File{Build: some(a.BuildCmd), Before: some(a.BeforeCmd), Start: some(a.RunCmd), Port: some(a.Port), Health: some(a.HealthPath)}
	if a.Watch != "" {
		f.Watch = a.Watch.List()
	}
	if a.BuildMethod == core.BuildDockerfile {
		f.Dockerfile = some(a.Dockerfile)
	}
	if !a.Web {
		f.Web = new(bool)
	}
	hidden = []string{}
	for _, v := range env {
		if v.Secret || v.Shared != "" {
			hidden = append(hidden, v.Key)
			continue
		}
		if f.Env == nil {
			f.Env = map[string]Value{}
		}
		f.Env[v.Key] = Value(v.Value)
	}
	for _, v := range vols {
		if f.Volumes == nil {
			f.Volumes = map[string]string{}
		}
		f.Volumes[v.Name] = v.Path
	}
	raw, err := yaml.Marshal(f)
	return string(raw), hidden, err
}

func some[T comparable](v T) *T {
	var none T
	if v == none {
		return nil
	}
	return &v
}
