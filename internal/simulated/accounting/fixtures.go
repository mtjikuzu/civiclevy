package accounting

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

type fixtureDirectory struct{ dir string }

type fixtureBehavior struct {
	Unavailable  bool
	RefuseReason string
}

func (d fixtureDirectory) read(entries []HandoffEntry) (fixtureBehavior, error) {
	if d.dir == "" {
		return fixtureBehavior{}, nil
	}
	root := os.DirFS(d.dir)
	if _, err := fs.Stat(root, "unavailable"); err == nil {
		return fixtureBehavior{Unavailable: true}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fixtureBehavior{}, fmt.Errorf("read accounting unavailable fixture: %w", err)
	}
	data, err := fs.ReadFile(root, "refuse.json")
	if errors.Is(err, fs.ErrNotExist) {
		return fixtureBehavior{}, nil
	}
	if err != nil {
		return fixtureBehavior{}, fmt.Errorf("read accounting refuse fixture: %w", err)
	}
	var rules map[string]string
	if err := json.Unmarshal(data, &rules); err != nil {
		return fixtureBehavior{}, fmt.Errorf("decode accounting refuse fixture: %w", err)
	}
	for reference, reason := range rules {
		if strings.TrimSpace(reason) == "" {
			return fixtureBehavior{}, fmt.Errorf("accounting refuse fixture for %q has no reason", reference)
		}
	}
	for _, entry := range entries {
		if reason, ok := rules[entry.BusinessReference]; ok {
			return fixtureBehavior{RefuseReason: reason}, nil
		}
	}
	if reason, ok := rules["*"]; ok {
		return fixtureBehavior{RefuseReason: reason}, nil
	}
	return fixtureBehavior{}, nil
}
