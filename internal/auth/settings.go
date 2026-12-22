package auth

import (
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	settingsKey    = "auth.security"
	maxSessionDays = 90
)

// Who must use 2FA.
const (
	twoFactorOff      = "off"
	twoFactorAdmins   = "admins"
	twoFactorEveryone = "everyone"
)

type securitySettings struct {
	RequireTwoFactor string `json:"requireTwoFactor"`
	CheckBreaches    bool   `json:"checkBreaches"`
	SessionDays      int    `json:"sessionDays"`
}

var defaultSettings = securitySettings{RequireTwoFactor: twoFactorOff, SessionDays: 14}

func (s *securitySettings) sessionLife() time.Duration {
	return time.Duration(s.SessionDays) * 24 * time.Hour
}

// mustEnable reports whether somebody has to turn on 2FA before doing anything else.
// "admins" means the roles that may do everything: owner and admin. On a panel that is open to the internet
// they always need it, because then a password is all that stands between a stranger and the machine.
func (s *Service) mustEnable(caps []core.Cap, twoFactor bool) bool {
	if twoFactor {
		return false
	}
	who := s.settings.Load().RequireTwoFactor
	return who == twoFactorEveryone ||
		slices.Contains(caps, core.CapAll) && (who == twoFactorAdmins || s.opt.Public != nil && s.opt.Public())
}

func (s *Service) getSettings(c *gin.Context) { httpx.OK(c, s.settings.Load()) }

func (s *Service) putSettings(c *gin.Context) {
	var in securitySettings
	if !httpx.Bind(c, &in) {
		return
	}
	if !slices.Contains([]string{twoFactorOff, twoFactorAdmins, twoFactorEveryone}, in.RequireTwoFactor) {
		httpx.Fail(c, core.Bad("requireTwoFactor", "bad_value", core.T("Choose who needs two-step sign-in: nobody, admins or everyone.", "İki adımlı girişin kimler için zorunlu olduğunu seçin: hiç kimse, yöneticiler ya da herkes.")))
		return
	}
	if in.SessionDays < 1 || in.SessionDays > maxSessionDays {
		httpx.Fail(c, core.Bad("sessionDays", "bad_value", core.T("Choose a number of days between 1 and 90.", "1 ile 90 arasında bir gün sayısı seçin.")))
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if _, err := s.caller(c.Request.Context(), s.store.DB, httpx.User(c), core.CapSettings); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := s.store.SetSetting(c.Request.Context(), settingsKey, in); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.settings.Store(&in)
	s.store.Record(c.Request.Context(), httpx.User(c), "settings.security", "settings", "security",
		map[string]any{"requireTwoFactor": in.RequireTwoFactor, "checkBreaches": in.CheckBreaches, "sessionDays": in.SessionDays})
	httpx.OK(c, in)
}
