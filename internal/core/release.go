package core

import (
	"slices"
	"time"
)

// Who has to agree before a new version of an app goes live.
const (
	ApproveNobody = ""
	ApproveOne    = "one" // somebody who manages the app; whoever does may also publish directly
	ApproveTwo    = "two" // somebody who manages the app and did not ask for this version
)

// What a version that is ready waits for.
const (
	WaitsForApproval = "approval"
	WaitsForFreeze   = "freeze"
	WaitsForSwitch   = "switch" // the data of another panel on this machine is not here yet
)

// Release says who lets a new version of an app go live, and when none does.
type Release struct {
	Approval string `json:"approval"`
	// Every week: on these days, 0 = Sunday, between two times as "15:04". No times mean the whole day, and an end
	// that is not after the start means the next day.
	Days []int  `json:"days"`
	From string `json:"from"`
	To   string `json:"to"`
	// Once: from the first to the last day as "2006-01-02", both included.
	First string `json:"first"`
	Last  string `json:"last"`
}

// Empty tells that every version goes live as soon as it is ready.
func (r Release) Empty() bool {
	return r.Approval == ApproveNobody && len(r.Days) == 0 && r.First == ""
}

// Agreed tells whether everybody who has to agree to this version did.
func (r Release) Agreed(d Deployment) bool {
	switch r.Approval {
	case ApproveNobody:
		return true
	case ApproveOne:
		return d.ApprovedBy != ""
	}
	return d.ApprovedBy != "" && d.ApprovedBy != d.CreatedBy
}

// FrozenUntil returns when versions go live again, zero when they do now. It uses the clock of now's zone.
func (r Release) FrozenUntil(now time.Time) time.Time {
	at := now
	for range 500 { // one time without versions can follow the other
		end := r.end(at)
		if end.IsZero() {
			break
		}
		at = end
	}
	if at.Equal(now) {
		return time.Time{}
	}
	return at
}

// end returns the end of a time without versions that at lies in, zero when there is none.
func (r Release) end(at time.Time) time.Time {
	y, m, d := at.Date()
	day := func(n int, clock string) time.Time {
		c, _ := time.Parse("15:04", clock) // midnight when there is none
		return time.Date(y, m, d+n, c.Hour(), c.Minute(), 0, 0, at.Location())
	}
	if today := at.Format(time.DateOnly); r.First != "" && today >= r.First && today <= r.Last {
		if last, err := time.Parse(time.DateOnly, r.Last); err == nil {
			return time.Date(last.Year(), last.Month(), last.Day()+1, 0, 0, 0, 0, at.Location())
		}
	}
	for _, n := range []int{0, -1} { // what began yesterday may last until today
		if !slices.Contains(r.Days, int(day(n, "").Weekday())) {
			continue
		}
		from, to := day(n, r.From), day(n, r.To)
		if !to.After(from) {
			to = day(n+1, r.To)
		}
		if !at.Before(from) && at.Before(to) {
			return to
		}
	}
	return time.Time{}
}
