package deploy

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// prune keeps the newest versions for rollbacks and removes the rest, together with old logs.
// It is given up when Gocker stops or the driver does not answer; the next deployment goes on with it.
func (s *Service) prune(drv core.Driver, appID, server string) {
	ctx, cancel := context.WithTimeout(s.base, s.tm.prune)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	old, err := s.ids(ctx, `SELECT id FROM deployments WHERE app_id=? ORDER BY number DESC LIMIT 100 OFFSET ?`, appID, keepLogs)
	if err != nil {
		slog.Warn("old logs not looked up", "app", appID, "err", err)
	}
	for _, id := range old {
		s.removeLog(id)
	}
	s.dropSkipped(ctx, appID)
	drop, err := s.unneeded(ctx, appID, server)
	if err != nil {
		slog.Warn("old versions not looked up", "app", appID, "err", err)
		return
	}
	for _, a := range drop {
		if ctx.Err() != nil {
			return
		}
		s.dropArtifact(ctx, drv, appID, server, a)
	}
	s.pruneAway(appID, server)
}

// dropSkipped forgets the versions that were not needed, except the newest one: it tells which code was looked at last.
// In a busy repository they would soon hide the versions of a quiet app that people can go back to.
func (s *Service) dropSkipped(ctx context.Context, appID string) {
	old, err := s.ids(ctx, `SELECT id FROM deployments WHERE app_id=? AND status=? ORDER BY number DESC LIMIT 100 OFFSET 1`, appID, core.DeploySkipped)
	for _, id := range old {
		s.removeLog(id)
		if err == nil {
			_, err = s.st.DB.ExecContext(ctx, `DELETE FROM deployments WHERE id=?`, id)
		}
	}
	if err != nil {
		slog.Warn("versions that were not needed not removed", "app", appID, "err", err)
	}
}

// unneeded lists the artifacts of an app on one machine that are neither live, nor on trial, nor waiting, nor among the newest ones that worked.
func (s *Service) unneeded(ctx context.Context, appID, server string) ([]string, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT status, artifact FROM deployments WHERE app_id=? AND server_id=? AND artifact<>'' ORDER BY number DESC`, appID, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keep, rest, worked := map[string]bool{}, []string{}, 0
	for rows.Next() {
		var status, artifact string
		if err := rows.Scan(&status, &artifact); err != nil {
			return nil, err
		}
		switch status {
		case core.DeployLive, core.DeployTrial, core.DeployWaiting, core.DeployQueued, core.DeployBuilding, core.DeployStarting:
			if !keep[artifact] && status == core.DeployLive {
				worked++
			}
			keep[artifact] = true
		case core.DeployReplaced:
			if !keep[artifact] && worked < keepArtifacts {
				worked++
				keep[artifact] = true
			}
		}
		rest = append(rest, artifact)
	}
	var drop []string
	for _, a := range rest {
		if !keep[a] {
			keep[a] = true // once is enough
			drop = append(drop, a)
		}
	}
	return drop, rows.Err()
}

// dropArtifact removes one artifact from a machine unless another app there runs from the same image.
func (s *Service) dropArtifact(ctx context.Context, drv core.Driver, appID, server, artifact string) {
	var shared bool
	err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE artifact=? AND server_id=? AND app_id<>?)`, artifact, server, appID).Scan(&shared)
	if err == nil && !shared {
		err = drv.RemoveArtifact(ctx, artifact)
	}
	if err == nil {
		_, err = s.st.DB.ExecContext(ctx, `UPDATE deployments SET artifact='' WHERE app_id=? AND server_id=? AND artifact=?`, appID, server, artifact)
	}
	if err != nil {
		slog.Warn("old version not removed, trying again after the next deployment", "app", appID, "artifact", artifact, "err", err)
	}
}

// sweepWork removes the work folders of deployments that are over.
func (s *Service) sweepWork(mine map[string]bool) {
	root := filepath.Join(s.o.DataDir, "work")
	entries, err := os.ReadDir(root)
	if err != nil {
		return // never built anything
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "dep_") && !mine[e.Name()] {
			if err := removeTree(filepath.Join(root, e.Name())); err != nil {
				slog.Warn("work folder not removed", "dir", e.Name(), "err", err)
			}
		}
	}
}

// versionKeeper is a driver that keeps versions in files here, for the apps of every machine.
type versionKeeper interface {
	Versions() []string
	Discard(ctx context.Context, artifact string) error
}

// sweepVersions removes what is left of versions whose making was cut off. A version the database does not know at all
// stays: somebody may have gone back to an older copy of the database.
func (s *Service) sweepVersions(ctx context.Context) {
	k, ok := s.o.Drivers.Get(core.DriverCompose).(versionKeeper)
	if !ok {
		return
	}
	mine := s.queued()
	servers := map[string]string{}
	for _, artifact := range k.Versions() {
		id := artifact[strings.LastIndex(artifact, "/")+1:]
		found, err := s.ids(ctx, `SELECT server_id FROM deployments WHERE id=? AND artifact='' AND status IN (?,?,?,?)`, id, core.DeployFailed, core.DeployCanceled, core.DeploySuperseded, core.DeploySkipped)
		if err != nil {
			slog.Error("unfinished versions not looked up", "err", err)
			return
		}
		if len(found) == 1 && !mine[id] {
			servers[artifact] = found[0]
		}
	}
	if len(servers) == 0 {
		return
	}
	s.spawn(func() { // a machine far away may take its time
		for artifact, server := range servers {
			drv, ok := s.o.Drivers.Get(core.Place(core.DriverCompose, server)).(versionKeeper)
			if !ok {
				continue
			}
			ctx, cancel := context.WithTimeout(s.base, s.tm.remove)
			if err := drv.Discard(ctx, artifact); err != nil {
				slog.Warn("unfinished version not removed, trying again at the next start", "artifact", artifact, "err", err)
			}
			cancel()
		}
	})
}

// removeTree is os.RemoveAll for folders some build tools leave write-protected.
func removeTree(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) // only our own checked-out copy; links are not followed
		}
		return nil
	})
	return os.RemoveAll(dir)
}
