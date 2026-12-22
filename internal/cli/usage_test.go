package cli

import (
	"slices"
	"strings"
	"testing"
)

func TestOtherWordsAreNotOurs(t *testing.T) {
	home(t)
	for _, args := range [][]string{nil, {"serve"}, {"service", "stop"}, {"setup-token"}, {"backup", "x"}, {"version"}, {"help"}, {"--help"}, {"nonsense"}} {
		if r := gocker(t, args...); r.handled || r.code != 0 || r.out+r.err != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

func TestWrongUsage(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	for _, args := range []string{
		"deploy", "deploy blog shop", "deploy blog --commit", "deploy blog --no-wait=yes", "deploy blog --hunter2", "logs blog -n 0", "logs blog -n hunter2", "logs blog -n 5001",
		"rollback blog hunter2", "rollback blog -1", "env", "env blog hunter2", "env blog set", "env blog unset", "env blog set hun-ter2", "env blog set A=1 A=hunter2", "env blog unset A=hunter2",
		"env blog set A B", "env blog --secret", "env blog set A=hunter2 --json", "env blog unset A --secret", "scan . --app blog", "scan --app blog --online", "scan a b", "status now", "login a b",
		"login " + testToken, "login --token " + testToken, "login --token=" + testToken,
	} {
		r := gocker(t, strings.Fields(args)...)
		r.want(t, 2, "Usage: gocker "+strings.Fields(args)[0])
		if r.out != "" {
			t.Errorf("%s: wrote to standard output: %s", args, r.out)
		}
		if args != "deploy blog --hunter2" && strings.Contains(r.err, "hunter2") {
			t.Errorf("%s: repeated what may be a password: %s", args, r.err)
		}
	}
	if len(f.requests()) != 0 {
		t.Errorf("wrong commands reached the panel: %v", f.requests())
	}
}

func TestHelp(t *testing.T) {
	home(t)
	for _, lang := range []string{"en_US.UTF-8", "tr_TR.UTF-8"} {
		t.Setenv("LANG", lang)
		all := Commands()
		for _, c := range commands() {
			r := gocker(t, c.name, "--help")
			r.want(t, 0, "gocker "+c.name, c.example)
			if r.err != "" || !strings.Contains(all, "gocker "+c.name) {
				t.Errorf("%s: incomplete help", c.name)
			}
			if c.about.TR == "" || c.usage.TR == "" {
				t.Errorf("%s: no Turkish help", c.name)
			}
			words := strings.Fields(c.example)
			if _, err := parse(c, words[2:]); words[1] != c.name || err != nil {
				t.Errorf("%s: the example does not work: %v", c.name, err)
			}
			for _, o := range c.options {
				if !strings.Contains(r.out, dashed(o.name)) || !strings.Contains(c.usage.TR, dashed(o.name)) {
					t.Errorf("%s: %s is not explained", c.name, dashed(o.name))
				}
			}
		}
	}
	gocker(t, "logout", "-h").want(t, 0, "Kayıtlı anahtarı siler.")
}

func TestOptionsAnywhere(t *testing.T) {
	c := commands()[slices.IndexFunc(commands(), func(c command) bool { return c.name == "deploy" })]
	for _, args := range []string{"blog --commit abc --no-wait", "--commit=abc --no-wait blog", "--no-wait --commit abc -- blog"} {
		in, err := parse(c, strings.Fields(args))
		if err != nil || len(in.words) != 1 || in.words[0] != "blog" || in.options["commit"] != "abc" || !in.has("no-wait") {
			t.Errorf("%s: %+v, %v", args, in, err)
		}
	}
}

func TestLanguage(t *testing.T) {
	home(t)
	for _, c := range []struct{ all, messages, lang, want string }{
		{"", "", "tr_TR.UTF-8", "tr"}, {"", "tr", "en_US", "tr"}, {"en_US.UTF-8", "tr_TR", "tr_TR", "en"}, {"C", "", "tr_TR", "en"}, {"", "", "TR", "tr"}, {"", "", "de_DE", "en"},
	} {
		t.Setenv("LC_ALL", c.all)
		t.Setenv("LC_MESSAGES", c.messages)
		t.Setenv("LANG", c.lang)
		if got := Locale(); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
