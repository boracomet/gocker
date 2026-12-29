package build

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const webPackage = `{"scripts":{"build":"vite build","start":"node server.js"},"dependencies":{"@acme/ui":"workspace:*"}}`

func TestWorkspace(t *testing.T) {
	pnpm := files{"package.json": `{"engines":{"node":"22"}}`, "pnpm-lock.yaml": "lockfileVersion: '9.0'", "pnpm-workspace.yaml": "packages:\n  - 'apps/*' # ours\n  - packages/*\n",
		"packages/ui/package.json": "{}", "apps/web/package.json": webPackage, "examples/one/package.json": webPackage}
	npm := func(list string) files {
		return files{"package.json": `{"workspaces":` + list + `}`, "package-lock.json": "{}", "apps/web/package.json": webPackage}
	}
	for _, c := range []struct {
		name  string
		files files
		app   core.App
		sub   string // "" = the app's folder is built alone
	}{
		{"pnpm", pnpm, core.App{RootDir: "apps/web"}, "apps/web"},
		{"a folder the workspace does not name", pnpm, core.App{RootDir: "examples/one"}, ""},
		{"the top", pnpm, core.App{}, ""},
		{"npm", npm(`["./apps/*"]`), core.App{RootDir: "/apps/web/"}, "apps/web"},
		{"old yarn", npm(`{"packages":["apps/**"]}`), core.App{RootDir: "apps/web"}, "apps/web"},
		{"left out", npm(`["apps/*","!apps/web"]`), core.App{RootDir: "apps/web"}, ""},
		{"no workspace", files{"package.json": "{}", "apps/web/package.json": webPackage}, core.App{RootDir: "apps/web"}, ""},
		{"another language", files{"package.json": `{"workspaces":["apps/*"]}`, "apps/web/package.json": "{}", "apps/web/go.mod": "module x", "apps/web/main.go": "package main"}, core.App{RootDir: "apps/web"}, ""},
		{"a workspace below the top", files{"js/package.json": `{"workspaces":["web"]}`, "js/web/package.json": webPackage}, core.App{RootDir: "js/web"}, "web"},
		{"its own Dockerfile", files{"package.json": `{"workspaces":["apps/*"]}`, "apps/web/package.json": webPackage, "apps/web/Dockerfile": "FROM x"}, core.App{RootDir: "apps/web"}, ""},
		{"its Dockerfile without containers", files{"package.json": `{"workspaces":["apps/*"]}`, "apps/web/package.json": webPackage, "apps/web/Dockerfile": "FROM x"},
			core.App{RootDir: "apps/web", Driver: core.DriverProcess}, "apps/web"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := project(t, c.files)
			folder, p, err := Find(t.Context(), dir, c.app)
			if err != nil {
				t.Fatal(err)
			}
			full, err := SourceDir(dir, c.app.RootDir)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.TrimSuffix(full, filepath.FromSlash("/"+c.sub)); p.dir != c.sub || (c.sub != "" && folder != want) || (c.sub == "" && folder != full) {
				t.Errorf("folder %s, app in %q", folder, p.dir)
			}
		})
	}
}

