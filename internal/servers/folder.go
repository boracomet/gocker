package servers

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// folderScript says where a folder really is, what holds it and which computer this is. Listing it first wakes a
// storage that is mounted only when somebody needs it.
const folderScript = `export LC_ALL=C
t=; command -v timeout >/dev/null 2>&1 && t='timeout 8'
real=$($t readlink -f "$f") && [ -n "$real" ] || { echo missing; exit 0; }
$t ls "$real/." >/dev/null 2>&1; [ $? = 124 ] && { echo silent; exit 0; }
[ -d "$real" ] || { echo missing; exit 0; }
printf 'real %s\n' "$real"
printf 'disk %s\n' "$($t df -P "$real" 2>/dev/null | sed -n '2s/^.*[0-9-]%*  *\(\/.*\)$/\1/p')"
[ "$($t stat -f -c %T "$real" 2>/dev/null)" = autofs ] && echo waiting
printf 'host %s\n' "$(cat /etc/machine-id 2>/dev/null)"
`

// lookFolder looks at a folder of the server.
func (l *link) lookFolder(ctx context.Context, folder string) (core.SeenFolder, error) {
	var out bytes.Buffer
	err := l.run(ctx, "f='"+strings.ReplaceAll(folder, "'", `'\''`)+"'\n"+folderScript, &out)
	var failed *ssh.ExitError
	if err != nil && !errors.As(err, &failed) {
		if ctx.Err() != nil {
			return core.SeenFolder{}, ctx.Err()
		}
		return core.SeenFolder{}, explain(err, l.name(), l.target())
	}
	return readFolder(out.String())
}

func readFolder(said string) (seen core.SeenFolder, err error) {
	for line := range strings.Lines(said) {
		switch what, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " "); what {
		case "missing", "waiting":
			return seen, fs.ErrNotExist
		case "silent":
			return seen, context.DeadlineExceeded
		case "real":
			seen.Real = value
		case "disk":
			seen.Disk = value
		case "host":
			seen.Host = runtime.HostMark(value)
		}
	}
	if !strings.HasPrefix(seen.Real, "/") {
		return seen, fs.ErrNotExist
	}
	return seen, nil
}
