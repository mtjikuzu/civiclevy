package payments_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const internalPath = "github.com/mtjikuzu/civiclevy/internal/"

var sharedPackages = map[string]bool{
	"accountingcontract": true,
	"api":                true,
	"approval":           true,
	"audit":              true,
	"auth":               true,
	"clock":              true,
	"countrypack":        true,
	"delivery":           true,
	"disputecontract":    true,
	"domain":             true,
	"external":           true,
	"httproute":          true,
	"idempotency":        true,
	"jobs":               true,
	"paymentcontract":    true,
	"protected":          true,
	"publiclimit":        true,
	"store":              true,
	"testpack":           true,
}

func TestPaymentsImportBoundaries(t *testing.T) {
	t.Parallel()
	graph := internalImportGraph(t, "..")
	for pkg := range graph {
		if isPaymentsPackage(pkg) {
			assertPaymentsImportsOnlyShared(t, graph[pkg])
			continue
		}
		for target, file := range graph[pkg] {
			if isPaymentsPackage(target) && !allowedPaymentsImporter(pkg, target) {
				t.Errorf("%s imports %s; only wiring imports the Payments module",
					file, target)
			}
		}
	}
}

func assertPaymentsImportsOnlyShared(t *testing.T, imports map[string]string) {
	t.Helper()
	for target, file := range imports {
		if !paymentsMayImport(target, file) {
			t.Errorf("%s imports %s across the Payments module boundary",
				file, target)
		}
	}
}

func paymentsMayImport(target, file string) bool {
	if !strings.HasPrefix(target, internalPath) {
		return true
	}
	if isPaymentsPackage(target) {
		return true
	}
	if target == internalPath+"external/stub" {
		return false
	}
	top, _, _ := strings.Cut(strings.TrimPrefix(target, internalPath), "/")
	if top == "testpack" {
		return strings.HasSuffix(file, "_test.go")
	}
	return sharedPackages[top]
}

func allowedPaymentsImporter(pkg, target string) bool {
	if pkg == internalPath+"wiring" || strings.HasPrefix(pkg, internalPath+"wiring/") {
		return true
	}
	return pkg == internalPath+"store/storetest" &&
		target == internalPath+"payments/migrations"
}

func isPaymentsPackage(pkg string) bool {
	return pkg == internalPath+"payments" ||
		strings.HasPrefix(pkg, internalPath+"payments/")
}

// internalImportGraph records production and test imports for every package
// under root, keyed by import path.
func internalImportGraph(t *testing.T, root string) map[string]map[string]string {
	t.Helper()
	graph := map[string]map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		return recordImports(graph, root, path)
	})
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func recordImports(graph map[string]map[string]string, root, path string) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil {
		return err
	}
	pkg := internalPath + filepath.ToSlash(rel)
	fileRel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if graph[pkg] == nil {
		graph[pkg] = map[string]string{}
	}
	for _, spec := range file.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		if _, seen := graph[pkg][target]; !seen {
			graph[pkg][target] = filepath.ToSlash(fileRel)
		}
	}
	return nil
}
