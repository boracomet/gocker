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
	say(log, core.Tf("Downloading %s, branch %s", "%s indiriliyor, dal %s", r.FullName, branch))
	// Remember what the app starts from, before the download: a push that comes while it runs is then seen as a change.
	c, note, err := s.download(ctx, r, branch, sha, dir, fullTree, func(head string) {
		if err := s.firstHead(context.WithoutCancel(ctx), r.ID, branch, head); err != nil {
			logWarn("branch not recorded", r.ID, err)
		}
	})
	if e := (*core.Error)(nil); errors.As(err, &e) && (e.Code == errRepoEmpty.Code || e.Code == errBranchMissing("").Code) {
		// Nothing there yet. Note that, so that the first commit counts as a change and is published.
		if ferr := s.firstHead(context.WithoutCancel(ctx), r.ID, branch, noCommit); ferr != nil {
			logWarn("branch not recorded", r.ID, ferr)
		}
	}
	if err != nil {
		return core.Commit{}, err
	}
	say(log, core.Tf("Got version %s", "%s sürümü alındı", short(c.SHA)))
	if log != nil {
		_, _ = fmt.Fprintf(log, "  %s (%s)\n", c.Message, c.Author)
	}
	if note.submodules {
		say(log, core.T(
			"Note: this repository uses Git submodules. Gocker does not download them, so their folders are empty.",
			"Not: bu depo Git alt modülleri (submodule) kullanıyor. Gocker onları indirmez, bu yüzden klasörleri boş kalır."))
	}
	if note.lfs {
		say(log, core.T(
			"Note: this repository keeps large files in Git LFS. Gocker does not download them; small placeholder files are in their place.",
			"Not: bu depo büyük dosyaları Git LFS'te tutuyor. Gocker onları indirmez; yerlerinde küçük yer tutucu dosyalar bulunur."))
	}
	if note.hidden {
		say(log, noteHidden)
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

// download puts one commit into dir. Before the code is fetched, seen is told the newest commit of the
// branch, or the wanted one when the newest did not have to be looked up.
func (s *Service) download(ctx context.Context, r core.Repo, branch, sha, dir string, o treeOptions, seen func(head string)) (c core.Commit, note treeNotes, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return c, note, errDiskWrite.With(err)
	}
	if list, err := os.ReadDir(dir); err != nil || len(list) > 0 {
		return c, note, errors.Join(fmt.Errorf("checkout folder %s is not empty", dir), err)
	}
	token, git, err := s.reach(ctx, r)
	if err != nil {
		return c, note, err
	}
	if r.Provider != providerGitHub {
		c, note, err = git.clone(ctx, r.CloneURL, branch, sha, dir, seen)
		s.noteAccount(ctx, r.AccountID, err)
		return c, note, err
	}
	if token != "" {
		if r, _, err = s.sameRepo(ctx, r, token); err != nil {
			s.noteAccount(ctx, r.AccountID, err)
			return c, note, err
		}
	}
	c, head, err := s.resolve(ctx, r, token, branch, sha)
	if err != nil {
		s.noteAccount(ctx, r.AccountID, err)
		return c, note, err
	}
	s.noteAccount(ctx, r.AccountID, nil)
	seen(head)
	ctx, cancel := context.WithTimeout(ctx, downloadTime)
	defer cancel()
	body, err := s.gh.archive(ctx, token, r.FullName, c.SHA)
	if err != nil {
		return c, note, err
	}
	defer body.Close()
	quiet := time.AfterFunc(stallTime, cancel)
	defer quiet.Stop()
	note, err = extract(&alive{r: body, t: quiet}, dir, o)
	if err != nil && errors.Is(context.Cause(ctx), context.Canceled) && errors.Is(err, errTreeDamaged) {
		err = errTreeDamaged.With(errors.New("canceled, or no data for a minute"))
	}
	return c, note, err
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

// resolve finds the commit to download on GitHub and makes sure it belongs to the branch.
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
	newest, err := s.gh.commit(ctx, token, r.FullName, "heads/"+branch)
	if st := apiStatus(err); st == 404 || st == 422 {
		if token == "" { // with an account we have just seen that the repository is there
			if _, rerr := s.gh.repo(ctx, token, r.FullName); rerr != nil {
				return c, "", rerr
			}
		}
		return c, "", errBranchMissing(branch).With(err)
	}
	if err != nil || sha == "" || sha == newest.SHA {
		return newest, newest.SHA, err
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
