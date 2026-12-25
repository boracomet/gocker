package backup

import (
	"slices"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// An app that follows tags must not get the newest commit of a branch only because it was stopped for a backup.
func TestCatchUpLeavesAppsOfTagsAlone(t *testing.T) {
	w := newWorld(t)
	w.app("app_a", core.StateRunning, nil)
	w.exec(`INSERT INTO repos (id, provider, full_name, clone_url, default_branch, created_at) VALUES ('repo_x','git','ada/x','https://example.com/x','main',1)`)
	w.exec(`INSERT INTO repo_heads (repo_id, branch, sha, seen_at) VALUES ('repo_x','main','c0ffee',50)`)
	w.exec(`UPDATE apps SET source='git', repo_id='repo_x', branch='main', auto_deploy=1, tag_pattern='v*' WHERE id='app_a'`)
	must(t, w.s.catchUp(t.Context(), "app_a", 10))
	if slices.Contains(w.dep.calls, "deploy:poll:c0ffee") {
		t.Fatal("published a commit without a tag")
	}
	w.exec(`UPDATE apps SET tag_pattern='' WHERE id='app_a'`)
	must(t, w.s.catchUp(t.Context(), "app_a", 10))
	if !slices.Contains(w.dep.calls, "deploy:poll:c0ffee") {
		t.Error("the code that came meanwhile was forgotten")
	}
}
