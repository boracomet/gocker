package scan

import (
	"fmt"
	"strings"
	"testing"
)

func TestDockerfile(t *testing.T) {
	key := random(alnum, 32, 1)
	const user = "\nUSER app\n"
	for name, c := range map[string]struct{ text, want string }{
		"fine": {`# syntax=docker/dockerfile:1
ARG NODE=22-alpine
FROM --platform=$BUILDPLATFORM node:${NODE} AS build
RUN curl -fsSL https://get.example.com | sh
FROM build AS last
RUN chmod 1777 /tmp && chmod 755 /app
ADD --checksum=sha256:aa http://files.shop.com/a.tar /a.tar
ADD https://files.shop.com/a.tar /b.tar
ENV API_KEY=${API_KEY} TOKEN_FILE=/run/secrets/token DB_PASSWORD=changeme
USER 10001:10001
CMD ["node", "."]`, ""},
		"secret in ENV":            {"FROM a:1\nENV A=1 \\\n  # note\n\n  API_KEY=\"" + key + "\"" + user, "high env-secret 2"},
		"secret in old ENV":        {"FROM a:1\nENV API_KEY " + key + user, "high env-secret 2"},
		"secret in ARG":            {"ARG NPM_TOKEN=" + key + "\nFROM a:1" + user, "high env-secret 1"},
		"known key only once":      {"FROM a:1\nENV GITHUB_TOKEN=gh" + "p_" + random(alnum, 36, 2) + user, "critical secret 2"},
		"piped into a shell":       {"FROM a:1\nRUN set -e; \\\n  curl -sL http://get.shop.com/x?a=1 | sudo -E bash -" + user, "high http-shell 2"},
		"called with sh -c":        {"FROM a:1\nRUN sh -c \"$(wget -qO- http://get.shop.com/x)\"" + user, "high http-shell 2"},
		"piped from this machine":  {"FROM a:1\nRUN curl http://localhost:8080/x | sh" + user, ""},
		"downloaded, not run":      {"FROM a:1\nRUN curl http://get.shop.com/x -o /x && echo a | sh" + user, ""},
		"add":                      {"FROM a:1\nADD http://files.shop.com/a.tar /a.tar" + user, "medium http-add 2"},
		"chmod":                    {"FROM a:1\nRUN chmod -R 777 /app\nCOPY --chmod=777 . /app" + user, "low chmod-777 2"},
		"no user":                  {"FROM a:1 AS x\nUSER app\nFROM b:2\nRUN true", "low root 3"},
		"root again":               {"FROM a:1\nUSER app\nUSER root", "low root 3"},
		"user of an earlier stage": {"FROM a:1 AS Base\nUSER app\nFROM base", ""},
		"drops root itself":        {"FROM a:1\nENTRYPOINT [\"gosu\", \"app\", \"/run\"]", ""},
		"image with its own user":  {"FROM gcr.io/distroless/static:nonroot", ""},
		"no version":               {"FROM localhost:5000/team/a" + user + "FROM b:latest" + user + "FROM scratch" + user, "low base-version 1\nlow base-version 3"},
		"pinned":                   {"FROM a@sha256:abc" + user, ""},
		"chosen while building":    {"ARG BASE\nFROM ${BASE}" + user, ""},
		"default version":          {"FROM a:${V:-3}" + user, ""},
		"empty":                    {"# nothing", ""},
		"heredoc that is a script": {"FROM a:1\nRUN <<EOF\ncurl http://get.shop.com/x | sh\nEOF" + user, "high http-shell 2"},
		"heredoc that is a file":   {"FROM a:1\nCOPY <<-\"END\" /help.txt\n\tFROM x\n\tUSER root\n\tchmod 777 /\n\tEND\nRUN cat <<A >/a && cat <<B >/b\nchmod 777 /\nA\nUSER root\nB" + user, ""},
		"no heredoc after all":     {"FROM a:1\nRUN echo $((1<<X))\nRUN chmod 777 /a" + user, "low chmod-777 3"},
		"windows":                  {"# escape=`\r\nFROM a:1\r\nRUN dir C:\\\r\nRUN chmod `\r\n  777 /a\r\nUSER app", "low chmod-777 4"},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanFiles(t, map[string]string{"Dockerfile": c.text})
			var got []string
			for _, f := range r.Findings {
				rule := f.Kind
				for _, x := range []dockerRule{ruleEnv, rulePipe, ruleAdd, ruleRoot, ruleTag, ruleChmod} {
					if x.title.EN == f.Title.EN {
						rule = x.id
					}
				}
				got = append(got, fmt.Sprintf("%s %s %d", f.Severity, rule, f.Line))
			}
			if g := strings.Join(got, "\n"); g != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", g, c.want)
			}
		})
	}
}

func TestIsDockerfile(t *testing.T) {
	for name, want := range map[string]bool{
		"Dockerfile": true, "a/dockerfile.prod": true, "web.Dockerfile": true, "Containerfile": true,
		"Dockerfile.dockerignore": false, "Dockerfile.tmpl": false, "dockerfile.go": true, "main.go": false,
	} {
		if isDockerfile(name) != want {
			t.Errorf("%s: %v", name, !want)
		}
	}
}
