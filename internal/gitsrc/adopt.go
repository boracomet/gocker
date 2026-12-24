package gitsrc

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
)

// An app that comes over from another panel runs already, with the image that panel made. Its repository is connected
// too, so that its next versions are made here. The key the other panel read it with goes on working for that.

var noteNoAccess = core.T(
	"The app runs, but new versions need access to its repository: open the page “Code” and let Gocker read it.",
	"Uygulama çalışıyor, ancak yeni sürümler için deposuna erişim gerekiyor: “Kodlar” sayfasını açıp Gocker'ın depoyu okumasına izin verin.")

// Adopt connects the repository an app of another panel comes from. key is the private key that panel used for it, ""
// when there is none. A repository that cannot be read is connected all the same, and note says what is left to do.
func (s *Service) Adopt(ctx context.Context, p *core.Principal, address, branch, key string) (repoID string, note core.Text, err error) {
	a, err := parseAddress(address)
	if err != nil {
		return "", note, err
	}
	if checkBranch(branch) != nil {
		branch = "main" // only a guess, until the repository can be asked
	}
	if id, note, err := s.connected(ctx, p, a.URL, branch); id != "" || err != nil {
		return id, note, err
	}
	if !p.Can(core.CapReposManage) {
		return "", note, core.ErrForbidden
	}
	private, public := importKey(key)
	r, remote, host, err := s.findAny(ctx, a, private)
	switch {
	case ctx.Err() != nil:
		return "", note, ctx.Err()
	case errors.Is(err, errPrivateAddress): // the form for new repositories refuses it, too
		return "", note, err
	case err == nil && !samePlace(r.CloneURL, a.URL): // it was renamed, and may be here under its new name
		if id, note, err := s.connected(ctx, p, r.CloneURL, branch); id != "" || err != nil {
			return id, note, err
		}
	case err != nil:
		note = noteNoAccess
		r = core.Repo{Provider: a.Provider, FullName: a.FullName, CloneURL: a.URL, DefaultBranch: branch, Private: isSSH(a.URL)}
		if errors.Is(err, errKeyRefused) {
			private = "" // it gets a new key, which a person can add on the server
		}
	}
	ctx = context.WithoutCancel(ctx)
	v, aerr := s.attach(ctx, p, r, remote)
	if errors.Is(aerr, errRepoExists) { // another app of the same repository was faster
		if id, note, err := s.connected(ctx, p, r.CloneURL, branch); id != "" || err != nil {
			return id, note, err
		}
	}
	if aerr != nil {
		return "", note, aerr
	}
	switch {
	case isSSH(r.CloneURL) && private != "":
		problem := core.Text{}
		if host == "" {
			problem = errKeyWaits.Message
		}
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET key_enc=?, public_key=?, host_key=?, last_error=? WHERE id=?`,
			s.store.Box.Seal(keyScope(v.ID), private), public, host, packText(problem), v.ID); err != nil {
			return "", note, errors.Join(err, s.removeRepo(ctx, v.ID))
		}
		s.audit.Record(ctx, p, "repo.key.import", core.GrantRepo, v.ID, map[string]any{"name": r.FullName, "server": fingerprint(host)})
	case err != nil && !isSSH(r.CloneURL):
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE repos SET last_error=? WHERE id=?`, packText(asText(err)), v.ID); err != nil {
			logWarn("state of a new repository not saved", v.ID, err)
		}
	}
	return v.ID, note, nil
}

// connected finds a repository that is here already, whichever way its address is written.
func (s *Service) connected(ctx context.Context, p *core.Principal, address, branch string) (id string, note core.Text, err error) {
	all, err := s.repos(ctx)
	if err != nil {
		return "", note, err
	}
	hidden := false
	for _, r := range all {
		switch {
		case !samePlace(r.CloneURL, address):
			continue
		case p.RepoLevel(r.ID) < core.LevelUse:
			hidden = true
			continue
		case r.problem.IsZero():
			return r.ID, core.Text{}, nil
		}
		if _, err := s.remoteHeads(ctx, r.Repo, []string{branch}, &repoState{}); err == nil {
			return r.ID, core.Text{}, nil
		}
		id, note = r.ID, noteNoAccess // unless it is here a second time, in a way that works
	}
	if id == "" && hidden {
		err = errRepoExists
	}
	return id, note, err
}

