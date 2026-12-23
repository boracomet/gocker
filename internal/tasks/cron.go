package tasks

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// schedule is a line as the program cron reads it: minute, hour, day of the month, month and day of the week.
type schedule struct {
	minutes, hours, days, months, weekdays []bool // by value
	everyHour                              bool
	anyDay, anyWeekday                     bool
}

var (
	errSchedule = errors.New("not a schedule")

	short = map[string]string{
		"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *",
	}
	monthNames = []string{"", "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

func parse(line string) (s schedule, err error) {
	line = strings.ToLower(strings.TrimSpace(line))
	if long, ok := short[line]; ok {
		line = long
	}
	f := strings.Fields(line)
	if len(f) != 5 {
		return s, errSchedule
	}
	for i, p := range []struct {
		to       *[]bool
		min, max int
		names    []string
	}{{&s.minutes, 0, 59, nil}, {&s.hours, 0, 23, nil}, {&s.days, 1, 31, nil}, {&s.months, 1, 12, monthNames}, {&s.weekdays, 0, 7, dayNames}} {
		if *p.to, err = values(f[i], p.min, p.max, p.names); err != nil {
			return s, err
		}
	}
	s.weekdays[0] = s.weekdays[0] || s.weekdays[7] // both are Sunday
	s.everyHour = !slices.Contains(s.hours, false)
	s.anyDay, s.anyWeekday = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return s, nil
}

// values reads one field: "*", "5", "1-5", "*/15", "10-30/5", names, and any of them with commas in between.
func values(field string, low, high int, names []string) ([]bool, error) {
	out := make([]bool, high+1)
	number := func(s string) (int, error) {
		if i := slices.Index(names, s); i >= 0 && s != "" {
			return i, nil
		}
		if len(s) == 0 || len(s) > 2 || strings.Trim(s, "0123456789") != "" {
			return 0, errSchedule
		}
		return strconv.Atoi(s)
	}
	for part := range strings.SplitSeq(field, ",") {
		span, by, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			var err error
			if step, err = number(by); err != nil || step < 1 {
				return nil, errSchedule
			}
		}
		from, to := low, high
		if span != "*" {
			a, b, isRange := strings.Cut(span, "-")
			var err error
			if from, err = number(a); err != nil {
				return nil, err
			}
			switch {
			case isRange:
				if to, err = number(b); err != nil {
					return nil, err
				}
			case !stepped: // "5/10" means from 5 on
				to = from
			}
		}
		if from < low || to > high || from > to {
			return nil, errSchedule
		}
		for v := from; v <= to; v += step {
			out[v] = true
		}
	}
	return out, nil
}

// on tells whether a day fits. When both the day of the month and the day of the week are given, one of them is enough.
func (s schedule) on(t time.Time) bool {
	if !s.months[t.Month()] {
		return false
	}
	day, weekday := s.days[t.Day()], s.weekdays[t.Weekday()]
	if s.anyDay || s.anyWeekday {
		return day && weekday
	}
	return day || weekday
}

// next returns the first time after t on the clock of t's zone, zero when there is none, as on 30 February. A time that
// the change to summer time leaves out comes an hour beside it, and one that the change back repeats comes once.
func (s schedule) next(t time.Time) time.Time {
	loc := t.Location()
	y, m, d := t.Date()
	for i := range 8*366 + 1 { // 29 February can be eight years away
		day := time.Date(y, m, d+i, 12, 0, 0, 0, loc) // noon exists on every day
		if !s.on(day) {
			continue
		}
		var best time.Time
		if s.everyHour { // counted in real minutes, so nothing is left out in an hour that comes twice
			at := t.Truncate(time.Minute).Add(time.Minute)
			if i > 0 {
				at = midnight(day)
			}
			for ; at.Day() == day.Day(); at = at.Add(time.Minute) {
				if s.minutes[at.Minute()] {
					return at
				}
			}
			continue
		}
		for h, ok := range s.hours {
			for min, fits := range s.minutes {
				if !ok || !fits {
					continue
				}
				if at := time.Date(day.Year(), day.Month(), day.Day(), h, min, 0, 0, loc); at.After(t) && (best.IsZero() || at.Before(best)) {
					best = at
				}
			}
		}
		if !best.IsZero() {
			return best
		}
	}
	return time.Time{}
}

// midnight is the first minute of a day. In some zones the clock jumps from 23:59 to 1:00.
func midnight(day time.Time) time.Time {
	t := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
	for t.Day() != day.Day() {
		t = t.Add(time.Minute)
	}
	return t
}
