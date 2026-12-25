package gitsrc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	gitTimeout  = 15 * time.Minute
	olderCommit = 200 // how far back an older commit is looked for
)

var errGitMissing = core.Unavailable("git_not_installed", core.T(
	"Gocker needs the program “git” to download this repository. Install git on this machine (https://git-scm.com/downloads) and try again.",
	"Gocker'ın bu depoyu indirmek için “git” programına ihtiyacı var. Bu makineye git kurun (https://git-scm.com/downloads) ve tekrar deneyin."))

var errGitFailed = core.Unavailable("git_failed", core.T(
	"Downloading the code with git did not work. Please try again; the details are in Gocker's log.",
	"Kod git ile indirilemedi. Lütfen tekrar deneyin; ayrıntılar Gocker günlüğünde."))

func findGit() (string, error) {
	p, err := exec.LookPath("git")
	for _, dir := range []string{"/usr/local/bin", "/opt/homebrew/bin"} { // a service starts with a short PATH
		if err == nil {
			break
		}
		p, err = exec.LookPath(filepath.Join(dir, "git"))
	}
	if err != nil {
		return "", errGitMissing.With(err)
	}
	// macOS ships a stand-in that opens an installer window instead of running git.
	if runtime.GOOS == "darwin" && p == "/usr/bin/git" {
		if err := exec.Command("/usr/bin/xcode-select", "-p").Run(); err != nil {
			return "", errGitMissing.With(err)
		}
	}
	return p, nil
}

// gitRun runs git commands for one checkout.
type gitRun struct {
	bin, dir string
	conf     []string
	env      []string
}

