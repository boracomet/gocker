package gitsrc

import (
	"cmp"
	"context"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Apps that follow tags get the newest one that looks like their pattern. The newest is the one with the highest version
// number: when a tag was made is not known without downloading it, and an old line may get a correction after a new one.

// noTag is written down for an app when no tag fits, so that the first one counts as new.
const noTag = "-"

var errNoTag = core.Conflict("no_tag", core.T(
	"No tag in this repository looks like the pattern in the settings of the app and has a version number. Make one, for example v1.0.0, or follow the branch instead.",
	"Bu depoda, uygulamanın ayarlarındaki kalıba uyan ve sürüm numarası olan bir etiket yok. Örneğin v1.0.0 adında bir etiket oluşturun ya da bunun yerine dalı izleyin."))

// fits tells whether a name looks like a pattern, in which each star stands for any text.
func fits(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return name == pattern
	}
	rest, ok := strings.CutPrefix(name, parts[0])
	for _, p := range parts[1 : len(parts)-1] {
		if _, after, found := strings.Cut(rest, p); found {
			rest = after
		} else {
			return false
		}
	}
	return ok && strings.HasSuffix(rest, parts[len(parts)-1])
}

// version is the number in the name of a tag.
type version struct {
	nums []int
	pre  string // rc1, beta.2: comes before the number itself
}

// versionIn reads the number in a tag that fits the pattern. Trial versions only count when the pattern speaks of them,
// as v*-rc* does.
func versionIn(pattern, tag string) (v version, ok bool) {
	before, after, star := strings.Cut(pattern, "*")
	s, _, _ := strings.Cut(strings.TrimPrefix(tag, strings.TrimRight(before, "0123456789.")), "+")
	i := strings.IndexAny(s, "0123456789")
	if i < 0 {
		return v, false
	}
	s = s[i:]
	date := strings.Trim(s, "0123456789-_") == "" // such as 2026-05-01
	for {
		n := len(s) - len(strings.TrimLeft(s, "0123456789"))
		num, err := strconv.Atoi(s[:n])
		if err != nil {
			return v, false
		}
		v.nums, s = append(v.nums, num), s[n:]
		if len(s) < 2 || s[1] < '0' || s[1] > '9' || s[0] != '.' && (!date || s[0] != '-' && s[0] != '_') {
			break
		}
		s = s[1:]
	}
	v.pre = strings.TrimLeft(s, "-._")
	return v, v.pre == "" || !star || after != ""
}

func (v version) compare(o version) int {
	for i := range max(len(v.nums), len(o.nums)) {
		var a, b int
		if i < len(v.nums) {
			a = v.nums[i]
		}
		if i < len(o.nums) {
			b = o.nums[i]
		}
		if a != b {
			return cmp.Compare(a, b)
		}
	}
	if (v.pre == "") != (o.pre == "") {
		return cmp.Compare(boolInt(v.pre == ""), boolInt(o.pre == ""))
	}
	return natural(v.pre, o.pre)
}

