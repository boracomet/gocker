// Package cloudkey proves to the interfaces of Amazon and Google who is asking.
package cloudkey

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// SignAWS adds the signature with which every API of Amazon wants its requests, version 4 (https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-create-signed-request.html).
func SignAWS(r *http.Request, body []byte, service, region, id, secret string, now time.Time) {
	day, at := now.UTC().Format("20060102"), now.UTC().Format("20060102T150405Z")
	r.Header.Set("X-Amz-Date", at)
	names, headers := []string{}, ""
	for _, k := range []string{"content-type", "host", "x-amz-date", "x-amz-target"} {
		v := r.Header.Get(k)
		if k == "host" {
			v = r.URL.Host
		}
		if v != "" {
			names, headers = append(names, k), headers+k+":"+v+"\n"
		}
	}
	hash := func(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
	signed, scope := strings.Join(names, ";"), day+"/"+region+"/"+service+"/aws4_request"
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, headers, signed, hash(body)}, "\n")
	k := []byte("AWS4" + secret)
	for _, part := range []string{day, region, service, "aws4_request", "AWS4-HMAC-SHA256\n" + at + "\n" + scope + "\n" + hash([]byte(canonical))} {
		m := hmac.New(sha256.New, k)
		m.Write([]byte(part))
		k = m.Sum(nil)
	}
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+id+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(k))
}