// findAny tries every way to read a repository: as anybody, with the accounts that are connected here, and over SSH
// with key. host is the server that took the key.
func (s *Service) findAny(ctx context.Context, a address, key string) (r core.Repo, remote, host string, err error) {
	open, over := a, a // the same repository over HTTPS and over SSH
	if p, ok := splitSSH(a.URL); ok {
		open = address{}
		if p.port == "22" { // else the server is an unusual one, and nobody knows its port for HTTPS
			open, _ = parseAddress((&url.URL{Scheme: "https", Host: inURL(p.host), Path: "/" + strings.TrimPrefix(p.path, "/")}).String())
		}
	} else if u, uerr := url.Parse(a.URL); uerr == nil {
		over, _ = parseSSH("git@" + inURL(u.Hostname()) + ":" + strings.TrimPrefix(u.Path, "/"))
	}
	err = errKeyRefused
	if open.URL != "" {
		if r, err = s.findByAddress(ctx, open.URL); err == nil {
			return r, "", "", nil
		}
		if open.Provider == providerGitHub {
			if r, remote, ok := s.findOnGitHub(ctx, open.FullName); ok {
				return r, remote, "", nil
			}
		}
	}
	if key == "" || over.URL == "" || ctx.Err() != nil {
		if isSSH(a.URL) && !errors.Is(err, errPrivateAddress) {
			err = errKeyRefused
		}
		return r, "", "", err
	}
	l, kerr := s.git.as(access{key: key, met: &host}).refs(ctx, over.URL)
	if kerr == nil {
		r = core.Repo{Provider: over.Provider, FullName: over.FullName, CloneURL: over.URL, Private: true}
		if r.DefaultBranch, kerr = mainBranch(l); kerr == nil {
			return r, "", host, nil
		}
	}
	if isSSH(a.URL) {
		err = kerr // about the address as it was given
	}
	return r, "", "", err
}

// findOnGitHub looks for a private repository with the GitHub accounts that are connected.
func (s *Service) findOnGitHub(ctx context.Context, full string) (r core.Repo, remote string, ok bool) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM git_accounts WHERE provider=? ORDER BY created_at, id`, providerGitHub)
	if err != nil {
		return r, "", false
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Close()
	for _, id := range ids {
		if r, remote, err = s.findOnAccount(ctx, id, full); err == nil {
			return r, remote, true
		}
	}
	return r, "", false
}

// importKey reads a private key in PEM or OpenSSH form. One that cannot be used, or that has a password, gives "".
func importKey(raw string) (private, public string) {
	private = strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n")) + "\n"
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil { // not logged: nothing of a key belongs in a log
		return "", ""
	}
	return private, hostKeyLine(signer.PublicKey())
}

func inURL(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// samePlace tells whether two checked addresses mean the same repository. HTTPS and SSH have ports of their own, so
// those count only between two of a kind.
func samePlace(a, b string) bool {
	ah, ap, an := placeOf(a)
	bh, bp, bn := placeOf(b)
	return an != "" && an == bn && ah == bh && (ap == bp || isSSH(a) != isSSH(b))
}

func placeOf(address string) (host, port, name string) {
	var path string
	if p, ok := splitSSH(address); ok {
		host, port, path = p.host, p.port, p.path
	} else if u, err := url.Parse(address); err == nil {
		host, port, path = u.Hostname(), u.Port(), u.Path
	}
	path = strings.TrimPrefix(strings.TrimPrefix(path, "/"), "~/")
	return strings.ToLower(host), port, strings.ToLower(strings.TrimSuffix(strings.TrimRight(path, "/"), ".git"))
}
