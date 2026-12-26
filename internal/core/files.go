package core

import (
	"context"
	"io"
	"io/fs"
)

// Kinds of a File.
const (
	FileFolder = "folder"
	FileFile   = "file"
	FileLink   = "link"
	FileOther  = "other" // devices, sockets
)

// File is an entry of a folder inside an instance.
type File struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Size      int64  `json:"size"`
	ChangedAt int64  `json:"changedAt"`

	Mode fs.FileMode `json:"-"` // only the permissions; known for the files of a Disk
}

// Filer is a Driver that can show the files of an instance.
type Filer interface {
	// Files lists a folder of a running instance; more tells that there are others than those returned.
	Files(ctx context.Context, id, dir string) (list []File, more bool, err error)
	// ReadFile opens a file, or a folder as a tar archive. It works for stopped instances too.
	ReadFile(ctx context.Context, id, path string) (File, io.ReadCloser, error)
}

// FileWriter is a Filer that can also change the files of a running instance. kept tells whether the next version has
// them too. Nothing follows a link out of the folder that was named.
type FileWriter interface {
	// PutFile streams size bytes into a new file. Unless they all arrive, nothing is changed.
	PutFile(ctx context.Context, id, dir, name string, size int64, replace bool, from io.Reader) (kept bool, err error)
	MakeFolder(ctx context.Context, id, dir, name string) (kept bool, err error)
	DeleteFile(ctx context.Context, id, path string) error
}

// Part is one of the containers of an instance.
type Part struct {
	ID   string   // for a Filer
	Kept []string // the folders in it that outlive a version
}

// Grouper is a Driver whose instances consist of several containers.
type Grouper interface {
	// Part finds the container of a service, "" stands for the one that answers the visitors.
	Part(ctx context.Context, id, service string) (Part, error)
}

// LiveInstance finds the running instance of an app, "" when there is none; during a deployment the one visitors see.
func LiveInstance(ctx context.Context, d Driver, a App) (id string, err error) {
	list, err := d.List(ctx)
	for _, in := range list {
		if in.AppID == a.ID && in.Running && (id == "" || in.DeploymentID == a.CurrentID) {
			id = in.ID
		}
	}
	return id, err
}

// Disk is the files of a machine, as the account sees them that the panel uses there. Paths are whole and written with
// "/", on Windows too ("/C:/Users"). Errors are those of io/fs where one fits.
type Disk interface {
	Home(ctx context.Context) (string, error)
	// Real is the path without links in it. The last part has to exist.
	Real(ctx context.Context, path string) (string, error)
	// List tells what is in a folder, at most limit entries; more tells that there are others.
	List(ctx context.Context, dir string, limit int) (list []File, more bool, err error)
	// Look tells about one entry, and with follow about what a link leads to.
	Look(ctx context.Context, path string, follow bool) (File, error)
	Open(ctx context.Context, path string) (io.ReadCloser, error)
	// Create makes a new file that only the account can read. It fails when there is something of that name.
	Create(ctx context.Context, path string) (io.WriteCloser, error)
	Mkdir(ctx context.Context, path string) error
	// Rename fails when there is something of the new name, unless a file may be replaced.
	Rename(ctx context.Context, from, to string, replace bool) error
	// Remove deletes a file, a link or an empty folder.
	Remove(ctx context.Context, path string) error
	ReadLink(ctx context.Context, path string) (string, error)
	Link(ctx context.Context, to, path string) error
	// Dress gives a file or a folder its permissions and its date (0 = leave it).
	Dress(ctx context.Context, path string, mode fs.FileMode, changedAt int64) error
}
