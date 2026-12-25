package store

import (
	"context"

	"github.com/boracomet/gocker/internal/core"
)

// ImageNews is what a registry last said about the image of an app.
type ImageNews struct {
	AppID, Image string // for another image it does not count any more
	NextAt       int64  // when to ask again
	AnsweredAt   int64  // of the last answer, 0 = none yet
	NewerThan    string // the version that runs something older, "" = none does
	Done         string // the digest that was dealt with: it runs, people were told, or it was published. Never twice
	Told         bool   // people know that a newer one is there
}

// ImageNews returns that of one app, or of all when appID is "".
func (s *Store) ImageNews(ctx context.Context, appID string) (map[string]ImageNews, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT app_id, image, next_at, answered_at, newer_than, done, told FROM app_images WHERE ?1 = '' OR app_id = ?1`, appID)
	list, err := collect(rows, err, func(r scanner) (n ImageNews, err error) {
		return n, r.Scan(&n.AppID, &n.Image, &n.NextAt, &n.AnsweredAt, &n.NewerThan, &n.Done, &n.Told)
	})
	out := map[string]ImageNews{}
	for _, n := range list {
		out[n.AppID] = n
	}
	return out, err
}

// SetImageNews saves it.
func (s *Store) SetImageNews(ctx context.Context, n ImageNews) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO app_images (app_id, image, next_at, answered_at, newer_than, done, told) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (app_id) DO UPDATE SET image=excluded.image, next_at=excluded.next_at, answered_at=excluded.answered_at, newer_than=excluded.newer_than, done=excluded.done, told=excluded.told`,
		n.AppID, n.Image, n.NextAt, n.AnsweredAt, n.NewerThan, n.Done, n.Told)
	return err
}

// ForgetImageNews makes Gocker ask again soon, and lets it publish what people were only told about so far.
func (s *Store) ForgetImageNews(ctx context.Context, appID string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM app_images WHERE app_id=?`, appID)
	return err
}

// ImagesDue lists the running apps from a registry that were not asked about since their time came. One far ahead of
// horizon means that the clock was changed.
func (s *Store) ImagesDue(ctx context.Context, now, horizon int64) ([]core.App, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+appCols+` FROM apps WHERE source IN ('image','template') AND driver='docker' AND desired='running' AND current_id<>'' AND image NOT LIKE '%@%'
		AND NOT EXISTS (SELECT 1 FROM app_images i WHERE i.app_id=apps.id AND i.image=apps.image AND i.next_at>?1 AND i.next_at<?2) ORDER BY created_at`, now, horizon)
	return collect(rows, err, scanApp)
}

// HadImage tells whether an app was ever to run this content.
func (s *Store) HadImage(ctx context.Context, appID, digest string) (yes bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE app_id=? AND artifact LIKE ?)`, appID, "%@"+digest).Scan(&yes)
	return yes, err
}
