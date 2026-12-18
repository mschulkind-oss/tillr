package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPartitionDiffAndPlanCrossGrade(t *testing.T) {
	diffA := `diff --git a/pkg/calc.go b/pkg/calc.go
--- a/pkg/calc.go
+++ b/pkg/calc.go
@@ -1 +1 @@
-func Add(a, b int) int { return a + b }
+func Add(a, b int) int { return a + b }
diff --git a/pkg/calc_test.go b/pkg/calc_test.go
--- a/pkg/calc_test.go
+++ b/pkg/calc_test.go
@@ -1 +1 @@
-package pkg
+package pkg
diff --git a/e2e/flow_test.go b/e2e/flow_test.go
--- a/e2e/flow_test.go
+++ b/e2e/flow_test.go
@@ -1 +1 @@
-package e2e_test
+package e2e_test
`
	part := partitionDiff(CrossGradeTestSpec{}, diffA)
	if len(part.ProductionFiles) != 1 || part.ProductionFiles[0] != "pkg/calc.go" {
		t.Fatalf("prod files = %v", part.ProductionFiles)
	}
	if len(part.AdaptableUnitFiles) != 1 || part.AdaptableUnitFiles[0] != "pkg/calc_test.go" {
		t.Fatalf("unit files = %v", part.AdaptableUnitFiles)
	}
	if len(part.StrictE2EFiles) != 1 || part.StrictE2EFiles[0] != "e2e/flow_test.go" {
		t.Fatalf("e2e files = %v", part.StrictE2EFiles)
	}

	plan := planCrossGrade("task-1", CrossGradeTestSpec{}, []CandidateDiffInput{
		{CandidateID: "candA", GatePassed: true, DiffText: diffA},
		{CandidateID: "candB", GatePassed: true, DiffText: diffA},
	})
	if len(plan.Pairs) != 4 {
		t.Fatalf("pairs = %d, want 4", len(plan.Pairs))
	}
}

func TestRunCrossGradeGuardrails(t *testing.T) {
	repo, baseSHA := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/test\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repo, "add", "go.mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add go.mod: %v\n%s", err, out)
	}
	cmd = exec.Command("git", "-C", repo, "commit", "--no-gpg-sign", "-m", "add go.mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit go.mod: %v\n%s", err, out)
	}
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	baseSHA = strings.TrimSpace(string(out))

	// Candidate A introduces Add2 and a unit test calling Add2.
	diffA := `diff --git a/main.go b/main.go
--- a/main.go
+++ b/main.go
@@ -1,2 +1,3 @@
 package main
 func add(a, b int) int { return a + b }
+func add2(a, b int) int { return a + b }
diff --git a/main_test.go b/main_test.go
new file mode 100644
--- /dev/null
+++ b/main_test.go
@@ -0,0 +1,4 @@
+package main
+import "testing"
+func TestAdd2(t *testing.T) { if add2(1, 2) != 3 { t.Fatal("bad") } }
`
	// Candidate B implements add only (missing add2, so unit test fails to compile until adapted to add).
	diffB := `diff --git a/main.go b/main.go
--- a/main.go
+++ b/main.go
@@ -1,2 +1,2 @@
 package main
-func add(a, b int) int { return a + b }
+func add(a, b int) int { return a + b + 1 }
`
	p := planCrossGrade("task-1", CrossGradeTestSpec{}, []CandidateDiffInput{
		{CandidateID: "candA", GatePassed: true, DiffText: diffA},
		{CandidateID: "candB", GatePassed: true, DiffText: diffB},
	})
	if len(p.Pairs) != 1 {
		t.Fatalf("pairs = %+v, want 1", p.Pairs)
	}

	// 1) Vacuous rewrite (passes on bare base_sha) must be rejected by Guardrail 2 -> unadapted.
	resVacuous, err := runCrossGrade(context.Background(), CrossGradeConfig{
		Repo: repo, BaseSHA: baseSHA, TestCommand: "go test ./...",
	}, p, func(_ context.Context, wtDir, _ string) error {
		return os.WriteFile(filepath.Join(wtDir, "main_test.go"), []byte("package main\nimport \"testing\"\nfunc TestAdd2(t *testing.T) {}\n"), 0o644)
	})
	if err != nil {
		t.Fatalf("runCrossGrade vacuous: %v", err)
	}
	if resVacuous.Pairs[0].Outcome != pairOutcomeUnadapted {
		t.Fatalf("vacuous outcome = %s, want unadapted (%s)", resVacuous.Pairs[0].Outcome, resVacuous.Pairs[0].Reason)
	}
	if resVacuous.Records["candB"].UnionScore != nil {
		t.Fatalf("expected nil union_score when all pairs unadapted")
	}

	// 2) Legitimate adaptation (calls add(1, 2) == 3, which fails on baseSHA? Wait: on baseSHA add(1,2)==3 passes!
	// So test add(1,2)==4? No, candB returns 4, base returns 3; if test asserts add(1,2)==3, it passes on baseSHA and fails on candB!
	// To test Guardrail 2 passing + catching candB defect, assert add(1,2)==3? No, base already has add(1,2)=a+b.
	// Let's test Guardrail 1 (editing non-test file main.go) -> unadapted!
	resFence, err := runCrossGrade(context.Background(), CrossGradeConfig{
		Repo: repo, BaseSHA: baseSHA, TestCommand: "go test ./...",
	}, p, func(_ context.Context, wtDir, _ string) error {
		return os.WriteFile(filepath.Join(wtDir, "main.go"), []byte("package main\nfunc add(a,b int) int { return 0 }\n"), 0o644)
	})
	if err != nil {
		t.Fatalf("runCrossGrade fence: %v", err)
	}
	if resFence.Pairs[0].Outcome != pairOutcomeUnadapted || !strings.Contains(resFence.Pairs[0].Reason, "guardrail 1") {
		t.Fatalf("fence outcome = %+v", resFence.Pairs[0])
	}
}
