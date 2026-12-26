package accounting_test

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

func TestAccountingImportBoundaries(t *testing.T) {
	t.Parallel()
	for _, module := range []string{"accounting", "registration", "filing", "simulated"} {
		root := filepath.Join("..", module)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			if !entry.IsDir() && strings.HasSuffix(path, ".go") {
				checkAccountingImports(t, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func checkAccountingImports(t *testing.T, path string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	pkg := strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "../")
	for _, spec := range file.Imports {
		target, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if !allowedImport(pkg, target) {
			t.Errorf("%s imports %s across the Accounting module boundary", path, target)
		}
	}
}

func allowedImport(pkg, target string) bool {
	module, sub, _ := strings.Cut(pkg, "/")
	dest, _, _ := strings.Cut(strings.TrimPrefix(target, internalPath), "/")
	if module != "accounting" {
		return dest != "accounting"
	}
	leaf, _, _ := strings.Cut(sub, "/")
	switch leaf {
	case "calc", "allocation", "charge", "bankfile":
		first, _, _ := strings.Cut(target, "/")
		return !strings.Contains(first, ".") || target == internalPath+"domain" || target == internalPath+pkg
	}
	switch dest {
	case "registration", "filing", "simulated", "wiring":
		return false
	}
	return true
}
