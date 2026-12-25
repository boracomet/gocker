package deploy

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type fakeMarks struct {
	mu   sync.Mutex
	list []core.CommitMark
}

func (f *fakeMarks) MarkCommit(_ context.Context, repo string, m core.CommitMark) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.SHA = repo + " " + m.SHA
	f.list = append(f.list, m)
}

// said returns the states in order and forgets them.
func (f *fakeMarks) said() (states string, last core.CommitMark) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.list {
		states, last = states+m.State+" ", m
	}
	f.list = nil
	return states, last
}

func TestCommitsAreMarked(t *testing.T) {
	b, marks := newBench(t), &fakeMarks{}
	b.o.Marks = marks
	app := b.addGitApp("one")
	b.must(b.st.AddDomain(bg, core.Domain{ID: "dom_1", AppID: app.ID, Host: "one.example.com", HTTPS: true, Status: domainActive, CreatedAt: 1}))
	b.live(app.ID)
	states, last := marks.said()
	if want := (core.CommitMark{SHA: "repo_one abcdef1234", Name: "gocker/" + app.Slug, State: core.MarkGood, Note: "Version #1 is live", URL: "https://one.example.com"}); states != "pending good " || last != want {
		t.Errorf("%s %+v", states, last)
	}

	b.drv.build = func(context.Context, core.BuildRequest, io.Writer) (string, error) {
		return "", fmt.Errorf("no such package as s3cret")
	}
	if d := b.wait(b.deploy(app.ID).ID); d.Status != core.DeployFailed {
		t.Fatal(d.Status)
	}
	if states, last = marks.said(); states != "pending bad " || last.URL != "" || strings.Contains(last.Note, "s3cret") {
		t.Errorf("%s %+v", states, last)
	}
	b.drv.build = nil

	// The live commit once more, and then not: its mark must not wait for ever.
	began := make(chan struct{})
	b.drv.build = func(ctx context.Context, _ core.BuildRequest, _ io.Writer) (string, error) {
		close(began)
		<-ctx.Done()
		return "", ctx.Err()
	}
	again := b.deploy(app.ID)
	<-began
	b.must(b.Cancel(bg, *again))
	if d := b.wait(again.ID); d.Status != core.DeployCanceled {
		t.Fatal(d.Status)
	}
	if states, last = marks.said(); states != "pending good " || last.Note != "Version #1 is live" {
		t.Errorf("%s %+v", states, last)
	}
	b.drv.build = nil

	// An approval is still to come: a rule that waits for the mark goes on waiting.
	b.must(b.st.SetRelease(bg, app.ID, core.Release{Approval: core.ApproveOne}))
	d := b.deploy(app.ID)
	b.until("the waiting version", func() bool { d, _ := b.st.Deployment(bg, d.ID); return d.Status == core.DeployWaiting && b.told(d) })
	if states, _ = marks.said(); states != "pending pending " {
		t.Error(states)
	}

	// Previews share one name, whatever their request is.
	made := b.addApp(func(a *core.App) {
		a.Source, a.Image, a.RepoID, a.Branch, a.BuildMethod = core.SourceGit, "", app.RepoID, "work", core.BuildAuto
		a.Preview = core.Preview{Of: app.ID, Number: 7}
	}, nil, nil)
	b.live(made.ID)
	if states, last = marks.said(); states != "pending good " || last.Name != "gocker/"+app.Slug+"/preview" || last.URL != "" {
		t.Errorf("%s %+v", states, last)
	}

	image := b.addApp(nil, nil, nil)
	if b.live(image.ID); len(marks.list) != 0 {
		t.Errorf("%+v", marks.list)
	}
}
