// Package tui is the full-screen view of Gocker for the terminal. It shows the same things as the web panel and
// reaches them the same way: through the API, with the rights of whoever is signed in.
package tui

import (
	"context"

	"github.com/boracomet/gocker/internal/core"
)

// Client is a signed-in connection to a panel. Its errors are sentences for people (*core.Error).
type Client interface {
	Call(ctx context.Context, method, path string, in, out any) error
	// Stream follows a live route once, until it ends or emit returns false.
	Stream(ctx context.Context, path string, emit func(name string, data []byte) bool) error
}

// app is what GET /apps tells about an app, as far as it is shown here.
type app struct {
	core.App
	Level     string           `json:"level"`
	URL       string           `json:"url"`
	State     string           `json:"state"`
	Health    core.Text        `json:"health"`
	Unchecked bool             `json:"unchecked"` // its machine does not answer
	RepoName  string           `json:"repoName"`
	Current   *core.Deployment `json:"current"`
	Latest    *core.Deployment `json:"latest"`
	Share     *struct {
		Status  string    `json:"status"`
		URL     string    `json:"url"`
		Problem core.Text `json:"problem"`
	} `json:"share"` // the temporary address
}

// shown is the state as people should read it: what was not checked is not called running.
func (a app) shown() string {
	if a.Unchecked && a.State == "running" {
		return "unchecked"
	}
	return a.State
}

// mayUse reports whether the person may publish, start and stop the app. The panel checks it again.
func (a app) mayUse() bool { return a.Level != "" && a.Level != "view" }

// mayApprove reports whether the person may let a waiting version go live. Whether somebody else has to, the panel says.
func (a app) mayApprove(d core.Deployment) bool {
	return a.Level == "manage" && d.Status == core.DeployWaiting
}

type version struct {
	core.Deployment
	CreatedByName string `json:"createdByName"`
	CanRollback   bool   `json:"canRollback"`
}

type sample struct {
	At       int64   `json:"at"`
	CPU      float64 `json:"cpu"`
	MemUsed  uint64  `json:"memUsed"`
	DiskUsed uint64  `json:"diskUsed"`
	NetRx    float64 `json:"netRx"`
	NetTx    float64 `json:"netTx"`
	Load1    float64 `json:"load1"`
}

type system struct {
	Hostname      string `json:"hostname"`
	Platform      string `json:"platform"`
	Arch          string `json:"arch"`
	CPUModel      string `json:"cpuModel"`
	Cores         int    `json:"cores"`
	MemoryTotal   uint64 `json:"memoryTotal"`
	DiskTotal     uint64 `json:"diskTotal"`
	UptimeSeconds uint64 `json:"uptimeSeconds"`
	Now           sample `json:"now"`
}

type check struct {
	ID       string    `json:"id"`
	Group    string    `json:"group"`
	Status   string    `json:"status"`
	Title    core.Text `json:"title"`
	Why      core.Text `json:"why"`
	Fix      core.Text `json:"fix"`
	Commands []struct {
		Label   core.Text `json:"label"`
		Command string    `json:"command"`
	} `json:"commands"`
}

type report struct {
	Score     int     `json:"score"`
	CheckedAt int64   `json:"checkedAt"`
	Items     []check `json:"items"`
	Servers   []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		CheckedAt int64  `json:"checkedAt"` // 0 = not checked
	} `json:"servers"`
}
