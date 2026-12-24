package core

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
)

func TestRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	_, err = net.Dial("tcp", l.Addr().String())
	if !Refused(fmt.Errorf("mail: %w", err)) {
		t.Errorf("%v (%T) is not recognised", err, err)
	}
	if _, err = net.Dial("tcp", "127.0.0.1:nothing"); err == nil || Refused(err) || Refused(nil) {
		t.Errorf("%v counts as refused", err)
	}
}

func TestEnviron(t *testing.T) {
	t.Setenv("PSModulePath", "somewhere")
	t.Setenv("GOCKER_TEST_KEPT", "a=b")
	env := Environ()
	if !slices.Contains(env, "GOCKER_TEST_KEPT=a=b") || slices.ContainsFunc(env, func(v string) bool { return strings.HasPrefix(strings.ToLower(v), "psmodulepath=") }) {
		t.Error(env)
	}
}
