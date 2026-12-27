package accounting_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRegistryBalanceAdapterDoesNotReadAccountSnapshot(t *testing.T) {
	t.Parallel()
	scanned := 0
	for _, root := range []string{"../registration", "../wiring"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !adapterProductionFile(path, entry) {
				return nil
			}
			scanned++
			return checkAdapterFile(t, path)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned == 0 {
		t.Fatal("no registry or wiring production files scanned")
	}
}

func adapterProductionFile(path string, entry fs.DirEntry) bool {
	return !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")
}

func checkAdapterFile(t *testing.T, path string) error {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return err
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if snapshotLiteral(node) {
			t.Errorf("%s references account_snapshot", path)
		}
		return true
	})
	return nil
}

func snapshotLiteral(node ast.Node) bool {
	literal, ok := node.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return false
	}
	value, err := strconv.Unquote(literal.Value)
	return err == nil && strings.Contains(value, "account_snapshot")
}
