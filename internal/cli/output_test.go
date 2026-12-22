package cli

import (
	"bufio"
	"errors"
	"io"
	"log"
	"runtime"
	"strings"
	"testing"
)

func quietLog() *log.Logger { return log.New(io.Discard, "", 0) }

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"plain çğıİöşü 漢字 👋\tx":            "plain çğıİöşü 漢字 👋\tx",
		"\x1b[31mred\x1b[0m":               "red",
		"\x1b]0;title\x07a":                "a",
		"\x1b]52;c;aGk=\x1b\\a":            "a", // writes to the clipboard
		"\x1b]8;;http://x\x1b\\link":       "link",
		"\x1b]never ends":                  "never ends",
		"\x1bP1$r\x1b\\a\x1b_x\x1b\\b":     "ab",
		"\u009b2Ja\u009d0;x\u009cb\u0085c": "abc",
		"\x1b(Ba\x1bcb\x1b7c\x1b":          "abc",
		"a\rb\bc\x7f\x00d":                 "abcd",
		"\x1b[2\x1b[2Jx":                   "x",
		"abc\u202edef\u2066\u200f":         "abcdef",
		"bad \xff\x9b2J":                   "bad \uFFFD2J",
	} {
		if got := clean(in, false); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"\x1b[1;31mred\x1b[m x": "\x1b[1;31mred\x1b[m x\x1b[0m", "\x1b[38:2::1:2:3mx": "\x1b[38:2::1:2:3mx\x1b[0m",
		"\x1b[2Jx": "x", "\x1b[?25lx": "x", "\x1b[>4;2mx": "x", "\x1b[ mx": "x", "\u009b31mx": "x", "\x1b[" + strings.Repeat("1;", 50) + "mx": "x",
	} {
		if got := clean(in, true); got != want {
			t.Errorf("colours, %q: %q, want %q", in, got, want)
		}
	}
	if got, err := cleanJSON([]byte("{\"b\":\"\u009b\x7f\u202e\",\"a\":1}")); err != nil || got != "{\n  \"b\": \"\\u009b\\u007f\\u202e\",\n  \"a\": 1\n}" {
		t.Errorf("%q, %v", got, err)
	}
}

func TestTableLinesUp(t *testing.T) {
	got := columns([][]string{{"Işık", "1"}, {"漢字漢字", "2"}, {"e\u0301", "3"}, {"👋", "4"}, {"x", ""}}, " ")
	want := " Işık      1\n 漢字漢字  2\n e\u0301         3\n 👋        4\n x\n"
	if got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}
}

func TestColoursOnlyOnATerminal(t *testing.T) {
	k := &sink{w: io.Discard}
	if k.paint(red, "x") != "x" {
		t.Error("colours in a file")
	}
	k.colour = true
	if k.paint(red, "x") != red+"x"+reset {
		t.Error("no colours on a terminal")
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestFullDiskIsNoSuccess(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	runWith(t, func(s *session) { s.out = newSink(fullDisk{}) }, "apps", "--json").want(t, 1, "could not be written")
}

// A small answer must not need a lot of memory.
func TestAnswersThatWouldFillTheMemory(t *testing.T) {
	deep := func(n int) []byte {
		return []byte(strings.Repeat(`{"a":[`, n/2) + `"]}\"[["` + strings.Repeat("]}", n/2))
	}
	if _, err := cleanJSON(deep(maxDepth)); err != nil {
		t.Errorf("%d levels: %v", maxDepth, err)
	}
	if _, err := cleanJSON(deep(maxDepth + 2)); err == nil {
		t.Error("too many levels were printed")
	}
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps", `{"items":[`+strings.Repeat("{},", maxAnswer/3)+`{}]}`)
	gocker(t, "apps").want(t, 1, "not the way a Gocker panel does")
	// 200 variables of 32 KB are allowed.
	f = newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/env", `{"items":[{"key":"A","value":"`+strings.Repeat("x", 6<<20)+`"}]}`)
	gocker(t, "env", "blog", "--json").want(t, 0)

	endless := strings.NewReader("event: log\n" + strings.Repeat("data: "+strings.Repeat("x", 60)+"\n", 40*maxEvent/60))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_ = readEvents(endless, func() {}, func(event) bool { t.Error("half an event"); return false })
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 16*maxEvent {
		t.Errorf("an event without an end took %d MB", used>>20)
	}
}

func TestReadEvents(t *testing.T) {
	huge := "event: log\ndata: " + strings.Repeat("x", maxEvent+10) + "\n\n"
	many := "event: log\n" + strings.Repeat("data: "+strings.Repeat("x", 1000)+"\n", 1100) + "\n"
	in := ": ping\n\n" + huge + many + "event:a\r\ndata: 1\r\ndata:2\r\n\r\nid: 5\nretry: 1\nevent: b\n\nevent: cut\ndata: off"
	var got []string
	lines := 0
	err := readEvents(strings.NewReader(in), func() { lines++ }, func(e event) bool {
		got = append(got, e.name+"="+string(e.data))
		return true
	})
	if err != io.EOF || strings.Join(got, "|") != "a=1\n2|b=" || lines == 0 {
		t.Errorf("%d events, %v", len(got), err)
	}
	err = readEvents(bufio.NewReader(strings.NewReader("event: a\n\nevent: b\n\n")), func() {}, func(event) bool { return false })
	if err == nil || err == io.EOF {
		t.Errorf("went on after the reader left: %v", err)
	}
}
