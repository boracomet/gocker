package deploy

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

// What only this package has to remember about an app. Both are settings; the app's ID follows.
const (
	keyPastVolumes = "deploy.past_volumes." // names of storage from earlier lists; its data is still on the disk
	keyLiveSecrets = "deploy.live_secrets." // sealed: the secret values the live version was started with
)

// notePastVolumes keeps the names of a list that is about to change, so that the data can still be deleted with the app.
func (s *Service) notePastVolumes(ctx context.Context, appID string, old []core.Volume) error {
	var past []string
	if _, err := s.st.Setting(ctx, keyPastVolumes+appID, &past); err != nil {
		return err
	}
	n := len(past)
	for _, v := range old {
		if !slices.Contains(past, v.Name) {
			past = append(past, v.Name)
		}
	}
	if len(past) == n {
		return nil
	}
	return s.st.SetSetting(ctx, keyPastVolumes+appID, past)
}

// everyVolume names all storage the app has or ever had.
func (s *Service) everyVolume(ctx context.Context, appID string) ([]string, error) {
	var names []string
	if _, err := s.st.Setting(ctx, keyPastVolumes+appID, &names); err != nil {
		return nil, err
	}
	vols, err := s.st.Volumes(ctx, appID)
	for _, v := range vols {
		if !slices.Contains(names, v.Name) {
			names = append(names, v.Name)
		}
	}
	return names, err
}

// liveSecrets returns the secret variables the live version may still hold, whatever the settings say today.
func (s *Service) liveSecrets(ctx context.Context, appID string) ([]core.EnvVar, error) {
	raw, err := s.st.SecretSetting(ctx, keyLiveSecrets+appID)
	if err != nil || raw == "" {
		return nil, err
	}
	var env []core.EnvVar
	return env, json.Unmarshal([]byte(raw), &env)
}

// addLiveSecrets remembers the secrets of env next to those already there.
func (s *Service) addLiveSecrets(ctx context.Context, appID string, env []core.EnvVar) error {
	known, err := s.liveSecrets(ctx, appID)
	if err != nil {
		return err
	}
	n := len(known)
	for _, v := range env {
		if v.Secret && !slices.Contains(known, v) {
			known = append(known, v)
		}
	}
	if len(known) == n {
		return nil
	}
	return s.setLiveSecrets(ctx, appID, known)
}

// setLiveSecrets remembers the secrets of env and forgets all others.
func (s *Service) setLiveSecrets(ctx context.Context, appID string, env []core.EnvVar) error {
	keep := []core.EnvVar{}
	for _, v := range env {
		if v.Secret {
			keep = append(keep, v)
		}
	}
	if known, err := s.liveSecrets(ctx, appID); err != nil || slices.Equal(known, keep) {
		return err
	}
	raw, err := json.Marshal(keep)
	if err != nil {
		return err
	}
	return s.st.SetSecretSetting(ctx, keyLiveSecrets+appID, string(raw))
}

// forgetApp removes these notes together with the app.
func (s *Service) forgetApp(ctx context.Context, appID string) {
	if _, err := s.st.DB.ExecContext(ctx, `DELETE FROM settings WHERE key IN (?,?,?)`, keyPastVolumes+appID, keyLiveSecrets+appID, keyUnlaid+appID); err != nil {
		slog.Warn("notes about a deleted app not removed", "app", appID, "err", err)
	}
	if _, err := s.st.DB.ExecContext(ctx, `DELETE FROM left_behind WHERE app_id=?`, appID); err != nil {
		slog.Warn("notes about a deleted app not removed", "app", appID, "err", err)
	}
}
