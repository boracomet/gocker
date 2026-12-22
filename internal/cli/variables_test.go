package cli

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func stdin(text string) func(*session) {
	return func(s *session) { s.Stdin = strings.NewReader(text) }
}

func typing(answers ...string) func(*session) {
	return func(s *session) {
		s.keyboard = true
		s.readHidden = func() (string, error) {
			a := answers[0]
			answers = answers[1:]
			return a, nil
		}
	}
}

func TestVariables(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/env", `{"items":[{"key":"MODE","value":"prod","secret":false},{"key":"CERT","value":"a\nb","secret":false},{"key":"DB_PASSWORD","value":"","secret":true}]}`)
	f.json("PUT /apps/app_blog/env", `{"needsDeploy":true}`)

	gocker(t, "env", "blog").want(t, 0, "MODE", "prod", `a\nb`, "DB_PASSWORD", "(secret, not shown)")
	gocker(t, "env", "blog", "--json").want(t, 0, `"key": "MODE"`)

	keep := []any{map[string]any{"key": "MODE", "value": nil, "secret": false}, map[string]any{"key": "CERT", "value": nil, "secret": false}, map[string]any{"key": "DB_PASSWORD", "value": nil, "secret": true}}
	with := func(at int, v any) []any {
		out := append([]any{}, keep...)
		if at == len(out) {
			return append(out, v)
		}
		out[at] = v
		return out
	}
	for name, c := range map[string]struct {
		change func(*session)
		args   string
		want   []any
	}{
		"new":                {nil, "set NEW=a=b", with(3, map[string]any{"key": "NEW", "value": "a=b", "secret": false})},
		"empty value":        {nil, "set NEW=", with(3, map[string]any{"key": "NEW", "value": "", "secret": false})},
		"changed":            {nil, "set MODE=test", with(0, map[string]any{"key": "MODE", "value": "test", "secret": false})},
		"now secret":         {nil, "set MODE=test --secret", with(0, map[string]any{"key": "MODE", "value": "test", "secret": true})},
		"a secret stays one": {stdin("s3cret-value\n"), "set DB_PASSWORD", with(2, map[string]any{"key": "DB_PASSWORD", "value": "s3cret-value", "secret": true})},
		"typed":              {typing("s3cret-value"), "set NEW --secret", with(3, map[string]any{"key": "NEW", "value": "s3cret-value", "secret": true})},
		"several lines":      {stdin("-----BEGIN\nx\n"), "set CERT", with(1, map[string]any{"key": "CERT", "value": "-----BEGIN\nx", "secret": false})},
		"removed":            {nil, "unset MODE CERT", keep[2:]},
	} {
		r := runWith(t, c.change, append([]string{"env", "blog"}, strings.Fields(c.args)...)...)
		r.want(t, 0, "Saved.", "gocker deploy blog")
		if strings.Contains(r.out+r.err, "s3cret") {
			t.Errorf("%s: a secret was printed", name)
		}
		var sent struct{ Items []any }
		if err := json.Unmarshal([]byte(f.body("PUT /apps/app_blog/env")), &sent); err != nil || !reflect.DeepEqual(sent.Items, c.want) {
			t.Errorf("%s: sent %s", name, f.body("PUT /apps/app_blog/env"))
		}
	}

	// The question waits for as long as somebody needs. What a colleague saves meanwhile must stay.
	list := `{"items":[{"key":"MODE","value":"prod","secret":false}`
	f.json("GET /apps/app_blog/env", list+`]}`)
	runWith(t, func(s *session) {
		s.keyboard = true
		s.readHidden = func() (string, error) {
			f.json("GET /apps/app_blog/env", list+`,{"key":"STRIPE_KEY","value":"","secret":true}]}`)
			return "x", nil
		}
	}, "env", "blog", "set", "NEW", "--secret").want(t, 0, "Saved.")
	if sent := f.body("PUT /apps/app_blog/env"); !strings.Contains(sent, `{"key":"STRIPE_KEY","value":null,"secret":true}`) {
		t.Errorf("a variable of somebody else was deleted: %s", sent)
	}

	before := len(f.requests())
	// Nothing is no value: an empty pipe or a stray Enter would wipe a secret that nobody can read again.
	for _, nothing := range []func(*session){stdin(""), stdin("\n"), typing("")} {
		runWith(t, nothing, "env", "blog", "set", "STRIPE_KEY", "--secret").want(t, 1, "Nothing was entered", "gocker env blog set STRIPE_KEY=")
	}
	runWith(t, func(s *session) {
		s.keyboard = true
		s.readHidden = func() (string, error) { return "", errSeveralLines }
	}, "env", "blog", "set", "CERT", "--secret").want(t, 1, "several lines", "Nothing was changed", "gocker env blog set CERT --secret < FILE")
	gocker(t, "env", "blog", "unset", "MODE", "TYPO").want(t, 1, "no variable called TYPO", "Nothing was changed")
	runWith(t, stdin(strings.Repeat("x", maxValue+1)), "env", "blog", "set", "NEW").want(t, 1, "too long")
	for _, r := range f.requests()[before:] {
		if strings.HasPrefix(r, "PUT") {
			t.Error("something was saved after an error")
		}
	}
	f.json("PUT /apps/app_blog/env", `{"needsDeploy":false}`)
	gocker(t, "env", "blog", "set", "MODE=prod").want(t, 0, "Nothing changed")
	f.json("GET /apps/app_shop/env", `{"items":[]}`)
	gocker(t, "env", "shop").want(t, 0, "has no variables")
}

func TestValuesAreShownAsTheyAre(t *testing.T) {
	for in, want := range map[string]string{
		"plain": "plain", "two  spaces": "two  spaces", " start": `" start"`, "end ": `"end "`, "a\tb": `"a\tb"`, "a\nb": `a\nb`, "a\n": `"a\n"`, "": "", "\x1b[2Jx\u202e": "x",
	} {
		if got := shownValue(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/env", `{"items":[{"key":"A","value":" two  spaces ","secret":false}]}`)
	gocker(t, "env", "blog").want(t, 0, `A     " two  spaces "`)
}
