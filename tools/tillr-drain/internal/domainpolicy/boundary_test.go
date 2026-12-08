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

	"github.com/mschulkind-oss/tillr/definition"
)

func TestBoundaryDrainDomainPolicyPackage(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	var violations []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		violations = append(violations, checkDrainBoundaryFile(fset, file, filepath.Base(name))...)
	}
	if len(violations) > 0 {
		t.Fatalf("boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

func TestBoundaryDrainGuardCatchesViolations(t *testing.T) {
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
`, definition.GitLandingName),
			want: definition.GitLandingName,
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
			name: "invoke exec.CommandContext git fetch",
			src: `package p
import (
	"context"
	"os/exec"
)
func f(ctx context.Context) error {
	return exec.CommandContext(ctx, "git", "fetch", "origin").Run()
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
			violations := checkDrainBoundaryFile(fset, file, "synthetic.go")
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

func checkDrainBoundaryFile(fset *token.FileSet, file *ast.File, path string) []string {
	var violations []string
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				val, err := strconv.Unquote(node.Value)
				if err != nil {
					return true
				}
				if val == definition.GitLandingName {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden pack-name literal %q", path, pos.Line, val))
				}
				if strings.Contains(strings.Join(strings.Fields(strings.ToLower(val)), " "), "git fetch") {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden git fetch literal %q", path, pos.Line, val))
				}
			}
		case *ast.CallExpr:
			if isDrainSelectorCall(node.Fun, "os", "Getenv") || isDrainSelectorCall(node.Fun, "os", "LookupEnv") {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden %s call", path, pos.Line, drainExprName(node.Fun)))
			}
			if isDrainSelectorCall(node.Fun, "exec", "Command") || isDrainSelectorCall(node.Fun, "exec", "CommandContext") {
				if drainHasStringArg(node.Args, "git") && drainHasStringArg(node.Args, "fetch") {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden network git fetch exec call", path, pos.Line))
				}
			}
			if isDrainFormattingOrExecCall(node.Fun) {
				for _, arg := range node.Args {
					if ident := findDrainSecretIdent(arg); ident != "" {
						pos := fset.Position(arg.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d: forbidden interpolation of secret identifier %q in %s", path, pos.Line, ident, drainExprName(node.Fun)))
					}
				}
			}
		case *ast.StructType:
			if node.Fields != nil {
				for _, f := range node.Fields.List {
					for _, name := range f.Names {
						if isForbiddenDrainSecretIdent(name.Name) {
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

func isDrainSelectorCall(fun ast.Expr, pkg, fn string) bool {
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

func drainExprName(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		return drainExprName(v.X) + "." + v.Sel.Name
	case *ast.Ident:
		return v.Name
	default:
		return "call"
	}
}

func drainHasStringArg(args []ast.Expr, want string) bool {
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

func isDrainFormattingOrExecCall(fun ast.Expr) bool {
	return isDrainSelectorCall(fun, "fmt", "Sprintf") ||
		isDrainSelectorCall(fun, "fmt", "Fprintf") ||
		isDrainSelectorCall(fun, "fmt", "Sprint") ||
		isDrainSelectorCall(fun, "strings", "Replace") ||
		isDrainSelectorCall(fun, "strings", "ReplaceAll") ||
		isDrainSelectorCall(fun, "exec", "Command") ||
		isDrainSelectorCall(fun, "exec", "CommandContext")
}

func findDrainSecretIdent(e ast.Expr) string {
	var found string
	ast.Inspect(e, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		if id, ok := n.(*ast.Ident); ok {
			if isForbiddenDrainSecretIdent(id.Name) {
				found = id.Name
				return false
			}
		}
		return true
	})
	return found
}

func isForbiddenDrainSecretIdent(name string) bool {
	lower := strings.ToLower(name)
	for _, tok := range []string{"rawsecret", "secretvalue", "tokenvalue", "rawtoken", "password", "apikey", "privatekey"} {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}
