package cli

import (
	"strings"
	"unicode"
)

// cell is one field of a table with its colour.
type cell struct{ text, style string }

// table prints rows under a heading. Every text may come from the panel.
func (s *session) table(head []string, rows [][]cell) {
	for _, r := range rows {
		for i := range r {
			r[i].text = word(r[i].text)
		}
	}
	s.exactTable(head, rows)
}

// exactTable is table for text that is clean already, has one line, and whose spaces matter.
func (s *session) exactTable(head []string, rows [][]cell) {
	all := make([][]cell, 0, len(rows)+1)
	first := make([]cell, len(head))
	for i, h := range head {
		first[i] = cell{h, faint}
	}
	all = append(append(all, first), rows...)
	s.write(s.out, layout(all, "", s.out.paint))
}

// columns lays out plain text of our own.
func columns(rows [][]string, indent string) string {
	all := make([][]cell, len(rows))
	for i, r := range rows {
		for _, c := range r {
			all[i] = append(all[i], cell{text: c})
		}
	}
	return layout(all, indent, func(_, text string) string { return text })
}

func layout(rows [][]cell, indent string, paint func(style, text string) string) string {
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], width(c.text))
		}
	}
	var b strings.Builder
	for _, r := range rows {
		last := len(r) - 1
		for last > 0 && r[last].text == "" { // no spaces at the end of a line
			last--
		}
		b.WriteString(indent)
		for i, c := range r[:last+1] {
			b.WriteString(paint(c.style, c.text))
			if i < last {
				b.WriteString(strings.Repeat(" ", widths[i]-width(c.text)+2))
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// width is how many columns a terminal uses for s, close enough for tables.
func width(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		case isWide(r):
			n += 2
		default:
			n++
		}
	}
	return n
}

// isWide covers the East Asian scripts and emoji that take two columns (Unicode TR11, in broad strokes).
func isWide(r rune) bool {
	if r < 0x1100 {
		return false
	}
	switch {
	case r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf && r != 0x303f, r >= 0xac00 && r <= 0xd7a3, r >= 0xf900 && r <= 0xfaff,
		r >= 0xfe30 && r <= 0xfe6f, r >= 0xff00 && r <= 0xff60, r >= 0xffe0 && r <= 0xffe6,
		r >= 0x1f300 && r <= 0x1f64f, r >= 0x1f680 && r <= 0x1f6ff, r >= 0x1f900 && r <= 0x1f9ff, r >= 0x20000 && r <= 0x3fffd:
		return true
	}
	return false
}

// short cuts s to at most n characters.
func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
