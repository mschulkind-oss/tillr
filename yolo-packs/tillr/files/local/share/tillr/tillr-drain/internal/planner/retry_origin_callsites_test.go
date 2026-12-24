package planner

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// TestRetryCandidateCallSitesStampOrigin asserts, over the source of plan.go, that every
// planner call to operatorRetryCandidate is wrapped in withRetryOrigin(..., RetryOriginOperator)
// and the single retryCandidate call is wrapped in withRetryOrigin(..., RetryOriginAutomatic).
// It is the D-ISD4 Test group 10 call-site assertion: a construction site that forgot the
// stamp would fail here, since the planner's own decide/planItems need a full store fixture.
func TestRetryCandidateCallSitesStampOrigin(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "plan.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	type site struct{ fn, origin string }
	var wrapped []site
	bare := map[string]int{}
	wrappedCalls := map[*ast.CallExpr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "withRetryOrigin" && len(call.Args) == 2 {
			inner, ok := call.Args[0].(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := inner.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if origin, ok := call.Args[1].(*ast.Ident); ok {
				wrapped = append(wrapped, site{fn: sel.Sel.Name, origin: origin.Name})
				wrappedCalls[inner] = true
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || wrappedCalls[call] {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "p" && (sel.Sel.Name == "operatorRetryCandidate" || sel.Sel.Name == "retryCandidate") {
				bare[sel.Sel.Name]++
			}
		}
		return true
	})
	if len(bare) != 0 {
		t.Fatalf("retry candidate calls not stamped with an origin: %v", bare)
	}
	counts := map[site]int{}
	for _, s := range wrapped {
		counts[s]++
	}
	if got := counts[site{"operatorRetryCandidate", "RetryOriginOperator"}]; got != 4 {
		t.Errorf("operatorRetryCandidate stamped RetryOriginOperator at %d sites, want 4", got)
	}
	if got := counts[site{"retryCandidate", "RetryOriginAutomatic"}]; got != 1 {
		t.Errorf("retryCandidate stamped RetryOriginAutomatic at %d sites, want 1", got)
	}
	if len(wrapped) != 5 {
		t.Errorf("stamped retry candidate sites = %d, want 5 (%v)", len(wrapped), wrapped)
	}
}
