package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxEvent   = 1 << 20
	silence    = time.Minute      // the panel sends a sign of life every 20 seconds
	steady     = 10 * time.Second // a connection that was open this long was a good one
	maxRetries = 7                // about half a minute, enough for a panel that restarts
)

// event is one server-sent event.
type event struct {
	name string
	data []byte
}

// watcher receives a live route. It is called from one goroutine.
type watcher interface {
	path() string // called before every connection
	// event reports whether the event was something new, and whether it was the last one.
	event(e event) (news, done bool)
	// pause is called when nothing came for a moment and when the connection ended; broken = in the middle.
	pause(broken bool)
}

// watch follows a live route until the watcher is done or ctx ends, and connects again when the connection breaks.
func (s *session) watch(ctx context.Context, w watcher) error {
	told := false
	for failures, first := 0, true; ; first = false {
		news, done, open, err := s.connect(ctx, w)
		switch {
		case done:
			return nil
		case s.out.err != nil:
			return s.outputError() // nobody can see what comes now
		case ctx.Err() != nil:
			return ctx.Err()
		}
		var known *core.Error
		if errors.As(err, &known) && (known.Status >= 400 && known.Status < 500 || known.Status >= 500 && first) {
			return err // signed out, deleted, no container engine: the panel said why, trying again changes nothing
		}
		if news || open >= steady {
			failures, told = 0, false
		}
		if failures++; failures > maxRetries {
			if err == nil {
				err = s.panel.tunnelHint()
			}
			return err
		}
		if err != nil && !told {
			told = true
			s.note(core.T("The connection broke. Trying again…", "Bağlantı koptu. Yeniden deneniyor…"))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.pause(failures)):
		}
	}
}

// connect follows one connection and tells how long it was open. It returns after the reading goroutine has ended.
func (s *session) connect(parent context.Context, w watcher) (news, done bool, open time.Duration, err error) {
	ctx, cancel := context.WithCancel(parent)
	events := make(chan event, 64)
	type end struct {
		open time.Duration
		err  error
	}
	ended := make(chan end, 1)
	path := w.path()
	go func() {
		defer close(events)
		open, err := s.panel.stream(ctx, http.MethodGet, path, nil, func() {}, func(e event) bool {
			select {
			case events <- e:
				return true
			case <-ctx.Done():
				return false
			}
		})
		ended <- end{open, err}
	}()
	defer func() {
		cancel()
		for range events { // until the goroutine has closed it
		}
	}()
	quiet := time.NewTimer(s.settle)
	defer quiet.Stop()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				last := <-ended
				w.pause(last.err != nil && parent.Err() == nil)
				return news, false, last.open, last.err
			}
			isNews, done := w.event(e)
			news = news || isNews
			if done || s.out.err != nil {
				return news, done, 0, nil
			}
			quiet.Reset(s.settle)
		case <-quiet.C:
			if len(events) > 0 { // we were slow, not the panel
				quiet.Reset(s.settle)
				continue
			}
			w.pause(false)
		}
	}
}

// stream reads one live route and tells for how long there was a sign of life after the panel had answered.
// No error means that the panel ended it properly. opened is called when the panel has answered.
func (p *panel) stream(ctx context.Context, method, path string, in any, opened func(), emit func(event) bool) (open time.Duration, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(silence, cancel)
	defer watchdog.Stop()
	res, err := p.send(ctx, method, path, in, "text/event-stream")
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		e := *errNotGocker
		e.Status = http.StatusNotAcceptable // final: the next answer would be the same
		return 0, &e
	}
	opened()
	began := time.Now()
	last := began
	err = readEvents(res.Body, func() { last = time.Now(); watchdog.Reset(silence) }, emit)
	if ctx.Err() == nil {
		last = time.Now() // it broke; the watchdog would mean that it was dead since the last line
	}
	if err == io.EOF {
		return last.Sub(began), nil
	}
	return last.Sub(began), p.tunnelHint().With(err)
}

// readEvents splits a stream into events (WHATWG HTML, section 9.2). An event that is too large is left out.
// alive is called for every line. It always returns an error: io.EOF at a proper end.
func readEvents(r io.Reader, alive func(), emit func(event) bool) error {
	br := bufio.NewReaderSize(r, 32<<10)
	var line, data []byte
	name, large := "", false
	for {
		line = line[:0]
		for {
			part, err := br.ReadSlice('\n')
			if len(line)+len(part) <= maxEvent {
				line = append(line, part...)
			} else {
				large = true
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err != nil {
				return err // a line that never ended is not an event
			}
			break
		}
		alive()
		text := bytes.TrimRight(line, "\r\n")
		if len(text) == 0 {
			if name != "" && !large && !emit(event{name, bytes.Clone(data)}) {
				return context.Canceled
			}
			name, data, large = "", data[:0], false
			continue
		}
		field, value, _ := bytes.Cut(text, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			name = string(value)
		case "data":
			if len(data)+len(value) >= maxEvent {
				large = true
			}
			if large { // an event that never ends must not grow either
				continue
			}
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, value...)
		}
	}
}
