package gitsrc

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// A project can name other repositories as parts of itself (submodules). Public ones are simply downloaded. Private
// ones are only read when an administrator chose them for this very project: whoever writes to a repository also writes
// its .gitmodules, and must not get at other private code through the access that Gocker has.

const (
	maxModules     = 100
	maxModuleDepth = 5 // submodules can have submodules
	maxConfFile    = 256 << 10
)

var errModuleAddress = core.Conflict("submodule_address", core.T(
	"Gocker cannot use its address.", "Gocker onun adresini kullanamıyor."))

func errPartGone(sha string) *core.Error {
	return core.Conflict("submodule_commit_gone", core.Tf(
		"The version %s, which the project asks for, is not there.",
		"Projenin istediği %s sürümü orada yok.", short(sha)))
}

// module is one entry of .gitmodules.
type module struct {
	path, url string
	none      bool // the project itself says that it is not needed
}

func parseModules(text string) (out []module) {
	at := map[string]int{}
	for _, v := range parseConf(text) {
		if v.section != "submodule" || v.name == "" {
			continue
		}
		i, ok := at[v.name]
		if !ok {
			i = len(out)
			at[v.name], out = i, append(out, module{})
		}
		switch v.key {
		case "path":
			out[i].path = v.value
		case "url":
			out[i].url = v.value
		case "update":
			out[i].none = v.value == "none"
		}
	}
	return out
}

// moduleURL is the address of a submodule. Git allows ones that start from the address of the project, "../other.git".
func moduleURL(parent, raw string) string {
	if !strings.HasPrefix(raw, "./") && !strings.HasPrefix(raw, "../") {
		return raw
	}
	base, sep := strings.TrimRight(parent, "/"), "/"
	for {
		if rest, ok := strings.CutPrefix(raw, "./"); ok {
			raw = rest
			continue
		}
		rest, ok := strings.CutPrefix(raw, "../")
		if !ok {
			return base + sep + raw
		}
		raw = rest
		if i := strings.LastIndexByte(base, '/'); i >= 0 {
			base = base[:i]
		} else if i := strings.LastIndexByte(base, ':'); i >= 0 { // git@host:name.git
			base, sep = base[:i], ":"
		}
	}
}

// overHTTPS turns the address of a submodule into the one where everybody can read it, if it is public. A name or a
// password in it is left out.
func overHTTPS(raw string) (address, error) {
	if p, ok := splitSSH(raw); ok {
		host := p.host
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		raw = "https://" + host + "/" + strings.TrimPrefix(strings.TrimPrefix(p.path, "/"), "~/")
	} else if u, err := url.Parse(raw); err != nil || u.Host == "" {
		return address{}, errModuleAddress
	} else {
		switch u.Scheme {
		case "https":
		case "http", "git":
			if p := u.Port(); p == "80" || p == "9418" {
				u.Host = strings.TrimSuffix(u.Host, ":"+p)
			}
			u.Scheme = "https"
		default:
			return address{}, errModuleAddress
		}
		u.User = nil
		raw = u.String()
	}
	a, err := parseAddress(raw)
	if err != nil {
		return address{}, errModuleAddress.With(err)
	}
	return a, nil
}

// whereabouts is an address without the way to get there, to compare two of them.
func whereabouts(address string) string {
	var host, name string
	if p, ok := splitSSH(address); ok {
		host, name = p.host, strings.TrimPrefix(strings.TrimPrefix(p.path, "/"), "~/")
	} else if u, err := url.Parse(address); err == nil {
		host, name = u.Hostname(), u.Path
	}
	return strings.ToLower(host + "/" + strings.TrimSuffix(strings.Trim(name, "/"), ".git"))
}

// passing tells whether the same download may well work later. Everything else stays as it is until somebody changes
// something.
func passing(err error) bool {
	var e *core.Error
	if !errors.As(err, &e) || !retryAfter(err).IsZero() {
		return true
	}
	switch e.Code {
	case errGitMissing.Code, errOldGit.Code, "host_certificate":
		return false
	}
	return e.Status == http.StatusServiceUnavailable
}

// gather completes one download: with the submodules, and with the large files that lie elsewhere.
type gather struct {
	s      *Service
	top    core.Repo
	root   *os.Root
	dir    string
	log    io.Writer
	chosen []core.Repo // the private repositories that this one may read
	left   treeOptions // how much more may be written
	count  int
	pieces []piece
}

