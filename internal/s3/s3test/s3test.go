// Package s3test is a storage in memory for tests. It checks signatures, so a client that signs wrongly is noticed.
package s3test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Server is one bucket.
type Server struct {
	Fail int // so many pieces of files are answered with 503 first
	Down bool

	mu                  sync.Mutex
	bucket, key, secret string
	files               map[string][]byte
	parts               map[string]map[int][]byte
	begun               map[string]string // the file of an upload
	n                   int
}

// New makes an empty bucket.
func New(bucket, key, secret string) *Server {
	return &Server{bucket: bucket, key: key, secret: secret, files: map[string][]byte{}, parts: map[string]map[int][]byte{}, begun: map[string]string{}}
}

// Files returns a copy of what is stored.
func (s *Server) Files() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.files)
}

// Set changes one stored file; nil deletes it.
func (s *Server) Set(key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if data == nil {
		delete(s.files, key)
		return
	}
	s.files[key] = data
}

// SetDown makes every request fail.
func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Down = down
}

// Open is the number of uploads that nobody finished or gave up.
func (s *Server) Open() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.parts)
}

func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0"?><Error><Code>%s</Code><Message>%s, says the test</Message></Error>`, code, code)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil || r.ContentLength > 0 && int64(len(body)) != r.ContentLength {
		fail(w, 400, "IncompleteBody")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	switch {
	case s.Down:
		fail(w, 503, "SlowDown")
		return
	case !s.signed(r):
		fail(w, 403, "SignatureDoesNotMatch")
		return
	case bucket != s.bucket:
		fail(w, 404, "NoSuchBucket")
		return
	}
	id := q.Get("uploadId")
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.n++
		id = "upload " + strconv.Itoa(s.n)
		s.parts[id], s.begun[id] = map[int][]byte{}, key
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
	case id != "" && s.parts[id] == nil:
		fail(w, 404, "NoSuchUpload")
	case r.Method == http.MethodPut && id != "":
		if s.Fail > 0 {
			s.Fail--
			fail(w, 503, "SlowDown")
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		s.parts[id][n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, n))
	case r.Method == http.MethodPost && id != "":
		var in struct {
			Part []struct {
				PartNumber int
				ETag       string
			}
		}
		if err := xml.Unmarshal(body, &in); err != nil || len(in.Part) != len(s.parts[id]) {
			fail(w, 400, "MalformedXML")
			return
		}
		var all []byte
		for i, p := range in.Part {
			if p.PartNumber != i+1 || p.ETag != fmt.Sprintf(`"%d"`, i+1) {
				fail(w, 400, "InvalidPart")
				return
			}
			all = append(all, s.parts[id][p.PartNumber]...)
		}
		s.files[key] = all
		delete(s.parts, id)
		io.WriteString(w, `<CompleteMultipartUploadResult></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodDelete && id != "":
		delete(s.parts, id)
		w.WriteHeader(204)
	case r.Method == http.MethodPut:
		s.files[key] = body
	case r.Method == http.MethodDelete:
		delete(s.files, key)
		w.WriteHeader(204)
	case r.Method == http.MethodGet && key == "" && q.Has("uploads"):
		type upload struct{ Key, UploadId string }
		var all struct {
			XMLName xml.Name `xml:"ListMultipartUploadsResult"`
			Upload  []upload
		}
		for id := range s.parts {
			if strings.HasPrefix(s.begun[id], q.Get("prefix")) {
				all.Upload = append(all.Upload, upload{s.begun[id], id})
			}
		}
		_ = xml.NewEncoder(w).Encode(all)
	case r.Method == http.MethodGet && key == "":
		s.list(w, q.Get("prefix"), q.Get("continuation-token"))
	case s.files[key] == nil && !slices.Contains(slices.Collect(maps.Keys(s.files)), key):
		fail(w, 404, "NoSuchKey")
	default:
		w.Header().Set("Content-Length", strconv.Itoa(len(s.files[key])))
		if r.Method == http.MethodGet {
			_, _ = w.Write(s.files[key])
		}
	}
}

// list gives two files a page, so that everybody learns to ask for the next one.
func (s *Server) list(w io.Writer, prefix, after string) {
	type object struct {
		Key          string
		Size         int
		LastModified string
	}
	var page struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		IsTruncated           bool
		NextContinuationToken string
		Contents              []object
	}
	for _, k := range slices.Sorted(maps.Keys(s.files)) {
		if !strings.HasPrefix(k, prefix) || k <= after {
			continue
		}
		if len(page.Contents) == 2 {
			page.IsTruncated, page.NextContinuationToken = true, page.Contents[1].Key
			break
		}
		page.Contents = append(page.Contents, object{k, len(s.files[k]), "2026-01-02T03:04:05.000Z"})
	}
	_ = xml.NewEncoder(w).Encode(page)
}

// signed computes the signature on its own, from what arrived.
func (s *Server) signed(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
	if !ok {
		return false
	}
	f := map[string]string{}
	for _, p := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		f[k] = v
	}
	who, scope, _ := strings.Cut(f["Credential"], "/")
	var headers strings.Builder
	for _, k := range strings.Split(f["SignedHeaders"], ";") {
		v := r.Header.Get(k)
		if k == "host" {
			v = r.Host
		}
		headers.WriteString(k + ":" + v + "\n")
	}
	raw := strings.Split(r.URL.RawQuery, "&")
	slices.Sort(raw)
	sum := sha256.Sum256([]byte(strings.Join([]string{r.Method, r.URL.EscapedPath(), strings.Join(raw, "&"), headers.String(), f["SignedHeaders"], r.Header.Get("X-Amz-Content-Sha256")}, "\n")))
	key := []byte("AWS4" + s.secret)
	for _, part := range append(strings.Split(scope, "/"), "AWS4-HMAC-SHA256\n"+r.Header.Get("X-Amz-Date")+"\n"+scope+"\n"+hex.EncodeToString(sum[:])) {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(part))
		key = m.Sum(nil)
	}
	return who == s.key && hex.EncodeToString(key) == f["Signature"]
}
