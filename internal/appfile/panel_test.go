package appfile

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func ptr[T any](v T) *T { return &v }

func TestPanelFileComesBackAsItWas(t *testing.T) {
	in := Panel{
		Projects: map[string]Project{"Shop": {Vars: Vars{Env: map[string]Value{"REGION": "eu"}}, Environments: map[string]Vars{"Live": {Secrets: []string{"STRIPE"}}, "Test": {}}}},
		Apps: map[string]PanelApp{
			"shop": {
				Name: ptr("Dükkân: 1"), Project: ptr("Shop"), Environment: ptr("Live"), Repo: ptr("acme/shop"), Port: ptr(3000), Web: ptr(true), CPU: ptr(0.5), Memory: ptr(0), Copies: ptr(2),
				Domains: []Domain{{Host: "shop.example.com"}, {Host: "old.example.com", HTTPS: ptr(false)}}, Compose: &Compose{},
				Tasks: []Task{{Name: "night", Schedule: "0 3 * * *", Command: "echo a\necho b"}}, Volumes: map[string]string{"data": "/data"},
				Access: &Access{Password: ptr(true), From: []string{"10.0.0.0/8"}},
				Vars:   Vars{Env: map[string]Value{"VERSION": "1.10", "ON": "true", "TEXT": "a\nb\t c", "ESC": "\x1b[2J\u009b\u202e\x7f\a\v👩\u200d🚀", "EMPTY": ""}, Secrets: []string{"KEY"}, BuildSecrets: []string{"NPM"}, Shared: map[string]string{"S": "SMTP"}},
			},
			"db": {Template: ptr("postgres"), Domains: []Domain{}, Tasks: []Task{}, Vars: Vars{Env: map[string]Value{}, Secrets: []string{}}},
		},
		Checks: []Check{{Name: "Shop", URL: "https://shop.example.com"}},
	}
	text, err := in.Text()
	if err != nil {
		t.Fatal(err)
	}
	out, err := ParsePanel(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("wrote\n%s\nread %+v\nwant %+v", text, out, in)
	}
	for _, want := range []string{"domains: []", "- shop.example.com\n", "secrets: []"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing in\n%s", want, text)
		}
	}
	if strings.ContainsRune(text, 0x1b) {
		t.Error("a control character reaches the terminal")
	}
}

func TestPanelFileMistakes(t *testing.T) {
	for text, want := range map[string]string{
		"build: npm ci":                "Line 1: there is no setting called build",
		"apps:\n  shop:\n    ports: 3": "Line 3: there is no setting called ports",
		"apps:\n  shop:\n    domains:\n      - host: a.example.com\n        htps: true": "htps",
		"apps:\n  shop:\n    port: many":                                                "Line 3: a number",
		"apps:\n  Shop 1: {}":                                                           "short name",
		"apps:\n  shop: {repo: a/b, image: nginx}":                                      "only one of",
		"apps:\n  shop: {environment: Live}":                                            "needs its project",
		"apps:\n  shop: {secrets: [A], env: {A: x}}":                                    "A is there twice",
		"apps:\n  shop: {secrets: [\"KEY=hunter2\"]}":                                   "never values",
		"apps:\n  shop: {tasks: [{name: x}]}":                                           "every task needs",
		"projects:\n  P:\n    environments:\n      Live: {secrets: [1x]}":               "P / Live",
		"checks: [{name: x}]":                                                           "Every check",
	} {
		_, err := ParsePanel(text)
		var known *core.Error
		if !errors.As(err, &known) || !strings.Contains(known.Message.EN, want) || known.Message.TR == "" || strings.Contains(known.Message.EN, "hunter2") {
			t.Errorf("%q: %v", text, err)
		}
	}
	for _, text := range []string{"", "# nothing", "apps:\n  shop:\n", "projects:\n  P:\n    environments:\n      Live:\n"} {
		if _, err := ParsePanel(text); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}
