package filing_test

import (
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

	leafAllow := map[string]map[string]bool{
		internalPath + "filing/calendar": {internalPath + "domain": true, internalPath + "countrypack": true},
		internalPath + "filing/formula":  {internalPath + "domain": true},
		internalPath + "filing/canon":    {internalPath + "domain": true},
	}
	for pkg, allow := range leafAllow {
		for imp, file := range graph[pkg] {
			if isStandardLibrary(imp) || allow[imp] || imp == pkg {
				continue
			}
			t.Errorf("%s imports %s; leaf packages allow only the standard library and internal/domain (calendar also the pack's calendar types)", file, imp)
		}
	}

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

func internalImportGraph(t *testing.T, root string) map[string]map[string]string {
	t.Helper()
	graph := map[string]map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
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
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		dir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		fileRel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		pkg := internalPath + filepath.ToSlash(dir)
		if graph[pkg] == nil {
			graph[pkg] = map[string]string{}
		}
		for _, spec := range file.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if _, seen := graph[pkg][imp]; !seen {
				graph[pkg][imp] = filepath.ToSlash(fileRel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return graph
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
		"domain", "external", "httproute", "idempotency", "jobs", "store", "wiring":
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
