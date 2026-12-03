package item_test

import (
	"github.com/mschulkind-oss/tillr-item/item"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProseRewriteSyncCreatesNoStandaloneItem(t *testing.T) {
	s := syncStore(t)
	root := scratch(t)
	bad := strings.Replace(proseBlock, ` prose="2"`, "", 1)
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[prose]\nrewrite = true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		report := runSync(t, s, root, doc("docs/api.md", bad))
		if report.CreatedCount > 1 {
			t.Fatalf("sync %d created a standalone rewrite: %+v", i, report)
		}
		// The finding is still reported: row 2 turns it into a rewrite node.
		if len(item.ProseRewriteFindings(report)["item-read-api"]) == 0 {
			t.Fatalf("sync %d dropped the prose finding: %+v", i, report)
		}
	}
	if got := column(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'rewrite-%'`); got != "0" {
		t.Fatalf("standalone rewrite items = %s", got)
	}
}

func TestProseRewriteProtectedAttributesWithDirectiveWhitespace(t *testing.T) {
	for _, opening := range []string{"<!-- tillr: item", "<!-- tillr:  item", "<!-- tillr: item\n"} {
		for _, key := range []string{"paths", "blocked_by", "seat"} {
			t.Run(opening+key, func(t *testing.T) {
				before := strings.Replace(proseBlock, "<!-- tillr: item", opening, 1)
				after := before
				switch key {
				case "paths":
					after = strings.Replace(after, `paths="tools/view/"`, `paths="tools/other/"`, 1)
				case "blocked_by":
					after = strings.Replace(after, `prose="2"`, `prose="2" blocked_by="item-other"`, 1)
				case "seat":
					after = strings.Replace(after, `prose="2"`, `prose="2" seat="design"`, 1)
				}
				got := item.ValidateProseRewrite("docs/api.md", "item-read-api", []byte(before), []byte(after))
				if !strings.HasPrefix(got, key+" changed:") {
					t.Fatalf("protected %s escaped: %q", key, got)
				}
			})
		}
	}
}
