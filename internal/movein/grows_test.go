package movein

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// A few lines of aliases can stand for gigabytes. The compose file of another panel comes from outside.
func TestComposeFileThatGrowsWithoutEnd(t *testing.T) {
	var b strings.Builder
	b.WriteString("x0: &x0 [a, a, a, a, a, a, a, a]\n")
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&b, "x%d: &x%d [%s*x%d]\n", i, i, strings.Repeat(fmt.Sprintf("*x%d, ", i-1), 7), i-1)
	}
	b.WriteString("services:\n  web: {image: nginx, networks: [coolify], labels: *x6}\nnetworks: {coolify: {external: true}}\n")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var i Item
	i.setCompose(b.String())
	runtime.ReadMemStats(&after)
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 20 || i.Compose.Text != b.String() {
		t.Errorf("%d MB were used, and the text has %d bytes", used, len(i.Compose.Text))
	}
}
