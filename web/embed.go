// Package web holds the panel's pages. They are plain files: no build step, embedded in the binary.
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/boracomet/gocker/internal/lang"
)

//go:embed static
var embedded embed.FS

type file struct {
	raw, zip    []byte
	etag, ctype string
}

// Handler serves the pages. With dev set they are read from disk on every request, so edits show at once.
func Handler(dev bool) http.Handler {
	root, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err) // the folder is compiled in
	}
	if dev {
		root = os.DirFS("web/static")
	}
	h := &handler{root: root, dev: dev, cache: map[string]*file{}}
	return h
}

type handler struct {
	root  fs.FS
	dev   bool
	mu    sync.Mutex
	cache map[string]*file
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	f, err := h.load(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	head := w.Header()
	head.Set("Content-Type", f.ctype)
	head.Set("ETag", f.etag)
	head.Set("Cache-Control", "no-cache") // always ask, answer 304: an update never leaves old scripts behind
	head.Add("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == f.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := f.raw
	if f.zip != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		head.Set("Content-Encoding", "gzip")
		body = f.zip
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

func (h *handler) load(name string) (*file, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if f := h.cache[name]; f != nil && !h.dev {
		return f, nil
	}
	raw, err := h.read(name)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	f := &file{raw: raw, etag: `"` + hex.EncodeToString(sum[:8]) + `"`, ctype: contentType(name)}
	var b bytes.Buffer
	z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if _, err := z.Write(raw); err == nil && z.Close() == nil && b.Len() < len(raw) {
		f.zip = b.Bytes()
	}
	h.cache[name] = f
	return f, nil
}

func (h *handler) read(name string) ([]byte, error) {
	if code, ok := strings.CutPrefix(name, "assets/lang/"); ok {
		if raw := lang.Raw(strings.TrimSuffix(code, ".json")); raw != nil {
			return raw, nil
		}
		return nil, fs.ErrNotExist
	}
	return fs.ReadFile(h.root, name)
}

// contentType does not ask the operating system first: a Windows registry can claim that .js is text/plain.
func contentType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json"
	case ".svg":
		return "image/svg+xml"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}
