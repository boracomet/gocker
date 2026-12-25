package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// runOnce runs a command in a new container of the live version, prints what it writes and ends with its exit code.
// It never connects a second time: that would run the command again.
func (s *session) runOnce(ctx context.Context, in input) error {
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	var end *struct {
		Code    int       `json:"code"`
		Problem core.Text `json:"problem"`
	}
	_, err = s.panel.stream(ctx, http.MethodPost, appPath(app)+"/run", map[string]string{"command": shellLine(in.words[1:])}, func() {}, func(e event) bool {
		switch e.name {
		case "log":
			s.logLine(e.data)
		case "exit":
			_ = json.Unmarshal(e.data, &end)
		}
		return s.out.err == nil && end == nil
	})
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case s.out.err != nil:
		return s.outputError()
	case end != nil && !end.Problem.IsZero():
		return &core.Error{Code: "not_run", Message: end.Problem}
	case end != nil && end.Code == 0:
		return nil
	case end != nil:
		s.note(core.Tf("The command ended with the code %d.", "Komut %d koduyla bitti.", end.Code))
		if end.Code < 0 || end.Code > 255 { // only one byte arrives, and what is left of it may look like success
			end.Code = exitFailed
		}
		return &ExitError{end.Code}
	}
	var known *core.Error
	var dial *net.OpError
	if errors.As(err, &known) && known.Status > 0 || errors.As(err, &dial) && dial.Op == "dial" { // nothing ran
		return err
	}
	return problem("run_lost",
		"The connection to the panel broke before the command had ended. The panel then stops the command. Check what it has done before you run it again.",
		"Komut bitmeden panelle bağlantı koptu. Panel bu durumda komutu durdurur. Yeniden çalıştırmadan önce neleri yaptığına bakın.").With(err)
}

// shellLine writes words for the shell of the app. A single one is a whole line already, as somebody wrote it in quotes.
func shellLine(words []string) string {
	if len(words) == 1 {
		return words[0]
	}
	out := make([]string, len(words))
	for i, w := range words {
		if w == "" || strings.ContainsFunc(w, needsQuotes) {
			w = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		out[i] = w
	}
	return strings.Join(out, " ")
}

func needsQuotes(r rune) bool {
	return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("-_./:=,@%+", r))
}
