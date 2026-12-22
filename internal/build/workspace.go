package build

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Find recognises an app inside a repository that was checked out into dir. folder is what the build needs:
// the app's folder or, for a member of a JavaScript workspace, the whole workspace. Its lock file and the
// packages its members share are above the app's folder.
func Find(dir string, app core.App) (folder string, p Plan, err error) {
	if folder, err = SourceDir(dir, app.RootDir); err != nil {
		return "", Plan{}, err
	}
	if p, err = Detect(folder); err != nil || p.Lang != "node" {
		return folder, p, err
	}
	own := app.BuildMethod == core.BuildDockerfile || (p.HasDockerfile && app.BuildCmd == "")
	if own && app.Driver != core.DriverProcess { // their Dockerfile expects its own folder
		return folder, p, nil
	}
	top, sub, err := workspaceOf(dir, folder)
	if err != nil || sub == "" {
		return folder, p, err
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return "", Plan{}, err
	}
	defer root.Close()
	inner, err := root.OpenRoot(filepath.FromSlash(sub))
	if err != nil {
		return "", Plan{}, err
	}
	defer inner.Close()
	above, s := newSource(root), newSource(inner)
	s.above, s.sub = &above, sub
	return top, detect(s), nil
}

// workspaceOf finds the nearest workspace around folder that names it as a member. sub is the way from there
// to folder; it is empty when there is none.
func workspaceOf(dir, folder string) (top, sub string, err error) {
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(base, folder)
	if err != nil || rel == "." {
		return "", "", err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	s := newSource(root)
	rel = filepath.ToSlash(rel)
	for at := path.Dir(rel); ; at = path.Dir(at) {
		sub := strings.TrimPrefix(rel, at+"/")
		if isMember(workspaceMembers(s, at), sub) {
			if !safePath.MatchString(sub) {
				return "", "", core.Bad("rootDir", "workspace_folder_name", core.T(
					"This app belongs to a workspace, and its folder has a name we cannot use in commands. Rename it with letters, digits, dots, dashes and underscores only.",
					"Bu uygulama bir çalışma alanının parçası ve klasörünün adı komutlarda kullanılamıyor. Klasöre yalnızca harf, rakam, nokta, tire ve alt çizgiden oluşan bir ad verin."))
			}
			return filepath.Join(base, filepath.FromSlash(at)), sub, nil
		}
		if at == "." {
			return "", "", nil
		}
	}
}

// workspaceMembers returns the patterns with which a workspace at dir names its members.
func workspaceMembers(s source, dir string) []string {
	if text := s.read(path.Join(dir, "pnpm-workspace.yaml")); text != "" { // pnpm looks at nothing else
		return yamlList(text, "packages")
	}
	raw := packageAt(s, dir).Workspaces
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		var o struct {
			Packages []string `json:"packages"`
		}
		_ = json.Unmarshal(raw, &o) // anything else names no members
		list = o.Packages
	}
	return list
}

// yamlList reads a list of plain words at the top of a YAML file, in either of its two forms.
func yamlList(text, key string) []string {
	var out []string
	add := func(item string) {
		item, _, _ = strings.Cut(item, " #")
		if item = strings.Trim(strings.TrimSpace(item), `"'`); item != "" {
			out = append(out, item)
		}
	}
	inside := false
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n ")
		if rest, ok := strings.CutPrefix(line, key+":"); ok {
			inside = true
			if list, ok := strings.CutPrefix(strings.TrimSpace(rest), "["); ok {
				list, _, _ = strings.Cut(list, "]")
				for item := range strings.SplitSeq(list, ",") {
					add(item)
				}
			}
			continue
		}
		item, isItem := strings.CutPrefix(strings.TrimSpace(line), "- ")
		switch {
		case inside && isItem:
			add(item)
		case line != "" && !strings.HasPrefix(strings.TrimSpace(line), "#"):
			inside = false
		}
	}
	return out
}

func isMember(patterns []string, dir string) bool {
	found := false
	for _, p := range patterns {
		p, not := strings.CutPrefix(p, "!")
		if p = path.Clean(strings.TrimPrefix(p, "./")); !matchPath(strings.Split(p, "/"), strings.Split(dir, "/")) {
			continue
		}
		if not {
			return false
		}
		found = true
	}
	return found
}

// matchPath compares folder by folder; ** stands for any number of them.
func matchPath(pattern, dir []string) bool {
	if len(pattern) == 0 || len(dir) == 0 {
		return len(dir) == 0 && !slices.ContainsFunc(pattern, func(p string) bool { return p != "**" })
	}
	if pattern[0] == "**" {
		return matchPath(pattern[1:], dir) || matchPath(pattern, dir[1:])
	}
	ok, _ := path.Match(pattern[0], dir[0])
	return ok && matchPath(pattern[1:], dir[1:])
}

// workspaceNote names the members that can be started, for somebody who chose the top of a workspace.
func workspaceNote(s source) (core.Text, bool) {
	members := workspaceMembers(s, ".")
	if len(members) == 0 {
		return core.Text{}, false
	}
	var found []string
	_, dirs := s.list(".")
	for _, d := range dirs {
		_, below := s.list(d)
		for _, dir := range append([]string{d}, prefixed(d, below)...) {
			if len(found) < 6 && isMember(members, dir) && packageAt(s, dir).Scripts["start"] != "" {
				found = append(found, dir)
			}
		}
	}
	if len(found) == 0 {
		return core.Text{}, false
	}
	names := strings.Join(found, ", ")
	return core.Text{
		EN: "This repository holds several projects. Choose the one to run as the app's folder: " + names + ".",
		TR: "Bu depoda birden fazla proje var. Çalıştırılacak olanı uygulamanın klasörü olarak seçin: " + names + "."}, true
}

// enterFolder is what a shell command starts with to run in a member's folder.
func enterFolder(goos, sub string) string {
	switch {
	case sub == "":
		return ""
	case goos == "windows":
		return "cd " + strings.ReplaceAll(sub, "/", `\`) + " && "
	}
	return "cd " + sub + " && "
}
