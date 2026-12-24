package deploy

import (
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

const (
	maxNoticeTitle = 100
	maxNoticeText  = 1000
)

// noticeView is the maintenance page of an app as the panel shows it.
type noticeView struct {
	On    bool     `json:"on"`
	Title string   `json:"title"`
	Text  string   `json:"text"`
	From  []string `json:"from"`

	Address string `json:"address"` // see guardView
	Server  string `json:"server"`
}

func (s *Service) noticeView(c *gin.Context, app core.App, n core.Notice) noticeView {
	v := s.guardView(c, app, core.Guard{})
	return noticeView{On: n.On, Title: n.Title, Text: n.Text, From: texts(n.From), Address: v.Address, Server: v.Server}
}

func (s *Service) getNotice(c *gin.Context) {
	app, _, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	all, err := s.st.Notices(c.Request.Context(), app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": s.noticeView(c, app, all[app.ID])})
}

// patchNotice changes only what was sent.
func (s *Service) patchNotice(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b struct {
		On    *bool     `json:"on"`
		Title *string   `json:"title"`
		Text  *string   `json:"text"`
		From  *[]string `json:"from"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.st.Notices(ctx, app.ID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	n := all[app.ID]
	set(&n.On, b.On)
	if b.Title != nil {
		n.Title = strings.Join(strings.Fields(*b.Title), " ")
	}
	if b.Text != nil {
		n.Text = strings.TrimSpace(strings.ReplaceAll(*b.Text, "\r\n", "\n"))
	}
	for _, x := range []struct {
		field, text string
		most        int
	}{{"title", n.Title, maxNoticeTitle}, {"text", n.Text, maxNoticeText}} {
		if utf8.RuneCountInString(x.text) > x.most {
			httpx.Fail(c, core.Bad(x.field, "too_long", core.Tf("Use at most %d characters.", "En fazla %d karakter kullanın.", x.most)))
			return
		}
		if strings.ContainsFunc(x.text, func(r rune) bool { return r < ' ' && r != '\n' && r != '\t' || r == 0x7f || r == utf8.RuneError }) {
			httpx.Fail(c, core.Bad(x.field, "bad_text", core.T("There is a character in it that cannot be shown.", "İçinde gösterilemeyen bir karakter var.")))
			return
		}
	}
	if b.From != nil {
		if n.From, err = networks("from", *b.From); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := s.st.SetNotice(ctx, app.ID, n); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.notice", "app", app.ID, map[string]any{"name": app.Name, "on": n.On, "title": n.Title, "from": texts(n.From)})
	s.applyRoutes(ctx)
	s.tellNow(ctx, app, nil)
	httpx.OK(c, gin.H{"item": s.noticeView(c, app, n)})
}
