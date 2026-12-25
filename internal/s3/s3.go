// Package s3 keeps files in storage that speaks the S3 protocol: AWS, Cloudflare R2, Backblaze B2, Hetzner, MinIO and
// many others. It knows only what backups need, and nothing outside the standard library.
package s3

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/httpx"
)

// Bucket is one place for files.
type Bucket struct {
	Endpoint  string // https://s3.eu-central-1.amazonaws.com
	Region    string // "auto" where there are none
	Name      string
	AccessKey string
	Secret    string

	HTTP  *http.Client     // nil: one that never follows a redirect
	Now   func() time.Time // nil: time.Now
	Pause time.Duration    // before the first new attempt; it doubles
}

// Error is an answer of the storage that says no.
type Error struct {
	Status  int
	Code    string // "NoSuchBucket", as the storage calls it
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("the storage answered %d %s: %s", e.Status, e.Code, e.Message)
}

// Code returns what the storage calls the problem, "" when err is something else.
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Object is one file in a bucket.
type Object struct {
	Key      string    `xml:"Key"`
	Size     int64     `xml:"Size"`
	Modified time.Time `xml:"LastModified"`
}

const (
	attempts = 4
	stubborn = 11     // attempts for a piece of a large file, about six minutes: a line that comes back must not cost all of it
	longest  = 32     // of the first pause, so a minute
	maxParts = 10_000 // of the protocol
	maxReply = 8 << 20
)

// PartSize is the smallest piece a large file is sent in.
const PartSize = 16 << 20

var plain = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: httpx.NotHidden}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Check tells what is wrong with the address, in the words of a programmer.
func (b *Bucket) Check() error {
	u, err := url.Parse(b.Endpoint)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || strings.Trim(u.Path, "/") != "" {
		return errors.New("not an address like https://s3.example.com")
	}
	return nil
}

// address is where a file lies. AWS wants the name of the bucket in front of the host, everybody else takes it as a folder.
func (b *Bucket) address(key string, q url.Values) (*url.URL, error) {
	if err := b.Check(); err != nil {
		return nil, err
	}
	u, _ := url.Parse(b.Endpoint)
	path := "/" + b.Name + "/" + key
	if strings.HasSuffix(u.Hostname(), ".amazonaws.com") && !strings.Contains(b.Name, ".") {
		u.Host, path = b.Name+"."+u.Host, "/"+key
	}
	u.Path, u.RawPath, u.RawQuery = path, escape(path, true), query(q)
	return u, nil
}

// send makes one request and tries again when the storage or the network had a bad moment. body is asked for a new
// reader every time.
func (b *Bucket) send(ctx context.Context, method, key string, q url.Values, header http.Header, size int64, body func() io.Reader) (*http.Response, error) {
	u, err := b.address(key, q)
	if err != nil {
		return nil, err
	}
	most := attempts
	if q.Has("partNumber") {
		most = stubborn
	}
	pause := b.Pause
	if pause == 0 {
		pause = 2 * time.Second
	}
	for try := 1; ; try++ {
		res, err := b.once(ctx, method, u, header, size, body)
		if err == nil || try == most || ctx.Err() != nil || !worthAnother(err) {
			return res, err
		}
		select {
		case <-time.After(min(pause<<(try-1), longest*pause)):
		case <-ctx.Done():
			return nil, err
		}
	}
}

func worthAnother(err error) bool {
	var e *Error
	return !errors.As(err, &e) || e.Status >= 500 || e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout || e.Code == "RequestTimeout"
}

func (b *Bucket) once(ctx context.Context, method string, u *url.URL, header http.Header, size int64, body func() io.Reader) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = io.NopCloser(body())
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), r)
	if err != nil {
		return nil, err
	}
	req.URL = u // with our own escaping, which is the one that is signed
	for k, v := range header {
		req.Header[k] = v
	}
	payload := emptyHash
	if body != nil {
		req.ContentLength = size
		if size == 0 {
			req.Body = http.NoBody
		}
		payload = "UNSIGNED-PAYLOAD" // what we send is encrypted and proves itself when it is read
	}
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	b.sign(req, payload, now())
	client := b.HTTP
	if client == nil {
		client = plain
	}
	res, err := client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) { // it repeats the address
			err = u.Err
		}
		return nil, err
	}
	if res.StatusCode < 300 {
		return res, nil
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	e := &Error{Status: res.StatusCode, Code: strconv.Itoa(res.StatusCode), Message: http.StatusText(res.StatusCode)}
	var x struct{ Code, Message string }
	if xml.Unmarshal(raw, &x) == nil && x.Code != "" {
		e.Code, e.Message = x.Code, x.Message
	} else if res.StatusCode == http.StatusNotFound {
		e.Code = "NoSuchKey" // HEAD has no body
	}
	return nil, e
}

