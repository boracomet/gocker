package cli

import (
	"context"
	"encoding/json"

	"github.com/boracomet/gocker/internal/scan"
)

// scanDir looks through a folder and answers with JSON in the shape of GET /apps/:id/scan. Replaced in tests.
var scanDir = func(ctx context.Context, dir string, online bool) ([]byte, error) {
	r, err := scan.Dir(ctx, dir, scan.DirOptions{Online: online})
	if err != nil {
		return nil, err
	}
	return json.Marshal(r)
}
