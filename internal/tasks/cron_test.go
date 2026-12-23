package tasks

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNext(t *testing.T) {
	const layout = "2006-01-02 15:04 -0700"
	for _, c := range []struct{ zone, line, after, want string }{
		{"UTC", "*/15 * * * *", "2026-05-04 10:07 +0000", "2026-05-04 10:15 +0000"},
		{"UTC", "*/15 * * * *", "2026-05-04 10:15 +0000", "2026-05-04 10:30 +0000"},
		{"UTC", "@hourly", "2026-12-31 23:00 +0000", "2027-01-01 00:00 +0000"},
		{"UTC", "30 3 * * *", "2026-05-04 03:30 +0000", "2026-05-05 03:30 +0000"},
		{"UTC", "0 9 * * mon-fri", "2026-05-08 09:00 +0000", "2026-05-11 09:00 +0000"}, // from Friday to Monday
		{"UTC", "0 9 * * 7", "2026-05-08 09:00 +0000", "2026-05-10 09:00 +0000"},       // 7 is Sunday
		{"UTC", "0 0 13 * fri", "2026-05-04 00:00 +0000", "2026-05-08 00:00 +0000"},    // either is enough
		{"UTC", "0 0 29 2 *", "2026-01-01 00:00 +0000", "2028-02-29 00:00 +0000"},
		{"UTC", "10-30/10,45 8,20 1 jan,JUL *", "2026-07-01 08:30 +0000", "2026-07-01 08:45 +0000"},
		{"UTC", "50/5 0 * * *", "2026-07-01 00:50 +0000", "2026-07-01 00:55 +0000"},
		{"Europe/Istanbul", "0 3 * * *", "2026-05-04 12:00 +0300", "2026-05-05 03:00 +0300"},
		{"Europe/Berlin", "30 2 * * *", "2026-10-25 02:30 +0100", "2026-10-26 02:30 +0100"},
		{"Europe/Berlin", "*/30 * * * *", "2026-10-25 02:30 +0200", "2026-10-25 02:00 +0100"}, // no gap in the hour that comes twice
		{"Europe/Berlin", "0 * * * *", "2026-03-29 01:00 +0100", "2026-03-29 03:00 +0200"},
		{"Asia/Kolkata", "0 * * * *", "2026-05-04 10:07 +0530", "2026-05-04 11:00 +0530"},
	} {
		after, err := time.Parse(layout, c.after)
		if err != nil {
			t.Fatal(err)
		}
		s, err := parse(c.line)
		if err != nil {
			t.Errorf("%q: %v", c.line, err)
			continue
		}
		if got := s.next(after.In(zone(t, c.zone))).Format(layout); got != c.want {
			t.Errorf("%q after %s: %s, want %s", c.line, c.after, got, c.want)
		}
	}
	// The hour that is left out: once that night, close to the time that was meant.
	s, _ := parse("30 2 * * *")
	at := s.next(time.Date(2026, 3, 28, 12, 0, 0, 0, zone(t, "Europe/Berlin")))
	if at.Day() != 29 || at.Hour() != 1 && at.Hour() != 3 {
		t.Errorf("in the hour that is left out: %s", at)
	}
	if again := s.next(at); again.Day() != 30 {
		t.Errorf("twice in the night of the change: %s", again)
	}
	// The hour that comes twice: once too.
	at = s.next(time.Date(2026, 10, 24, 12, 0, 0, 0, zone(t, "Europe/Berlin")))
	if again := s.next(at); at.Day() != 25 || again.Day() != 26 {
		t.Errorf("in the night with two such hours: %s, then %s", at, again)
	}
	if s, err := parse("0 0 30 2 *"); err != nil || !s.next(time.Now()).IsZero() {
		t.Error("30 February")
	}
}

func TestBadSchedules(t *testing.T) {
	for _, line := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "5-1 * * * *", "*/0 * * * *", "a * * * *", "-1 * * * *", "1, * * * *", "@reboot", "* * * foo *", "1-2-3 * * * *", "+1 * * * *"} {
		if _, err := parse(line); err == nil {
			t.Errorf("%q was taken", line)
		}
	}
}