func TestWorkspaceCommands(t *testing.T) {
	dir := project(t, files{"package.json": `{"engines":{"node":"22"},"packageManager":"pnpm@10.2.0"}`, "pnpm-lock.yaml": "", "pnpm-workspace.yaml": `packages: ["apps/*", "packages/*"]`,
		"apps/web/package.json": webPackage, "apps/pages/package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`,
		"apps/next/package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"16"}}`, "apps/next/next.config.js": "output: 'standalone'"})
	find := func(sub string) Plan {
		t.Helper()
		_, p, err := Find(t.Context(), dir, core.App{RootDir: sub})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := find("apps/web")
	text, err := p.Dockerfile(core.App{})
	if err != nil {
		t.Fatal(err)
	}
	// Installed at the top with its lock file, built and started in the app's folder.
	var got []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "WORKDIR") || strings.HasPrefix(line, "COPY") || strings.Contains(line, "pnpm install") || strings.Contains(line, `["sh"`) {
			got = append(got, line)
		}
	}
	if want := []string{"WORKDIR /app", "COPY . .", "RUN pnpm install --frozen-lockfile", "WORKDIR /app/apps/web", `RUN ["sh","-c","pnpm run build"]`,
		"WORKDIR /app", "COPY --from=build --chown=10001:10001 /app /app", "WORKDIR /app/apps/web", `CMD ["sh","-c","pnpm run start"]`}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if !strings.Contains(text, "FROM node:22 AS build") {
		t.Errorf("the workspace's Node version was not used:\n%s", text)
	}
	build, run, _, err := p.OnHost("linux").Commands(core.App{})
	if err != nil || build != "NODE_ENV= pnpm install --frozen-lockfile && cd apps/web && pnpm run build" || run != "cd apps/web && pnpm run start" {
		t.Errorf("%q %q %v", build, run, err)
	}
	build, run, _, err = p.OnHost("windows").Commands(core.App{BuildCmd: "npm run x", RunCmd: "node y"})
	if err != nil || build != `cd apps\web && npm run x` || run != `cd apps\web && node y` {
		t.Errorf("their own commands: %q %q %v", build, run, err)
	}
	if _, run, _, _ := p.OnHost("linux").Commands(core.App{BuildCmd: p.BuildCmd, RunCmd: p.RunCmd}); run != "cd apps/web && pnpm run start" {
		t.Errorf("with the shown commands: %q", run)
	}

	p = find("apps/pages")
	text, err = p.Dockerfile(core.App{})
	if err != nil || !strings.Contains(text, `COPY --from=build ["/app/apps/pages/dist/","/usr/share/nginx/html/"]`) {
		t.Errorf("%v\n%s", err, text)
	}
	if _, _, static, err := p.OnHost("linux").Commands(core.App{}); err != nil || static != "apps/pages/dist" {
		t.Errorf("%q %v", static, err)
	}
	if p = find("apps/next"); p.RunCmd != "npx next start" {
		t.Errorf("next: %q", p.RunCmd)
	}
	// Somebody who chose the top learns which folders there are.
	if p = find(""); p.RunCmd != "" || !slices.ContainsFunc(p.Notes, func(n core.Text) bool {
		return strings.Contains(n.EN, "folder: apps/web.") && strings.Contains(n.TR, "seçin: apps/web.")
	}) {
		t.Errorf("%+v", p.Notes)
	}
}

func TestWorkspaceFolderName(t *testing.T) {
	dir := project(t, files{"package.json": `{"workspaces":["apps/*"]}`, "apps/my app/package.json": webPackage})
	var e *core.Error
	if _, _, err := Find(t.Context(), dir, core.App{RootDir: "apps/my app"}); !errors.As(err, &e) || e.Code != "workspace_folder_name" {
		t.Errorf("got %v", err)
	}
	if _, _, err := Find(t.Context(), dir, core.App{RootDir: "../x"}); !errors.As(err, &e) || e.Code != "bad_root_dir" {
		t.Errorf("got %v", err)
	}
}

func TestWorkspaceMatching(t *testing.T) {
	for _, c := range []struct {
		patterns []string
		folder   string
		want     bool
	}{
		{[]string{"apps/**/web/**"}, "apps/web", true},
		{[]string{"apps/**/web/**"}, "apps/team/project/web/assets", true},
		{[]string{"apps/**/web/**"}, "apps/team/project/api", false},
		{[]string{"**/app[1-3]", "!internal/**", "**"}, "internal/tools/app2", false},
		{[]string{"**/app[1-3]"}, "public/tools/app2", true},
		{[]string{"apps/["}, "apps/web", false},
	} {
		w := newWorkspaceSearch(t.Context())
		if got := w.isMember(c.patterns, c.folder); got != c.want || w.err != nil {
			t.Errorf("patterns %q, folder %q: got %v, %v; want %v", c.patterns, c.folder, got, w.err, c.want)
		}
	}
}

func TestWorkspaceDetectionBudget(t *testing.T) {
	dir := project(t, files{"package.json": `{"workspaces":["apps/*"]}`,
		"apps/admin/package.json": "{}", "apps/web/package.json": webPackage})
	// Limit one detection to enough work to parse the manifest but too little
	// to finish checking its member suggestions.
	w := newWorkspaceSearch(t.Context())
	w.left = 70
	var e *core.Error
	if _, err := detectDir(dir, w); !errors.As(err, &e) || e.Code != "workspace_too_complex" {
		t.Fatalf("got %v; want workspace_too_complex", err)
	}
	if p, err := Detect(dir); err != nil || !slices.ContainsFunc(p.Notes, func(n core.Text) bool {
		return strings.Contains(n.EN, "folder: apps/web.")
	}) {
		t.Fatalf("normal budget: got %+v, %v", p, err)
	}
}

func TestWorkspaceDetectionCanceled(t *testing.T) {
	dir := project(t, files{"package.json": `{"workspaces":["apps/*"]}`, "apps/web/package.json": webPackage})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Find(ctx, dir, core.App{RootDir: "apps/web"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v; want context.Canceled", err)
	}
}
