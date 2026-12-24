// Package prom writes numbers in the text format that Prometheus, Grafana, Datadog and most other monitoring programs read.
// https://prometheus.io/docs/instrumenting/exposition_formats/
package prom

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Source adds the numbers that p may see.
type Source func(ctx context.Context, p *core.Principal, out *Page) error

// Page collects numbers. The format wants all lines of one name together, whoever wrote them.
type Page struct {
	order []string
	by    map[string]*family
}

type family struct {
	kind, help string
	lines      strings.Builder
}

func (p *Page) family(name, kind, help string) *family {
	f := p.by[name]
	if f == nil {
		f = &family{kind: kind, help: help}
		if p.by == nil {
			p.by = map[string]*family{}
		}
		p.by[name] = f
		p.order = append(p.order, name)
	}
	return f
}

// Gauge adds a number that goes up and down. labels are names and values in turn.
func (p *Page) Gauge(name, help string, v float64, labels ...string) {
	p.family(name, "gauge", help).add(name, v, labels)
}

// Counter adds a number that only grows until Gocker starts again. Its name ends in _total.
func (p *Page) Counter(name, help string, v int64, labels ...string) {
	p.family(name, "counter", help).add(name, float64(v), labels)
}

// Histogram adds how many values were at most as large as each of the bounds, from counts per class.
// counts has one more entry than bounds: the values above all of them.
func (p *Page) Histogram(name, help string, bounds []float64, counts []int64, sum float64, labels ...string) {
	f := p.family(name, "histogram", help)
	var n int64
	for i, c := range counts {
		n += c
		le := math.Inf(1)
		if i < len(bounds) {
			le = bounds[i]
		}
		f.add(name+"_bucket", float64(n), append(labels[:len(labels):len(labels)], "le", number(le)))
	}
	f.add(name+"_sum", sum, labels)
	f.add(name+"_count", float64(n), labels)
}

var escape = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)

func (f *family) add(name string, v float64, labels []string) {
	f.lines.WriteString(name)
	for i := 0; i+1 < len(labels); i += 2 {
		f.lines.WriteString(map[bool]string{true: "{", false: ","}[i == 0])
		f.lines.WriteString(labels[i] + `="` + escape.Replace(strings.ToValidUTF8(labels[i+1], "?")) + `"`)
	}
	if len(labels) > 1 {
		f.lines.WriteByte('}')
	}
	f.lines.WriteString(" " + number(v) + "\n")
}

func number(v float64) string {
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func (p *Page) String() string {
	var b strings.Builder
	for _, name := range p.order {
		f := p.by[name]
		b.WriteString("# HELP " + name + " " + f.help + "\n# TYPE " + name + " " + f.kind + "\n" + f.lines.String())
	}
	return b.String()
}

// Answer sends the page.
func (p *Page) Answer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(p.String()))
}
