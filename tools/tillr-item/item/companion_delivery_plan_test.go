package item

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A `*-delivery-plan.md` whose mechanical `-plan.md` strip names no file on disk pairs with the
// existing owning design its depends-on or Implementation hand-off declares, not with the
// nonexistent stripped sibling.
func TestCompanionDeliveryPlanPairsWithOwningDesign(t *testing.T) {
	const planRel = "docs/design/foo-delivery-plan.md"
	planBody := func(front, body string) string {
		return "---\ntitle: Foo Delivery Plan\nstage: DECIDED\nplanning-actions: none\n" +
			front + "---\n" + body + "## Tasks\n\n### Task d1: Build the delivery part\n" +
			"- **After:** none\n- **Seat:** build\n- **Criteria:**\n  - **c1:** The delivery part works.\n"
	}
	write := func(t *testing.T, dir, rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	design := func(title string) string {
		return "---\ntitle: " + title + "\nstage: DECIDED\n---\n# " + title + "\n"
	}
	taskInvalid := func(t *testing.T, dir string) []SyncNote {
		t.Helper()
		report, err := CheckCompanionPlan(dir, planRel)
		if err != nil {
			t.Fatalf("CheckCompanionPlan: %v", err)
		}
		var out []SyncNote
		for _, f := range report.Findings {
			if f.Rule == ruleTaskInvalid {
				out = append(out, f)
			}
		}
		return out
	}

	t.Run("depends-on names an existing design, stripped sibling absent", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "docs/design/foo.md", design("Foo"))
		write(t, dir, planRel, planBody("depends-on:\n  - foo.md\n", ""))
		if f := taskInvalid(t, dir); len(f) != 0 {
			t.Fatalf("findings = %+v, want no plan-task-invalid finding", f)
		}
	})

	t.Run("Implementation hand-off names an existing design, stripped sibling absent", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "docs/design/foo.md", design("Foo"))
		write(t, dir, planRel, planBody("", "**Implementation hand-off:** build from `foo.md`.\n\n"))
		if f := taskInvalid(t, dir); len(f) != 0 {
			t.Fatalf("findings = %+v, want no plan-task-invalid finding", f)
		}
	})

	t.Run("an unrelated existing dependency does not stand in for the design", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "docs/design/bar.md", design("Bar"))
		write(t, dir, planRel, planBody("depends-on:\n  - bar.md\n", ""))
		found := false
		for _, f := range taskInvalid(t, dir) {
			found = found || strings.Contains(f.Message, "foo-delivery.md")
		}
		if !found {
			t.Fatal("want plan-task-invalid naming foo-delivery.md when only an unrelated dependency exists")
		}
	})

	t.Run("still refuses when no declared design exists", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, planRel, planBody("depends-on:\n  - foo.md\n", ""))
		found := false
		for _, f := range taskInvalid(t, dir) {
			found = found || strings.Contains(f.Message, "foo-delivery.md")
		}
		if !found {
			t.Fatal("want plan-task-invalid naming foo-delivery.md when the declared design is absent")
		}
	})

	t.Run("load-document path honors depends-on design", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, planRel, planBody("depends-on:\n  - foo.md\n", ""))
		docs := map[string]string{"docs/design/foo.md": design("Foo")}
		report, err := CheckCompanionPlanWithOptions(dir, planRel, CheckPlanOptions{
			LoadDocument: func(rel string) (string, bool, error) {
				c, ok := docs[rel]
				return c, ok, nil
			},
		})
		if err != nil {
			t.Fatalf("CheckCompanionPlanWithOptions: %v", err)
		}
		for _, f := range report.Findings {
			if f.Rule == ruleTaskInvalid {
				t.Fatalf("findings = %+v, want no plan-task-invalid finding", report.Findings)
			}
		}
	})
}
