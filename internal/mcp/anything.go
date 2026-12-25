package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/boracomet/gocker/docs"
	"github.com/boracomet/gocker/internal/core"
)

const maxAnswer = 4 << 20 // of the API, before it is cut for the assistant

var (
	errPath = core.Bad("path", "bad_path", core.T("Write a path below /api/v1, for example /apps.", "/api/v1 altındaki bir yolu yazın, örneğin /apps."))
	errFile = core.Conflict("not_text", core.T("This is a file and not text. Download it in the panel.", "Bu bir metin değil, dosya. Panelden indirin."))
)

// chapters cuts the description of the API at its headings.
func chapters() (first string, list []string) {
	all := strings.Split(docs.API, "\n## ")
	return strings.TrimSpace(all[0]), all[1:]
}

func title(chapter string) string {
	t, _, _ := strings.Cut(chapter, "\n")
	t, _, _ = strings.Cut(t, " — ")
	return strings.TrimSpace(t)
}

// guide returns the chapters whose title has the word, or else the paragraphs and lines that have it.
func guide(_ context.Context, _ *caller, in input) (any, error) {
	first, list := chapters()
	word := strings.ToLower(strings.TrimSpace(in.About))
	var out strings.Builder
	if word == "" {
		out.WriteString(first + "\n\nChapters:\n")
		for _, c := range list {
			out.WriteString("- " + title(c) + "\n")
		}
		return out.String(), nil
	}
	for _, c := range list {
		if strings.Contains(strings.ToLower(title(c)), word) {
			out.WriteString("## " + strings.TrimSpace(c) + "\n\n")
		}
	}
	if out.Len() > 0 {
		return out.String(), nil
	}
	for _, c := range list {
		found := ""
		for l := range strings.Lines(c) {
			if strings.Contains(strings.ToLower(l), word) {
				found += l
			}
		}
		if found != "" {
			out.WriteString("## " + title(c) + "\n" + found + "\n")
		}
	}
	if out.Len() == 0 {
		return "Nothing about this. Call panel_guide without arguments for the list of chapters.", nil
	}
	return out.String(), nil
}

// request passes one request on. The key decides what it may do, as for every other tool.
func request(ctx context.Context, k *caller, in input) (any, error) {
	path := "/" + strings.TrimLeft(strings.TrimPrefix(strings.TrimSpace(in.Path), "/api/v1"), "/")
	u, err := url.Parse(path)
	if err != nil || u.Host != "" || u.Path == "/" || u.Path == "/mcp" || strings.Contains(u.Path, "..") {
		return nil, errPath
	}
	var body any
	if len(in.Body) > 0 && !bytes.Equal(in.Body, []byte("null")) {
		body = in.Body
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := k.request(ctx, in.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	// A live stream that is read never ends by itself: what it says until it is quiet is the answer. One that was sent
	// is a command that is running, and leaving would end it.
	reads := in.Method == http.MethodGet
	var got bytes.Buffer
	w := &answer{head: http.Header{}}
	stream, file := false, false
	still := time.AfterFunc(callTime, cancel)
	defer still.Stop()
	w.begin = func() {
		kind, _, _ := mime.ParseMediaType(w.head.Get("Content-Type"))
		if stream = kind == "text/event-stream"; stream && reads {
			still.Reset(5 * time.Second) // the first line may take longer
		}
		file = !stream && kind != "" && kind != "application/json" && !strings.HasPrefix(kind, "text/")
	}
	w.watch = func(p []byte) {
		if file || got.Len()+len(p) > maxAnswer {
			cancel()
			return
		}
		got.Write(p)
		if stream && reads {
			still.Reset(k.s.quiet)
		}
	}
	k.s.panel().ServeHTTP(w, r)
	if file {
		return nil, errFile
	}
	if w.code != 0 && w.code != http.StatusOK {
		_, err := w.result()
		return nil, err
	}
	if stream && !reads {
		if ctx.Err() != nil {
			got.WriteString("\nThe command was stopped before its end: it took longer than a minute or wrote too much. Tell the user, who can run it with: gocker run")
		}
		return newest(got.String()), nil
	}
	if json.Valid(got.Bytes()) {
		return json.RawMessage(got.Bytes()), nil
	}
	return got.String(), nil
}
