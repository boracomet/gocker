package proxy

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
)

// paused shows the maintenance page of an app that is closed for work. It returns true when it has answered.
func (p *Proxy) paused(w *answer, r *http.Request, to *app) bool {
	n := to.notice
	if n == nil {
		return false
	}
	w.notice = n
	if !n.On || core.Within(n.From, p.visitor(r).addr) || p.ownCheck(r, to.id) {
		return false
	}
	showPage(w, r, pagePaused())
	return true
}

func pagePaused() page {
	return page{status: http.StatusServiceUnavailable, again: true, owners: true,
		title: core.T("We will be right back", "Birazdan döneriz"),
		what:  core.T("This site is being worked on. Nothing is wrong with your device or your connection.", "Bu sitede çalışma var. Cihazınızda ya da bağlantınızda bir sorun yok."),
		todo:  core.T("Please come back a little later.", "Lütfen biraz sonra tekrar gelin."),
	}
}

// inOwnWords puts what the owner wrote in the place of our own words, where a page allows it.
func inOwnWords(p page, n *core.Notice) page {
	if !p.owners || !n.Own() {
		return p
	}
	ours := pagePaused()
	p.title, p.what, p.todo = ours.title, ours.what, ours.todo // "is stopped" would not fit to what follows
	if n.Title != "" {
		p.title = core.Plain(n.Title)
	}
	if n.Text != "" {
		p.what, p.todo = core.Plain(n.Text), core.Text{}
	}
	return p
}

// oneLine is a page for programs.
func oneLine(title, what string) string {
	if last, _ := utf8.DecodeLastRuneInString(title); !strings.ContainsRune(".!?…。！？", last) {
		title += "."
	}
	return title + " " + what + "\n"
}
