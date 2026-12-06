package watch

import (
	"context"
	"testing"
)

func TestLintCharterGraphPolicy(t *testing.T) {
	registerLintTestKinds(t)
	charter := func(policy string) string {
		return `{"definition":"gp","version":1,"states":["ready","done"],"ready":"ready","blocked":"ready","closed":"done","finished":["done"],"transitions":[{"from":"ready","to":"done"},{"from":"done","to":"ready"}],"completes":"landing",` + policy + `}`
	}
	root := t.TempDir()
	writeLintFile(t, root, "definition.json", charter(`"graph_policy":{"allow_downstream_insert":true,"allow_append_after_finished":true,"max_expanded_nodes":8}`))
	findings, err := Lint(context.Background(), LintOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	assertNoLintCode(t, findings, CodeWatchLintCharterSchema)

	bad := t.TempDir()
	writeLintFile(t, bad, "definition.json", charter(`"graph_policy":{"max_expanded_nodes":-2}`))
	findings, err = Lint(context.Background(), LintOptions{Root: bad})
	if err != nil {
		t.Fatal(err)
	}
	assertHasLintCode(t, findings, CodeWatchLintCharterSchema, "graph_policy.max_expanded_nodes")
}
