package compose

import (
	"bytes"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
)

const maxRepeated = 100_000

// Grows tells whether the aliases of a YAML file repeat so much that reading it would fill the memory: a dozen lines of
// them can stand for gigabytes.
func Grows(text []byte) bool {
	if !bytes.Contains(text, []byte("*")) {
		return false
	}
	f, err := parser.ParseBytes(text, 0)
	if err != nil {
		return false // reading it fails too, with a reason
	}
	c := &counter{sizes: map[string]int{}}
	for _, d := range f.Docs {
		if d.Body != nil {
			ast.Walk(c, d.Body)
		}
	}
	return c.repeated > maxRepeated
}

// counter adds up how many values the aliases stand for. sizes holds that for each anchor.
type counter struct {
	sizes         map[string]int
	all, repeated int
}

func (c *counter) Visit(n ast.Node) ast.Visitor {
	c.all++
	switch n := n.(type) {
	case *ast.AnchorNode:
		before := c.all
		ast.Walk(c, n.Value)
		c.sizes[n.Name.String()] = c.all - before
		return nil
	case *ast.AliasNode:
		size := c.sizes[n.Value.String()]
		c.all, c.repeated = min(c.all+size, 1<<30), min(c.repeated+size, 1<<30)
		return nil
	}
	return c
}
