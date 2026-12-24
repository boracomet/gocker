package runtime

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// labelStage marks the images that the steps before the last one of a build leave behind. They have no name.
const labelStage = "dev.gocker.stage"

// stage is one FROM instruction of a Dockerfile.
type stage struct {
	end  int    // number of the first line after it
	base string // the image; "" when it is an earlier stage or cannot be told
}

var heredoc = lazyre.New(`(?:^|\s)\d*<<-?["']?([A-Za-z_][A-Za-z0-9_]*)["']?(?:\s|$)`)

// findStages reads the FROM instructions. args are the build variables that are passed on.
func findStages(dockerfile string, args map[string]string) []stage {
	lines := strings.Split(dockerfile, "\n")
	escape := "\\"
	if strings.Contains(strings.ToLower(strings.ReplaceAll(lines[0], " ", "")), "#escape=`") {
		escape = "`"
	}
	vars := map[string]string{}
	names := map[string]bool{"scratch": true}
	var out []stage
	for n := 0; n < len(lines); n++ {
		text := ""
		for ; n < len(lines); n++ {
			line := strings.TrimSpace(lines[n])
			if strings.HasPrefix(line, "#") || line == "" && text != "" {
				continue // both are allowed inside an instruction too
			}
			rest, more := strings.CutSuffix(line, escape)
			text += rest + " "
			if !more {
				break
			}
		}
		word, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
		switch strings.ToUpper(word) {
		case "RUN", "COPY", "ADD":
			for _, doc := range heredoc.FindAllStringSubmatch(rest, -1) {
				for n++; n < len(lines) && strings.TrimSpace(lines[n]) != doc[1]; n++ {
				}
			}
		case "ARG":
			if len(out) > 0 {
				continue // it belongs to a stage and cannot be used in FROM
			}
			for _, f := range strings.Fields(rest) {
				name, value, given := strings.Cut(f, "=")
				if v, ok := args[name]; ok {
					vars[name] = v
				} else if given {
					vars[name] = expand(strings.Trim(value, `"'`), vars)
				}
			}
		case "FROM":
			s := stage{end: n + 1}
			f := strings.Fields(rest)
			usual := true
			for len(f) > 0 && strings.HasPrefix(f[0], "--") {
				usual = usual && (strings.HasSuffix(f[0], "BUILDPLATFORM") || strings.HasSuffix(f[0], "TARGETPLATFORM") || strings.HasSuffix(f[0], "PLATFORM}"))
				f = f[1:]
			}
			if len(f) > 0 {
				base := expand(strings.Trim(f[0], `"'`), vars)
				if usual && !names[strings.ToLower(base)] && imagePattern.MatchString(base) {
					s.base = base
				}
			}
			if len(f) > 2 && strings.EqualFold(f[1], "as") {
				names[strings.ToLower(f[2])] = true
			}
			out = append(out, s)
		}
	}
	return out
}

func expand(s string, vars map[string]string) string {
	return os.Expand(s, func(name string) string {
		name, fallback, _ := strings.Cut(name, ":-")
		if v := vars[name]; v != "" {
			return v
		}
		return fallback
	})
}

// markStages gives every stage a label, so that pruneStages finds what is ours.
func markStages(dockerfile string, stages []stage, panel string) string {
	lines := strings.Split(dockerfile, "\n")
	for _, s := range slices.Backward(stages) {
		if s.end <= len(lines) {
			lines = slices.Insert(lines, s.end, "LABEL "+labelStage+"="+panel)
		}
	}
	return strings.Join(lines, "\n")
}

// pruneStages deletes nameless images of earlier builds. Those of the last day stay: they make the next build fast.
func (d *Docker) pruneStages(ctx context.Context, e *engine, panel string) {
	q := url.Values{"filters": {`{"dangling":["true"],"label":["` + labelStage + `=` + panel + `"],"until":["24h"]}`}}
	if err := e.call(context.WithoutCancel(ctx), http.MethodPost, "/images/prune", q, nil, nil); err != nil {
		slog.Warn("docker: could not remove what old builds left behind", "err", err)
	}
}

// refreshBases downloads the newest version of the images a Dockerfile builds on. The builders are content with
// whatever is on this machine, and security fixes would never arrive. Without a connection the build goes on:
// the builder uses the copy that is here, or says what is wrong.
func (d *Docker) refreshBases(ctx context.Context, stages []stage, log io.Writer) {
	done := map[string]bool{}
	for _, s := range stages {
		name, _ := splitImage(s.base)
		if s.base == "" || done[s.base] || strings.Contains(s.base, "@") || reservedName(name) || ctx.Err() != nil {
			continue
		}
		done[s.base] = true
		pinned, _, err := d.pull(ctx, s.base, log)
		if err != nil {
			slog.Info("docker: could not look for a newer base image", "image", s.base, "err", err)
			continue
		}
		var old []string
		d.remember(func(st *panelState) { old = st.addBase(s.base, pinned) })
		for _, o := range old {
			if d.RemoveArtifact(ctx, o) == nil { // while versions built on it are kept, the next build tries again
				d.remember(func(st *panelState) {
					st.Bases[s.base] = slices.DeleteFunc(st.Bases[s.base], func(p string) bool { return p == o })
				})
			}
		}
	}
}

// addBase notes what name stands for now and returns what it stood for before.
func (st *panelState) addBase(name, pinned string) (old []string) {
	if st.Bases == nil {
		st.Bases = map[string][]string{}
	}
	old = slices.DeleteFunc(slices.Clone(st.Bases[name]), func(p string) bool { return p == pinned })
	st.Bases[name] = append(slices.Clone(old), pinned)
	return old
}
