package terminal

import (
	"context"
	"io"
	"math"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"

	"github.com/boracomet/gocker/internal/core"
)

// Every terminal begins with a greeting: the name, then how the machine or the app is doing. The command line starts
// below it. It is written by us and not by the shell, so nobody's settings are touched and it works in every container.

// The colours of the panel on the dark ground of its terminal.
const (
	plain   = "\x1b[0m"
	bold    = "\x1b[1m"
	faint   = "\x1b[38;2;143;158;182m"
	line    = "\x1b[38;2;65;85;122m"
	navy    = "\x1b[38;2;169;194;239m"
	whale   = "\x1b[38;2;106;147;214m"
	sea     = "\x1b[38;2;127;180;201m"
	apricot = "\x1b[38;2;235;162;95m"
	good    = "\x1b[38;2;111;211;165m"
	warn    = "\x1b[38;2;240;194;102m"
	bad     = "\x1b[38;2;255;154;130m"
)

// The gopher on its whale, and below it the colour of every character.
var (
	picture = []string{
		`    . : .    n____n            `,
		`     ':'    ( o  o )     _   _ `,
		`   ___|_____(  ww  )__   \\_// `,
		`  /          ""  ""   \__/ /   `,
		` |  o                    _/    `,
		`  \___~__           __,-'      `,
	}
	colours = []string{
		`    sssss    gggggg            `,
		`     sss    g w  w g     b   b `,
		`   bbbsbbbbbg  ww  gbb   bbbbb `,
		`  b          gg  gg   bbbb b   `,
		` b  w                    bb    `,
		`  bbbbbbb           bbbbb      `,
	}
	ink = map[byte]string{'s': sea, 'g': apricot, 'w': bold, 'b': whale}

	wordmark = []string{
		` ██████╗  ██████╗  ██████╗██╗  ██╗███████╗██████╗ `,
		`██╔════╝ ██╔═══██╗██╔════╝██║ ██╔╝██╔════╝██╔══██╗`,
		`██║  ███╗██║   ██║██║     █████╔╝ █████╗  ██████╔╝`,
		`██║   ██║██║   ██║██║     ██╔═██╗ ██╔══╝  ██╔══██╗`,
		`╚██████╔╝╚██████╔╝╚██████╗██║  ██╗███████╗██║  ██║`,
		` ╚═════╝  ╚═════╝  ╚═════╝╚═╝  ╚═╝╚══════╝╚═╝  ╚═╝`,
	}
	smallName = []string{ // for a phone
		`┏━╸┏━┓┏━╸╻┏ ┏━╸┏━┓`,
		`┃╺┓┃ ┃┃  ┣┻┓┣╸ ┣┳┛`,
		`┗━┛┗━┛┗━╸╹ ╹┗━╸╹┗╸`,
	}
)

// painted is one line of the picture in its colours.
func painted(n int) string {
	var b strings.Builder
	last := ""
	for i := range len(picture[n]) {
		if c := ink[colours[n][i]]; c != "" && c != last {
			b.WriteString(plain + c)
			last = c
		}
		b.WriteByte(picture[n][i])
	}
	return b.String() + plain
}

func banner(cols int) []string {
	const gap = 2
	wide, both := ansi.StringWidth(wordmark[0]), len(picture[0])+ansi.StringWidth(wordmark[0])+gap
	var out []string
	switch {
	case cols > both:
		for i := range picture {
			out = append(out, painted(i)+strings.Repeat(" ", gap)+navy+wordmark[i]+plain)
		}
		out = append(out, line+strings.Repeat("~", both)+plain)
	case cols > wide+1:
		for _, l := range wordmark {
			out = append(out, " "+navy+l+plain)
		}
	default:
		for _, l := range smallName {
			out = append(out, " "+navy+l+plain)
		}
	}
	return out
}

// fact is one line of the summary.
type fact struct {
	name, value core.Text
	part        float64 // percent in use, drawn as a bar; -1 = no bar
	style       string
}

