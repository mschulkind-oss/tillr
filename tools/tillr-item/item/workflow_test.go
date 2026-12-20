package item_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWorkflowShowReadsAnUnmigratedStore(t *testing.T) {
	s := syncStore(t)
	root := scratch(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/plan.md"), []byte(goodBlock), 0644); err != nil {
		t.Fatal(err)
	}
	runSync(t, s, root, doc("docs/plan.md", goodBlock))
	exec(t, s, `ALTER TABLE items DROP COLUMN workflow`)
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		env, err := fixtureShow(r, "item-build-thing", root)
		if err != nil {
			return err
		}
		var p map[string]any
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return err
		}
		if p["workflow"] != "" {
			t.Errorf("legacy workflow: %v", p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='workflow'`); n != 0 {
		t.Fatal("read mutated schema")
	}
}

func TestSyncWorkflow(t *testing.T) {
	root := scratch(t)
	dir := filepath.Join(root, "config/tillr/workflows")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scout-then-build@v1.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ value, rule string }{{"scout-then-build@v1", ""}, {"bad", "invalid-workflow"}, {"missing@v1", "workflow-missing"}, {"", ""}} {
		t.Run(tc.value, func(t *testing.T) {
			s := syncStore(t)
			block := strings.Replace(goodBlock, `paths="tools/thing/"`, `paths="tools/thing/" workflow="`+tc.value+`"`, 1)
			if err := os.MkdirAll(filepath.Join(root, "docs"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "docs/plan.md"), []byte(block), 0644); err != nil {
				t.Fatal(err)
			}
			report := runSync(t, s, root, doc("docs/plan.md", block))
			if tc.rule != "" {
				if len(report.Findings) != 1 || report.Findings[0].Rule != tc.rule || report.Findings[0].ItemID != "item-build-thing" {
					t.Fatalf("findings: %+v", report.Findings)
				}
				return
			}
			if len(report.Findings) != 0 {
				t.Fatal(report.Findings)
			}
			if got := column(t, s, `SELECT workflow FROM items`); got != tc.value {
				t.Fatalf("workflow %q", got)
			}
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				env, err := fixtureShow(r, "item-build-thing", root)
				if err != nil {
					return err
				}
				var payload map[string]any
				if err = json.Unmarshal(env.Payload, &payload); err != nil {
					return err
				}
				if payload["workflow"] != tc.value {
					t.Fatalf("show: %s", env.Payload)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSyncPreservesOperatorWorkflowWhenBlockOmitsWorkflow(t *testing.T) {
	ctx := context.Background()
	root := scratch(t)
	s := syncStore(t)
	initial := strings.Replace(goodBlock, `paths="tools/thing/"`, `paths="tools/thing/" workflow="single-worker@v1"`, 1)
	runSync(t, s, root, doc("docs/plan.md", initial))

	operatorWorkflow := "work-then-judge-long@v1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID: "item-build-thing", By: "whale", Workflow: &operatorWorkflow,
			At: syncAt.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	report := runSync(t, s, root, doc("docs/plan.md", goodBlock))
	if len(report.Findings) != 0 {
		t.Fatalf("sync findings: %+v", report.Findings)
	}
	if got := column(t, s, `SELECT workflow FROM items WHERE item_id='item-build-thing'`); got != operatorWorkflow {
		t.Fatalf("workflow after sync = %q, want operator workflow %q", got, operatorWorkflow)
	}
}

func TestSyncExplicitWorkflowOverridesStoredWorkflow(t *testing.T) {
	root := scratch(t)
	s := syncStore(t)
	workflowDir := filepath.Join(root, "config/tillr/workflows")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workflowDir, "block-workflow@v1.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSync(t, s, root, doc("docs/plan.md", goodBlock))
	exec(t, s, `UPDATE items SET workflow='operator-workflow@v1' WHERE item_id='item-build-thing'`)

	block := strings.Replace(goodBlock, `paths="tools/thing/"`, `paths="tools/thing/" workflow="block-workflow@v1"`, 1)
	runSync(t, s, root, doc("docs/plan.md", block))
	if got := column(t, s, `SELECT workflow FROM items WHERE item_id='item-build-thing'`); got != "block-workflow@v1" {
		t.Fatalf("workflow after explicit block sync = %q, want block-workflow@v1", got)
	}
}

func TestResolveWorkflowsDirCheckoutToolsInstallRoot(t *testing.T) {
	checkout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(checkout, "tools", "tillr-item"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "tools", "tillr-item", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-item\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wfDir := filepath.Join(checkout, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TILLR_INSTALL_ROOT", filepath.Join(checkout, "tools"))
	got, err := item.ResolveWorkflowsDir()
	if err != nil {
		t.Fatalf("ResolveWorkflowsDir with checkout tools install root: %v", err)
	}
	if got != wfDir {
		t.Fatalf("got %q, want %q", got, wfDir)
	}

	consumer := t.TempDir()
	if err := os.MkdirAll(filepath.Join(consumer, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(consumer, "config", "tillr", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_INSTALL_ROOT", filepath.Join(consumer, "tools"))
	if _, err := item.ResolveWorkflowsDir(); err == nil {
		t.Fatal("expected error for non-tillr consumer tools dir")
	}
}
