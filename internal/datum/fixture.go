// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package datum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FixtureLister is a Lister that reads list documents from a directory. Each
// resource is a file named <plural>.<group>.json holding a list with an
// "items" array, the same shape `datumctl get <kind> -o json` prints. A
// missing file lists as empty.
//
// It stands in for resources whose API is not available yet (Metal, Connect)
// and backs the tests.
type FixtureLister struct {
	Dir string
}

// List implements Lister.
func (f FixtureLister) List(_ context.Context, r Resource) ([]json.RawMessage, error) {
	path := filepath.Join(f.Dir, r.Plural+"."+r.Group+".json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading fixture %s: %w", path, err)
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("decoding fixture %s: %w", path, err)
	}
	return list.Items, nil
}

// Overlay is a Lister that answers from Fixtures for the resources whose
// group is listed in Groups, and from Live for everything else. It lets a
// demo or test mix live data with stand-ins for APIs that have no data yet.
type Overlay struct {
	Live     Lister
	Fixtures Lister
	Groups   map[string]bool
}

// List implements Lister.
func (o Overlay) List(ctx context.Context, r Resource) ([]json.RawMessage, error) {
	if o.Groups[r.Group] {
		return o.Fixtures.List(ctx, r)
	}
	return o.Live.List(ctx, r)
}
