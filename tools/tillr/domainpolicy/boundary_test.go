package domainpolicy

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func loadDefaultPackName(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("builtin", "default", "pack.toml"))
	if err != nil {
		t.Fatalf("read builtin/default/pack.toml: %v", err)
	}
	var manifest PackManifest
	if err := DecodeStrictTOML("builtin/default/pack.toml", raw, &manifest); err != nil {
		t.Fatalf("decode builtin/default/pack.toml: %v", err)
	}
	if manifest.Pack.Name == "" {
		t.Fatal("builtin/default/pack.toml has empty pack.name")
	}
	return manifest.Pack.Name
}

func TestBoundaryCorePackages(t *testing.T) {
	defaultPackName := loadDefaultPackName(t)
	violations, err := scanBoundaryDir(".", defaultPackName)
	if err != nil {
		t.Fatalf("scanBoundaryDir(%q): %v", ".", err)
	}
	if len(violations) > 0 {
		t.Fatalf("core policy boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

func TestBoundaryGuardCatchesViolations(t *testing.T) {
	defaultPackName := loadDefaultPackName(t)
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "branch on default landing pack name",
			src: fmt.Sprintf(`package p
func f(name string) bool {
	return name == %q
}
`, defaultPackName),
			want: defaultPackName,
		},
		{
			name: "invoke exec.Command git fetch",
			src: `package p
import "os/exec"
func f() error {
	return exec.Command("git", "fetch", "origin").Run()
}
`,
			want: "git fetch",
		},
		{
			name: "git fetch string literal",
			src: `package p
func f() string {
	return "git fetch --all"
}
`,
			want: "git fetch",
		},
		{
			name: "os.Getenv secret interpolation",
			src: `package p
import (
	"fmt"
	"os"
)
func f() string {
	return fmt.Sprintf("Authorization: Bearer %s", os.Getenv("API_TOKEN"))
}
`,
			want: "os.Getenv",
		},
		{
			name: "raw secret variable interpolated into command or brief",
			src: `package p
import (
	"fmt"
	"os/exec"
)
func f(rawSecret string) *exec.Cmd {
	return exec.Command("sh", "-c", fmt.Sprintf("echo %s", rawSecret))
}
`,
			want: "secret",
		},
		{
			name: "forbidden raw secret struct field",
			src: `package p
type Bad struct {
	RawSecret string
}
`,
			want: "RawSecret",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "synthetic.go", tc.src, 0)
			if err != nil {
				t.Fatalf("parse synthetic: %v", err)
			}
			violations := checkBoundaryFile(fset, file, "synthetic.go", defaultPackName)
			if len(violations) == 0 {
				t.Fatalf("expected boundary violation containing %q, got none", tc.want)
			}
			joined := strings.Join(violations, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("violations %q do not mention %q", joined, tc.want)
			}
		})
	}
}

func scanBoundaryDir(dir, defaultPackName string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var violations []string
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		violations = append(violations, checkBoundaryFile(fset, file, path, defaultPackName)...)
	}
	return violations, nil
}

func checkBoundaryFile(fset *token.FileSet, file *ast.File, path, defaultPackName string) []string {
	var violations []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				if val == defaultPackName {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden pack-name literal %q in core policy package", path, pos.Line, val))
				}
				normalized := strings.Join(strings.Fields(strings.ToLower(val)), " ")
				if strings.Contains(normalized, "git fetch") {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden network git fetch literal %q in core policy package", path, pos.Line, val))
				}
			}
		case *ast.CallExpr:
			if isSelectorCall(node.Fun, "os", "Getenv") || isSelectorCall(node.Fun, "os", "LookupEnv") {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden %s call in core policy package (use secret-by-pointer)", path, pos.Line, exprName(node.Fun)))
			}
			if isSelectorCall(node.Fun, "exec", "Command") || isSelectorCall(node.Fun, "exec", "CommandContext") {
				if hasStringArg(node.Args, "git") && hasStringArg(node.Args, "fetch") {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden network git fetch exec call in core policy package", path, pos.Line))
				}
			}
			if isFormattingOrExecCall(node.Fun) {
				for _, arg := range node.Args {
					if ident := findSecretIdent(arg); ident != "" {
						pos := fset.Position(arg.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d: forbidden interpolation of secret identifier %q in %s", path, pos.Line, ident, exprName(node.Fun)))
					}
				}
			}
		case *ast.StructType:
			if node.Fields != nil {
				for _, f := range node.Fields.List {
					for _, name := range f.Names {
						if isForbiddenSecretField(name.Name) {
							pos := fset.Position(name.Pos())
							violations = append(violations, fmt.Sprintf("%s:%d: forbidden raw secret struct field %q", path, pos.Line, name.Name))
						}
					}
				}
			}
		}
		return true
	})
	return violations
}

func isSelectorCall(fun ast.Expr, pkg, fn string) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return ident.Name == pkg && sel.Sel.Name == fn
}

func exprName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		return exprName(v.X) + "." + v.Sel.Name
	case *ast.Ident:
		return v.Name
	default:
		return "call"
	}
}

func hasStringArg(args []ast.Expr, want string) bool {
	for _, arg := range args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		val, err := strconv.Unquote(lit.Value)
		if err == nil && val == want {
			return true
		}
	}
	return false
}

func isFormattingOrExecCall(fun ast.Expr) bool {
	return isSelectorCall(fun, "fmt", "Sprintf") ||
		isSelectorCall(fun, "fmt", "Fprintf") ||
		isSelectorCall(fun, "fmt", "Sprint") ||
		isSelectorCall(fun, "strings", "Replace") ||
		isSelectorCall(fun, "strings", "ReplaceAll") ||
		isSelectorCall(fun, "exec", "Command") ||
		isSelectorCall(fun, "exec", "CommandContext")
}

func findSecretIdent(e ast.Expr) string {
	var found string
	ast.Inspect(e, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		if id, ok := n.(*ast.Ident); ok {
			if isForbiddenSecretIdent(id.Name) {
				found = id.Name
				return false
			}
		}
		return true
	})
	return found
}

func isForbiddenSecretIdent(name string) bool {
	lower := strings.ToLower(name)
	for _, token := range []string{"rawsecret", "secretvalue", "tokenvalue", "rawtoken", "password", "apikey", "privatekey"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func isForbiddenSecretField(name string) bool {
	return isForbiddenSecretIdent(name)
}
