package wiring

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestF3nProductionWiringDoesNotImportFilingSimulation proves the retired
// in-memory simulation is not wired into the service. Registry unit tests keep
// using it as a test double outside this package's production files.
func TestF3nProductionWiringDoesNotImportFilingSimulation(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read wiring package: %v", err)
	}
	const simulation = "github.com/mtjikuzu/civiclevy/internal/simulated/filing"
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		scanned++
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(".", name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("decode import in %s: %v", name, err)
			}
			if path == simulation {
				t.Fatalf("production wiring file %s imports the retired Filing simulation %s", name, path)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("no production wiring files scanned")
	}
}
