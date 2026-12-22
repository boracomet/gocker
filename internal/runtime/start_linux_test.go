package runtime

import (
	"os"
	"strings"
	"testing"
)

func TestSystemStart(t *testing.T) {
	a, err := systemStart(os.Getpid())
	b, _ := systemStart(os.Getpid())
	boot, ticks, _ := strings.Cut(a, "/")
	if err != nil || a != b || len(boot) != 36 || ticks == "" || ticks == "0" {
		t.Errorf("%q %q %v", a, b, err)
	}
	if first, err := systemStart(1); err == nil && first == a && os.Getpid() != 1 {
		t.Error("two programs cannot be told apart")
	}
}
