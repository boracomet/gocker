package core

import (
	"context"
	"path"
	"slices"
	"strings"
)

// HostFolder is a folder of the machine that an app gets. Only people who look after the whole panel give one away,
// so it stands apart from Volume: nothing that copies the settings of an app may take it along.
type HostFolder struct {
	Folder   string `json:"folder"` // on the machine
	Path     string `json:"path"`   // inside the container
	ReadOnly bool   `json:"readOnly"`

	ServerID string `json:"-"` // the machine it is on, "" = the panel's
	SeenFolder
}

// SeenFolder is what a folder was when somebody looked.
type SeenFolder struct {
	Real string `json:"-"` // where it is without any links
	Disk string `json:"-"` // where the disk or network storage that holds it is mounted, "" = not known
	Host string `json:"-"` // tells computers apart, "" = not known
}

// FolderLooker is a Driver whose apps can get folders of its machine.
type FolderLooker interface {
	// LookFolder refuses what is not there and what no app may have.
	LookFolder(ctx context.Context, folder string) (SeenFolder, error)
}

// machineFolders belong to the system of a machine, with everything in them.
var machineFolders = []string{"/etc", "/proc", "/sys", "/dev", "/run", "/var/run", "/boot", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/usr",
	"/var/lib/docker", "/var/lib/containers", "/var/lib/containerd"}

// MachineFolder tells whether a path of a machine belongs to its system or to the program that runs the containers.
func MachineFolder(p string) bool {
	return slices.ContainsFunc(machineFolders, func(dir string) bool { return InFolder(p, dir) })
}

// InFolder tells whether p is dir or lies in it.
func InFolder(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

var (
	// Whoever writes there could run programs as the system, or read what it keeps.
	alsoClosed = []string{"/var/lib", "/var/spool", "/var/log", "/root", "/efi", "/system", "/library", "/applications",
		"/windows", "/program files", "/program files (x86)", "/programdata"}
	closedAlone = []string{"/", "/var", "/home", "/users", "/private", "/volumes", "/tmp", "/var/tmp"}
	closedNames = []string{".ssh", ".gnupg", ".docker", ".colima", ".orbstack", ".rd", ".gocker", ".aws", ".kube"}
)

// ClosedFolder tells whether no app may ever have this folder of a machine. own are places that are closed on this
// machine besides, with everything above them.
func ClosedFolder(p string, own ...string) bool {
	p = plainFolder(p)
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case MachineFolder(p), slices.Contains(closedAlone, p),
		slices.ContainsFunc(alsoClosed, func(dir string) bool { return InFolder(p, dir) }),
		slices.ContainsFunc(parts, func(name string) bool { return slices.Contains(closedNames, name) }),
		(parts[0] == "home" || parts[0] == "users") && (len(parts) == 2 || parts[2] == "library" || parts[2] == "appdata"):
		return true
	}
	return slices.ContainsFunc(own, func(o string) bool {
		o = plainFolder(o)
		return o != "/" && (InFolder(p, o) || InFolder(o, p))
	})
}

// plainFolder writes the paths of all systems in one way. Some of them do not care about upper and lower case.
func plainFolder(p string) string {
	p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	if len(p) > 1 && p[1] == ':' {
		p = p[2:]
	}
	p = path.Clean("/" + p)
	for _, dir := range []string{"/etc", "/var", "/tmp"} { // on macOS these are links to there
		if InFolder(p, "/private"+dir) {
			return strings.TrimPrefix(p, "/private")
		}
	}
	return p
}
