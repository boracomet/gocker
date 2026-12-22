package cli

import (
	"os"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemLanguage is the language of Windows' own menus, for example "tr-TR".
func systemLanguage() string {
	tags, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil || len(tags) == 0 {
		return ""
	}
	return tags[0]
}

// understandsColour turns on colour codes for a console window. Old consoles cannot do it.
func understandsColour(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_PROCESSED_OUTPUT|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

var peekConsoleInput = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekConsoleInputW")

// inputRecord is an INPUT_RECORD that holds a KEY_EVENT_RECORD,
// see https://learn.microsoft.com/en-us/windows/console/key-event-record-str.
type inputRecord struct {
	kind                    uint16
	_                       uint16
	down                    int32
	repeat, key, scan, char uint16
	state                   uint32
}

const keyEvent = 1

// arrives reports whether a console has something to read now or within the time. Letting go of a key or moving
// the mouse is an event too, so the events have to be looked at.
func arrives(f *os.File, within time.Duration) bool {
	for until := time.Now().Add(within); ; time.Sleep(10 * time.Millisecond) {
		var events [256]inputRecord
		var n uint32
		ok, _, _ := peekConsoleInput.Call(f.Fd(), uintptr(unsafe.Pointer(&events[0])), uintptr(len(events)), uintptr(unsafe.Pointer(&n)))
		if ok == 0 {
			return false
		}
		if slices.ContainsFunc(events[:min(int(n), len(events))], func(e inputRecord) bool { return e.kind == keyEvent && e.down != 0 && e.char != 0 }) {
			return true
		}
		if time.Now().After(until) {
			return false
		}
	}
}
