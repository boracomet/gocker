package lang_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lang"
)

// go test ./internal/lang -run Languages -args -missing /tmp/missing
// writes what each language file still lacks: the English sentence, where it stands, and the Turkish one as a second opinion.
var missing = flag.String("missing", "", "a folder for the sentences that are not translated yet")

// source is one sentence of the program.
type source struct {
	turkish []string // more than one when the same English sentence stands in several places
	where   string
}

type sources map[string]*source

func (s sources) add(key, turkish, where string) {
	if strings.Trim(regexp.MustCompile(`\{\d}`).ReplaceAllString(key, ""), " \n·:,.()/-–") == "" {
		return // only values
	}
	one := s[key]
	if one == nil {
		one = &source{where: where}
		s[key] = one
	}
	if !slices.Contains(one.turkish, turkish) {
		one.turkish = append(one.turkish, turkish)
	}
}

// Every sentence has a translation in every file, with the same values in it, and no file has leftovers.
func TestLanguages(t *testing.T) {
	all := sources{}
	goSources(t, all)
	pageSources(t, all)
	if len(all) < 1500 {
		t.Fatalf("only %d sentences found: the search is broken", len(all))
	}
	for _, l := range lang.All {
		if l.Code == "en" || l.Code == "tr" {
			continue
		}
		var book map[string]string
		if err := json.Unmarshal(lang.Raw(l.Code), &book); err != nil {
			t.Errorf("%s.json: %v", l.Code, err)
			continue
		}
		lacks := map[string]string{}
		for _, key := range slices.Sorted(maps.Keys(all)) {
			if book[key] == "" {
				lacks[key] = all[key].where + "\t" + strings.Join(all[key].turkish, " | ")
				if len(lacks) <= 5 && *missing == "" {
					t.Errorf("%s.json has no translation for %q (%s)", l.Code, key, all[key].where)
				}
			} else if problem := compare(key, book[key]); problem != "" {
				t.Errorf("%s.json: %s\n  %q\n  %q", l.Code, problem, key, book[key])
			}
		}
		if len(lacks) > 5 && *missing == "" {
			t.Errorf("%s.json lacks %d sentences", l.Code, len(lacks))
		}
		if *missing != "" {
			write(t, filepath.Join(*missing, l.Code+".json"), lacks)
		}
		for _, key := range slices.Sorted(maps.Keys(book)) {
			if all[key] == nil {
				t.Errorf("%s.json: nothing uses %q any more", l.Code, key)
			}
		}
	}
}

func write(t *testing.T, path string, v any) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	e := json.NewEncoder(f)
	e.SetEscapeHTML(false)
	e.SetIndent("", " ")
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
}

var (
	values = regexp.MustCompile(`\{\d}`)
	verbs  = regexp.MustCompile(`%[sdvq]`)
	fixed  = regexp.MustCompile(`https?://[^\s"'<>)]+|\bGOCKER_[A-Z_]+|\bgocker [a-z][a-z-]+|--[a-z][a-z-]+`) // what a computer reads
)

func compare(english, other string) string {
	set := func(s string, r *regexp.Regexp) []string {
		return slices.Compact(slices.Sorted(slices.Values(r.FindAllString(s, -1))))
	}
	trimmed := func(s string) (string, string) {
		return s[:len(s)-len(strings.TrimLeft(s, " \n"))], s[len(strings.TrimRight(s, " \n")):]
	}
	if !slices.Equal(set(english, values), set(other, values)) {
		return "the values differ"
	}
	if !slices.Equal(verbs.FindAllString(english, -1), verbs.FindAllString(other, -1)) {
		return "the values differ"
	}
	for _, word := range set(english, fixed) {
		if word = strings.TrimRight(word, ".,:;"); !strings.Contains(other, word) && !strings.HasPrefix(word, "gocker ") {
			return "it must contain " + word
		}
	}
	a, b := trimmed(english)
	if c, d := trimmed(other); a != c || b != d {
		return "the spaces around it differ"
	}
	if strings.Count(english, "\n") != strings.Count(other, "\n") {
		return "the number of lines differs"
	}
	return ""
}

// The list for the page and the one for the program are the same.
func TestPageLanguages(t *testing.T) {
	b, err := os.ReadFile("../../web/static/assets/js/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, l := range lang.All {
		want = append(want, fmt.Sprintf("['%s', '%s']", l.Code, l.Name))
	}
	if !strings.Contains(string(b), "LANGS = ["+strings.Join(want, ", ")+"];") {
		t.Error("LANGS in i18n.js is not the list in lang.go")
	}
}

