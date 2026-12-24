package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestAppFromSentCode(t *testing.T) {
	w := newWeb(t)
	send := func(id, user string) { w.code.mu.Lock(); w.code.sent[id] = user; w.code.mu.Unlock() }
	send("code_1", "user_dev")

	// Somebody else's code, or none, makes no app.
	for _, body := range []string{`{"name":"Site","source":"upload","port":80}`, `{"name":"Site","source":"upload","uploadId":"code_1","port":80}`} {
		if status, code, _ := w.call("creator", "POST", "/apps", body); status != 409 || code != "upload_gone" {
			t.Errorf("%s: %d %s", body, status, code)
		}
	}
	out := w.ok("dev", "POST", "/apps", `{"name":"Site","source":"upload","uploadId":"code_1","port":80,"rootDir":"web/","branch":"x","repoId":"repo_x","autoDeploy":true}`)
	id := item(out, "item", "id").(string)
	app, err := w.st.App(context.Background(), id)
	w.must(err)
	if app.RootDir != "web" || app.Branch != "" || app.RepoID != "" || app.AutoDeploy || app.BuildMethod == "" {
		t.Errorf("%+v", app)
	}
	d := w.live(id)
	if d.CommitMessage != "code_1" || d.CommitSHA != "" || !strings.HasPrefix(d.Artifact, "img:") {
		t.Errorf("%+v", d)
	}

	// Newer code is a change of what runs: publishing rights alone are not enough, a stranger's upload neither.
	send("code_2", "user_dev")
	send("code_3", "user_owner")
	made := w.addApp(func(a *core.App) { a.Source, a.CreatedBy, a.Image = core.SourceUpload, "user_owner", "" }, nil, nil)
	if status, code, _ := w.call("dev", "POST", "/apps/"+made.ID+"/deploy", `{"uploadId":"code_2"}`); status != 403 || code != "forbidden" {
		t.Errorf("%d %s", status, code)
	}
	if status, code, _ := w.call("dev", "POST", "/apps/"+id+"/deploy", `{"uploadId":"code_3"}`); status != 409 || code != "upload_gone" {
		t.Errorf("%d %s", status, code)
	}
	image := w.addApp(func(a *core.App) { a.CreatedBy = "user_dev" }, nil, nil)
	if status, code, _ := w.call("dev", "POST", "/apps/"+image.ID+"/deploy", `{"uploadId":"code_2"}`); status != 409 || code != "code_not_sent" {
		t.Errorf("%d %s", status, code)
	}
	w.ok("dev", "POST", "/apps/"+id+"/deploy", `{"uploadId":"code_2"}`)
	w.until("the second version", func() bool {
		a, err := w.st.App(context.Background(), id)
		return err == nil && a.CurrentID != d.ID
	})
	if d = w.live(id); d.CommitMessage == "code_1" {
		t.Errorf("%+v", d)
	}

	// Publishing again takes the same code, also with other settings.
	w.ok("dev", "PATCH", "/apps/"+id, `{"rootDir":"","buildCmd":"make","branch":"main","image":"nginx"}`)
	if app, err = w.st.App(context.Background(), id); err != nil || app.RootDir != "" || app.BuildCmd != "make" || app.Branch != "" || app.Image != "" {
		t.Errorf("%+v %v", app, err)
	}

	w.ok("owner", "DELETE", "/apps/"+id, "")
	if w.code.Waiting(context.Background(), "tidy", "asked") != nil {
		t.Error("the files of a deleted app stay")
	}
}

func TestSentCodeThatIsGoneMakesNoApp(t *testing.T) {
	w := newWeb(t)
	w.code.sent["code_late"] = "user_dev" // used by somebody else between the check and the end
	if status, code, _ := w.call("dev", "POST", "/apps", `{"name":"Late","source":"upload","uploadId":"code_late","port":80}`); status != 409 || code != "upload_gone" {
		t.Errorf("%d %s", status, code)
	}
	var n int
	w.must(w.st.DB.QueryRow(`SELECT COUNT(*) FROM apps`).Scan(&n))
	if n != 0 {
		t.Errorf("%d apps", n)
	}
}

func TestSentCodeForTheMachineItself(t *testing.T) {
	w := newWeb(t)
	w.code.sent["code_1"] = "user_dev"
	body := `{"name":"Bot","source":"upload","uploadId":"code_1","driver":"process","buildMethod":"command","runCmd":"./bot"}`
	if status, code, _ := w.call("dev", "POST", "/apps", body); status != 403 {
		t.Errorf("%d %s", status, code)
	}
	bot := w.addApp(func(a *core.App) {
		a.Source, a.Driver, a.Image, a.RunCmd = core.SourceUpload, core.DriverProcess, "", "./bot"
	}, nil, nil)
	w.people["manager"] = &core.Principal{UserID: "user_dev", Grants: grants(core.GrantApp, "*", core.LevelManage)}
	if status, code, _ := w.call("manager", "POST", "/apps/"+bot.ID+"/deploy", `{"uploadId":"code_1"}`); status != 403 {
		t.Errorf("%d %s", status, code)
	}
	if w.code.sent["code_1"] == "" {
		t.Error("the code was given away in spite of that")
	}
}