func (s *Service) complete(ctx context.Context, r core.Repo, p piece, dir string, log io.Writer) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errDiskWrite.With(err)
	}
	defer root.Close()
	g := &gather{s: s, top: r, root: root, dir: dir, log: log, pieces: []piece{p}}
	g.left = treeOptions{bytes: maxTreeBytes - p.note.bytes, entries: maxTreeEntries - p.note.entries}
	if g.chosen, err = s.mayRead(ctx, r.ID); err != nil {
		return err
	}
	if err := g.modules(ctx, p, 1); err != nil {
		return err
	}
	return g.largeFiles(ctx)
}

// text reads a small file of the project, "" when there is none.
func (g *gather) text(name string) (string, error) {
	name = filepath.FromSlash(name)
	fi, err := g.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || err == nil && (!fi.Mode().IsRegular() || fi.Size() > maxConfFile) {
		return "", nil
	} else if err != nil {
		return "", errDiskWrite.With(err)
	}
	b, err := g.root.ReadFile(name)
	if err != nil {
		return "", errDiskWrite.With(err)
	}
	return string(b), nil
}

// modules downloads the submodules of p, and theirs.
func (g *gather) modules(ctx context.Context, p piece, depth int) error {
	text, err := g.text(path.Join(p.dir, ".gitmodules"))
	if err != nil || text == "" {
		return err
	}
	for _, m := range parseModules(text) {
		if m.none || m.path == "" || m.url == "" {
			continue
		}
		name, err := entryName("x/" + path.Clean(m.path)) // the same rules as for every file of a project
		if err != nil || name == "" {
			continue // Git has no submodule at such a place either
		}
		// Counted before GitHub is asked: a long list of made-up ones would use up the questions of the whole account.
		if g.count++; g.count > maxModules || depth > maxModuleDepth {
			say(g.log, core.Tf(
				"Note: the folder “%s” stays empty. Gocker downloads at most %d submodules, %d levels deep.",
				"Not: “%s” klasörü boş kalıyor. Gocker en fazla %d alt modül indirir, en çok %d kat derine iner.", oneLine(path.Join(p.dir, name), 200), maxModules, maxModuleDepth))
			if g.count > maxModules {
				return nil
			}
			continue
		}
		sha := p.note.modules[name]
		if p.github != "" {
			if sha, err = g.s.gh.submodule(ctx, p.token, p.github, p.sha, name); err != nil {
				return g.stop(ctx, path.Join(p.dir, name), err)
			}
		}
		if !validSHA(sha) {
			continue // an entry that was left behind: the project has no submodule there
		}
		part, err := g.fetch(ctx, p, module{path: path.Join(p.dir, name), url: moduleURL(p.url, m.url)}, sha)
		if err != nil {
			return err
		}
		if part.sha == "" {
			continue
		}
		g.pieces = append(g.pieces, part)
		if err := g.modules(ctx, part, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// stop ends the download because of something that may well work later.
func (g *gather) stop(ctx context.Context, name string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return core.Unavailable("submodule_failed", core.Join(" ",
		core.Tf("The submodule “%s” could not be downloaded.", "“%s” alt modülü indirilemedi.", oneLine(name, 200)), asText(err),
		core.T("If the app does not need it, write “update = none” for it in the file .gitmodules.", "Uygulamanın ona ihtiyacı yoksa .gitmodules dosyasında onun için “update = none” yazın."))).With(err)
}

// fetch downloads one submodule. The answer is empty when Gocker cannot have it, which the log then says.
func (g *gather) fetch(ctx context.Context, parent piece, m module, sha string) (piece, error) {
	if err := g.folder(m.path); err != nil {
		return piece{}, err
	}
	public, err := overHTTPS(m.url)
	if err != nil {
		say(g.log, core.Join(" ", core.Tf("Note: the submodule in the folder “%s” is left out.", "Not: “%s” klasöründeki alt modül alınmadı.", oneLine(m.path, 200)), asText(err)))
		return piece{}, nil
	}
	say(g.log, core.Tf("Downloading the submodule %s (%s)", "%s alt modülü indiriliyor (%s)", oneLine(m.path, 200), public.FullName))
	for _, r := range g.chosen {
		if whereabouts(r.CloneURL) != whereabouts(public.URL) {
			continue
		}
		p, err := g.fetchChosen(ctx, r, m.path, sha)
		if err != nil { // somebody made sure that it is there, so it is missed
			return piece{}, g.stop(ctx, m.path, err)
		}
		return p, nil
	}
	p, err := g.fetchWithKey(ctx, parent, m, sha)
	if err != nil && !passing(err) {
		if err := g.clear(m.path); err != nil {
			return piece{}, err
		}
		p, err = g.fetchPublic(ctx, parent, public, m.path, sha)
	}
	if err == nil {
		return p, nil
	}
	if ctx.Err() != nil || passing(err) {
		return piece{}, g.stop(ctx, m.path, err)
	}
	logWarn("submodule left out", g.top.FullName+": "+m.path, err)
	if err := g.clear(m.path); err != nil {
		return piece{}, err
	}
	var e *core.Error
	if errors.As(err, &e); e.Code == "repo_not_public" || e.Code == errGitHubNotFound.Code {
		say(g.log, core.Tf(
			"Note: the folder “%s” stays empty. It is a submodule, and its repository %s is private or not there any more. To use a private one, connect it to Gocker as well and choose it on the page of this repository under “Private submodules”.",
			"Not: “%s” klasörü boş kalıyor. Bu bir alt modül ve deposu (%s) özel ya da artık yok. Özel bir depoyu kullanmak için onu da Gocker'a bağlayın ve bu deponun sayfasındaki “Özel alt modüller” bölümünde seçin.", oneLine(m.path, 200), public.FullName))
		return piece{}, nil
	}
	say(g.log, core.Join(" ", core.Tf("Note: the submodule in the folder “%s” is left out.", "Not: “%s” klasöründeki alt modül alınmadı.", oneLine(m.path, 200)), e.Message))
	return piece{}, nil
}

// folder makes sure that name is an empty folder which no link leads away from.
func (g *gather) folder(name string) error {
	for i := range len(name) + 1 {
		if i < len(name) && name[i] != '/' {
			continue
		}
		part := filepath.FromSlash(name[:i])
		fi, err := g.root.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			if err = g.root.Mkdir(part, 0o755); err == nil {
				continue
			}
		}
		if err != nil {
			return errDiskWrite.With(err)
		}
		if !fi.IsDir() {
			return errUnsafe(name, "the folder of a submodule is not a folder")
		}
	}
	f, err := g.root.Open(filepath.FromSlash(name))
	if err != nil {
		return errDiskWrite.With(err)
	}
	defer f.Close()
	if list, err := f.ReadDir(1); len(list) > 0 {
		return errUnsafe(name, "the folder of a submodule is not empty")
	} else if err != nil && err != io.EOF {
		return errDiskWrite.With(err)
	}
	return nil
}

// clear empties the folder of a submodule again.
func (g *gather) clear(name string) error {
	name = filepath.FromSlash(name)
	if err := errors.Join(g.root.RemoveAll(name), g.root.Mkdir(name, 0o755)); err != nil {
		return errDiskWrite.With(err)
	}
	return nil
}

// fetchChosen reads a repository with the access that Gocker has to it.
func (g *gather) fetchChosen(ctx context.Context, r core.Repo, name, sha string) (piece, error) {
	token, git, err := g.s.reach(ctx, r)
	if err != nil {
		return piece{}, err
	}
	if r.Provider == providerGitHub {
		if token == "" {
			return g.fromPublicGitHub(ctx, r.CloneURL, name, sha)
		}
		if r, _, err = g.s.sameRepo(ctx, r, token); err != nil {
			return piece{}, err
		}
		return g.fromGitHub(ctx, token, r.FullName, name, sha)
	}
	return g.fromGit(ctx, git, r.CloneURL, name, sha)
}

// fetchWithKey tries the key of the project on the same server: its owner may have added it to the submodule as well.
func (g *gather) fetchWithKey(ctx context.Context, parent piece, m module, sha string) (piece, error) {
	if parent.git == nil || parent.git.key == "" {
		return piece{}, errKeyRefused
	}
	from, _ := splitSSH(parent.url)
	to, ok := splitSSH(m.url)
	a, valid := parseSSH(m.url)
	if !ok || !valid || from.user != to.user || !strings.EqualFold(from.host, to.host) || from.port != to.port {
		return piece{}, errKeyRefused
	}
	return g.fromGit(ctx, parent.git, a.URL, m.path, sha)
}

// fetchPublic reads what everybody may read.
func (g *gather) fetchPublic(ctx context.Context, parent piece, a address, name, sha string) (piece, error) {
	if a.Provider != providerGitHub {
		return g.fromGit(ctx, g.s.git, a.URL, name, sha)
	}
	if parent.token != "" {
		// GitHub answers far more questions with an account. It is only used for what is public anyway.
		if r, err := g.s.gh.repo(ctx, parent.token, a.FullName); err == nil && !r.Private && validGitHubName(r.FullName) {
			return g.fromGitHub(ctx, parent.token, r.FullName, name, sha)
		}
	}
	return g.fromPublicGitHub(ctx, a.URL, name, sha)
}

// fromPublicGitHub reads what no account is needed for, with git or, where that is not possible, as an archive.
func (g *gather) fromPublicGitHub(ctx context.Context, repoURL, name, sha string) (piece, error) {
	p, err := g.fromGit(ctx, g.s.git, repoURL, name, sha)
	if err == nil || ctx.Err() != nil || !gitUnusable(err) {
		return p, err
	}
	logWarn("submodule not read with git, taking the archive", repoURL, err)
	if err := g.clear(name); err != nil {
		return piece{}, err
	}
	l, err := g.s.git.refs(ctx, repoURL, "main") // tells whether everybody may read it, and where it is now
	if err != nil {
		return piece{}, err
	}
	a, err := parseAddress(l.URL)
	if err != nil || a.Provider != providerGitHub {
		return piece{}, errModuleAddress
	}
	note, err := g.s.unpackArchive(ctx, a.URL, sha, g.folderOf(name), g.left, errPartGone(sha))
	return g.fromArchive(piece{dir: name, url: a.URL, sha: sha, note: note, github: a.FullName, git: g.s.git}, err)
}

func (g *gather) folderOf(name string) string { return filepath.Join(g.dir, filepath.FromSlash(name)) }

func (g *gather) fromGitHub(ctx context.Context, token, full, name, sha string) (piece, error) {
	note, err := g.s.unpackGitHub(ctx, token, full, sha, g.folderOf(name), g.left)
	return g.fromArchive(piece{dir: name, url: githubURL(full), sha: sha, note: note, github: full, token: token, git: g.s.git}, err)
}

// fromArchive says what an archive may have left out.
func (g *gather) fromArchive(p piece, err error) (piece, error) {
	if err == nil && p.note.hidden {
		say(g.log, core.Join(" ", core.Plain(oneLine(p.dir, 200)+":"), noteHidden))
	}
	return g.taken(p, err)
}

func (g *gather) fromGit(ctx context.Context, git *gitHost, repoURL, name, sha string) (piece, error) {
	note, err := git.cloneAt(ctx, repoURL, sha, g.folderOf(name), g.left)
	return g.taken(piece{dir: name, url: note.from, sha: sha, note: note, git: git}, err)
}

// taken counts what a submodule brought.
func (g *gather) taken(p piece, err error) (piece, error) {
	if err != nil {
		return piece{}, err
	}
	g.left.bytes -= p.note.bytes
	g.left.entries -= p.note.entries
	return p, nil
}

// settingMayRead holds for each repository which other private ones it may read as its submodules.
const (
	settingMayRead = "git.may_read"
	maxMayRead     = 50
)

func (s *Service) mayReadIDs(ctx context.Context) (map[string][]string, error) {
	all := map[string][]string{}
	_, err := s.store.Setting(ctx, settingMayRead, &all)
	return all, err
}

func (s *Service) mayRead(ctx context.Context, repoID string) (out []core.Repo, err error) {
	all, err := s.mayReadIDs(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range all[repoID] {
		r, err := s.repo(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			continue // it was removed
		} else if err != nil {
			return nil, err
		}
		out = append(out, r.Repo)
	}
	return out, nil
}

// setMayRead lets repoID read the repositories ids as its submodules. Whoever adds one must manage that one too.
func (s *Service) setMayRead(ctx context.Context, p *core.Principal, repoID string, ids []string) error {
	s.allowing.Lock()
	defer s.allowing.Unlock()
	all, err := s.mayReadIDs(ctx)
	if err != nil {
		return err
	}
	had := all[repoID]
	delete(all, repoID)
	var list []string
	for _, id := range ids {
		if slices.Contains(list, id) || id == repoID {
			continue
		}
		if _, err := s.repo(ctx, id); errors.Is(err, core.ErrNotFound) && slices.Contains(had, id) {
			continue
		} else if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		} else if err != nil || p.RepoLevel(id) < core.LevelManage && !slices.Contains(had, id) {
			return errMayRead
		}
		list = append(list, id)
	}
	if len(list) > maxMayRead {
		return core.Bad("mayRead", "too_many_repos", core.Tf("Choose at most %d repositories.", "En fazla %d depo seçin.", maxMayRead))
	}
	if len(list) > 0 {
		all[repoID] = list
	}
	return s.store.SetSetting(ctx, settingMayRead, all)
}

var errMayRead = core.Bad("mayRead", "repo_not_yours", core.T(
	"You can only choose repositories that you may manage.", "Yalnızca yönetebildiğiniz depoları seçebilirsiniz."))
