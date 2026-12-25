package deploy

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/movein"
)

// settingTakeKeys holds what our keys changed in old panels and nobody has taken back yet, by panel.
const settingTakeKeys = "panel.takeover.keys"

const (
	tidyTime = time.Minute // for one try
	tidyRest = time.Hour   // the longest wait between two
)

func (s *Service) keysThere(ctx context.Context) (map[string]movein.Trace, error) {
	all := map[string]movein.Trace{}
	_, err := s.st.Setting(ctx, settingTakeKeys, &all)
	return all, err
}

// noteKey writes down what has to be taken back in a panel; an empty trace says that nothing has. It needs keyMu.
func (s *Service) noteKey(ctx context.Context, panel string, t movein.Trace) error {
	ctx = context.WithoutCancel(ctx)
	all, err := s.keysThere(ctx)
	if err != nil {
		return err
	}
	if all[panel] = t; t.Mark == "" {
		delete(all, panel)
	}
	return s.st.KeepSetting(ctx, settingTakeKeys, all) // the old panel is changed right after this
}

// takeBackKey tells whether nothing of our keys is left in a panel. It needs keyMu.
func (s *Service) takeBackKey(ctx context.Context, n neighborhood, panel string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, tidyTime)
	defer cancel()
	keys, err := s.keysThere(ctx)
	t, there := keys[panel]
	if err != nil || !there {
		return err == nil, err
	}
	found, err := movein.Find(ctx, n)
	if err != nil {
		return false, err
	}
	done := false
	if at := slices.IndexFunc(found, func(f movein.Found) bool { return f.Panel == panel }); at < 0 {
		done, err = movein.Gone(ctx, n, panel)
	} else if found[at].Problem.IsZero() {
		done, err = movein.TakeBack(ctx, n, found[at], t)
	}
	if err != nil || !done {
		return false, err
	}
	return true, s.noteKey(ctx, panel, movein.Trace{})
}

// dropKey takes the key back that was just used. When that does not work, it is tried again in the background.
func (s *Service) dropKey(ctx context.Context, n neighborhood, panel string) {
	done, err := s.takeBackKey(context.WithoutCancel(ctx), n, panel)
	if err != nil {
		slog.Error("the temporary key in the old panel could not be taken back yet, Gocker tries it again; it is called Gocker there and ends by itself after an hour", "err", err)
	}
	if !done {
		s.tidyKeys(s.tm.tidy)
	}
}

// tidyKeys takes back what earlier keys left in old panels, until it worked once.
func (s *Service) tidyKeys(wait time.Duration) {
	if keys, err := s.keysThere(s.base); (err == nil && len(keys) == 0) || !s.taken.tidy.CompareAndSwap(false, true) {
		return
	}
	s.spawn(func() {
		for {
			select {
			case <-s.base.Done():
				return
			case <-time.After(wait):
			}
			if s.tidyOnce() {
				return
			}
			wait = min(max(2*wait, s.tm.tidy), tidyRest)
		}
	})
}

// tidyOnce tells whether nothing is left to do.
func (s *Service) tidyOnce() bool {
	if !s.taken.keyMu.TryLock() { // whoever reads the old panel right now needs the key
		return false
	}
	defer s.taken.keyMu.Unlock()
	left, err := s.takeBackKeys(s.base)
	if err != nil {
		slog.Warn("a key in the old panel could not be taken back yet", "err", err)
	}
	left = left || err != nil
	s.taken.tidy.Store(left)
	return !left
}

// takeBackKeys goes through all panels and tells whether something is left. It needs keyMu.
func (s *Service) takeBackKeys(ctx context.Context) (left bool, err error) {
	keys, err := s.keysThere(ctx)
	if err != nil || len(keys) == 0 {
		return false, err
	}
	n, err := s.neighborhood(ctx)
	if err != nil {
		return true, err
	}
	for panel := range keys {
		done, wrong := s.takeBackKey(ctx, n, panel)
		left, err = left || !done, errors.Join(err, wrong)
	}
	return left, err
}
