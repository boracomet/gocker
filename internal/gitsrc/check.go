package gitsrc

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	tick          = 10 * time.Second // how often Run looks for repositories that are due
	checksAtOnce  = 4
	longestPause  = time.Hour // between checks of a repository that keeps failing
	afterPushWait = 30 * time.Second
)

// repoState is what is remembered about a repository between two checks. It is lost on a
// restart, which costs one full request per branch.
type repoState struct {
	busy chan struct{} // holds one value while a check or a webhook change runs

	// guarded by Service.mu
	nextAt   time.Time
	failures int
	again    bool // an app still waits for a new version: look again soon, even when the timer is off
	changed  bool // the interval was changed: a check that began before must not plan with the old one

	// guarded by busy
	cache map[string]cachedHead
}

func (s *Service) state(id string) *repoState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.states[id]
	if st == nil {
		st = &repoState{busy: make(chan struct{}, 1), cache: map[string]cachedHead{}}
		s.states[id] = st
	}
	return st
}

func (s *Service) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, id)
}

// checkSoon clears the pauses after an account was repaired.
func (s *Service) checkSoon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.states {
		st.nextAt, st.failures = time.Time{}, 0
	}
}

// newInterval drops the plan that was made with an older interval.
func (s *Service) newInterval(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.states[id]; st != nil {
		st.nextAt, st.failures, st.changed = time.Time{}, 0, true
	}
}

// lookAgain notes whether an app still waits for a new version and brings the next check forward if so.
func (s *Service) lookAgain(st *repoState, waiting bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st.again = waiting
	soon := s.now().Add(afterPushWait)
	if waiting && st.failures == 0 && (st.nextAt.IsZero() || st.nextAt.After(soon)) {
		st.nextAt = soon
	}
}

