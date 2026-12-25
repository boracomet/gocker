package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	stallTime    = time.Minute // a download that sends nothing for this long is given up
	downloadTime = 30 * time.Minute
)

// Checkout implements core.SourceFetcher.
func (s *Service) Checkout(ctx context.Context, repoID, branch, sha, dir string, log io.Writer) (core.Commit, error) {
	row, err := s.repo(ctx, repoID)
	if err != nil {
		return core.Commit{}, err
	}
	r := row.Repo
	if branch == "" {
		branch = r.DefaultBranch
	}
	if err := checkBranch(branch); err != nil {
		return core.Commit{}, err
	}
	if sha = strings.ToLower(strings.TrimSpace(sha)); sha != "" && !validSHA(sha) {
		return core.Commit{}, core.Bad("commitSha", "commit_invalid", core.T("This is not a full commit number (40 letters and digits).", "Bu tam bir commit numarası değil (40 harf ve rakam)."))
	}
	tag, tagged := strings.CutPrefix(branch, core.TagRef)
	if tagged {
		say(log, core.Tf("Downloading %s, tag %s", "%s indiriliyor, etiket %s", r.FullName, tag))
	} else {
		say(log, core.Tf("Downloading %s, branch %s", "%s indiriliyor, dal %s", r.FullName, branch))
	}
	// Remember what the app starts from, before the download: a push that comes while it runs is then seen as a change.
	c, got, err := s.download(ctx, r, branch, sha, dir, fullTree, func(head string) {
		if tagged {
			return
		}
		if err := s.firstHead(context.WithoutCancel(ctx), r.ID, branch, head); err != nil {
			logWarn("branch not recorded", r.ID, err)
		}
	})
	if e := (*core.Error)(nil); !tagged && errors.As(err, &e) && (e.Code == errRepoEmpty.Code || e.Code == errBranchMissing("").Code) {
		// Nothing there yet. Note that, so that the first commit counts as a change and is published.
		if ferr := s.firstHead(context.WithoutCancel(ctx), r.ID, branch, noCommit); ferr != nil {
			logWarn("branch not recorded", r.ID, ferr)
		}
	}
	if err != nil {
		return core.Commit{}, err
	}
	say(log, core.Tf("Got version %s", "%s sürümü alındı", short(c.SHA)))
	if log != nil && c.Message != "" {
		_, _ = fmt.Fprintf(log, "  %s (%s)\n", c.Message, c.Author)
	}
	if got.note.hidden {
		say(log, noteHidden)
	}
	if err := s.complete(ctx, r, got, dir, log); err != nil {
		return core.Commit{}, err
	}
	return c, nil
}

// noCommit is what Git itself writes for "there was no commit before".
var noCommit = strings.Repeat("0", 40)

var noteHidden = core.T(
	"Note: the file .gitattributes of this repository leaves files out of downloads (export-ignore) or changes them (export-subst). If something is missing, look there.",
	"Not: bu deponun .gitattributes dosyası bazı dosyaları indirmelerin dışında bırakıyor (export-ignore) ya da değiştiriyor (export-subst). Eksik bir şey varsa oraya bakın.")

// say writes one line. A log that knows the language of its reader chooses that one, any other gets English.
func say(log io.Writer, t core.Text) {
	if l, ok := log.(interface{ Say(core.Text) }); ok {
		l.Say(t)
	} else if log != nil {
		_, _ = fmt.Fprintln(log, t.EN)
	}
}

// piece is code from one repository, as it lies in the folder of a download.
type piece struct {
	dir  string // below that folder, "" for the project itself
	url  string // its address; the ones of its submodules may be relative to it
	sha  string
	note treeNotes

	// How it was read: through GitHub's API, or from a Git server.
	github, token string
	git           *gitHost
}

