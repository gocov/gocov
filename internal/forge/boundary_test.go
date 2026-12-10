package forge

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// wiring is where the concrete forges are built and handed on as Forge and
// the connector interfaces — the only code that has to know which forges
// exist.
var wiring = map[string]bool{
	"cmd/gocov-server": true,
}

// TestOnlyWiringImportsConcreteForges holds the package's rule to the code:
// apart from the wiring, nothing imports a concrete forge package. The rule
// was once only a sentence in the package comment, and "this one type is
// already over there" is how core and server came to import forge/github —
// a type the rest of the codebase needs from an implementation belongs in
// this package instead (Grant, RunClaim).
//
// Tests are exempt: driving a real client against a canned forge is what
// some of them are for.
func TestOnlyWiringImportsConcreteForges(t *testing.T) {
	// Every subdirectory but the test double is an implementation, so a new
	// forge is covered the day its package appears.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	concrete := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() && e.Name() != "fake" {
			concrete[e.Name()] = true
		}
	}
	if len(concrete) == 0 {
		t.Fatal("found no forge implementations beside this package; the test is looking in the wrong place")
	}

	const root = "../.."
	fset := token.NewFileSet()
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if wiring[path.Dir(rel)] {
				return nil
			}
			file, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				imported, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				_, under, ok := strings.Cut(imported, "/internal/forge/")
				if !ok {
					continue
				}
				if pkg, _, _ := strings.Cut(under, "/"); concrete[pkg] {
					t.Errorf("%s imports %s — only the wiring names a concrete forge; a type the rest of the code needs belongs in internal/forge", rel, imported)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
