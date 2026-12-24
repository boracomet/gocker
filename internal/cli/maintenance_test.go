package cli

import "testing"

func TestMaintenance(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("GET /apps/app_blog/notice", `{"item":{"on":false,"title":"","text":"","from":[]}}`)
	f.json("PATCH /apps/app_blog/notice", `{"item":{"on":true,"title":"Back soon","text":"New shelves","from":["198.51.100.7"]}}`)
	gocker(t, "maintenance", "blog").want(t, 0, "the app", "We will be right back", "(ready-made)")
	gocker(t, "maintenance", "blog", "--json").want(t, 0, `"on": false`)
	for want, args := range map[string][]string{
		`{"on":true}`:  {"--on"},
		`{"on":false}`: {"--off"},
		`{"from":["198.51.100.7"],"on":true,"text":"New shelves","title":"Back soon"}`: {"--on", "--title", "Back soon", "--text", "New shelves", "--from", "198.51.100.7"},
		`{"title":""}`: {"--title", ""},
	} {
		gocker(t, append([]string{"maintenance", "blog"}, args...)...).want(t, 0, "Saved.", "the maintenance page", "Back soon", "New shelves", "198.51.100.7")
		if got := f.body("PATCH /apps/app_blog/notice"); got != want {
			t.Errorf("%v sent %s", args, got)
		}
	}
}
