package core

import "strings"

const roomApart = "apart"

// RoomOf names the network of an app: "" is the one all apps share. project is that of the app when it is kept apart.
// alone means a preview that must not reach any app: those of one such project have a room of their own.
func RoomOf(project string, alone bool) string {
	switch {
	case !alone:
		return project
	case project == "":
		return roomApart
	}
	return project + "-" + roomApart
}

// IsRoom tells whether a word is the name of a room, other than the shared one.
func IsRoom(s string) bool { return s == roomApart || strings.HasPrefix(s, "prj_") }

// AtHome tells whether an app is only in the rooms where it belongs. Nobody knows of an empty list, so it is fine.
func (a App) AtHome(rooms []string) bool {
	if len(rooms) == 0 {
		return true
	}
	return len(rooms) == 1 && (rooms[0] == a.Room || a.Preview.Of != "" && rooms[0] == RoomOf(a.Room, true))
}
