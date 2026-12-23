package build

import (
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestSecretsOfTheBuild(t *testing.T) {
	p := Plan{Label: "Node.js", build: "npm run build", run: "node .", recipe: recipe{
		base: "node", image: "node", prepare: []string{"npm install -g pnpm"}, manifests: []string{"package.json"}, install: []string{"npm ci"}, finish: []string{"npm prune"}}}
	plain, err := p.Dockerfile(core.App{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain, "secret") {
		t.Errorf("without secrets:\n%s", plain)
	}
	text, err := p.WithSecrets("0af1", "NPM_TOKEN", "DB_URL", "NPM_TOKEN", "bad name\nUSER root", "A-B").Dockerfile(core.App{})
	if err != nil {
		t.Fatal(err)
	}
	const mounts = "--mount=type=secret,id=DB_URL,mode=0444 --mount=type=secret,id=NPM_TOKEN,mode=0444 "
	const start = `: 0af1; export DB_URL="$(cat /run/secrets/DB_URL)" NPM_TOKEN="$(cat /run/secrets/NPM_TOKEN)"; `
	lines := strings.Split(text, "\n")
	for _, want := range []string{
		"RUN npm install -g pnpm", // system packages do not need them
		"RUN " + mounts + start + "npm ci",
		"RUN " + mounts + shellForm(start+"npm run build"),
		"RUN " + mounts + start + "npm prune",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no line %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "USER root") || strings.Contains(text, "A-B") {
		t.Errorf("a name that is not one got in:\n%s", text)
	}
	if other, _ := p.WithSecrets("0af2", "NPM_TOKEN", "DB_URL").Dockerfile(core.App{}); other == text {
		t.Error("new secrets do not start the steps again")
	}
	if odd, _ := p.WithSecrets("x; rm -rf /", "DB_URL").Dockerfile(core.App{}); strings.Contains(odd, "rm -rf") {
		t.Errorf("the mark is not checked:\n%s", odd)
	}
	if !IsOurs(text) || IsOurs("FROM a") {
		t.Error("IsOurs")
	}
	for _, name := range []string{"DB_URL", "NPM_TOKEN"} {
		if !UsesSecret(text, name) {
			t.Errorf("%s is not found in our own Dockerfile", name)
		}
	}
}

func TestUsesSecret(t *testing.T) {
	for text, want := range map[string]bool{
		"FROM a\nRUN --mount=type=secret,id=KEY x":               true,
		"FROM a\nRUN --mount=id=KEY,type=secret,required=true x": true,
		`RUN --mount=type=secret,id="KEY" x`:                     true,
		"RUN --mount=type=secret,id=KEY2 x":                      false,
		"RUN --mount=type=cache,id=KEY x":                        false,
		"ARG KEY":                                                false,
	} {
		if UsesSecret(text, "KEY") != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
