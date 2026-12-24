package runtime

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// maxShebang is the longest first line that every system accepts.
const maxShebang = 120

// Relocated repairs the built versions after the folder of the driver has moved. They are told where they lie at every
// start, but Python writes the full path of a virtual environment into its scripts.
func Relocated(from, to string) error {
	envs, err := filepath.Glob(filepath.Join(to, "releases", "*", "*", "*", "pyvenv.cfg"))
	for _, cfg := range envs {
		files, gerr := filepath.Glob(filepath.Join(filepath.Dir(cfg), "bin", "*"))
		err = errors.Join(err, gerr)
		for _, f := range append(files, cfg) {
			err = errors.Join(err, readdress(f, []byte(from+string(filepath.Separator)), []byte(to+string(filepath.Separator))))
		}
	}
	return err
}

func readdress(file string, from, to []byte) error {
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 { // python itself is a link
		return err
	}
	raw, err := os.ReadFile(file)
	if err != nil || !bytes.Contains(raw, from) || slices.Contains(raw, 0) {
		return err
	}
	out := bytes.ReplaceAll(raw, from, to)
	if line, rest, ok := bytes.Cut(out, []byte("\n")); ok {
		if python, script := bytes.CutPrefix(line, []byte("#!")); script && bytes.HasPrefix(python, to) && (bytes.ContainsRune(python, ' ') || len(line) > maxShebang) {
			// The system takes no such name for a program, so a shell starts it. For Python the same two lines are
			// a string that does nothing. pip writes them too.
			out = slices.Concat([]byte("#!/bin/sh\n'''exec' \""), python, []byte("\" \"$0\" \"$@\"\n' '''\n"), rest)
		}
	}
	tmp := file + ".new"
	if err := os.WriteFile(tmp, out, st.Mode().Perm()); err != nil {
		return err
	}
	return errors.Join(os.Chmod(tmp, st.Mode().Perm()), os.Rename(tmp, file))
}
