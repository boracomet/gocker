package deploy

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

func TestConfigFiles(t *testing.T) {
	w := newWeb(t)
	app := w.addApp(withMigration, nil, []core.Volume{{Name: "data", Path: "/data"}})
	a := "/apps/" + app.ID + "/configs"
	put := func(body string) any { return w.ok("owner", "PUT", a, body)["needsDeploy"] }
	if put(`{"items":[{"path":" /etc/nginx/./nginx.conf ","content":"one"},{"path":"config/key.pem","content":"hunter2hunter2","secret":true}]}`) != true {
		t.Error("nobody is told to publish")
	}
	if got := fmt.Sprint(w.ok("owner", "GET", a, "")["items"]); !strings.Contains(got, "/etc/nginx/nginx.conf") || !strings.Contains(got, "one") || !strings.Contains(got, "config/key.pem") || strings.Contains(got, "hunter2") {
		t.Errorf("items: %s", got)
	}
	if put(`{"items":[{"path":"/etc/nginx/nginx.conf","content":null},{"path":"config/key.pem","content":null,"secret":true}]}`) != false {
		t.Error("nothing changed")
	}

	for body, code := range map[string]string{
		`{}`: "missing_items",
		`{"items":[{"path":"config/key.pem","content":null,"secret":false}]}`:        "missing_content", // would make a secret readable
		`{"items":[{"path":"new.txt","content":null}]}`:                              "missing_content",
		`{"items":[{"path":"","content":""}]}`:                                       "bad_file_path",
		`{"items":[{"path":"/etc/nginx/","content":""}]}`:                            "bad_file_path",
		`{"items":[{"path":"a/../../b","content":""}]}`:                              "bad_file_path",
		`{"items":[{"path":"/etc/hosts","content":""}]}`:                             "system_file",
		`{"items":[{"path":"/usr/bin","content":""}]}`:                               "system_file",
		`{"items":[{"path":"/proc/x","content":""}]}`:                                "system_file",
		`{"items":[{"path":"/data/app.conf","content":""}]}`:                         "file_in_storage",
		`{"items":[{"path":"/a","content":""},{"path":"/a","content":""}]}`:          "double_file",
		`{"items":[{"path":"/a","content":""},{"path":"/a/b","content":""}]}`:        "double_file",
		`{"items":[{"path":"/a","content":"a\u0000b"}]}`:                             "bad_content",
		`{"items":[{"path":"/a","content":"` + strings.Repeat("x", 300<<10) + `"}]}`: "bad_content",
	} {
		if status, got, _ := w.call("owner", "PUT", a, body); status != 400 || got != code {
			t.Errorf("%.80s: %d %s, want %s", body, status, got, code)
		}
	}
	if status, code, _ := w.call("owner", "PUT", "/apps/"+app.ID+"/volumes", `{"items":[{"name":"data","path":"/data"},{"name":"web","path":"/etc/nginx"}]}`); status != 400 || code != "file_in_storage" {
		t.Errorf("storage on top of a file: %d %s", status, code)
	}

	// Every way into a version brings them along.
	var before core.InstanceSpec
	w.drv.with(func() {
		w.drv.first = func(_ context.Context, s core.InstanceSpec, _ string, _ io.Writer) (int, error) {
			before = s
			return 0, nil
		}
	})
	d := w.live(app.ID)
	var started core.InstanceSpec
	w.drv.with(func() { started = w.drv.specs[d.InstanceID] })
	now, err := w.st.App(bg, app.ID)
	w.must(err)
	spare, err := w.Spare(bg, now)
	w.must(err)
	for name, s := range map[string]core.InstanceSpec{"command": before, "version": started, "trial of a backup": spare} {
		if len(s.Files) != 2 || s.Files[0].Content != "one" || s.Files[1].Path != "config/key.pem" || s.Files[1].Content != "hunter2hunter2" {
			t.Errorf("%s: %+v", name, s.Files)
		}
	}

	var sealed, audit string
	w.must(w.st.DB.QueryRow(`SELECT content_enc FROM app_files WHERE path='config/key.pem'`).Scan(&sealed))
	all := `group_concat(action || detail)`
	if storetest.Postgres() {
		all = `string_agg(action || detail, ',')`
	}
	w.must(w.st.DB.QueryRow(`SELECT ` + all + ` FROM audit_log`).Scan(&audit))
	if strings.Contains(sealed, "hunter2") || strings.Contains(audit, "hunter2") || !strings.Contains(audit, "app.configs") || !strings.Contains(audit, "key.pem") {
		t.Errorf("sealed %q, audit %s", sealed, audit)
	}
	if put(`{"items":[]}`) != true {
		t.Error("they stay")
	}
}

func TestConfigPathsWithoutAContainer(t *testing.T) {
	for in, want := range map[string]string{"config.json": "config.json", " ./a//b.toml": "a/b.toml", "/etc/passwd": "", "../x": "", `a\b`: "", ".": ""} {
		if got, err := checkConfigPath(core.DriverProcess, in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}
