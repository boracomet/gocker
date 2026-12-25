package cli

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// trialState is the version that runs beside the live one.
type trialState struct {
	Version *core.Deployment `json:"version"`
	Percent int              `json:"percent"`
	Key     string           `json:"key"`
	Running bool             `json:"running"`
}

// trial shows the version on trial and decides who gets it.
func (s *session) trial(ctx context.Context, in input) error {
	chosen := 0
	for _, o := range []string{"percent", "open", "end"} {
		if in.has(o) {
			chosen++
		}
	}
	if chosen > 1 {
		return misused("Use one of --percent, --open and --end.", "--percent, --open ve --end seçeneklerinden yalnızca birini kullanın.")
	}
	percent := 0
	if in.has("percent") {
		n, err := strconv.Atoi(in.options["percent"])
		if err != nil || n < 0 || n > 100 {
			return misused("Write a number from 0 to 100 after --percent.", "--percent seçeneğinden sonra 0 ile 100 arasında bir sayı yazın.")
		}
		percent = n
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	if app.Trial == nil || app.Trial.Version == nil {
		return problem("no_trial", "No version of %s is on trial. To start one: gocker deploy %s --trial", "%s uygulamasının denenen bir sürümü yok. Başlatmak için: gocker deploy %s --trial", word(app.Name), word(app.Slug))
	}
	number, path := app.Trial.Version.Number, appPath(app)+"/trial"
	switch {
	case in.has("open"):
		if _, err := s.panel.call(ctx, http.MethodPost, path+"/open", nil, nil); err != nil {
			return err
		}
		s.good(core.Tf("Everybody gets version %d of %s now.", "Artık herkes %[2]s uygulamasının %[1]d numaralı sürümünü görüyor.", number, word(app.Name)))
		return nil
	case in.has("end"):
		if _, err := s.panel.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
		s.good(core.Tf("The trial of version %d is over. Everybody gets the live version of %s.", "%d numaralı sürümün denemesi bitti. Herkes %s uygulamasının yayındaki sürümünü görüyor.", number, word(app.Name)))
		return nil
	}
	now := struct {
		Trial *trialState `json:"trial"`
	}{app.Trial}
	if in.has("percent") {
		if _, err := s.panel.call(ctx, http.MethodPatch, path, map[string]int{"percent": percent}, &now); err != nil {
			return err
		}
		if now.Trial == nil {
			return errNotGocker
		}
	}
	s.say(core.Tf("Version %d of %s is on trial.", "%[2]s uygulamasının %[1]d numaralı sürümü deneniyor.", number, word(app.Name)))
	if now.Trial.Percent > 0 {
		s.say(core.Tf("Visitors who get it: %d%%.", "Onu gören ziyaretçiler: %%%d.", now.Trial.Percent))
	} else {
		s.say(core.T("Only people with its link get it.", "Onu yalnızca bağlantısını bilenler görüyor."))
	}
	if now.Trial.Key != "" && app.URL != "" {
		s.put(s.out, "", strings.TrimSuffix(word(app.URL), "/")+"/?gocker-try="+word(now.Trial.Key))
	}
	return nil
}
