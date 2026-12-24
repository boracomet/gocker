package prom

import "testing"

func TestPage(t *testing.T) {
	var p Page
	p.Gauge("a_bytes", "Memory.", 1.5e9, "app", "blog")
	p.Counter("b_total", "Visits.", 12)
	p.Gauge("a_bytes", "Memory.", 0, "app", "sh\"op\\\n", "server", "")
	p.Histogram("c_seconds", "Time.", []float64{0.005, 1}, []int64{2, 0, 3}, 7.25, "app", "blog")
	want := `# HELP a_bytes Memory.
# TYPE a_bytes gauge
a_bytes{app="blog"} 1.5e+09
a_bytes{app="sh\"op\\\n",server=""} 0
# HELP b_total Visits.
# TYPE b_total counter
b_total 12
# HELP c_seconds Time.
# TYPE c_seconds histogram
c_seconds_bucket{app="blog",le="0.005"} 2
c_seconds_bucket{app="blog",le="1"} 2
c_seconds_bucket{app="blog",le="+Inf"} 5
c_seconds_sum{app="blog"} 7.25
c_seconds_count{app="blog"} 5
`
	if got := p.String(); got != want {
		t.Errorf("got\n%s", got)
	}
}
