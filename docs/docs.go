// Package docs carries the description of the API into the program, for assistants that work with the panel.
package docs

import _ "embed"

// API describes every route.
//
//go:embed API.md
var API string
