package runtime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// A version of a compose project is kept on the panel's machine: the files as they were, and which images belong to
// them. So an older version comes back exactly, on whatever machine the app runs.

// packed is what is known about a stored version without unpacking it.
type packed struct {
	File   string            `json:"file"`   // the compose file inside the archive
	Images map[string]string `json:"images"` // what every service runs
	Built  []string          `json:"built"`  // services whose image was built here
}

var artifactPattern = lazyre.New(`^compose/([A-Za-z0-9][A-Za-z0-9_-]{0,63})/([A-Za-z0-9][A-Za-z0-9_-]{0,63})$`)

func composeArtifact(appID, deploymentID string) string {
	return "compose/" + appID + "/" + deploymentID
}

// stored is the path of a version without its ending.
func (c *Compose) stored(artifact string) (string, error) {
	m := artifactPattern.FindStringSubmatch(artifact)
	if m == nil {
		return "", errArtifactMissing
	}
	return filepath.Join(c.o.Dir, m[1], m[2]), nil
}

func (c *Compose) load(artifact string) (base string, p packed, err error) {
	if base, err = c.stored(artifact); err != nil {
		return "", p, err
	}
	raw, err := os.ReadFile(base + ".json")
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	if err == nil {
		_, err = os.Stat(base + ".tar.gz")
	}
	if err != nil {
		return "", p, errArtifactMissing.With(err)
	}
	return base, p, nil
}

// contents lists an archive: its folders, its other entries, and a sum of every file.
type contents struct {
	dirs, files []string
	sums        map[string]string
}

// pack stores the folder dir. Links that lead out of it are left out: on the machine they would lead anywhere.
func pack(ctx context.Context, dir, file string, log io.Writer) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	zip, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		tw := tar.NewWriter(pw)
		err := writeTree(ctx, tw, root, func(rel string, _ bool) (bool, bool) {
			return isGit(rel) || rel == ".gocker-files" || strings.ContainsAny(rel, "\n\r"), false
		})
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	in, tw := tar.NewReader(pr), tar.NewWriter(zip)
	for {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeSymlink && (path.IsAbs(h.Linkname) || !filepath.IsLocal(filepath.FromSlash(path.Join(path.Dir(h.Name), h.Linkname)))) {
			fmt.Fprintf(log, "Left out, because it leads out of the project: %s\n", h.Name)
			continue
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, in); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), zip.Close(), out.Close())
}

func look(file string) (contents, error) {
	c := contents{sums: map[string]string{}}
	f, err := os.Open(file)
	if err != nil {
		return c, err
	}
	defer f.Close()
	zip, err := gzip.NewReader(f)
	if err != nil {
		return c, err
	}
	for in := tar.NewReader(zip); ; {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			return c, nil
		}
		if err != nil {
			return c, err
		}
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeDir {
			c.dirs = append(c.dirs, name)
			continue
		}
		sum := sha256.New()
		fmt.Fprintf(sum, "%c %o %s\n", h.Typeflag, h.Mode, h.Linkname)
		if _, err := io.Copy(sum, in); err != nil {
			return c, err
		}
		c.files, c.sums[name] = append(c.files, name), hex.EncodeToString(sum.Sum(nil))
	}
}

// seen sums up what the files at rel look like, "" when the version has none there.
func (c contents) seen(rel string) string {
	sum, any := sha256.New(), false
	for _, name := range slices.Sorted(slices.Values(c.files)) {
		if rel == "." || name == rel || strings.HasPrefix(name, rel+"/") {
			any = true
			fmt.Fprintf(sum, "%s %s\n", name, c.sums[name])
		}
	}
	if !any {
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// filesLabel changes when files change that a service sees: compose itself does not look into them, and the service
// would go on with the old ones.
func (c contents) filesLabel(f *compose.File, dir string) func(service string) string {
	return func(service string) string {
		sum, any := sha256.New(), false
		for _, b := range f.Binds() {
			if rel, ok := compose.Within(dir, b.Source); ok && b.Service == service {
				if s := c.seen(rel); s != "" {
					any = true
					fmt.Fprintf(sum, "%s %s\n", rel, s)
				}
			}
		}
		if !any {
			return ""
		}
		return hex.EncodeToString(sum.Sum(nil))[:32]
	}
}

// findFile finds the compose file of a version. want is what the app says, relative to the top.
func (c contents) findFile(folder, want string) (string, error) {
	if want != "" {
		if name := path.Join(folder, want); slices.Contains(c.files, name) {
			return name, nil
		}
		return "", core.Bad("composeFile", "no_compose_file", core.Tf("There is no file “%s” in this version of the code.", "Kodun bu sürümünde “%s” dosyası yok.", path.Join(folder, want)))
	}
	for _, n := range compose.Names {
		if name := path.Join(folder, n); slices.Contains(c.files, name) {
			return name, nil
		}
	}
	return "", core.Bad("composeFile", "no_compose_file", core.T(
		"There is no compose file in this folder. It is usually called compose.yaml or docker-compose.yml.",
		"Bu klasörde compose dosyası yok. Adı genellikle compose.yaml ya da docker-compose.yml olur."))
}

// copyVersion gives a stored version a second name.
func copyVersion(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	if err := os.Link(from, to); err == nil || errors.Is(err, fs.ErrExist) {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func openPacked(file string) (io.Closer, *gzip.Reader, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	zip, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, zip, nil
}

// readPacked returns one file of a version.
func readPacked(file, name string) ([]byte, error) {
	f, zip, err := openPacked(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	for in := tar.NewReader(zip); ; {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			return nil, errArtifactMissing.With(fmt.Errorf("%s is not in it", name))
		}
		if err != nil {
			return nil, err
		}
		if path.Clean(h.Name) == name {
			return io.ReadAll(io.LimitReader(in, compose.MaxText+1))
		}
	}
}
