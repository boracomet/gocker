package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

// theme holds the colours of the web panel. The background always stays the terminal's own.
type theme struct {
	ink, soft, faint, line     color.Color
	navy, onNavy, apricot, sea color.Color
	selected                   color.Color
	good, warn, bad, info      color.Color
}

func newTheme(dark bool) theme {
	pick := lipgloss.LightDark(dark)
	c := func(light, dark string) color.Color { return pick(lipgloss.Color(light), lipgloss.Color(dark)) }
	return theme{
		ink: c("#16233d", "#edf1f7"), soft: c("#4b5b72", "#b1bed2"), faint: c("#65748a", "#8f9eb6"), line: c("#b4c2cc", "#41557a"),
		navy: c("#2b4470", "#a9c2ef"), onNavy: c("#ffffff", "#101b30"), apricot: c("#a8581a", "#eba25f"), sea: c("#35558c", "#7fb4c9"),
		selected: c("#e6edf7", "#22324f"),
		good:     c("#1e7a52", "#6fd3a5"), warn: c("#8a5a00", "#f0c266"), bad: c("#b3341a", "#ff9a82"), info: c("#2b5c9b", "#9cc1f5"),
	}
}

// state is the colour of an app's state or a version's status.
func (t theme) state(s string) color.Color {
	switch s {
	case "running", "live", "trial", "ok":
		return t.good
	case "deploying", "queued", "building", "starting", "waiting", "warn", "unchecked":
		return t.warn
	case "crashed", "failed", "bad":
		return t.bad
	}
	return t.faint
}
