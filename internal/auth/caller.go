package auth

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Rights are read when the headers of a request arrive, but its body may take another minute and a live stream goes
// on for hours. Somebody who is about to lose their rights could hold requests open and finish them afterwards.
// Still answers for every module; the changes in this package also start with caller, inside their transaction.

// httpx looks for this interface at run time, so a wrong signature would go unnoticed.
var _ httpx.Rechecker = (*Service)(nil)

// Still implements httpx.Rechecker.
func (s *Service) Still(ctx context.Context, p *core.Principal) bool {
	var now access
	var err error
	if p.TokenID != "" {
		now, err = s.loadToken(ctx, `t.id = ?`, p.TokenID)
	} else {
		now, err = s.loadSession(ctx, s.store.DB, p.SessionID)
	}
	if err == nil && !s.twoFactorMet(ctx, now) { // before loadRights, as in Authenticate: a key for some apps has no capabilities after it
		return false
	}
	if err == nil {
		err = s.loadRights(ctx, now)
	}
	if err != nil {
		if !errors.Is(err, core.ErrUnauthorized) && ctx.Err() == nil {
			slog.Error("rights not read again", "err", err)
		}
		return false
	}
	return now.p.RoleID == p.RoleID && slices.Equal(now.p.Caps, p.Caps) && slices.Equal(now.p.Grants, p.Grants)
}

// caller reads the signed-in person again, as the first step of the write transaction that makes their change:
// their session must still be there, and the rights that count are the ones in the result.
func (s *Service) caller(ctx context.Context, q querier, u *core.Principal, need ...core.Cap) (*core.Principal, error) {
	a, err := s.loadSession(ctx, q, u.SessionID)
	if err != nil {
		return nil, err
	}
	for _, c := range need {
		if !a.p.Can(c) {
			return nil, core.ErrForbidden
		}
	}
	a.p.IP = u.IP
	return a.p, loadGrants(ctx, q, a.p)
}