// natural compares texts so that rc10 comes after rc9.
func natural(a, b string) int {
	digits := func(s string) string { return s[:len(s)-len(strings.TrimLeft(s, "0123456789"))] }
	for a != "" && b != "" {
		if x, y := digits(a), digits(b); x != "" && y != "" {
			p, q := strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if c := cmp.Or(cmp.Compare(len(p), len(q)), cmp.Compare(p, q)); c != 0 {
				return c
			}
			a, b = a[len(x):], b[len(y):]
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

// newestTag picks the tag of an app, "" when none fits.
func newestTag(pattern string, tags map[string]string) (newest string) {
	var best version
	for tag := range tags {
		if !fits(pattern, tag) || checkBranch(tag) != nil {
			continue
		}
		if v, ok := versionIn(pattern, tag); (ok || tag == pattern) && (newest == "" || cmp.Or(v.compare(best), cmp.Compare(tag, newest)) > 0) {
			newest, best = tag, v
		}
	}
	return newest
}

// tags asks for the commits of all tags that may fit one of the patterns.
func (s *Service) tags(ctx context.Context, r core.Repo, patterns ...string) (map[string]string, error) {
	token, git, err := s.reach(ctx, r)
	if err != nil {
		s.noteAccount(ctx, r.AccountID, err)
		return nil, err
	}
	if token != "" { // Git tells all of them at once, with the commits behind signed ones; the API would need many questions
		git = s.git.as(access{user: "x-access-token", secret: token})
	}
	var want []string
	for _, p := range patterns {
		start, _, star := strings.Cut(p, "*")
		if star {
			start += "*"
		}
		want = append(want, core.TagRef+start)
	}
	l, err := git.refs(ctx, r.CloneURL, want...)
	s.noteAccount(ctx, r.AccountID, err)
	out := map[string]string{}
	for name, sha := range l.Branches {
		out[strings.TrimPrefix(name, core.TagRef)] = sha
	}
	return out, err
}

// NewestTag implements core.TagFinder. What it finds counts as known from now on: the app gets it.
func (s *Service) NewestTag(ctx context.Context, app core.App) (tag, sha string, err error) {
	r, err := s.repo(ctx, app.RepoID)
	if err != nil {
		return "", "", err
	}
	all, err := s.tags(ctx, r.Repo, app.TagPattern)
	if err != nil {
		return "", "", err
	}
	tag = newestTag(app.TagPattern, all)
	sha = all[tag]
	if _, err := s.store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE apps SET tag_seen=? WHERE id=? AND tag_pattern=?`, seenTag(tag, sha), app.ID, app.TagPattern); err != nil {
		return "", "", err
	}
	if tag == "" {
		return "", "", errNoTag
	}
	return tag, sha, nil
}

func seenTag(tag, sha string) string {
	if tag == "" {
		return noTag
	}
	return sha + " " + tag
}

// checkTags looks for new tags and publishes them. When an app is looked at for the first time, what is there already is
// only noted: after a change in the settings the person decides when to publish.
func (s *Service) checkTags(ctx context.Context, r core.Repo, apps []core.App, q checkRequest, res *checkResult) (got progress, err error) {
	var patterns []string
	for _, a := range apps {
		patterns = append(patterns, a.TagPattern)
	}
	all, err := s.tags(ctx, r, patterns...)
	if err != nil {
		return got, err
	}
	got.waiting = q.tag != "" && all[q.tag] == "" // told of it, but not to be seen yet
	ctx = context.WithoutCancel(ctx)
	for _, a := range apps {
		var seen string
		if err := s.store.DB.QueryRowContext(ctx, `SELECT tag_seen FROM apps WHERE id=?`, a.ID).Scan(&seen); err != nil {
			continue // it was deleted meanwhile
		}
		tag := newestTag(a.TagPattern, all)
		now := seenTag(tag, all[tag])
		if now == seen {
			continue
		}
		fresh := isNewer(a.TagPattern, seen, tag) || q.tag != "" && q.tag == tag
		if fresh {
			res.Moved = append(res.Moved, movedBranch{tag, all[tag]})
		}
		if !follows(a) {
			continue // not noted: it gets the tag once it follows again
		}
		if fresh && !s.hasTag(ctx, a, tag, all[tag]) {
			if _, err := s.deploys().Deploy(ctx, core.DeployRequest{AppID: a.ID, Trigger: q.trigger, CommitSHA: all[tag], Tag: tag, UserID: q.userID}); err != nil {
				logWarn("automatic deployment did not start", a.ID, err)
				got.problem, got.waiting = errNotDeployed, true
				continue
			}
			got.deployed++
		}
		// Noted last, so that a restart in between loses no tag. When the newest one was deleted, what is live stays, and
		// the next one only has to be newer than those that are left.
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE apps SET tag_seen=? WHERE id=? AND tag_seen=? AND tag_pattern=?`, now, a.ID, seen, a.TagPattern); err != nil {
			logWarn("tag not noted", a.ID, err)
		}
	}
	return got, nil
}

// isNewer tells whether an app that knows seen should get a tag. The same name for another commit counts, too.
func isNewer(pattern, seen, tag string) bool {
	_, old, ok := strings.Cut(seen, " ")
	if tag == "" || !ok || old == tag {
		return tag != "" && seen != ""
	}
	a, _ := versionIn(pattern, tag)
	b, _ := versionIn(pattern, old)
	return cmp.Or(a.compare(b), cmp.Compare(tag, old)) > 0
}

// hasTag tells whether the newest version of an app is of this tag already.
func (s *Service) hasTag(ctx context.Context, a core.App, tag, sha string) bool {
	var branch, commit string
	err := s.store.DB.QueryRowContext(ctx, `SELECT branch, commit_sha FROM deployments WHERE app_id=? ORDER BY number DESC LIMIT 1`, a.ID).Scan(&branch, &commit)
	return err == nil && branch == core.TagRef+tag && commit == sha
}