// clone downloads one commit of a branch into dir, which must be empty, and removes Git's own files again.
// sha "" means the newest. seen is told the newest commit of the branch before the download starts.
func (g *gitHost) clone(ctx context.Context, repoURL, branch, sha, dir string, seen func(head string)) (c core.Commit, note treeNotes, err error) {
	fail := func(err error) (core.Commit, treeNotes, error) { return core.Commit{}, treeNotes{}, err }
	bin, err := g.findGit()
	if err != nil {
		return fail(err)
	}
	// Asking for the branch first gives a clear answer when it is missing, and the final address:
	// the git command below may not follow redirects.
	refs, err := g.refs(ctx, repoURL, branch)
	if err != nil {
		return fail(err)
	}
	head := refs.Branches[branch]
	if head == "" {
		return fail(errBranchMissing(branch))
	}
	seen(head)
	newest := sha == ""
	if newest {
		sha = head
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	defer func() {
		if rerr := os.RemoveAll(filepath.Join(dir, ".git")); err == nil && rerr != nil {
			c, note, err = fail(errDiskWrite.With(rerr))
		}
	}()
	run, err := g.prepare(ctx, bin, refs.URL, dir, len(head) == 64)
	if err != nil {
		return fail(err)
	}
	fetch := func(depth int) error {
		return run.fetch(ctx, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--depth="+strconv.Itoa(depth), "--", refs.URL, "+"+headsPrefix+branch+":"+headRef)
	}
	if err := fetch(1); err != nil {
		return fail(failed(ctx, err))
	}
	got, err := run.output(ctx, "rev-parse", "--verify", "--end-of-options", headRef+"^{commit}")
	if err != nil {
		return fail(failed(ctx, err))
	}
	got = strings.TrimSpace(got)
	if newest {
		sha = got // the branch may have moved a moment ago
	}
	if got != sha {
		if err := fetch(olderCommit); err != nil {
			return fail(failed(ctx, err))
		}
		_, err := run.output(ctx, "merge-base", "--is-ancestor", sha, headRef)
		if _, serr := os.Stat(filepath.Join(dir, ".git", "shallow")); err != nil && serr == nil {
			// It may only be older than what we have: fetch the whole history before saying it is gone.
			if err := run.fetch(ctx, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--unshallow", "--", refs.URL, "+"+headsPrefix+branch+":"+headRef); err != nil {
				return fail(failed(ctx, err))
			}
			_, err = run.output(ctx, "merge-base", "--is-ancestor", sha, headRef)
		}
		if err != nil {
			return fail(errCommitGone(sha, branch).With(err))
		}
	}
	if note, err = run.put(ctx, sha, fullTree); err != nil {
		return fail(err)
	}
	info, err := run.output(ctx, "log", "-1", "--no-show-signature", "--format=%an%x00%at%x00%s", sha)
	if err != nil {
		return fail(failed(ctx, err))
	}
	c = core.Commit{SHA: sha}
	if f := strings.SplitN(info, "\x00", 3); len(f) == 3 {
		at, _ := strconv.ParseInt(f[1], 10, 64)
		c.Author, c.At, c.Message = oneLine(f[0], 100), millis(time.Unix(at, 0)), oneLine(f[2], 200)
	}
	// The log leaves out what was not downloaded; the commit itself names it.
	if raw, err := run.output(ctx, "cat-file", "commit", sha); err == nil {
		if _, after, ok := strings.Cut(raw, "\nparent "); ok {
			c.Parent, _, _ = strings.Cut(after, "\n")
		}
	}
	note.from = refs.URL
	return c, note, nil
}

const headRef = "refs/gocker/head" // where a fetched commit is kept while its files are written

// cloneAt downloads a commit that is known by its number alone, which is how a project names its submodules.
func (g *gitHost) cloneAt(ctx context.Context, repoURL, sha, dir string, o treeOptions) (note treeNotes, err error) {
	bin, err := g.findGit()
	if err != nil {
		return note, err
	}
	refs, err := g.refs(ctx, repoURL, "main") // for the final address; it does not matter whether there is such a branch
	if err != nil {
		return note, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	defer func() {
		if rerr := os.RemoveAll(filepath.Join(dir, ".git")); err == nil && rerr != nil {
			err = errDiskWrite.With(rerr)
		}
	}()
	run, err := g.prepare(ctx, bin, refs.URL, dir, len(sha) == 64)
	if err != nil {
		return note, err
	}
	get := func(args ...string) error {
		return run.fetch(ctx, append([]string{"fetch", "--quiet", "--no-tags", "--no-recurse-submodules"}, args...)...)
	}
	if err := get("--depth=1", "--", refs.URL, "+"+sha+":"+headRef); errors.Is(err, errTreeTooBig) {
		return note, err
	} else if err != nil {
		// Older servers only give out what a branch or a tag points to, together with everything before it.
		if err := get("--", refs.URL, "+"+headsPrefix+"*:refs/gocker/b/*", "+refs/tags/*:refs/gocker/t/*"); err != nil {
			return note, failed(ctx, err)
		}
		if _, err := run.output(ctx, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return note, errPartGone(sha).With(err)
		}
	}
	note, err = run.put(ctx, sha, o)
	note.from = refs.URL
	return note, err
}

// prepare makes the folder dir ready for downloads from one address, which must be the final one.
func (g *gitHost) prepare(ctx context.Context, bin, repoURL, dir string, longIDs bool) (run gitRun, err error) {
	meta := filepath.Join(dir, ".git")
	run = gitRun{bin: bin, dir: dir, env: g.gitEnv(meta)}
	place, overSSH := splitSSH(repoURL)
	if overSSH {
		more, err := g.sshEnv(place)
		if err != nil {
			return run, err
		}
		run.conf, run.env = gitConfig(nil, nil), append(run.env, more...)
	} else {
		u, err := url.Parse(repoURL)
		if err != nil {
			return run, err
		}
		ips, err := g.resolvePublic(ctx, u.Hostname())
		if err != nil {
			return run, hostError(u.Hostname(), err)
		}
		run.conf = gitConfig(u, ips)
	}
	if !overSSH && (!g.allowPrivate || g.secret != "") { // over SSH, our own stand-in checks where it goes
		// Older versions ignore http.curloptResolve and would look the name up again, past our check.
		if v, err := run.output(ctx, "version"); err != nil || !gitKnowsResolve(v) {
			return run, errOldGit.With(errors.Join(errors.New(oneLine(v, 80)), err))
		}
	}
	setup := []string{"init", "--quiet", "--template="}
	if longIDs { // the repository uses SHA-256; both sides must agree
		setup = append(setup, "--object-format=sha256")
	}
	if _, err := run.output(ctx, setup...); err != nil {
		return run, failed(ctx, err)
	}
	if err := keepSizes(meta); err != nil {
		return run, errDiskWrite.With(err)
	}
	return run, nil
}

// put writes the files of a commit that was fetched, after a look at how many and how big they are.
func (r gitRun) put(ctx context.Context, sha string, o treeOptions) (treeNotes, error) {
	links, small, note, err := r.inspectTree(ctx, sha, o)
	if err != nil {
		return treeNotes{}, failed(ctx, err)
	}
	if _, err := r.output(ctx, "checkout", "--quiet", "--detach", "--force", sha); err != nil {
		return treeNotes{}, failed(ctx, err)
	}
	if err := checkLinks(r.dir, links); err != nil {
		return treeNotes{}, err
	}
	note.pointers = pointersIn(r.dir, small)
	return note, nil
}

// gitKnowsResolve reads the answer of "git version", e.g. "git version 2.39.5 (Apple Git-154)".
func gitKnowsResolve(answer string) bool {
	var major, minor int
	_, err := fmt.Sscanf(answer, "git version %d.%d", &major, &minor)
	return err == nil && (major > 2 || (major == 2 && minor >= 37))
}

// keepSizes switches off the attributes with which a repository could make its files many times larger
// than the sizes inspectTree checks. This file wins over every .gitattributes. Line endings stay as the
// project wants them.
func keepSizes(meta string) error {
	info := filepath.Join(meta, "info")
	if err := os.MkdirAll(info, 0o700); err != nil {
		return err
	}
	// "!" means "not set": Git stops with an error when an encoding is only switched off with "-".
	return os.WriteFile(filepath.Join(info, "attributes"), []byte("* -ident !working-tree-encoding\n"), 0o600)
}

func failed(ctx context.Context, err error) error {
	var known *core.Error
	if errors.As(err, &known) {
		return err
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return errGitFailed.With(err)
}

// gitConfig switches off everything that a repository, a server or this machine's own Git
// settings could use to run programs or reach other places.
func gitConfig(u *url.URL, ips []netip.Addr) []string {
	conf := []string{
		"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.askPass=", "credential.helper=",
		"core.protectNTFS=true", "core.protectHFS=true", "core.longpaths=true", "core.autocrlf=false",
		"core.symlinks=" + strconv.FormatBool(runtime.GOOS != "windows"),
		"protocol.allow=never",
		"http.followRedirects=false", "http.sslVerify=true", "http.lowSpeedLimit=1000", "http.lowSpeedTime=60",
		"submodule.recurse=false", "gc.auto=0", "maintenance.auto=false", "advice.detachedHead=false",
		"fetch.unpackLimit=1", // keeps the download in one file, which fetch watches
	}
	if u == nil {
		return append(conf, "protocol.ssh.allow=always")
	}
	conf = append(conf, "protocol.https.allow=always")
	if _, err := netip.ParseAddr(u.Hostname()); err != nil && len(ips) > 0 {
		port := u.Port()
		if port == "" {
			port = "443"
		}
		list := make([]string, 0, 4)
		for _, ip := range ips[:min(len(ips), 4)] {
			s := ip.String()
			if ip.Is6() {
				s = "[" + s + "]"
			}
			list = append(list, s)
		}
		conf = append(conf, "http.curloptResolve="+u.Hostname()+":"+port+":"+strings.Join(list, ","))
	}
	return conf
}

// gitEnv is built from nothing, so tokens and Git settings in Gocker's own environment stay out.
func (g *gitHost) gitEnv(meta string) []string {
	env := []string{
		"GIT_DIR=" + meta, "GIT_WORK_TREE=" + filepath.Dir(meta), "HOME=" + meta,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_ALLOW_PROTOCOL=https", "GIT_PROTOCOL_FROM_USER=0",
		"GIT_LFS_SKIP_SMUDGE=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_PAGER=cat", "LC_ALL=C",
	}
	if g.secret != "" { // not as an argument, which every user of the machine could read
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: "+g.header())
	}
	keep := []string{"PATH", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "TEMP", "TMP", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR", "DEVELOPER_DIR"}
	if g.allowPrivate {
		keep = append(keep, "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy")
	}
	for _, k := range keep {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, g.env...)
}

func (r gitRun) command(ctx context.Context, args ...string) *exec.Cmd {
	full := make([]string, 0, 2*len(r.conf)+len(args))
	for _, c := range r.conf {
		full = append(full, "-c", c)
	}
	cmd := exec.CommandContext(ctx, r.bin, append(full, args...)...)
	cmd.Dir, cmd.Env = r.dir, r.env
	cmd.WaitDelay = 5 * time.Second // its helpers may keep the pipes open after a cancel
	return cmd
}

// output runs a command with a short answer.
func (r gitRun) output(ctx context.Context, args ...string) (string, error) {
	var out, errs capped
	cmd := r.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, errs.String())
	}
	return out.String(), nil
}

// fetch runs a download and stops it when it grows beyond what a project may be.
func (r gitRun) fetch(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if packSize(filepath.Join(r.dir, ".git", "objects", "pack")) > maxTreeBytes {
					cancel(errTreeTooBig)
				}
			}
		}
	}()
	_, err := r.output(ctx, args...)
	if cause := context.Cause(ctx); errors.Is(cause, errTreeTooBig) {
		err = cause
	}
	cancel(nil)
	<-done
	return err
}

