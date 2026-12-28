package watch

import (
	"context"
	"os"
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

func TestLintCharterGraphPolicyHook(t *testing.T) {
	root := t.TempDir()
	hook := writeLintFile(t, root, "policy.sh", "#!/bin/sh\nprintf '%s\\n' '{\"hooks\":{\"graph-policy\":[]}}'\n")
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	writeLintFile(t, root, "definition.json", `{
  "definition":"foreign", "version":1, "states":["ready","done"],
  "ready":"ready", "blocked":"ready", "closed":"done", "finished":["done"],
  "transitions":[{"from":"ready","to":"done"}], "completes":"landing",
  "hooks":{"argv":["./policy.sh"],"names":["graph-policy"]},
  "graph_policy_fixtures":[{"name":"empty","input":{"graph":{},"facts":{}},"want":{"transformation":{},"waits":[]}}]
 }`)
	findings, err := Lint(context.Background(), LintOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	assertNoLintCode(t, findings, CodeWatchLintCharterSchema)
	assertNoLintCode(t, findings, CodeWatchLintHookContract)
}