func (b *Bucket) ask(ctx context.Context, method, key string, q url.Values, in []byte, out any) (http.Header, error) {
	var body func() io.Reader
	if in != nil {
		body = func() io.Reader { return bytes.NewReader(in) }
	}
	res, err := b.send(ctx, method, key, q, nil, int64(len(in)), body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	if err != nil {
		return nil, err
	}
	// Putting the pieces together can fail after the storage has already said 200.
	var x struct {
		XMLName       xml.Name
		Code, Message string
	}
	if xml.Unmarshal(raw, &x) == nil && x.XMLName.Local == "Error" {
		return nil, &Error{Status: http.StatusInternalServerError, Code: x.Code, Message: x.Message}
	}
	if out != nil {
		if err := xml.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("the storage gave an answer that is not S3: %w", err)
		}
	}
	return res.Header, nil
}

// Put stores size bytes under key. part returns a new reader for a piece of the file; it is asked again when a piece
// has to be sent once more, so nothing is kept in memory.
func (b *Bucket) Put(ctx context.Context, key string, size int64, part func(off, n int64) io.Reader) error {
	return b.put(ctx, key, size, PartSize, part)
}

func (b *Bucket) put(ctx context.Context, key string, size, piece int64, part func(off, n int64) io.Reader) (err error) {
	header := http.Header{"Content-Type": {"application/octet-stream"}}
	if size <= piece {
		res, err := b.send(ctx, http.MethodPut, key, nil, header, size, func() io.Reader { return part(0, size) })
		if err != nil {
			return err
		}
		return drain(res)
	}
	for size > piece*(maxParts-1) {
		piece *= 2
	}
	b.Tidy(ctx, key)
	var begun struct{ UploadId string }
	if _, err := b.ask(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, []byte{}, &begun); err != nil {
		return err
	}
	if begun.UploadId == "" {
		return errors.New("the storage did not begin the upload")
	}
	defer func() {
		if err != nil { // pieces that are never put together would cost money every month
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			_, _ = b.ask(ctx, http.MethodDelete, key, url.Values{"uploadId": {begun.UploadId}}, nil, nil)
		}
	}()
	type done struct {
		PartNumber int
		ETag       string
	}
	var all struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []done
	}
	for off := int64(0); off < size; off += piece {
		n := min(piece, size-off)
		no := len(all.Part) + 1
		res, err := b.send(ctx, http.MethodPut, key, url.Values{"partNumber": {strconv.Itoa(no)}, "uploadId": {begun.UploadId}}, nil, n, func() io.Reader { return part(off, n) })
		if err != nil {
			return fmt.Errorf("piece %d: %w", no, err)
		}
		all.Part = append(all.Part, done{no, res.Header.Get("ETag")})
		if err := drain(res); err != nil {
			return err
		}
	}
	raw, err := xml.Marshal(all)
	if err != nil {
		return err
	}
	_, err = b.ask(ctx, http.MethodPost, key, url.Values{"uploadId": {begun.UploadId}}, raw, nil)
	return err
}

// Tidy gives up uploads of the same file that an earlier program began and never ended. Their pieces cost money. A storage
// that does not want to list them is no reason not to send the file.
func (b *Bucket) Tidy(ctx context.Context, key string) {
	var open struct {
		XMLName xml.Name `xml:"ListMultipartUploadsResult"`
		Upload  []struct{ Key, UploadId string }
	}
	if _, err := b.ask(ctx, http.MethodGet, "", url.Values{"uploads": {""}, "prefix": {key}}, nil, &open); err != nil {
		return
	}
	for _, u := range open.Upload {
		if u.Key == key {
			_, _ = b.ask(ctx, http.MethodDelete, key, url.Values{"uploadId": {u.UploadId}}, nil, nil)
		}
	}
}

func drain(res *http.Response) error {
	defer res.Body.Close()
	_, err := io.Copy(io.Discard, io.LimitReader(res.Body, maxReply))
	return err
}

// Get opens a file. The caller closes it.
func (b *Bucket) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	res, err := b.send(ctx, http.MethodGet, key, nil, nil, 0, nil)
	if err != nil {
		return nil, 0, err
	}
	return res.Body, res.ContentLength, nil
}

// Size asks how large a stored file is.
func (b *Bucket) Size(ctx context.Context, key string) (int64, error) {
	res, err := b.send(ctx, http.MethodHead, key, nil, nil, 0, nil)
	if err != nil {
		return 0, err
	}
	return res.ContentLength, drain(res)
}

// Delete removes a file. One that is already gone is fine.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	_, err := b.ask(ctx, http.MethodDelete, key, nil, nil, nil)
	if c := Code(err); c == "NoSuchKey" || c == "404" {
		return nil
	}
	return err
}

// List returns every file whose name begins with prefix, up to limit.
func (b *Bucket) List(ctx context.Context, prefix string, limit int) ([]Object, error) {
	var out []Object
	for next := ""; ; {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if next != "" {
			q.Set("continuation-token", next)
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			IsTruncated           bool
			NextContinuationToken string
			Contents              []Object
		}
		if _, err := b.ask(ctx, http.MethodGet, "", q, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Contents...)
		if len(out) >= limit {
			return out[:limit], nil
		}
		if next = page.NextContinuationToken; !page.IsTruncated || next == "" {
			return slices.Clip(out), nil
		}
	}
}
