package forge

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// wiring is where the concrete forges are built and handed on as Forge and
// the connector interfaces — the only code that has to know which forges
// exist.
const wiring = "cmd/gocov-server"

// TestOnlyWiringImportsConcreteForges holds the package's rule to the code:
// apart from the wiring, no file — tests included — imports a forge
// implementation, which is every subpackage here but the test double. A
// type the rest of the codebase needs from one belongs in this package
// instead (Grant, RunClaim).
func TestOnlyWiringImportsConcreteForges(t *testing.T) {
	// From the module root, so a failure names the file by its repo path.
	t.Chdir("../..")
	fset := token.NewFileSet()
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(top, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name = filepath.ToSlash(name)
			if d.IsDir() {
				if d.Name() == "testdata" || name == wiring {
					return fs.SkipDir
				}
				return nil
			}
			// What the go tool builds: it ignores names starting with a dot
			// or an underscore, an editor's lock file among them.
			if base := d.Name(); !strings.HasSuffix(base, ".go") || base[0] == '.' || base[0] == '_' {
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
				pkg, _, _ := strings.Cut(under, "/")
				// An implementation's own files may import it: an external
				// test package has to.
				if pkg != "fake" && !strings.HasPrefix(name, "internal/forge/"+pkg+"/") {
					t.Errorf("%s imports %s — only the wiring names a concrete forge; a type the rest of the code needs belongs in internal/forge", name, imported)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
