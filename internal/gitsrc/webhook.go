package gitsrc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	hookPath      = "/hooks/git/"
	maxHookBody   = 5 << 20
	hookReaders   = 4  // bodies in memory at the same time
	hookStrangers = 2  // the same for addresses that belong to no webhook
	hookPerSender = 2  // of each, for one network address
	hookQueue     = 64 // pushes waiting for a worker
	hookWorkers   = 2
	hookReadTime  = 15 * time.Second
	hookWorkTime  = 2 * time.Minute
)

// pushJob is a push GitHub told us about, already verified.
type pushJob struct{ repoID, branch, before, after string }

var (
	errHookBusy = core.Unavailable("busy", core.T(
		"Gocker is busy right now. It will find the new version by itself at the next check.",
		"Gocker şu anda meşgul. Yeni sürümü bir sonraki kontrolde kendisi bulacak."))
	errHookTooBig = &core.Error{Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Message: core.T(
		"This message is larger than Gocker accepts (5 MB). That is fine: Gocker will find the new version by itself at the next check.",
		"Bu mesaj Gocker'ın kabul ettiğinden büyük (5 MB). Sorun değil: Gocker yeni sürümü bir sonraki kontrolde kendisi bulacak.")}
)

// HookHandler serves POST /hooks/git/:repoId for GitHub. It must be reachable from the internet,
// so it answers strangers the same way whatever they try.
func (s *Service) HookHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.receiveHook(w, r); err != nil {
			var e *core.Error
			if !errors.As(err, &e) {
				slog.Error("git: webhook failed", "err", err)
				e = errHookBusy
			}
			answer(w, e.Status, gin.H{"error": gin.H{"code": e.Code, "message": e.Message}})
			return
		}
		answer(w, http.StatusOK, gin.H{"ok": true})
	})
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) receiveHook(w http.ResponseWriter, r *http.Request) error {
	id, ok := strings.CutPrefix(r.URL.Path, hookPath)
	sent, err := hex.DecodeString(strings.TrimPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256="))
	if !ok || r.Method != http.MethodPost || id == "" || len(id) > 64 || err != nil || len(sent) != sha256.Size {
		return core.ErrNotFound
	}
	if r.ContentLength > maxHookBody {
		return errHookTooBig
	}
	secret, known, err := s.hookSecret(r.Context(), id)
	if err != nil {
		return err
	}
	// People who know no webhook must not be able to take the places of real pushes by sending slowly.
	pool, size := &s.strangers, hookStrangers
	if known {
		pool, size = &s.bodies, hookReaders
	}
	from := sender(r.RemoteAddr)
	if !pool.take(from, size) {
		return errHookBusy
	}
	defer pool.give(from)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(hookReadTime)) // a slow sender must not hold the place
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return errHookTooBig
	} else if err != nil {
		return core.ErrNotFound.With(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(mac.Sum(nil), sent) || !known {
		return core.ErrNotFound
	}
	if r.Header.Get("X-GitHub-Event") != "push" {
		return nil // "ping" and everything else needs no work
	}
	return s.receivePush(id, body)
}

// hookSecret returns the secret of a repository's webhook. When there is none, the message goes through the
// same steps with a throw-away secret.
func (s *Service) hookSecret(ctx context.Context, id string) (secret string, known bool, err error) {
	repo, err := s.repo(ctx, id)
	switch {
	case errors.Is(err, core.ErrNotFound) || (err == nil && (!repo.WebhookOn || repo.hookEnc == "")):
		return core.NewSecret(32), false, nil
	case err != nil:
		return "", false, err
	}
	secret, err = s.store.Box.Open(hookScope(id), repo.hookEnc)
	return secret, err == nil, err
}

// places counts the messages that are being received, in total and per sender.
type places struct {
	mu   sync.Mutex
	all  int
	from map[string]int
}

// take reports whether there is a place among size. If so, give must follow.
func (p *places) take(from string, size int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.all >= size || (from != "" && p.from[from] >= hookPerSender) {
		return false
	}
	if p.from == nil {
		p.from = map[string]int{}
	}
	p.all++
	p.from[from]++
	return true
}

func (p *places) give(from string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all--
	if p.from[from]--; p.from[from] == 0 {
		delete(p.from, from)
	}
}

// sender is the network address behind a connection. One customer usually gets a whole /64 of IPv6 addresses.
// "" means many senders: a private address belongs to a tunnel or proxy that passes on everybody's messages.
func sender(remote string) string {
	a, err := netip.ParseAddrPort(remote)
	if err != nil {
		return remote
	}
	ip := a.Addr().Unmap().WithZone("")
	if ip.IsLoopback() || ip.IsPrivate() {
		return ""
	}
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

func (s *Service) receivePush(repoID string, body []byte) error {
	var p struct {
		Ref     string `json:"ref"`
		Before  string `json:"before"`
		After   string `json:"after"`
		Deleted bool   `json:"deleted"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return core.Bad("", "bad_json", core.T("This message could not be read.", "Bu mesaj okunamadı.")).With(err)
	}
	branch, ok := strings.CutPrefix(p.Ref, headsPrefix)
	if !ok || p.Deleted || !validSHA(p.After) || strings.Trim(p.After, "0") == "" || checkBranch(branch) != nil {
		return nil // a tag, or a branch that was deleted
	}
	select {
	case s.jobs <- pushJob{repoID: repoID, branch: branch, before: p.Before, after: p.After}:
		return nil
	default:
		s.lookAgain(s.state(repoID), true)
		return errHookBusy
	}
}

func (s *Service) hookWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-s.jobs:
			jctx, cancel := context.WithTimeout(ctx, hookWorkTime)
			if err := s.handlePush(jctx, j); err != nil && ctx.Err() == nil {
				logWarn("push not handled", j.repoID, err)
				s.lookAgain(s.state(j.repoID), true)
			}
			cancel()
		}
	}
}

// handlePush deploys what a push changed. When the push continues from the commit we know, it is
// taken as it is. Otherwise (a repeated, late or skipped message) GitHub is asked what is newest,
// so an old message can never bring back an old version.
func (s *Service) handlePush(ctx context.Context, j pushJob) error {
	st := s.state(j.repoID)
	if err := st.lock(ctx); err != nil {
		return err
	}
	defer st.unlock()
	r, err := s.repo(ctx, j.repoID)
	if errors.Is(err, core.ErrNotFound) {
		s.forget(j.repoID)
		return nil
	} else if err != nil {
		return err
	}
	known, err := s.heads(ctx, j.repoID)
	if err != nil || known[j.branch] == j.after {
		return err
	}
	apps, err := s.store.AppsByRepo(ctx, j.repoID)
	if err != nil {
		return err
	}
	used := false
	for _, a := range apps {
		used = used || (follows(a) && branchOf(a, r.Repo) == j.branch)
	}
	if !used {
		return nil
	}
	q := checkRequest{trigger: core.TriggerPush, branch: j.branch}
	if known[j.branch] == "" || known[j.branch] != j.before || s.deploys() == nil {
		_, err := s.check(ctx, st, j.repoID, q)
		return err
	}
	ctx = context.WithoutCancel(ctx)
	won, got, err := s.advance(ctx, r.Repo, j.branch, j.before, j.after, q)
	if err != nil || !won {
		return err
	}
	// GitHub's API can lag behind its own webhooks for a moment; asking right away could look like a step back.
	delete(st.cache, j.branch)
	s.mu.Lock()
	if next := s.now().Add(afterPushWait); st.nextAt.Before(next) {
		st.nextAt = next
	}
	s.mu.Unlock()
	if got.waiting { // only a look at all branches may say that nobody waits any more
		s.lookAgain(st, true)
	}
	s.finishCheck(ctx, j.repoID, got.problem)
	return nil
}

// webhookInfo is the part of GET /repos/:id that explains the webhook.
type webhookInfo struct {
	URL       string    `json:"url"`
	Reachable bool      `json:"reachable"`
	Help      core.Text `json:"help"`
}

func (s *Service) webhookInfo(r repoRow) webhookInfo {
	base := s.hookBase()
	info := webhookInfo{Reachable: base != ""}
	if base != "" {
		info.URL = base + hookPath + r.ID
	}
	self := core.T(
		"The automatic check is off, so nothing tells Gocker about new versions. Turn it on, or deploy by hand.",
		"Otomatik kontrol kapalı, bu yüzden Gocker yeni sürümlerden haberdar olmaz. Onu açın ya da elle yayınlayın.")
	if r.PollSeconds > 0 {
		en, tr := everyText(r.PollSeconds)
		self = core.Text{EN: "Gocker checks the branch " + en + " by itself, so nothing else is needed.", TR: "Gocker dalı " + tr + " kendisi kontrol eder, başka bir şey yapmanız gerekmez."}
	}
	first := core.Text{}
	switch {
	case r.Provider != providerGitHub || r.AccountID == "":
		first = core.T("A webhook needs a GitHub repository connected through your account.", "Webhook için hesabınız üzerinden bağlanmış bir GitHub deposu gerekir.")
	case base == "":
		first = core.T("GitHub cannot reach this panel from the internet, and that is fine.", "GitHub bu panele internetten ulaşamıyor ve bu bir sorun değil.")
	case r.WebhookOn && r.hookURL != info.URL:
		first = core.T("The address of this panel has changed, but GitHub still calls the old one. Turn the webhook off and on again.", "Bu panelin adresi değişti ama GitHub hâlâ eskisini arıyor. Webhook'u kapatıp yeniden açın.")
	case r.WebhookOn:
		info.Help = core.T("GitHub tells Gocker about every push right away, so your apps are updated within seconds.", "GitHub her gönderimi (push) Gocker'a hemen bildirir; uygulamalarınız saniyeler içinde güncellenir.")
		return info
	default:
		first = core.T("You can let GitHub tell Gocker about every push right away. This is optional.", "GitHub'ın her gönderimi (push) Gocker'a hemen bildirmesini sağlayabilirsiniz. Bu isteğe bağlıdır.")
	}
	info.Help = core.Text{EN: first.EN + " " + self.EN, TR: first.TR + " " + self.TR}
	return info
}

func everyText(seconds int) (en, tr string) {
	switch {
	case seconds == 60:
		return "every minute", "her dakika"
	case seconds < 60:
		return "every " + itoa(seconds) + " seconds", "her " + itoa(seconds) + " saniyede bir"
	}
	return "every " + itoa(seconds/60) + " minutes", "her " + itoa(seconds/60) + " dakikada bir"
}

func (s *Service) createWebhook(c *gin.Context, r repoRow) {
	ctx := c.Request.Context()
	base := s.hookBase()
	if r.Provider != providerGitHub || r.AccountID == "" || base == "" {
		httpx.Fail(c, core.Conflict("webhook_not_possible", s.webhookInfo(r).Help))
		return
	}
	st := s.state(r.ID)
	if err := st.lock(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	defer st.unlock()
	r, err := s.repo(ctx, r.ID) // it may have changed while we waited
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	token, err := s.repoToken(ctx, r.Repo)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if r.Repo, _, err = s.sameRepo(ctx, r.Repo, token); err != nil { // GitHub changes nothing under an old name
		httpx.Fail(c, err)
		return
	}
	address := base + hookPath + r.ID
	// From here GitHub is changed: finish even when the browser goes away.
	ctx = context.WithoutCancel(ctx)
	if r.hookID != "" {
		if err := s.gh.deleteHook(ctx, token, r.FullName, r.hookID); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	// The secret is stored first, so GitHub's first message ("ping") can already be verified.
	secret := core.NewSecret(32)
	sealed := s.store.Box.Seal(hookScope(r.ID), secret)
	if err := s.setHook(ctx, r.ID, true, "", sealed, address); err != nil {
		httpx.Fail(c, err)
		return
	}
	id, err := s.gh.createHook(ctx, token, r.FullName, address, secret)
	if err == nil {
		if err = s.setHook(ctx, r.ID, true, id, sealed, address); err != nil {
			if derr := s.gh.deleteHook(ctx, token, r.FullName, id); derr != nil {
				logWarn("webhook left on GitHub", r.ID, derr)
			}
		}
	}
	if err != nil {
		if serr := s.setHook(ctx, r.ID, false, "", "", ""); serr != nil {
			logWarn("webhook state not saved", r.ID, serr)
		}
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "repo.webhook.create", core.GrantRepo, r.ID, map[string]any{"name": r.FullName})
	httpx.OK(c, nil)
}

var errHookLeft = core.Conflict("webhook_left_on_github", core.T(
	"Gocker no longer listens to this webhook, but could not remove it from GitHub. Please delete it there: open the repository → Settings → Webhooks.",
	"Gocker bu webhook'u artık dinlemiyor ama GitHub'dan kaldıramadı. Lütfen orada silin: depoyu açın → Settings → Webhooks."))

func (s *Service) removeWebhook(c *gin.Context, r repoRow) {
	ctx := c.Request.Context()
	st := s.state(r.ID)
	if err := st.lock(ctx); err != nil {
		httpx.Fail(c, err)
		return
	}
	defer st.unlock()
	r, err := s.repo(ctx, r.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !r.WebhookOn {
		httpx.OK(c, nil)
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.setHook(ctx, r.ID, false, "", "", ""); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit.Record(ctx, httpx.User(c), "repo.webhook.delete", core.GrantRepo, r.ID, map[string]any{"name": r.FullName})
	if err := s.dropRemoteHook(ctx, r); err != nil {
		httpx.Fail(c, errHookLeft.With(err))
		return
	}
	httpx.OK(c, nil)
}

func (s *Service) dropRemoteHook(ctx context.Context, r repoRow) error {
	if r.hookID == "" {
		return nil
	}
	token, err := s.repoToken(ctx, r.Repo)
	if err != nil {
		return err
	}
	return s.gh.deleteHook(ctx, token, r.FullName, r.hookID)
}
