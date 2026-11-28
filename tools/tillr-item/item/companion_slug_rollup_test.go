package item

import (
	"testing"

	"github.com/mschulkind-oss/tillr-item/rollup"
)

func TestCompanionSlugIsTheRollupPackagesSlug(t *testing.T) {
	for _, design := range []string{"docs/design/tillr-non-landing-workflow-gaps.md", "docs/tillr/Odd Name_v2.md", "docs/reference/a/b.md"} {
		if got, want := rollup.CompanionSlug(design), companionSlug(design); got != want {
			t.Fatalf("%s: rollup %q, item %q", design, got, want)
		}
	}
}
