package core

import (
	"context"
	"regexp"
	"slices"

	"github.com/boracomet/gocker/internal/lazyre"
)

// Preview tells for which change request an app is a copy. Of is "" for every other app.
type Preview struct {
	Of     string `json:"of"`     // the app it is a copy of
	Number int    `json:"number"` // of the request
	Title  string `json:"title"`
	URL    string `json:"url"`
}

// PreviewRules say how an app gets a copy for every open change request, and what those copies may know.
type PreviewRules struct {
	Most   int            `json:"most"` // at the same time
	By     string         `json:"by"`   // who switched it on
	Values []PreviewValue `json:"values"`
	Files  []string       `json:"files"` // secret files that the copies get too
	Skip   []int          `json:"skip"`  // requests whose copy somebody deleted by hand
}

// PreviewValue is a variable that the copies get in another way than the rest.
type PreviewValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Same  bool   `json:"same"` // the value of the app, although it is left out otherwise
}

// Why a variable is left out of the copies.
const (
	LeftSecret = "secret"
	LeftLeads  = "leads" // to another app, such as the live database
)

// LeftOut is a variable of an app that its previews do not get by themselves.
type LeftOut struct {
	Key string `json:"key"`
	Why string `json:"why"`
	App string `json:"app"` // the name of the app it leads to
}

// urlPassword finds an address that holds a password, whether or not somebody marked it as a secret.
var urlPassword = lazyre.New(`://[^/\s:@]*:[^/\s@]+@`)

// LeadsTo tells whether a value names the app with this slug, such as the address of a database.
func LeadsTo(value, slug string) bool {
	return regexp.MustCompile(`(?:^|[@/,])` + regexp.QuoteMeta(slug) + `(?:$|[:/,?])`).MatchString(value)
}

// Env gives a preview its variables: those of the app, but no secret and nothing that leads to another app, because
// the code of a request has not been looked at yet and must not change live data. others are the apps, by slug.
func (r PreviewRules) Env(all []EnvVar, others map[string]string) (given []EnvVar, left []LeftOut) {
	given, left = []EnvVar{}, []LeftOut{}
	for _, v := range all {
		out := LeftOut{Key: v.Key}
		for slug, name := range others {
			if LeadsTo(v.Value, slug) && (out.App == "" || name < out.App) {
				out.Why, out.App = LeftLeads, name
			}
		}
		if out.Why == "" && (v.Secret || urlPassword.MatchString(v.Value)) {
			out.Why = LeftSecret
		}
		if out.Why != "" {
			left = append(left, out)
		}
		i := slices.IndexFunc(r.Values, func(o PreviewValue) bool { return o.Key == v.Key })
		switch {
		case i >= 0 && !r.Values[i].Same:
			v.Value, v.Shared = r.Values[i].Value, ""
			v.Secret = v.Secret || urlPassword.MatchString(v.Value)
		case i < 0 && out.Why != "":
			continue
		}
		given = append(given, v)
	}
	for _, o := range r.Values { // some are only for previews
		if !o.Same && !slices.ContainsFunc(all, func(v EnvVar) bool { return v.Key == o.Key }) {
			given = append(given, EnvVar{Key: o.Key, Value: o.Value, Secret: true, Build: true})
		}
	}
	return given, left
}

// ChangeRequest asks to take the changes of one branch into another: a pull request, or a merge request on GitLab.
type ChangeRequest struct {
	Number int
	Title  string
	URL    string // "" when the server gave none that can be opened
	Branch string
	Into   string
}

// ChangeRequests are the open ones of a repository, the newest first.
type ChangeRequests struct {
	Open    []ChangeRequest
	Foreign int // from copies of the repository that belong to others: their code does not run here
}

// ChangeLister knows the change requests of connected repositories.
type ChangeLister interface {
	ChangeRequests(ctx context.Context, repoID string) (ChangeRequests, error)
	// ChangeOpen asks about a single one that was not in the list just read, because that can be too long to hold it.
	ChangeOpen(ctx context.Context, repoID string, number int) (bool, error)
}