// lock waits for a running check of the same repository.
func (st *repoState) lock(ctx context.Context) error {
	select {
	case st.busy <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (st *repoState) tryLock() bool {
	select {
	case st.busy <- struct{}{}:
		return true
	default:
		return false
	}
}

func (st *repoState) unlock() { <-st.busy }

// Run checks branches and works on received webhooks until ctx ends.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	s.sweep.Do(s.removeLeftovers)
	s.TidyUploads(ctx)
	for range hookWorkers {
		wg.Go(func() { s.hookWorker(ctx) })
	}
	wg.Go(func() { s.followLoop(ctx) })
	wg.Go(func() { s.markLoop(ctx) })
	slots := make(chan struct{}, checksAtOnce)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.checkDue(ctx, &wg, slots)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type dueRepo struct {
	id   string
	poll time.Duration
}

// due lists the repositories that have something to update automatically and whose time has come.
func (s *Service) due(ctx context.Context) ([]dueRepo, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT r.id, r.poll_seconds, r.last_checked_at FROM repos r WHERE
		EXISTS (SELECT 1 FROM apps a WHERE a.repo_id = r.id AND a.source = ? AND a.auto_deploy = 1 AND a.desired = ?)`, core.SourceGit, core.StateRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.now()
	var out []dueRepo
	for rows.Next() {
		var id string
		var poll, last int64
		if err := rows.Scan(&id, &poll, &last); err != nil {
			return nil, err
		}
		d := dueRepo{id: id, poll: time.Duration(poll) * time.Second}
		s.mu.Lock()
		var next time.Time
		again := false
		if st := s.states[id]; st != nil {
			next, again = st.nextAt, st.again
		}
		s.mu.Unlock()
		if poll == 0 && !again {
			continue
		}
		if next.IsZero() {
			next = time.UnixMilli(last).Add(d.poll)
		}
		// A time far ahead means the clock was changed: look now instead of waiting for it.
		if !next.After(now) || next.After(now.Add(25*time.Hour)) {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

func (s *Service) checkDue(ctx context.Context, wg *sync.WaitGroup, slots chan struct{}) {
	if s.deploys() == nil {
		return
	}
	list, err := s.due(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("git: cannot list the repositories to check", "err", err)
		}
		return
	}
	for _, d := range list {
		st := s.state(d.id)
		if !st.tryLock() {
			continue // somebody is checking it right now
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			st.unlock()
			return
		}
		wg.Go(func() {
			defer func() { <-slots; st.unlock() }()
			_, err := s.check(ctx, st, d.id, checkRequest{trigger: core.TriggerPoll})
			s.schedule(st, d.poll, err)
		})
	}
}

// schedule sets the time of the next check: regular with a little spread so that repositories do
// not all ask in the same second, and further and further apart while a check keeps failing.
func (s *Service) schedule(st *repoState, poll time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.changed {
		st.changed = false
		if err == nil {
			return // the time of this check and the new interval give the next one
		}
	}
	if poll == 0 {
		poll = defaultPoll * time.Second // the timer is off; this is only about an app that still waits
	}
	now := s.now()
	wait := poll
	if err == nil {
		st.failures = 0
		if st.again {
			wait = min(wait, afterPushWait)
		}
	} else {
		st.failures++
		wait = max(poll, min(poll<<min(st.failures, 8), longestPause))
		if until := retryAfter(err); until.After(now.Add(wait)) {
			wait = until.Sub(now)
		}
	}
	st.nextAt = now.Add(wait + rand.N(poll/10+1))
}

type checkRequest struct {
	trigger string
	userID  string // "" = automatic
	branch  string // only this one; "" = all that apps use
	tag     string // look at the tags only, because this one is new
	manual  bool   // a person asked: also report branches that nothing is deployed from automatically
}

type movedBranch struct {
	Branch string `json:"branch"`
	SHA    string `json:"sha"`
}

type checkResult struct {
	Moved    []movedBranch `json:"moved"`
	Deployed int           `json:"deployed"`
}

func follows(a core.App) bool {
	return a.Source == core.SourceGit && a.AutoDeploy && a.Desired == core.StateRunning
}

func branchOf(a core.App, r core.Repo) string {
	if a.Branch == "" {
		return r.DefaultBranch
	}
	return a.Branch
}

// check asks for the newest commits and deploys what moved. The caller holds st.
func (s *Service) check(ctx context.Context, st *repoState, id string, q checkRequest) (checkResult, error) {
	res := checkResult{Moved: []movedBranch{}}
	if s.deploys() == nil { // recording a move now would lose its deployment
		return res, core.Unavailable("starting", core.T("Gocker is still starting. Please try again in a moment.", "Gocker henüz açılıyor. Lütfen birazdan tekrar deneyin."))
	}
	r, err := s.repo(ctx, id)
	if err != nil {
		return res, err
	}
	apps, err := s.store.AppsByRepo(ctx, id)
	if err != nil {
		return res, err
	}
	follow, lasting := map[string]bool{}, map[string]bool{} // branch → does an app follow it, and one that is no preview?
	var byTag []core.App
	for _, a := range apps {
		if a.TagPattern != "" {
			if (q.manual || follows(a)) && q.branch == "" && (q.tag == "" || fits(a.TagPattern, q.tag)) {
				byTag = append(byTag, a)
			}
			continue
		}
		if b := branchOf(a, r.Repo); q.tag == "" && (q.manual || follows(a)) && (q.branch == "" || q.branch == b) {
			follow[b] = follow[b] || follows(a)
			lasting[b] = lasting[b] || a.Preview.Of == ""
		}
	}
	var tags progress
	if len(byTag) > 0 {
		if tags, err = s.checkTags(ctx, r.Repo, byTag, q, &res); err != nil {
			if ctx.Err() == nil {
				s.finishCheck(ctx, id, asText(err))
			}
			return res, err
		}
		res.Deployed += tags.deployed
	}
	if len(follow) == 0 {
		if len(byTag) > 0 {
			if tags.waiting || q.tag == "" {
				s.lookAgain(st, tags.waiting)
			}
			s.finishCheck(ctx, id, tags.problem)
			return res, nil
		}
		if !q.manual {
			return res, nil
		}
		follow[r.DefaultBranch], lasting[r.DefaultBranch] = false, true // nothing to update, but the person learns whether the connection works
	}
	// Read what we know before asking: if a webhook changes it meanwhile, our answer is the older one and loses.
	known, err := s.heads(ctx, id)
	if err != nil {
		return res, err
	}
	names := make([]string, 0, len(follow))
	for b := range follow {
		names = append(names, b)
	}
	slices.Sort(names)
	fresh, err := s.remoteHeads(ctx, r.Repo, names, st)
	if err != nil {
		if ctx.Err() == nil {
			s.finishCheck(ctx, id, asText(err))
		}
		return res, err
	}
	// From here on changes are made; a closed browser tab must not leave them half done.
	ctx = context.WithoutCancel(ctx)
	problem, waiting := tags.problem, tags.waiting
	for _, b := range names {
		sha, was := fresh[b], known[b]
		if sha == "" {
			if lasting[b] { // else its request was just closed, and the preview goes too
				problem = errBranchMissing(b).Message
			}
			continue
		}
		moved := was != "" && was != sha
		if moved && !follow[b] {
			// Not recorded: no app was brought to this version.
			res.Moved = append(res.Moved, movedBranch{b, sha})
			continue
		}
		won, got, err := s.advance(ctx, r.Repo, b, was, sha, q)
		if err != nil {
			s.lookAgain(st, true)
			return res, err
		}
		if !won {
			continue
		}
		if moved || got.deployed > 0 {
			res.Moved = append(res.Moved, movedBranch{b, sha})
		}
		res.Deployed += got.deployed
		waiting = waiting || got.waiting
		if !got.problem.IsZero() {
			problem = got.problem
		}
	}
	if waiting || q.branch == "" {
		s.lookAgain(st, waiting)
	}
	s.finishCheck(ctx, id, problem)
	return res, nil
}

// progress is what a new commit led to.
type progress struct {
	deployed int
	waiting  bool // an app that follows the branch could not be served yet
	problem  core.Text
}

// advance records the newest commit of a branch, which was at another one before ("" = never seen), and
// brings every app that follows the branch to it. won is false when somebody else recorded the move.
func (s *Service) advance(ctx context.Context, r core.Repo, branch, was, sha string, q checkRequest) (won bool, got progress, err error) {
	moved := was != "" && was != sha
	switch {
	case moved:
		if won, err = s.moveHead(ctx, r.ID, branch, was, sha); err != nil || !won {
			return won, got, err
		}
	case was == "":
		if err := s.firstHead(ctx, r.ID, branch, sha); err != nil {
			return false, got, err
		}
	}
	got = s.deployBranch(ctx, r, branch, sha, moved, q)
	if moved && got.waiting && got.deployed == 0 {
		// Nothing came of this move yet. Go back, so that the next check finds it again.
		if _, err := s.moveHead(ctx, r.ID, branch, sha, was); err != nil {
			logWarn("branch not set back", r.ID, err)
		}
	}
	return true, got, nil
}

func (s *Service) finishCheck(ctx context.Context, id string, problem core.Text) {
	_, err := s.store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE repos SET last_checked_at=?, last_error=? WHERE id=?`, s.now().UnixMilli(), packText(problem), id)
	if err != nil {
		logWarn("result of a check not saved", id, err)
	}
}

// remoteHeads asks the Git host for the newest commit of each branch. Missing branches are left out.
func (s *Service) remoteHeads(ctx context.Context, r core.Repo, branches []string, st *repoState) (map[string]string, error) {
	token, git, err := s.reach(ctx, r)
	if err != nil {
		s.noteAccount(ctx, r.AccountID, err)
		return nil, err
	}
	if token == "" {
		// Without an account GitHub's API allows 60 requests an hour, and unchanged answers count too.
		// Asking the Git server itself has no such limit.
		l, err := git.refs(ctx, r.CloneURL, branches...)
		s.noteAccount(ctx, r.AccountID, err)
		if err == nil && l.URL != r.CloneURL {
			// It was renamed. Keep the new address before somebody else can take the old one.
			if a, aerr := parseAddress(l.URL); aerr == nil {
				s.newAddress(ctx, r, a.FullName, a.URL, "")
			}
		}
		return l.Branches, err
	}
	out := map[string]string{}
	look := false                    // is there anything new, so that it matters whose repository this is?
	cache := map[string]cachedHead{} // rebuilt every time, so branches nobody uses fall out
	for _, b := range branches {
		h, moved, err := s.gh.head(ctx, token, r.FullName, b, st.cache[b])
		if noBranch(err) {
			continue
		}
		if err != nil {
			s.noteAccount(ctx, r.AccountID, err)
			return nil, err
		}
		look = look || moved || h.sha != st.cache[b].sha
		cache[b], out[b] = h, h.sha
	}
	// Every branch is gone? More likely the repository is out of reach. Ask, to give the right advice.
	if look || len(out) == 0 {
		if _, _, err := s.sameRepo(ctx, r, token); err != nil {
			return nil, err
		}
	}
	st.cache = cache
	s.noteAccount(ctx, r.AccountID, nil)
	return out, nil
}

// deployBranch starts a deployment for every app that follows a branch and lacks its newest commit.
func (s *Service) deployBranch(ctx context.Context, r core.Repo, branch, sha string, moved bool, q checkRequest) (got progress) {
	d := s.deploys()
	apps, err := s.store.AppsByRepo(ctx, r.ID)
	if err != nil {
		logWarn("a branch was checked but its apps could not be updated", r.ID, err)
		return progress{waiting: true, problem: errNotDeployed}
	}
	for _, a := range apps {
		if !follows(a) || a.TagPattern != "" || branchOf(a, r) != branch {
			continue
		}
		state, err := s.compare(ctx, a, branch, sha, moved)
		if err == nil && state == appBehind {
			if _, err = d.Deploy(ctx, core.DeployRequest{AppID: a.ID, Trigger: q.trigger, CommitSHA: sha, UserID: q.userID}); err == nil {
				got.deployed++
			}
		}
		if err != nil {
			logWarn("automatic deployment did not start", a.ID, err)
			got.problem = errNotDeployed
		}
		got.waiting = got.waiting || err != nil || state == appUndecided
	}
	return got
}

var errNotDeployed = core.T(
	"There is a new version, but it could not be published. Open the app and press “Publish newest code”.",
	"Yeni bir sürüm var ama yayınlama başlatılamadı. Uygulamayı açıp “En yeni kodu yayınla” düğmesine basın.")

type appState int

const (
	appCurrent   appState = iota // nothing to do
	appBehind                    // needs the newest commit
	appUndecided                 // a deployment is on its way that has not said yet which commit it takes
)

// compare tells how an app stands to the newest commit of its branch. moved: the branch just went there.
//
// The app's own deployments decide, not only the move: an app that was stopped or set to manual, or whose
// deployment could not be started, still gets the commit later. A commit it had before is only taken again
// when the branch really goes back to it, so a rollback stays until the next push.
func (s *Service) compare(ctx context.Context, a core.App, branch, sha string, moved bool) (appState, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT status, branch, commit_sha FROM deployments WHERE app_id=? ORDER BY number DESC LIMIT 100`, a.ID)
	if err != nil {
		return appCurrent, err
	}
	defer rows.Close()
	behind, newest := moved, true
	for rows.Next() {
		var status, from, commit string
		if err := rows.Scan(&status, &from, &commit); err != nil {
			return appCurrent, err
		}
		busy := status == core.DeployQueued || status == core.DeployBuilding || status == core.DeployStarting || status == core.DeployWaiting
		switch {
		case commit == "" && busy:
			return appUndecided, nil
		case commit == "":
			continue // it ended before the code was there
		case commit == sha && (!moved || busy || status == core.DeployLive || status == core.DeployTrial):
			return appCurrent, nil
		}
		// After a change of the branch in the settings the person decides when to deploy.
		if newest && (from == branch || from == a.Branch) {
			behind = true
		}
		newest = false
	}
	if err := rows.Err(); err != nil || !behind {
		return appCurrent, err
	}
	return appBehind, nil
}