func TestMatch(t *testing.T) {
	for in, want := range map[string]string{"de": "de", "DE-at": "de", "pt-BR": "pt", "zh_CN.UTF-8": "zh", "zh-Hans": "zh", "": "", "C": "", "nl": "", "../x": ""} {
		if got := lang.Match(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	for _, code := range []string{"", "en", "tr", "DE", "../lang", "xx"} {
		if lang.Raw(code) != nil {
			t.Errorf("%q has a file", code)
		}
	}
}

// writer is a function that takes a sentence in English and Turkish.
type writer struct {
	at     int // the place of the English one
	format bool
}

// goSources finds the sentences in the Go code: arguments called "en, tr" or, with values, "enFormat, trFormat".
func goSources(t *testing.T, all sources) {
	t.Helper()
	files := token.NewFileSet()
	packages := map[string][]*ast.File{}
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && d.Name() != ".." && strings.HasPrefix(d.Name(), ".") && path != "../..":
			return fs.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(files, path, nil, 0)
		packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], f)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for dir, group := range packages {
		writers := map[string]writer{"T": {}, "Tf": {format: true}}
		consts := constants(group)
		inside := map[ast.Node]bool{} // calls that pass their own arguments on
		note := func(name string, f *ast.FuncType, body *ast.BlockStmt) {
			at := 0
			for _, p := range f.Params.List {
				for i, n := range p.Names {
					if (n.Name == "en" || n.Name == "enFormat") && i+1 < len(p.Names) {
						writers[name] = writer{at, n.Name == "enFormat"}
						if body != nil {
							ast.Inspect(body, func(n ast.Node) bool { inside[n] = true; return true })
						}
					}
					at++
				}
				if len(p.Names) == 0 {
					at++
				}
			}
		}
		for _, f := range group {
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncDecl:
					note(x.Name.Name, x.Type, x.Body)
				case *ast.AssignStmt:
					for i, r := range x.Rhs {
						if fn, ok := r.(*ast.FuncLit); ok && i < len(x.Lhs) {
							if id, ok := x.Lhs[i].(*ast.Ident); ok {
								note(id.Name, fn.Type, fn.Body)
							}
						}
					}
				}
				return true
			})
		}
		for _, f := range group {
			ast.Inspect(f, func(n ast.Node) bool {
				where := func() string {
					p := files.Position(n.Pos())
					return strings.TrimPrefix(p.Filename, "../../") + ":" + strconv.Itoa(p.Line)
				}
				if lit, ok := n.(*ast.CompositeLit); ok && !strings.HasSuffix(dir, "internal/core") && len(lit.Elts) > 0 {
					if s, ok := lit.Type.(*ast.SelectorExpr); ok && s.Sel.Name == "Text" {
						t.Errorf("%s: use core.T, so that the sentence can be translated", where())
					}
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				w, ok := writers[name]
				if !ok || len(call.Args) < w.at+2 {
					return true
				}
				if inside[n] {
					return true
				}
				en, ok1 := constant(call.Args[w.at], consts)
				tr, ok2 := constant(call.Args[w.at+1], consts)
				switch {
				case ok1 && ok2 && w.format:
					key, _ := core.Template(en)
					turkish, _ := core.Template(tr)
					all.add(key, turkish, where())
				case ok1 && ok2:
					all.add(en, tr, where())
				default:
					t.Errorf("%s: both sentences must stand here as they are", where())
				}
				return true
			})
		}
	}
}

// constants are the named sentences of a package.
func constants(group []*ast.File) map[string]string {
	out := map[string]string{}
	for _, f := range group {
		ast.Inspect(f, func(n ast.Node) bool {
			if d, ok := n.(*ast.GenDecl); ok && d.Tok == token.CONST {
				for _, s := range d.Specs {
					v := s.(*ast.ValueSpec)
					for i := range v.Values {
						if text, ok := constant(v.Values[i], nil); ok {
							out[v.Names[i].Name] = text
						}
					}
				}
			}
			return true
		})
	}
	return out
}

func constant(e ast.Expr, consts map[string]string) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(x.Value)
		return s, err == nil && x.Kind == token.STRING
	case *ast.Ident:
		s, ok := consts[x.Name]
		return s, ok
	case *ast.ParenExpr:
		return constant(x.X, consts)
	case *ast.BinaryExpr:
		a, ok1 := constant(x.X, consts)
		b, ok2 := constant(x.Y, consts)
		return a + b, ok1 && ok2 && x.Op == token.ADD
	}
	return "", false
}

// pageSources finds t('English', 'Turkish', …) in the scripts of the panel. The English part may choose between
// sentences: n === 1 ? '1 app' : '{0} apps'.
func pageSources(t *testing.T, all sources) {
	t.Helper()
	start := regexp.MustCompile(`(^|[^\w.$])(t|say)\(`)
	err := filepath.WalkDir("../../web/static/assets/js", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".js") {
			return err
		}
		b, err := os.ReadFile(path)
		text := string(b)
		for _, m := range start.FindAllStringIndex(text, -1) {
			where := strings.TrimPrefix(path, "../../") + ":" + strconv.Itoa(1+strings.Count(text[:m[1]], "\n"))
			if line := text[strings.LastIndex(text[:m[0]+1], "\n")+1:]; strings.HasPrefix(line, "//") || strings.HasPrefix(line, "export const") && strings.Contains(line[:min(80, len(line))], "(en, tr") {
				continue
			}
			args := arguments(text[m[1]:])
			if len(args) < 2 {
				t.Errorf("%s: a sentence without Turkish", where)
				continue
			}
			en, ok1 := branches(args[0])
			tr, ok2 := branches(args[1])
			if !ok1 || !ok2 {
				t.Errorf("%s: both sentences must stand here as they are: %s", where, args[0])
				continue
			}
			for _, s := range en {
				all.add(s, strings.Join(tr, " / "), where)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// arguments splits what follows an opening bracket at its commas.
func arguments(s string) (out []string) {
	depth, from := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"', '`':
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return append(out, strings.TrimSpace(s[from:i]))
			}
			depth--
		case ',':
			if depth == 0 {
				out, from = append(out, strings.TrimSpace(s[from:i])), i+1
			}
		}
	}
	return out
}

var quoted = regexp.MustCompile(`^(?:'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)")$`)

// branches returns the sentence, or the sentences of "condition ? 'one' : 'more'".
func branches(s string) ([]string, bool) {
	if m := quoted.FindStringSubmatch(s); m != nil {
		return []string{strings.NewReplacer(`\'`, `'`, `\"`, `"`, `\n`, "\n", `\\`, `\`).Replace(m[1] + m[2])}, true
	}
	choice := regexp.MustCompile(`^[^'"` + "`" + `]+ \? (('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")) : (.+)$`).FindStringSubmatch(s)
	if choice == nil {
		return nil, false
	}
	a, ok1 := branches(choice[1])
	b, ok2 := branches(choice[3])
	return append(a, b...), ok1 && ok2
}
