package s3

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/s3/s3test"
)

// The examples of the AWS documentation, with its published example keys.
func TestSignature(t *testing.T) {
	b := &Bucket{Endpoint: "https://s3.amazonaws.com", Region: "us-east-1", Name: "examplebucket", AccessKey: "AKIAIOSFODNN7EXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	at := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		key    string
		q      url.Values
		header http.Header
		want   string
	}{
		{"test.txt", nil, http.Header{"Range": {"bytes=0-9"}}, "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		{"", url.Values{"lifecycle": {""}}, nil, "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		{"", url.Values{"max-keys": {"2"}, "prefix": {"J"}}, nil, "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	} {
		u, err := b.address(c.key, c.q)
		if err != nil {
			t.Fatal(err)
		}
		req := &http.Request{Method: http.MethodGet, URL: u, Header: http.Header{}}
		for k, v := range c.header {
			req.Header[k] = v
		}
		b.sign(req, emptyHash, at)
		if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+c.want) {
			t.Errorf("%s?%s: %s", c.key, u.RawQuery, got)
		}
	}
}

func bucket(t *testing.T) (*Bucket, *s3test.Server) {
	fake := s3test.New("backups", "key", "secret")
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return &Bucket{Endpoint: srv.URL, Region: "auto", Name: "backups", AccessKey: "key", Secret: "secret", Pause: time.Millisecond}, fake
}

func roundTrip(t *testing.T, b *Bucket, key string, size, piece int64) {
	t.Helper()
	data := make([]byte, size)
	_, _ = rand.Read(data)
	part := func(off, n int64) io.Reader { return io.NewSectionReader(bytes.NewReader(data), off, n) }
	if err := b.put(t.Context(), key, size, piece, part); err != nil {
		t.Fatalf("%d bytes: %v", size, err)
	}
	if n, err := b.Size(t.Context(), key); err != nil || n != size {
		t.Fatalf("size %d, %v", n, err)
	}
	r, _, err := b.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes came back as %d, %v", size, len(got), err)
	}
}

func TestRoundTrip(t *testing.T) {
	b, fake := bucket(t)
	roundTrip(t, b, "panel/a b+ş&=.enc", 0, 100)
	roundTrip(t, b, "panel/small", 100, 100)
	fake.Fail = 2 // two pieces are refused once
	roundTrip(t, b, "panel/large", 1050, 100)

	all, err := b.List(t.Context(), "panel/", 100)
	if err != nil || len(all) != 3 || all[2].Key != "panel/small" || all[2].Size != 100 {
		t.Fatalf("%+v, %v", all, err)
	}
	for range 2 {
		if err := b.Delete(t.Context(), "panel/small"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := b.Get(t.Context(), "panel/small"); Code(err) != "NoSuchKey" {
		t.Fatalf("a deleted file: %v", err)
	}
}

func TestRefused(t *testing.T) {
	b, fake := bucket(t)
	part := func(_, n int64) io.Reader { return bytes.NewReader(make([]byte, n)) }
	wrong := *b
	wrong.Secret = "other"
	if err := wrong.Put(t.Context(), "x", 1, part); Code(err) != "SignatureDoesNotMatch" {
		t.Errorf("a wrong key: %v", err)
	}
	wrong = *b
	wrong.Name = "nowhere"
	if err := wrong.Put(t.Context(), "x", 1, part); Code(err) != "NoSuchBucket" {
		t.Errorf("a wrong bucket: %v", err)
	}
	fake.Fail = 100
	if err := b.put(t.Context(), "x", 500, 100, part); err == nil || fake.Open() != 0 {
		t.Errorf("a broken upload: %v, %d left open", err, fake.Open())
	}
	b.Endpoint = "http://169.254.169.254"
	if err := b.Put(t.Context(), "x", 1, part); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("the keys of a cloud machine: %v", err)
	}
	b.Endpoint = "ftp://x"
	if err := b.Put(t.Context(), "x", 1, part); err == nil || errors.As(err, new(*Error)) {
		t.Errorf("a wrong address: %v", err)
	}
}

func TestLineThatIsAwayForMinutes(t *testing.T) {
	b, fake := bucket(t)
	fake.Fail = 9 // so often in a row
	roundTrip(t, b, "large", 500, 100)
}

func TestPiecesOfAKilledProgramGo(t *testing.T) {
	b, fake := bucket(t)
	for _, key := range []string{"large", "large too"} {
		if _, err := b.ask(t.Context(), http.MethodPost, key, url.Values{"uploads": {""}}, []byte{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	roundTrip(t, b, "large", 500, 100)
	if n := fake.Open(); n != 1 { // the other file may still be on its way
		t.Errorf("%d uploads are open", n)
	}
}

// TestReal runs against a real server, which the tests on GitHub start.
func TestReal(t *testing.T) {
	at := os.Getenv("GOCKER_TEST_S3")
	if at == "" {
		t.Skip("needs GOCKER_TEST_S3")
	}
	b := &Bucket{Endpoint: at, Region: "us-east-1", Name: "gocker", AccessKey: os.Getenv("GOCKER_TEST_S3_KEY"), Secret: os.Getenv("GOCKER_TEST_S3_SECRET")}
	roundTrip(t, b, "a folder/ş+&=.enc", 1000, 5<<20)
	roundTrip(t, b, "a folder/large", 11<<20, 5<<20)
	all, err := b.List(t.Context(), "a folder/", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v, %v", all, err)
	}
	for _, o := range all {
		if err := b.Delete(t.Context(), o.Key); err != nil {
			t.Error(err)
		}
	}
}