// download puts one commit into dir. Before the code is fetched, seen is told the newest commit of the
// branch, or the wanted one when the newest did not have to be looked up.
func (s *Service) download(ctx context.Context, r core.Repo, branch, sha, dir string, o treeOptions, seen func(head string)) (c core.Commit, p piece, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return c, p, errDiskWrite.With(err)
	}
	if list, err := os.ReadDir(dir); err != nil || len(list) > 0 {
		return c, p, errors.Join(fmt.Errorf("checkout folder %s is not empty", dir), err)
	}
	token, git, err := s.reach(ctx, r)
	if err != nil {
		return c, p, err
	}
	if r.Provider != providerGitHub {
		c, note, err := git.clone(ctx, r.CloneURL, branch, sha, dir, seen)
		s.noteAccount(ctx, r.AccountID, err)
		return c, piece{url: note.from, sha: c.SHA, note: note, git: git}, err
	}
	if token == "" {
		return s.clonePublic(ctx, r, branch, sha, dir, o, seen)
	}
	if r, _, err = s.sameRepo(ctx, r, token); err != nil {
		s.noteAccount(ctx, r.AccountID, err)
		return c, p, err
	}
	c, head, err := s.resolve(ctx, r, token, branch, sha)
	if err != nil {
		s.noteAccount(ctx, r.AccountID, err)
		return c, p, err
	}
	s.noteAccount(ctx, r.AccountID, nil)
	seen(head)
	note, err := s.unpackGitHub(ctx, token, r.FullName, c.SHA, dir, o)
	return c, piece{url: githubURL(r.FullName), sha: c.SHA, note: note, github: r.FullName, token: token, git: s.git}, err
}

// unpackGitHub writes the files of one commit into dir, which must be empty.
func (s *Service) unpackGitHub(ctx context.Context, token, full, sha, dir string, o treeOptions) (treeNotes, error) {
	return unpack(ctx, dir, o, func(ctx context.Context) (io.ReadCloser, error) { return s.gh.archive(ctx, token, full, sha) })
}

// unpack writes the archive that open gives into dir.
func unpack(ctx context.Context, dir string, o treeOptions, open func(context.Context) (io.ReadCloser, error)) (treeNotes, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTime)
	defer cancel()
	body, err := open(ctx)
	if err != nil {
		return treeNotes{}, err
	}
	defer body.Close()
	quiet := time.AfterFunc(stallTime, cancel)
	defer quiet.Stop()
	note, err := extract(&alive{r: body, t: quiet}, dir, o)
	if err != nil && errors.Is(context.Cause(ctx), context.Canceled) && errors.Is(err, errTreeDamaged) {
		err = errTreeDamaged.With(errors.New("canceled, or no data for a minute"))
	}
	return note, err
}

// alive postpones the stall timer whenever data arrives.
type alive struct {
	r io.Reader
	t *time.Timer
}

func (a *alive) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.t.Reset(stallTime)
	}
	return n, err
}

// resolve finds the commit to download with an account of GitHub and makes sure it belongs to the branch.
func (s *Service) resolve(ctx context.Context, r core.Repo, token, branch, sha string) (c core.Commit, head string, err error) {
	if sha != "" {
		known, err := s.heads(ctx, r.ID)
		if err != nil {
			return c, "", err
		}
		if known[branch] == sha { // GitHub itself told us that this is the branch
			c, err := s.gh.commit(ctx, token, r.FullName, sha)
			if apiStatus(err) == 422 || apiStatus(err) == 404 {
				err = errCommitGone(sha, branch).With(err)
			}
			return c, sha, err
		}
	}
	tag, tagged := strings.CutPrefix(branch, core.TagRef)
	at := "heads/" + branch
	if tagged {
		at = "tags/" + tag
	}
	newest, err := s.gh.commit(ctx, token, r.FullName, at)
	if st := apiStatus(err); st == 404 || st == 422 {
		return c, "", errBranchMissing(branch).With(err)
	}
	if err != nil || sha == "" || sha == newest.SHA {
		return newest, newest.SHA, err
	}
	if tagged { // somebody gave the name to another commit
		return c, "", errCommitGone(sha, branch)
	}
	ok, err := s.gh.contains(ctx, token, r.FullName, branch, sha)
	if err != nil {
		return c, "", err
	}
	if !ok {
		return c, "", errCommitGone(sha, branch)
	}
	c, err = s.gh.commit(ctx, token, r.FullName, sha)
	return c, newest.SHA, err
}
