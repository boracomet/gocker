package update

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"
)

// A Gocker that stands by for a panel follows the version of that one: it could not read the data of a newer panel.

// Settle proves that this program works when it is a new one, and makes it final. An error means that it does not.
func (g *Guard) Settle(ctx context.Context, healthy func(context.Context) error) error {
	return g.settle(ctx, settling, healthy)
}

// settling is how long that takes.
var settling = timings{settled: 10 * time.Second, limit: 3 * time.Minute, tick: time.Second}

func (g *Guard) settle(ctx context.Context, tm timings, healthy func(context.Context) error) error {
	if !g.Fresh() {
		return nil
	}
	began, good := time.Now(), time.Time{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(tm.tick):
		}
		err := healthy(ctx)
		switch {
		case err != nil && time.Since(began) > tm.limit:
			return err
		case err != nil:
			good = time.Time{}
		case good.IsZero():
			good = time.Now()
		case time.Since(good) >= tm.settled:
			// It works. Unless that is written down, the next start would take it for a broken one and go back.
			for told := false; ; told = true {
				err := g.confirm()
				if err == nil {
					break
				}
				if !told {
					slog.Error("the update cannot be marked as done; Gocker keeps trying", "err", err)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(10 * tm.tick):
				}
			}
			slog.Info("the update is complete", "from", g.st.From, "version", g.version)
			return nil
		}
	}
}

// Follow brings the newest version when the panel, which runs version panel, is ahead of this program. Without a need
// it returns nil. write copies the data of this Gocker, for the way back.
func (g *Guard) Follow(ctx context.Context, api, panel string, write func(context.Context, io.Writer) error) (*Next, error) {
	if !newer(panel, g.version) {
		return nil, nil
	}
	src := newSource(api, nil)
	r, err := src.latest(ctx)
	if err != nil {
		return nil, err
	}
	if !newer(r.Tag, g.version) {
		return nil, errNothing
	}
	if g.st != nil && g.st.Phase == undone && g.st.To == r.Tag {
		return nil, errDoesNotRun // it was tried and came back
	}
	if g.useless == r.Tag {
		return nil, errDoesNotRun // it need not be downloaded again to know that
	}
	if err := g.possible(); err != nil {
		return nil, err
	}
	slog.Info("installing a new version, because the panel has one", "from", g.version, "to", r.Tag)
	file, err := src.download(ctx, r, g.exe, nil)
	if err != nil {
		return nil, err
	}
	if err = try(ctx, file, r.Tag); err == nil {
		if err = g.save(ctx, write); err != nil {
			err = errNotKept.With(err)
		}
	}
	if err != nil {
		if errors.Is(err, errDoesNotRun) || errors.Is(err, errCannotRead) {
			g.useless = r.Tag
		}
		_ = os.Remove(file)
		return nil, err
	}
	return &Next{file: file, version: r.Tag}, nil
}
