package filing_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	modulePath   = "github.com/mtjikuzu/civiclevy/"
	internalPath = modulePath + "internal/"
)

func TestFilingImportsStayInsideTheModule(t *testing.T) {
	t.Parallel()
	graph := internalImportGraph(t, "..")
	assertLeafImports(t, graph)
	assertFilingIsolation(t, graph)
	assertRegistryIsolation(t, graph)
}

func assertLeafImports(t *testing.T, graph map[string]map[string]string) {
	t.Helper()
	allowed := map[string]map[string]bool{
		internalPath + "filing/calendar": {internalPath + "domain": true, internalPath + "countrypack": true},
		internalPath + "filing/formula":  {internalPath + "domain": true, internalPath + "countrypack/celguard": true},
		internalPath + "filing/canon":    {internalPath + "domain": true},
	}
	for pkg, allow := range allowed {
		for imp, file := range graph[pkg] {
			if isLeafImportAllowed(pkg, imp, allow) {
				continue
			}
			t.Errorf("%s imports %s; leaf packages allow only the standard library and internal/domain (calendar also the pack's calendar types)", file, imp)
		}
	}
}

func isLeafImportAllowed(pkg, imp string, allow map[string]bool) bool {
	return isStandardLibrary(imp) || allow[imp] || imp == pkg
}

func assertFilingIsolation(t *testing.T, graph map[string]map[string]string) {
	t.Helper()
	for pkg := range graph {
		if !isFilingPackage(pkg) {
			continue
		}
		for _, target := range reachable(graph, pkg) {
			if forbiddenForFiling(pkg, target) {
				t.Errorf("%s imports %s across the Filing module boundary", pkg, target)
			}
		}
	}
}

func assertRegistryIsolation(t *testing.T, graph map[string]map[string]string) {
	t.Helper()
	for pkg := range graph {
		if isFilingPackage(pkg) || isSharedMechanism(pkg) {
			continue
		}
		for _, target := range reachable(graph, pkg) {
			if isFilingPackage(target) {
				t.Errorf("%s imports %s; registry packages never import Filing", pkg, target)
			}
		}
	}
}

type importGrapher struct {
	root  string
	graph map[string]map[string]string
}

func internalImportGraph(t *testing.T, root string) map[string]map[string]string {
	t.Helper()
	g := &importGrapher{root: root, graph: map[string]map[string]string{}}
	if err := filepath.WalkDir(root, g.visit); err != nil {
		t.Fatal(err)
	}
	return g.graph
}

func (g *importGrapher) visit(path string, entry fs.DirEntry, walkErr error) error {
	if walkErr != nil {
		return walkErr
	}
	if entry.IsDir() {
		if entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		return nil
	}
	// Module boundaries govern production code; test packages may import the
	// test harness and stores to prove the boundary behaviourally.
	if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
		return nil
	}
	return g.recordFile(path)
}

func (g *importGrapher) recordFile(path string) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		return err
	}
	pkg, err := g.packagePath(path)
	if err != nil {
		return err
	}
	fileRel, err := filepath.Rel(g.root, path)
	if err != nil {
		return err
	}
	return g.addImports(pkg, filepath.ToSlash(fileRel), file.Imports)
}

func (g *importGrapher) packagePath(path string) (string, error) {
	dir, err := filepath.Rel(g.root, filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return internalPath + filepath.ToSlash(dir), nil
}

func (g *importGrapher) addImports(pkg, file string, specs []*ast.ImportSpec) error {
	if g.graph[pkg] == nil {
		g.graph[pkg] = map[string]string{}
	}
	for _, spec := range specs {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return err
		}
		if _, seen := g.graph[pkg][imp]; !seen {
			g.graph[pkg][imp] = file
		}
	}
	return nil
}

func reachable(graph map[string]map[string]string, start string) []string {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for imp := range graph[current] {
			if _, internal := graph[imp]; !internal || seen[imp] {
				continue
			}
			seen[imp] = true
			queue = append(queue, imp)
		}
	}
	var targets []string
	for target := range seen {
		if target != start {
			targets = append(targets, target)
		}
	}
	slices.Sort(targets)
	return targets
}

func isFilingPackage(pkg string) bool {
	return pkg == internalPath+"filing" || strings.HasPrefix(pkg, internalPath+"filing/")
}

func isSharedMechanism(pkg string) bool {
	switch strings.Split(strings.TrimPrefix(pkg, internalPath), "/")[0] {
	case "api", "approval", "audit", "auth", "clock", "countrypack", "delivery",
		"domain", "external", "httproute", "idempotency", "jobs", "protected", "publiclimit", "store", "wiring":
		return true
	}
	return false
}

func forbiddenForFiling(from, target string) bool {
	if target == internalPath+"filing/paper" {
		return !strings.HasPrefix(from, internalPath+"filing/paper")
	}
	if isFilingPackage(target) {
		return false
	}
	if target == internalPath+"server" || target == internalPath+"external/stub" {
		return true
	}
	return !isSharedMechanism(target)
}

func isStandardLibrary(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return !strings.Contains(first, ".")
}
