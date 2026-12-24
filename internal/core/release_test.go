package core

import (
	"testing"
	"time"
)

func TestFrozenUntil(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zones here")
	}
	const form = "Mon 2006-01-02 15:04"
	nights := Release{Days: []int{1, 2, 3, 4, 5}, From: "18:00", To: "08:00"} // the night after each working day
	weekend := Release{Days: []int{6, 0}}
	feast := Release{First: "2026-12-24", Last: "2027-01-01"}
	both := Release{Days: []int{6, 0}, First: "2027-01-01", Last: "2027-01-01"}
	for _, c := range []struct {
		name      string
		r         Release
		now, want string // want "" = versions go live
	}{
		{"no rule", Release{}, "2026-12-24 12:00", ""},
		{"working hours", nights, "2026-12-23 12:00", ""},
		{"the minute it begins", nights, "2026-12-23 18:00", "Thu 2026-12-24 08:00"},
		{"after midnight", nights, "2026-12-24 03:00", "Thu 2026-12-24 08:00"},
		{"the minute it ends", nights, "2026-12-24 08:00", ""},
		{"the night from Friday", nights, "2026-12-26 07:59", "Sat 2026-12-26 08:00"},
		{"the night from Sunday is free", nights, "2026-12-28 03:00", ""},
		{"Saturday and Sunday are one time", weekend, "2026-12-26 00:00", "Mon 2026-12-28 00:00"},
		{"Friday night", weekend, "2026-12-25 23:59", ""},
		{"first of the days", feast, "2026-12-24 00:00", "Sat 2027-01-02 00:00"},
		{"the day before", feast, "2026-12-23 23:59", ""},
		{"long over", feast, "2027-01-02 00:00", ""},
		{"a holiday before a weekend", both, "2027-01-01 10:00", "Mon 2027-01-04 00:00"},
		{"the clock goes forward in that night", Release{Days: []int{6}, From: "22:00", To: "02:30"}, "2027-03-28 01:30", "Sun 2027-03-28 03:30"},
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04", c.now, zone)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if until := c.r.FrozenUntil(now); !until.IsZero() {
			got = until.Format(form)
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	always := Release{Days: []int{0, 1, 2, 3, 4, 5, 6}} // refused by the settings, but it must not hang
	if always.FrozenUntil(time.Now()).IsZero() {
		t.Error("a week without a free minute counts as free")
	}
}

func TestAgreed(t *testing.T) {
	for _, c := range []struct {
		rule, asked, agreed string
		want                bool
	}{
		{ApproveNobody, "", "", true},
		{ApproveOne, "ada", "", false}, {ApproveOne, "ada", "ada", true}, {ApproveOne, "", "ada", true},
		{ApproveTwo, "ada", "", false}, {ApproveTwo, "ada", "ada", false}, {ApproveTwo, "ada", "ben", true}, {ApproveTwo, "", "ada", true},
	} {
		if got := (Release{Approval: c.rule}).Agreed(Deployment{CreatedBy: c.asked, ApprovedBy: c.agreed}); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}
