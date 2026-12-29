package build

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Find recognises an app inside a repository that was checked out into dir. folder is what the build needs:
// the app's folder or, for a member of a JavaScript workspace, the whole workspace. Its lock file and the
// packages its members share are above the app's folder.
func Find(ctx context.Context, dir string, app core.App) (folder string, p Plan, err error) {
	w := newWorkspaceSearch(ctx)
	if err := ctx.Err(); err != nil {
		return "", Plan{}, err
	}
	if folder, err = SourceDir(dir, app.RootDir); err != nil {
		return "", Plan{}, err
	}
	if p, err = detectDir(folder, w); err != nil || p.Lang != "node" {
		return folder, p, err
	}
	own := app.BuildMethod == core.BuildDockerfile || (p.HasDockerfile && app.BuildCmd == "")
	if own && app.Driver != core.DriverProcess { // their Dockerfile expects its own folder
		return folder, p, nil
	}
	top, sub, err := workspaceOf(dir, folder, w)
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
	p, err = detect(s, w)
	return top, p, err
}

// workspaceOf finds the nearest workspace around folder that names it as a member. sub is the way from there
// to folder; it is empty when there is none.
func workspaceOf(dir, folder string, w *workspaceSearch) (top, sub string, err error) {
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
		found := w.isMember(w.members(s, at), sub)
		if w.err != nil {
			return "", "", w.err
		}
		if found {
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

// members returns the patterns with which a workspace at dir names its members.
func (w *workspaceSearch) members(s source, dir string) []string {
	if !w.spend(1) {
		return nil
	}
	if text := s.read(path.Join(dir, "pnpm-workspace.yaml")); text != "" { // pnpm looks at nothing else
		if !w.spend(int64(len(text))) {
			return nil
		}
		return yamlList(text, "packages")
	}
	text := s.read(path.Join(dir, "package.json"))
	if !w.spend(int64(len(text))) {
		return nil
	}
	raw := parsePackage(text).Workspaces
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

// The same budget covers manifest parsing, member matching and notes across one detection.
const workspaceWork = 8 << 20

type workspaceSearch struct {
	ctx  context.Context
	left int64
	err  error
}

func newWorkspaceSearch(ctx context.Context) *workspaceSearch {
	return &workspaceSearch{ctx: ctx, left: workspaceWork}
}

func (w *workspaceSearch) spend(work int64) bool {
	if w.err == nil {
		w.err = w.ctx.Err()
	}
	if w.err != nil {
		return false
	}
	if work > w.left {
		w.err = core.Bad("rootDir", "workspace_too_complex", core.T(
			"This repository's workspace takes too much work to check. Simplify the workspace patterns or choose a more specific app folder.",
			"Bu deponun çalışma alanını denetlemek çok fazla işlem gerektiriyor. Çalışma alanı desenlerini basitleştirin veya uygulama için daha belirli bir klasör seçin."))
		return false
	}
	w.left -= work
	return true
}

func (w *workspaceSearch) isMember(patterns []string, dir string) bool {
	if len(patterns) == 0 || !w.spend(1+int64(len(dir))) {
		return false
	}
	parts := strings.Split(dir, "/")
	reachable := make([]bool, len(parts)+1)
	found := false
	for _, p := range patterns {
		if !w.spend(1 + int64(len(p))) {
			return false
		}
		p, not := strings.CutPrefix(p, "!")
		p = path.Clean(strings.TrimPrefix(p, "./"))
		if !w.matchPath(p, parts, reachable) {
			if w.err != nil {
				return false
			}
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
// reachable[j] says whether the pattern so far matches the first j folders.
func (w *workspaceSearch) matchPath(pattern string, dir []string, reachable []bool) bool {
	clear(reachable)
	reachable[0] = true
	for part := range strings.SplitSeq(pattern, "/") {
		if !w.spend(int64(len(reachable))) {
			return false
		}
		if part == "**" {
			for j := 1; j < len(reachable); j++ {
				reachable[j] = reachable[j] || reachable[j-1]
			}
			continue
		}
		any := false
		for j := len(dir); j > 0; j-- {
			reachable[j] = false
			if reachable[j-1] {
				// path.Match can retry a glob chunk at each byte of the name.
				if !w.spend(int64(len(part)+1) * int64(len(dir[j-1])+1)) {
					return false
				}
				reachable[j], _ = path.Match(part, dir[j-1])
				any = any || reachable[j]
			}
		}
		if !any {
			return false
		}
		reachable[0] = false
	}
	return reachable[len(dir)]
}

// workspaceNote names the members that can be started, for somebody who chose the top of a workspace.
func (w *workspaceSearch) workspaceNote(s source) (core.Text, bool) {
	members := w.members(s, ".")
	if len(members) == 0 {
		return core.Text{}, false
	}
	var found []string
	_, dirs := s.list(".")
	for _, d := range dirs {
		if !w.spend(1) {
			return core.Text{}, false
		}
		_, below := s.list(d)
		for _, dir := range append([]string{d}, prefixed(d, below)...) {
			if w.isMember(members, dir) {
				text := s.read(path.Join(dir, "package.json"))
				if !w.spend(int64(len(text))) {
					return core.Text{}, false
				}
				if parsePackage(text).Scripts["start"] != "" {
					found = append(found, dir)
				}
			}
			if w.err != nil {
				return core.Text{}, false
			}
			if len(found) == 6 {
				break
			}
		}
		if len(found) == 6 {
			break
		}
	}
	if len(found) == 0 {
		return core.Text{}, false
	}
	names := strings.Join(found, ", ")
	return core.Tf(
		"This repository holds several projects. Choose the one to run as the app's folder: %s.",
		"Bu depoda birden fazla proje var. Çalıştırılacak olanı uygulamanın klasörü olarak seçin: %s.", names), true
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
