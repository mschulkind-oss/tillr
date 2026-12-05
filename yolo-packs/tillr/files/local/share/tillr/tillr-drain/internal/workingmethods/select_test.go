package workingmethods

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
)

func mk(key, origin string, paths ...string) Method {
	return Method{MethodKey: key, Origin: origin, State: item.WorkingMethodStateActive, Summary: "sum " + key,
		Commands: []string{"cmd"}, Paths: paths, Recipe: "do " + key, ContentHash: "h-" + key}
}

func TestSelectForStageOrderScopeAndBudget(t *testing.T) {
	tr, rs := item.WorkingMethodOriginTracked, item.WorkingMethodOriginRunStaged
	methods := []Method{
		mk("e-run-wide", rs), mk("d-run-path", rs, "tools/x"), mk("c-tracked-wide", tr),
		mk("b-tracked-path", tr, "tools/x"), mk("a-unrelated", rs, "docs/y"), mk("z-pinned", rs),
	}
	ctx := StageContext{ItemID: "i", EffectiveFence: []string{"tools/x/main.go"}}
	res := SelectForStage(methods, map[string]bool{"z-pinned": true}, ctx, settings.BriefScopeAll)
	var got []string
	for _, m := range res.FullDelivered {
		got = append(got, m.MethodKey)
	}
	want := "z-pinned,b-tracked-path,c-tracked-wide,d-run-path,e-run-wide"
	if strings.Join(got, ",") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
	only := SelectForStage(methods, map[string]bool{"z-pinned": true}, ctx, settings.BriefScopeObstacleOnly)
	if len(only.FullDelivered) != 1 || only.FullDelivered[0].MethodKey != "z-pinned" {
		t.Fatalf("obstacle-only = %+v", only.FullDelivered)
	}
	sp := SelectForStage(methods, nil, ctx, settings.BriefScopeSameParent)
	if len(sp.FullDelivered) != 2 {
		t.Fatalf("same-parent without siblings should keep only matching tracked, got %d", len(sp.FullDelivered))
	}

	var big []Method
	for _, k := range []string{"m1", "m2", "m3", "m4", "m5", "m6"} {
		m := mk(k, tr)
		m.Recipe = strings.Repeat("é", 200)
		big = append(big, m)
	}
	r := SelectForStage(big, nil, StageContext{}, settings.BriefScopeAll)
	if !r.OverBudget || len(r.OverflowKeys) == 0 {
		t.Fatalf("expected overflow: %+v", r)
	}
	if n := len(strings.TrimSpace(r.Rendered)); n > MaxBriefMethodsBytes {
		t.Fatalf("rendered %d bytes > %d", n, MaxBriefMethodsBytes)
	}
	if !strings.Contains(r.Rendered, "- `"+r.OverflowKeys[0]+"`: sum") {
		t.Fatalf("overflow not summarized:\n%s", r.Rendered)
	}
}
