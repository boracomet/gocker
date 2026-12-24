package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestRealPreviews goes the whole way with a real Gitea and real containers: somebody opens a pull request, a copy of
// the app with that change appears, follows it, and goes when the request is closed. The Gitea answers encrypted, with
// a certificate this machine trusts, and the token belongs to its administrator:
//
//	GOCKER_ALLOW_PRIVATE_GIT=1 GOCKER_PREVIEW_TEST=https://127.0.0.1:3000 GOCKER_FORGE_TOKEN=… go test -run TestRealPreviews ./cmd/gocker
func TestRealPreviews(t *testing.T) {
	forge, token := os.Getenv("GOCKER_PREVIEW_TEST"), os.Getenv("GOCKER_FORGE_TOKEN")
	if forge == "" {
		t.Skip("set GOCKER_PREVIEW_TEST and GOCKER_FORGE_TOKEN to use a Gitea for tests")
	}
	ask := func(as, method, path string, body any) (out m) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(method, forge+"/api/v1"+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "token "+token)
		if as != "" {
			req.Header.Set("Sudo", as)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode >= 300 {
			t.Fatalf("%s %s: %s", method, path, res.Status)
		}
		_ = json.NewDecoder(res.Body).Decode(&out)
		return out
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	owner, _ := ask("", "GET", "/user", nil)["login"].(string)
	const guest = "gocker-visitor"
	ask("", "POST", "/admin/users", m{"username": guest, "email": "visitor@example.com", "password": fmt.Sprintf("Kx-%d-vR", time.Now().UnixNano()), "must_change_password": false})
	ask("", "POST", "/user/repos", m{"name": "window", "auto_init": true, "default_branch": "main", "private": true})
	repo := "/repos/" + owner + "/window"
	ask("", "PUT", repo+"/collaborators/"+guest, m{"permission": "read"})
	ask("", "POST", repo+"/contents/page.txt", m{"content": b64("the main page\n"), "message": "page", "branch": "main"})
	// The page tells which variables the app got.
	ask("", "POST", repo+"/contents/Dockerfile", m{"branch": "main", "message": "container", "content": b64(`FROM busybox:1.37
RUN mkdir /www
COPY page.txt /page.txt
EXPOSE 8090
CMD ["sh", "-c", "(cat /page.txt; env | grep ^WINDOW_ | sort) > /www/index.html; exec httpd -f -p 8090 -h /www"]
`)})

	cfg, b := startGocker(t)
	var acc, connected struct{ Item struct{ ID string } }
	b.call("POST", "/git/accounts", m{"provider": "gitea", "baseUrl": forge, "token": token}, &acc, 200)
	b.call("POST", "/repos", m{"accountId": acc.Item.ID, "fullName": owner + "/window"}, &connected, 200)
	var a appAnswer
	b.call("POST", "/apps", m{"name": "Window", "source": "git", "driver": "docker", "repoId": connected.Item.ID, "branch": "main", "buildMethod": "dockerfile", "port": 8090, "web": true, "env": []m{
		{"key": "WINDOW_COLOUR", "value": "green", "secret": false}, {"key": "WINDOW_KEY", "value": "only-for-the-live-app", "secret": true}, {"key": "WINDOW_MODE", "value": "live", "secret": false},
	}}, &a, 200)
	live := site{t, b, cfg, a.Item.ID, a.Item.Slug}
	defer func() {
		b.call("POST", "/auth/confirm", m{"password": e2ePassword}, nil, 200)
		b.call("DELETE", "/apps/"+live.id+"?data=1", nil, nil, 200)
	}()
	live.waitLive(1)
	const main = "the main page\nWINDOW_COLOUR=green\nWINDOW_KEY=only-for-the-live-app\nWINDOW_MODE=live\n"
	if code, body := live.visit(); code != 200 || body != main {
		t.Fatalf("the app shows %d %q", code, body)
	}

	type view struct {
		Item struct {
			On               bool
			Items            []struct{ ID, Slug, Name string }
			Waiting, Foreign int
			Problem          struct{ En string }
		}
	}
	look := func() (v view) { b.call("GET", "/apps/"+live.id+"/previews", nil, &v, 200); return v }
	b.call("PUT", "/apps/"+live.id+"/previews", m{"on": true, "most": 1, "values": []m{{"key": "WINDOW_MODE", "value": "trial"}}, "files": []string{}}, nil, 200)
	if v := look(); !v.Item.On || len(v.Item.Items) != 0 {
		t.Fatalf("%+v", v)
	}
	change := func(branch, text string) (sha string) {
		file := ask("", "GET", repo+"/contents/page.txt?ref="+branch, nil)
		out := ask("", "PUT", repo+"/contents/page.txt", m{"content": b64(text), "message": strings.TrimSpace(text), "branch": branch, "sha": file["sha"]})
		commit, _ := out["commit"].(map[string]any)
		sha, _ = commit["sha"].(string)
		return sha
	}
	ask("", "POST", repo+"/branches", m{"new_branch_name": "blue", "old_branch_name": "main"})
	change("blue", "a blue page\n")
	number := ask("", "POST", repo+"/pulls", m{"title": "A blue page", "head": "blue", "base": "main"})["number"]
	ask(guest, "POST", repo+"/forks", m{})
	eventually(t, "the copy of the visitor", time.Minute, func() bool {
		req, _ := http.NewRequest("GET", forge+"/api/v1/repos/"+guest+"/window/branches/main", nil)
		req.Header.Set("Authorization", "token "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	ask(guest, "POST", "/repos/"+guest+"/window/contents/evil.txt", m{"content": b64("evil"), "message": "evil", "new_branch": "evil", "branch": "main"})
	ask(guest, "POST", repo+"/pulls", m{"title": "From a copy", "head": guest + ":evil", "base": "main"})

	started := time.Now()
	var v view
	eventually(t, "the preview", 4*time.Minute, func() bool { v = look(); return len(v.Item.Items) == 1 && v.Item.Foreign == 1 })
	preview := site{t, b, cfg, v.Item.Items[0].ID, v.Item.Items[0].Slug}
	preview.waitLive(1)
	t.Logf("%s is live %s after its request", v.Item.Items[0].Name, time.Since(started).Round(time.Second))
	if code, body := preview.visit(); code != 200 || body != "a blue page\nWINDOW_COLOUR=green\nWINDOW_MODE=trial\n" {
		t.Errorf("the preview shows %d %q", code, body)
	}
	change("blue", "a darker blue page\n")
	started = time.Now()
	eventually(t, "the preview to follow its request", 5*time.Minute, func() bool { _, body := preview.visit(); return strings.HasPrefix(body, "a darker blue page\n") })
	t.Logf("a newer change is live after %s", time.Since(started).Round(time.Second))
	if code, body := live.visit(); code != 200 || body != main {
		t.Errorf("the app itself changed: %d %q", code, body)
	}
	ask("", "PATCH", fmt.Sprintf("%s/pulls/%v", repo, number), m{"state": "closed"})
	eventually(t, "the preview to go", 4*time.Minute, func() bool { return len(look().Item.Items) == 0 })
	b.call("GET", "/apps/"+preview.id, nil, nil, 404)
	if code, body := live.visit(); code != 200 || body != main {
		t.Errorf("the app itself afterwards: %d %q", code, body)
	}
}