func packSize(dir string) (n int64) {
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		if fi, err := e.Info(); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// inspectTree reads the file list of a commit before anything is written, so a small download
// that unpacks to something huge is refused in time. It returns the links, and files that may be LFS pointers.
func (r gitRun) inspectTree(ctx context.Context, sha string, o treeOptions) (links, small []string, note treeNotes, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var errs capped
	cmd := r.command(ctx, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", sha) // -t lists folders too
	cmd.Stderr = &errs
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, note, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, note, err
	}
	links, small, note, err = readTree(out, o)
	if err != nil {
		cancel() // it may still be writing
		_ = cmd.Wait()
		return nil, nil, note, err
	}
	if err := cmd.Wait(); err != nil {
		return nil, nil, note, fmt.Errorf("git ls-tree: %w: %s", err, errs.String())
	}
	return links, small, note, nil
}

// readTree parses "<mode> <type> <id> <size>\t<path>\0" records. Git stores a folder once however often it
// is used, so a tiny repository can hold very many and very long paths: both are limited.
func readTree(r io.Reader, o treeOptions) (links, small []string, note treeNotes, err error) {
	b := bufio.NewReaderSize(r, 64<<10)
	files, names := 0, 0
	for n := 0; ; n++ {
		rec, err := b.ReadSlice(0)
		if err == io.EOF && len(rec) == 0 {
			if files == 0 {
				return nil, nil, note, errRepoEmpty
			}
			return links, small, note, nil
		}
		if err != nil && err != bufio.ErrBufferFull { // a full buffer is a path that is much too long
			return nil, nil, note, err
		}
		meta, name, ok := bytes.Cut(rec[:len(rec)-1], []byte("\t"))
		f := strings.Fields(string(meta))
		if !ok || len(f) != 4 {
			return nil, nil, note, errors.New("unexpected ls-tree output")
		}
		if len(name) > maxPath {
			return nil, nil, note, errBadName(string(name))
		}
		if names += len(name); n >= o.entries || names > maxTreeNames {
			return nil, nil, note, errTreeTooBig
		}
		note.entries++
		if f[1] == "tree" {
			continue
		}
		files++
		size, _ := strconv.ParseInt(f[3], 10, 64) // "-" for submodules
		if note.bytes += size; note.bytes > o.bytes {
			return nil, nil, note, errTreeTooBig
		}
		switch {
		case f[0] == "120000":
			links = append(links, string(name))
		case f[0] == "160000":
			if note.modules == nil {
				note.modules = map[string]string{}
			}
			note.modules[string(name)] = f[2]
		case size > 100 && size < 200 && len(small) < maxPointers: // the size of every LFS pointer
			small = append(small, string(name))
		}
	}
}

// checkLinks refuses links that lead out of dir. Git itself never writes through them.
func checkLinks(dir string, links []string) error {
	if runtime.GOOS == "windows" {
		return nil // core.symlinks=false: they are plain files
	}
	for _, name := range links {
		target, err := os.Readlink(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return errDiskWrite.With(err)
		}
		if !linkStaysInside(name, target) {
			return errUnsafe(name, "symlink leaves the folder")
		}
	}
	return nil
}

// capped keeps the first 8 KB of a command's output.
type capped struct{ b bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := 8<<10 - c.b.Len(); room > 0 {
		c.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) String() string { return c.b.String() }
