package backup

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"strings"
)

const copyBuffer = 128 << 10

// pack writes a complete archive. Every file of the manifest is read from open and closed again; done, when
// it is not nil, is called after each of them so its space can be given back early.
func pack(ctx context.Context, w io.Writer, m manifest, open func(i int) (io.ReadCloser, error), done func(i int)) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(w, copyBuffer)
	// The fastest level: it is several times quicker than the default and the files are only a little larger.
	gz, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: manifestName, Mode: 0o600, Size: int64(len(raw))}); err != nil {
		return err
	}
	if _, err := tw.Write(raw); err != nil {
		return err
	}
	for i, f := range m.Files {
		if err := packFile(ctx, tw, f, func() (io.ReadCloser, error) { return open(i) }); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		if done != nil {
			done(i)
		}
	}
	return errors.Join(tw.Close(), gz.Close(), out.Flush())
}

func packFile(ctx context.Context, tw *tar.Writer, f manifestFile, open func() (io.ReadCloser, error)) error {
	r, err := open()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.Name, Mode: 0o600, Size: f.Size}); err != nil {
		return err
	}
	// checked notices when the file is no longer the one the manifest describes.
	_, err = io.CopyBuffer(struct{ io.Writer }{tw}, checked(ctxReader{ctx, r}, f), make([]byte, copyBuffer))
	return err
}

// unpack reads a whole archive and trusts nothing in it: only the files the manifest names may follow, in
// that order, as plain files of the announced size. accept sees the manifest before anything else is read.
// take gets the content of every file; what it was given is only known to be right when unpack returns nil.
func unpack(ctx context.Context, r io.Reader, kind string, accept func(*manifest) error, take func(f manifestFile, r io.Reader) error) (*manifest, error) {
	gz, err := gzip.NewReader(bufio.NewReaderSize(ctxReader{ctx, r}, copyBuffer))
	if err != nil {
		return nil, damaged(ctx, err)
	}
	tr := tar.NewReader(gz)
	m, err := readManifest(tr)
	if err != nil {
		return nil, damaged(ctx, err)
	}
	if err := m.check(kind); err != nil {
		return nil, err
	}
	if accept != nil {
		if err := accept(m); err != nil {
			return nil, err
		}
	}
	for _, f := range m.Files {
		h, err := tr.Next()
		if err != nil {
			return nil, damaged(ctx, err)
		}
		if h.Name != f.Name || h.Typeflag != tar.TypeReg || h.Size != f.Size || isSparse(h) {
			return nil, errDamaged.With(fmt.Errorf("unexpected entry %q", h.Name))
		}
		content := checked(tr, f)
		if err := take(f, content); err != nil {
			return nil, damaged(ctx, err)
		}
		if _, err := io.Copy(io.Discard, content); err != nil {
			return nil, damaged(ctx, err)
		}
	}
	if h, err := tr.Next(); err == nil {
		return nil, errDamaged.With(fmt.Errorf("extra entry %q", h.Name))
	} else if err != io.EOF {
		return nil, damaged(ctx, err)
	}
	// Reading to the end checks the last checksum of gzip. Nothing worth reading can follow the archive.
	if n, err := io.Copy(io.Discard, io.LimitReader(gz, copyBuffer)); err != nil || n == copyBuffer {
		return nil, damaged(ctx, errors.Join(err, errors.New("data after the end")))
	}
	return m, nil
}

func readManifest(tr *tar.Reader) (*manifest, error) {
	h, err := tr.Next()
	if err != nil {
		return nil, err
	}
	if h.Name != manifestName || h.Typeflag != tar.TypeReg || h.Size > maxManifest || isSparse(h) {
		return nil, fmt.Errorf("the first entry is %q", h.Name)
	}
	var m manifest
	if err := json.NewDecoder(tr).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// peek returns only the manifest of an archive.
func peek(r io.Reader, kind string) (*manifest, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, errDamaged.With(err)
	}
	m, err := readManifest(tar.NewReader(gz))
	if err != nil {
		return nil, errDamaged.With(err)
	}
	return m, m.check(kind)
}

// checkedReader ends with errDamaged instead of io.EOF when the content is not what the manifest promised.
// A driver that reads from it therefore never mistakes a damaged volume for a complete one.
type checkedReader struct {
	r    io.Reader
	want manifestFile
	h    hash.Hash
	n    int64
}

func checked(r io.Reader, f manifestFile) *checkedReader {
	return &checkedReader{r: r, want: f, h: sha256.New()}
}

func (c *checkedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.h.Write(p[:n])
	c.n += int64(n)
	if c.n > c.want.Size || err == io.EOF && (c.n != c.want.Size || hex.EncodeToString(c.h.Sum(nil)) != c.want.SHA256) {
		return 0, errDamaged.With(fmt.Errorf("%s does not match its checksum", c.want.Name))
	}
	return n, err
}

// checkVolume reads one volume's tar to its end. Links are part of an app's data and stay allowed: the
// drivers create them inside the volume only. Everything else that could reach outside or grow without
// limit is refused before a running app is touched.
func checkVolume(r io.Reader) error {
	in := bufio.NewReaderSize(r, copyBuffer)
	tr := tar.NewReader(in)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, in)
			return err
		}
		if err != nil {
			return err
		}
		inside := isInside(h.Name)
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink:
		case tar.TypeLink:
			inside = inside && isInside(h.Linkname)
		default:
			return fmt.Errorf("entry %q has the type %q", h.Name, h.Typeflag)
		}
		if !inside {
			return fmt.Errorf("entry %q leaves the volume", h.Name)
		}
		if isSparse(h) {
			return fmt.Errorf("entry %q is a sparse file", h.Name)
		}
	}
}

func isInside(name string) bool {
	clean := path.Clean(name)
	return !strings.ContainsRune(name, 0) && !path.IsAbs(name) && clean != ".." && !strings.HasPrefix(clean, "../")
}

// isSparse finds files that claim a size without bringing the bytes: a tiny archive of them fills a disk.
func isSparse(h *tar.Header) bool {
	if h.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// ctxReader lets long copies end when their context does.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := context.Cause(r.ctx); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// createFile makes a new private file and hands it to write. It is on the disk when createFile returns nil.
func createFile(name string, write func(w io.Writer) error) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err = write(f); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