func bar(part float64) string {
	const cells = 10
	part = min(max(part, 0), 100)
	full := int(part/100*cells + 0.5)
	if full == 0 && part >= 1 {
		full = 1
	}
	c := good
	switch { // as the bars of the panel
	case part >= 90:
		c = bad
	case part >= 75:
		c = warn
	}
	return c + strings.Repeat("█", full) + line + strings.Repeat("░", cells-full) + plain
}

// tidy leaves out what would steer the terminal: names come from people and from other machines.
func tidy(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// fold breaks a line that is too long for a phone between its parts. A part that is too long by itself is cut.
func fold(s string, room int) []string {
	const between = " · "
	var out []string
	for _, part := range strings.Split(s, between) {
		if last := len(out) - 1; last >= 0 && ansi.StringWidth(out[last]+between+part) <= room {
			out[last] += between + part
		} else {
			out = append(out, ansi.Truncate(part, room, "…"))
		}
	}
	return out
}

// greeting puts the picture and the facts together, for a terminal of that many columns.
func greeting(cols int, locale string, facts []fact) string {
	var b strings.Builder
	say := func(s string) { b.WriteString(s + "\r\n") }
	for _, l := range banner(cols) {
		say(l)
	}
	say("")
	names := 0
	for _, f := range facts {
		names = max(names, ansi.StringWidth(tidy(f.name.In(locale))))
	}
	for _, f := range facts {
		label := tidy(f.name.In(locale))
		text := " " + faint + label + plain + strings.Repeat(" ", names-ansi.StringWidth(label)+2)
		room := cols - names - 4
		if f.part >= 0 && cols >= 50 {
			text += bar(f.part) + "  "
			room -= 12
		}
		for i, part := range fold(tidy(f.value.In(locale)), max(room, 1)) {
			if i > 0 {
				text = strings.Repeat(" ", cols-1-room)
			}
			say(text + f.style + part + plain)
		}
	}
	if len(facts) > 0 {
		say("")
	}
	return b.String()
}

func size(n uint64) core.Text {
	v, unit := float64(n), 0
	units := []string{"B", "KB", "MB", "GB", "TB"}
	for v >= 1024 && unit < len(units)-1 {
		v, unit = v/1024, unit+1
	}
	digits := 1
	if v >= 100 || unit < 2 || math.Round(v*10) == math.Round(v)*10 {
		digits = 0
	}
	return core.Join(" ", core.Number(v, digits), core.Plain(units[unit]))
}

func percent(v float64) core.Text { return core.Tf("%.0f%%", "%%%.0f", v) }

func usage(label core.Text, used, total uint64) fact {
	part := 100 * float64(used) / float64(total)
	return fact{label, core.Join(" · ", percent(part), core.Tf("%s of %s", "%s / %s", size(used), size(total))), part, ""}
}

func uptime(d time.Duration) core.Text {
	switch hours, minutes := int(d.Hours()), int(d.Minutes()); {
	case hours >= 48:
		return core.Tf("up for %d days", "%d gündür açık", hours/24)
	case hours >= 24:
		return core.T("up for 1 day", "1 gündür açık")
	case hours >= 2:
		return core.Tf("up for %d hours", "%d saattir açık", hours)
	case hours == 1:
		return core.T("up for 1 hour", "1 saattir açık")
	case minutes == 1:
		return core.T("up for 1 minute", "1 dakikadır açık")
	default:
		return core.Tf("up for %d minutes", "%d dakikadır açık", minutes)
	}
}

var (
	labelProcessor = core.T("Processor", "İşlemci")
	labelMemory    = core.T("Memory", "Bellek")
)

// machineFacts says how a machine is doing. What was not measured is left out.
func machineFacts(label core.Text, m core.MachineState) []fact {
	about := []core.Text{core.Plain(m.Name)}
	if m.System != "" {
		about = append(about, core.Plain(m.System))
	}
	if m.Cores > 1 {
		about = append(about, core.Tf("%d cores", "%d çekirdek", m.Cores))
	}
	if m.Uptime > 0 {
		about = append(about, uptime(m.Uptime))
	}
	all := []fact{{label, core.Join(" · ", about...), -1, bold}}
	if m.CPU >= 0 {
		all = append(all, fact{labelProcessor, percent(m.CPU), m.CPU, ""})
	} else if m.Load > 0 {
		all = append(all, fact{labelProcessor, core.Tf("load %s", "yük %s", core.Number(m.Load, 2)), -1, ""})
	}
	if m.MemTotal > 0 {
		all = append(all, usage(labelMemory, m.MemUsed, m.MemTotal))
	}
	if m.DiskTotal > 0 {
		all = append(all, usage(core.T("Disk", "Disk"), m.DiskUsed, m.DiskTotal))
	}
	return all
}

// tally says how the apps of a machine are doing.
func tally(all, running, broken int) fact {
	f := fact{core.T("Apps", "Uygulamalar"), core.T("No apps yet", "Henüz uygulama yok"), -1, faint}
	if all == 0 {
		return f
	}
	f.value, f.style = core.Tf("%d of %d running", "%d / %d çalışıyor", running, all), good
	if running < all {
		f.style = ""
	}
	if broken > 0 {
		f.value, f.style = core.Join(" · ", f.value, core.Tf("with problems: %d", "sorunlu: %d", broken)), bad
	}
	return f
}

// facts are what the greeting of a terminal tells. It only uses what was measured already, so nobody waits for it.
func (s *Service) facts(ctx context.Context, t ticket) []fact {
	ctx, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	if t.app != nil {
		about := core.Plain(t.app.Name)
		if t.service != "" {
			about = core.Join(" · ", about, core.Plain(t.service))
		}
		all := []fact{{core.T("App", "Uygulama"), about, -1, bold}}
		if s.o.Metrics == nil {
			return all
		}
		for _, u := range s.o.Metrics.AppUsage() {
			if u.AppID != t.app.ID || time.Since(time.UnixMilli(u.At)) > 3*time.Minute {
				continue
			}
			all = append(all, fact{labelProcessor, percent(u.CPUPercent), -1, ""}) // 100 is one core, so there is no whole to draw
			if u.MemoryLimit > 0 {
				all = append(all, usage(labelMemory, u.MemoryBytes, u.MemoryLimit))
			} else {
				all = append(all, fact{labelMemory, size(u.MemoryBytes), -1, ""})
			}
		}
		return all
	}
	var all []fact
	if t.server != "" {
		m, ok := s.o.Servers.Machine(t.server)
		if !ok {
			m = core.MachineState{Name: s.o.Servers.Name(t.server), CPU: -1}
		}
		all = machineFacts(core.T("Server", "Sunucu"), m)
	} else if s.o.Metrics != nil {
		all = machineFacts(core.T("Machine", "Makine"), s.o.Metrics.Machine(ctx))
	}
	if s.o.Tally != nil {
		if n, running, broken, err := s.o.Tally(ctx, t.server); err == nil {
			all = append(all, tally(n, running, broken))
		}
	}
	return all
}

// greeted writes the greeting right before the first thing the shell shows. A shell that could not be opened therefore
// greets nobody.
type greeted struct {
	io.Writer
	hello string
	once  sync.Once
}

func (g *greeted) Write(p []byte) (int, error) {
	var err error
	g.once.Do(func() { _, err = io.WriteString(g.Writer, g.hello) })
	if err != nil {
		return 0, err
	}
	return g.Writer.Write(p)
}

func (s *Service) greet(ctx context.Context, t ticket, locale string, term core.TermSize, w io.Writer) io.Writer {
	if t.app == nil && t.server == "" && runtime.GOOS == "windows" {
		return w // its pseudo console begins by clearing the screen
	}
	return &greeted{Writer: w, hello: greeting(int(term.Cols), locale, s.facts(ctx, t))}
}
