package contract_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// Compile-time pins: a rename or removal of one of the symbols of the store settled by D-UC28
// stops this package building. The files under packages/ pin the rest by name; the
// definition package is named there, not imported, because only its lifecycle consumers
// may import it.
var (
	_ = store.RegisterVersionMigration
	_ store.VersionMigrationFunc
	_ = store.RecoveryCodeNeedsRecovery
	_ = store.NeedsRecovery
)

func readNames(t *testing.T, rel string) []string {
	t.Helper()
	raw, err := os.ReadFile(rel)
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return strings.Fields(string(raw))
}

// exportedNames answers every exported top-level declaration of a library package,
// methods by their own name, which is how the design's name lists give them.
func exportedNames(t *testing.T, pkg string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, filepath.Join("..", pkg), func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatalf("reading package %s: %v", pkg, err)
	}
	names := map[string]bool{}
	for _, p := range pkgs {
		for _, f := range p.Files {
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Name.IsExported() {
						names[d.Name.Name] = true
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch s := spec.(type) {
						case *ast.TypeSpec:
							if s.Name.IsExported() {
								names[s.Name.Name] = true
							}
						case *ast.ValueSpec:
							for _, n := range s.Names {
								if n.IsExported() {
									names[n.Name] = true
								}
							}
						}
					}
				}
			}
		}
	}
	return names
}

// TestContractPackageSymbols checks that every name the utilities use of a library
// package (contract/packages) is still exported by it.
func TestContractPackageSymbols(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("packages", "*.txt"))
	if err != nil || len(files) != 9 {
		t.Fatalf("want nine package pins, got %d (%v)", len(files), err)
	}
	for _, file := range files {
		pkg := strings.TrimSuffix(filepath.Base(file), ".txt")
		declared := exportedNames(t, pkg)
		for _, name := range readNames(t, file) {
			if !declared[name] {
				t.Errorf("contract/packages/%s.txt lists %s, which package %s no longer exports", pkg, name, pkg)
			}
		}
	}
}

// TestContractRecoveryCode pins the structured store-recovery code a consumer matches
// instead of the recovery sentence (RI-45).
func TestContractRecoveryCode(t *testing.T) {
	got := readNames(t, filepath.Join("names", "recovery-codes.txt"))
	if len(got) != 1 || got[0] != store.RecoveryCodeNeedsRecovery {
		t.Fatalf("contract/names/recovery-codes.txt = %v, want [%s]", got, store.RecoveryCodeNeedsRecovery)
	}
}
