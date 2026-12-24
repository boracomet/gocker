package lazyre

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFirstUse(t *testing.T) {
	r := &Regexp{source: `^(a+)-(\d)$`}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if m := r.FindStringSubmatch("aa-7"); len(m) != 3 || m[1] != "aa" || m[2] != "7" || r.MatchString("b") {
				t.Error(m)
			}
		})
	}
	wg.Wait()
	defer func() {
		if recover() == nil {
			t.Error("a wrong expression was not noticed")
		}
	}()
	New("(")
}

// A panel at rest should not hold what it does not need, so no package variable compiles an expression at the start.
func TestNobodyCompilesAtTheStart(t *testing.T) {
	seen := 0
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			seen++
			for _, d := range file.Decls {
				vars, ok := d.(*ast.GenDecl)
				if !ok || vars.Tok != token.VAR {
					continue
				}
				ast.Inspect(vars, func(n ast.Node) bool {
					if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "MustCompile" {
						t.Errorf("%s: use lazyre.New", set.Position(s.Pos()))
					}
					_, inside := n.(*ast.FuncLit)
					return !inside
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 100 {
		t.Errorf("only %d files were read", seen)
	}
}
