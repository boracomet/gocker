package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxQuestion = 1 << 20
	maxReply    = 4 << 20
)

// mcp passes what an assistant writes on its standard output to the panel, line by line, and the answers back.
func (s *session) mcp(ctx context.Context, _ input) error {
	if err := s.signedIn(); err != nil {
		return err
	}
	in := bufio.NewScanner(s.Stdin)
	in.Buffer(make([]byte, 64<<10), maxQuestion)
	for in.Scan() {
		line := bytes.TrimSpace(in.Bytes())
		var m struct {
			ID json.RawMessage `json:"id"`
		}
		if len(line) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &m); err == nil && len(m.ID) == 0 {
			continue // a notification; the panel remembers nothing between two requests
		}
		reply, err := s.panel.pass(ctx, line)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil { // the assistant shows this to the person
			if len(m.ID) == 0 {
				m.ID = json.RawMessage("null")
			}
			reply, err = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32000, "message": reason(err).In(s.locale)}})
			if err != nil {
				return err
			}
		}
		if _, err := s.Stdout.Write(append(bytes.TrimSpace(reply), '\n')); err != nil {
			return err
		}
	}
	if err := in.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func reason(err error) core.Text {
	var known *core.Error
	if errors.As(err, &known) && !known.Message.IsZero() {
		return known.Message
	}
	return core.T("Something unexpected went wrong. Please try again.", "Beklenmeyen bir sorun oldu. Lütfen tekrar deneyin.")
}

func (p *panel) pass(ctx context.Context, line []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*callTime)
	defer cancel()
	res, err := p.send(ctx, http.MethodPost, "/mcp", json.RawMessage(line), "application/json")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if err != nil {
		return nil, p.unreachable(err)
	}
	if len(raw) > maxReply || !json.Valid(raw) {
		return nil, errNotGocker
	}
	return raw, nil
}
