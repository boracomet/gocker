package share

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/runtime"
)

// version is the cloudflared that is fetched when the machine has none. The checksums are the ones GitHub lists for
// the files of that release; a file with another one is never started.
const version = "2026.12.2"

const source = "https://github.com/cloudflare/cloudflared/releases/download/" + version + "/"

type download struct {
	file, sum string
	size      int64
}

var downloads = map[string]download{
	"linux/amd64":   {"cloudflared-linux-amd64", "758796d8fdea3c095a6899865e50a7a80b99d12d63a6e0e881ac14dcb1da51c2", 40733367},
	"linux/arm64":   {"cloudflared-linux-arm64", "4dcab96c353485a9b7f3919c2762f2875560553469460c821a696b6f16e2d947", 38129246},
	"darwin/amd64":  {"cloudflared-darwin-amd64.tgz", "f64432dc7b116f78f70853900cc2bb2fd8bc2d9b38acd704b23dcdce2cacfa97", 22082726},
	"darwin/arm64":  {"cloudflared-darwin-arm64.tgz", "9a01239dc2fbdb1af4b7ea7230db612069ae2e6a2ca4466ee70e18b04b7156e3", 20120113},
	"windows/amd64": {"cloudflared-windows-amd64.exe", "6957105acaf646bd45a85f651057bde93738a7124dc41d6324f8abfe530a7264", 56006800},
	"windows/arm64": {"cloudflared-windows-amd64.exe", "6957105acaf646bd45a85f651057bde93738a7124dc41d6324f8abfe530a7264", 56006800}, // Windows runs it too
}

var (
	errNotOffered = problem("no_program", "Cloudflare offers no ready-made program for this system. Install cloudflared yourself, on FreeBSD with: pkg install cloudflared. Then try again.",
		"Cloudflare bu sistem için hazır bir program sunmuyor. cloudflared programını kendiniz kurun, FreeBSD'de şu komutla: pkg install cloudflared. Sonra tekrar deneyin.")
	errNotFetched = problem("not_fetched", "The program cloudflared could not be fetched from GitHub. Check the internet connection of this machine and try again, or install cloudflared yourself.",
		"cloudflared programı GitHub'dan alınamadı. Bu makinenin internet bağlantısını kontrol edip tekrar deneyin ya da cloudflared programını kendiniz kurun.")
	errAltered = problem("altered", "The file that arrived is not the one Cloudflare published, so it was thrown away. Please try again later.",
		"Gelen dosya Cloudflare'in yayımladığı dosya değil, bu yüzden silindi. Lütfen daha sonra tekrar deneyin.")
)

// findProgram prefers the cloudflared the machine already has: somebody keeps that one up to date.
func (s *Service) findProgram(ctx context.Context) (string, error) {
	if p := runtime.FindTool("cloudflared"); p != "" {
		return p, nil
	}
	d, ok := downloads[goruntime.GOOS+"/"+goruntime.GOARCH]
	if !ok {
		return "", errNotOffered
	}
	select {
	case s.fetching <- struct{}{}:
		defer func() { <-s.fetching }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	dir, err := s.makeDir("bin")
	if err != nil {
		return "", err
	}
	exe := filepath.Join(dir, "cloudflared-"+version)
	if goruntime.GOOS == "windows" {
		exe += ".exe"
	}
	if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() {
		return exe, nil // it was checked before it got this name
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	if err := fetch(ctx, http.DefaultClient, source+d.file, d, exe); err != nil {
		return "", err
	}
	slog.Info("cloudflared was fetched", "version", version)
	s.dropOld(dir, exe)
	return exe, nil
}

// dropOld removes the program of an earlier Gocker. One that still runs stays until the next time.
func (s *Service) dropOld(dir, keep string) {
	files, _ := filepath.Glob(filepath.Join(dir, "cloudflared-*"))
	for _, f := range files {
		if f != keep {
			_ = os.Remove(f)
		}
	}
}

// fetch loads a file, compares it with its checksum and only then makes a program of it.
func fetch(ctx context.Context, client *http.Client, url string, d download, exe string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "gocker")
	res, err := client.Do(req)
	if err != nil {
		return errNotFetched.With(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errNotFetched.With(fmt.Errorf("%s: %s", url, res.Status))
	}
	tmp, err := os.CreateTemp(filepath.Dir(exe), "part-*")
	if err != nil {
		return notStored(err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(res.Body, d.size+1))
	if err != nil {
		var disk *os.PathError
		if errors.As(err, &disk) {
			return notStored(err)
		}
		return errNotFetched.With(err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); n != d.size || got != d.sum {
		return errAltered.With(fmt.Errorf("%s: %d bytes, sha256 %s", d.file, n, got))
	}
	name := tmp.Name()
	if strings.HasSuffix(d.file, ".tgz") {
		if name, err = unpack(tmp, filepath.Dir(exe)); err != nil {
			return notStored(err)
		}
		defer os.Remove(name)
	}
	_ = tmp.Close() // Windows does not rename an open file
	if err := os.Chmod(name, 0o700); err != nil {
		return notStored(err)
	}
	return notStored(os.Rename(name, exe))
}

func notStored(err error) error {
	if err == nil {
		return nil
	}
	return problem("not_stored", "The program cloudflared could not be stored in Gocker's data folder. Is the disk full?",
		"cloudflared programı Gocker'ın veri klasörüne kaydedilemedi. Disk dolu olabilir mi?").With(err)
}

// unpack takes the one program out of the archive for macOS and returns the name of the new file.
func unpack(f *os.File, dir string) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err != nil {
			return "", err // also when there is no program in it
		}
		if h.Typeflag != tar.TypeReg || filepath.Base(h.Name) != "cloudflared" {
			continue
		}
		out, err := os.CreateTemp(dir, "part-*")
		if err != nil {
			return "", err
		}
		_, err = io.Copy(out, io.LimitReader(tr, 200<<20))
		if err = errors.Join(err, out.Close()); err != nil {
			_ = os.Remove(out.Name())
			return "", err
		}
		return out.Name(), nil
	}
}
