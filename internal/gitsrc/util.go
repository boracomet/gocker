package gitsrc

import (
	"log/slog"
	"strconv"
	"time"
)

func itoa[T int | int64](n T) string { return strconv.FormatInt(int64(n), 10) }

// millis converts to the form the database uses; an unknown time is 0.
func millis(t time.Time) int64 {
	if t.IsZero() || t.Unix() <= 0 {
		return 0
	}
	return t.UnixMilli()
}

func logWarn(msg, target string, err error) { slog.Warn("git: "+msg, "target", target, "err", err) }
