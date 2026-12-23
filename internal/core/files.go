package core

import (
	"context"
	"io"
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
}

// Filer is a Driver that can show the files of an instance.
type Filer interface {
	// Files lists a folder of a running instance; more tells that there are others than those returned.
	Files(ctx context.Context, id, dir string) (list []File, more bool, err error)
	// ReadFile opens a file, or a folder as a tar archive. It works for stopped instances too.
	ReadFile(ctx context.Context, id, path string) (File, io.ReadCloser, error)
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
