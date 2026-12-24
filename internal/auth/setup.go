package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

func (s *Service) setupFile() string { return filepath.Join(s.opt.DataDir, "setup-token") }

// SetupToken returns the one-time token that lets somebody create the first owner. It is made on first use and
// kept in a file only this account can read. needed is false, and the file is removed, once there is a user.
func (s *Service) SetupToken(ctx context.Context) (token string, needed bool, err error) {
	done, err := anyUsers(ctx, s.store.DB)
	if err != nil {
		return "", false, err
	}
	if done {
		s.removeSetupFile()
		return "", false, nil
	}
	token, err = s.readSetupFile()
	if errors.Is(err, os.ErrNotExist) {
		token = core.NewSecret(secretBytes)
		if err = writeNew(s.setupFile(), token); errors.Is(err, os.ErrExist) {
			// Another process was faster; its token is the valid one.
			token, err = s.readSetupFile()
		}
	}
	return token, err == nil, err
}

func (s *Service) readSetupFile() (string, error) {
	b, err := os.ReadFile(s.setupFile())
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(b))
	if len(token) != secretLen {
		// Half written or edited: a short token would be easy to guess.
		if err := os.Remove(s.setupFile()); err != nil {
			return "", err
		}
		return "", os.ErrNotExist
	}
	return token, nil
}

func writeNew(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text + "\n")
	return errors.Join(err, f.Close())
}

func (s *Service) removeSetupFile() {
	if err := os.Remove(s.setupFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("setup token file not removed", "err", err)
	}
}

func (s *Service) getSetup(c *gin.Context) {
	done, err := anyUsers(c.Request.Context(), s.store.DB)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"needed": !done})
}

// Newcomer lets somebody with the setup code go on, as long as nobody has an account here. Otherwise it answers the
// request itself.
func (s *Service) Newcomer(c *gin.Context, token string) bool {
	good, ok := s.allow(c, guardSetup, "")
	if !ok {
		return false
	}
	want, needed, err := s.SetupToken(c.Request.Context())
	if err == nil && !needed {
		err = errAlreadySetUp
	}
	if err == nil {
		got, expected := sha256.Sum256([]byte(strings.TrimSpace(token))), sha256.Sum256([]byte(want))
		if subtle.ConstantTimeCompare(got[:], expected[:]) != 1 {
			err = errSetupToken
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return false
	}
	good()
	return true
}

func (s *Service) postSetup(c *gin.Context) {
	var in struct {
		Token    string `json:"token"`
		Name     string `json:"name"`
		Email    string `json:"email"`
		Password string `json:"password"`
		Locale   string `json:"locale"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	if !s.Newcomer(c, in.Token) {
		return
	}
	ctx := c.Request.Context()
	p, err := s.newPerson(ctx, in.Email, in.Name, in.Password, in.Locale, core.RoleOwner)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	// The change is made even when the browser leaves now.
	ctx = context.WithoutCancel(ctx)
	err = s.store.Tx(ctx, func(tx *sql.Tx) error {
		// Write transactions run one after another, so of two requests at once the second one finds the first owner.
		if done, err := anyUsers(ctx, tx); err != nil {
			return err
		} else if done {
			return errAlreadySetUp
		}
		if err := insertPerson(ctx, tx, p); err != nil {
			return err
		}
		p, err = personByID(ctx, tx, p.id)
		return err
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.removeSetupFile()
	s.recordOwn(ctx, p.principal(c.RemoteIP()), "setup.complete", nil)
	s.signIn(c, p, bySetup)
}

// newPerson checks what somebody typed for a new account and hashes the password. It does not store anything.
func (s *Service) newPerson(ctx context.Context, email, name, password, locale, roleID string) (p person, err error) {
	if email, err = validEmail(email); err != nil {
		return p, err
	}
	if name, err = validName(name); err != nil {
		return p, err
	}
	if locale, err = validLocale(locale); err != nil {
		return p, err
	}
	hash, err := s.newPassword(ctx, password, email, name)
	if err != nil {
		return p, err
	}
	now := s.now().UnixMilli()
	return person{id: core.NewID("usr"), email: email, name: name, locale: locale, passwordHash: hash, roleID: roleID, createdAt: now, changedAt: now}, nil
}
