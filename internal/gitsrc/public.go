package gitsrc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Public repositories on GitHub that no account belongs to. GitHub's API answers 60 questions an hour for an address,
// which others may share, so everything that Git itself can tell is asked there. The program git brings the code. Where
// it is missing, the archive that GitHub offers on its website does, and the API only adds the words of a commit.

// clonePublic puts one commit into dir, which must be empty.
func (s *Service) clonePublic(ctx context.Context, r core.Repo, branch, sha, dir string, o treeOptions, seen func(head string)) (core.Commit, piece, error) {
	known, err := s.heads(ctx, r.ID)
	if err != nil {
		return core.Commit{}, piece{}, err
	}
	head := ""
	c, note, err := s.git.clone(ctx, r.CloneURL, branch, sha, dir, func(h string) { head = h; seen(h) })
	if err == nil {
		return c, piece{url: note.from, sha: c.SHA, note: note, git: s.git}, nil
	}
	older := sha != "" && head != "" && sha != head
	switch {
	case ctx.Err() != nil:
		return c, piece{}, err
	case gitUnusable(err):
	case older && errors.Is(err, errTreeTooBig): // the way back to it may be long, not the version itself
	case older && known[branch] == sha && errors.Is(err, errCommitGone(sha, branch)): // it was the newest a moment ago
	default:
		return c, piece{}, err
	}
	logWarn("code not read with git, taking the archive", r.FullName, err)
	if err := emptyFolder(dir); err != nil {
		return core.Commit{}, piece{}, err
	}
	return s.unpackPublic(ctx, r, branch, sha, known[branch], dir, o, seen)
}

// unpackPublic does the same without the program git. known is the commit that was the newest of the branch before.
func (s *Service) unpackPublic(ctx context.Context, r core.Repo, branch, sha, known, dir string, o treeOptions, seen func(head string)) (c core.Commit, p piece, err error) {
	l, err := s.git.refs(ctx, r.CloneURL, branch)
	if err != nil {
		return c, p, err
	}
	a, err := parseAddress(l.URL)
	if err != nil || a.Provider != providerGitHub {
		return c, p, errGitHubOdd.With(errors.New("the repository is not on GitHub any more"))
	}
	head := l.Branches[branch]
	if head == "" {
		return c, p, errBranchMissing(branch)
	}
	seen(head)
	if sha == "" {
		sha = head
	}
	if sha != head && sha != known {
		if strings.HasPrefix(branch, core.TagRef) {
			return c, p, errCommitGone(sha, branch)
		}
		if ok, err := s.gh.contains(ctx, "", a.FullName, branch, sha); err != nil {
			return c, p, err
		} else if !ok {
			return c, p, errCommitGone(sha, branch)
		}
	}
	if c, err = s.gh.commit(ctx, "", a.FullName, sha); ctx.Err() != nil {
		return c, p, ctx.Err()
	} else if err != nil {
		logWarn("words of a commit not read", a.FullName, err)
		c = core.Commit{SHA: sha}
	}
	note, err := s.unpackArchive(ctx, a.URL, sha, dir, o, errCommitGone(sha, branch))
	return c, piece{url: a.URL, sha: sha, note: note, github: a.FullName, git: s.git}, err
}

// unpackArchive writes the files of one commit of a public repository into dir. gone is the answer when it is not there.
func (s *Service) unpackArchive(ctx context.Context, repoURL, sha, dir string, o treeOptions, gone *core.Error) (treeNotes, error) {
	return unpack(ctx, dir, o, func(ctx context.Context) (io.ReadCloser, error) { return s.git.archive(ctx, repoURL, sha, gone) })
}

// archive opens the .tar.gz of one commit where GitHub's website has it, which is no question to the API.
func (g *gitHost) archive(ctx context.Context, repoURL, sha string, gone *core.Error) (io.ReadCloser, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(repoURL, ".git")+"/archive/"+sha+".tar.gz", nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", userAgent)
	client := http.Client{Transport: g.client.Transport, CheckRedirect: keepToServer}
	resp, err := client.Do(r)
	if err != nil {
		return nil, unreachable(ctx, withoutURL(err))
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	_ = resp.Body.Close()
	cause := fmt.Errorf("archive: status %d", resp.StatusCode)
	switch st := resp.StatusCode; {
	case st == http.StatusNotFound:
		return nil, gone.With(cause)
	case st == http.StatusTooManyRequests || st >= 500:
		return nil, errGitHubDown.With(cause)
	}
	return nil, errGitHubOdd.With(cause)
}

// gitUnusable tells whether the program git is missing or did not do its work, so that another way may still lead there.
func gitUnusable(err error) bool {
	return errors.Is(err, errGitMissing) || errors.Is(err, errOldGit) || errors.Is(err, errGitFailed)
}

func emptyFolder(dir string) error {
	list, err := os.ReadDir(dir)
	for _, e := range list {
		err = errors.Join(err, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	if err != nil {
		return errDiskWrite.With(err)
	}
	return nil
}
