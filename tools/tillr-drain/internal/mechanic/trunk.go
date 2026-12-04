package mechanic

import (
	"context"
	"os/exec"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// GreenRef is the pointer to the last proved trunk commit.
const GreenRef = "refs/tillr/green"

// ReadTrunk counts the commits on trunkRef that refs/tillr/green has not proved. A
// repository without the green ref, or one where git cannot answer, reads as zero: the
// readings only observe, so an unreadable trunk must not stop a refusal being recorded.
func ReadTrunk(ctx context.Context, root, trunkRef string, red bool) Trunk {
	out := Trunk{TrunkRed: red}
	sha := func(ref string) string {
		if fastOut, fastErr, handled := heavy.RevParseFast(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); handled {
			if fastErr != nil {
				return ""
			}
			return strings.TrimSpace(fastOut)
		}
		raw, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	out.GreenSHA, out.TrunkSHA = short(sha(GreenRef)), short(sha(trunkRef))
	if out.GreenSHA == "" || out.TrunkSHA == "" {
		return out
	}
	raw, err := exec.CommandContext(ctx, "git", "-C", root, "rev-list", "--count", GreenRef+".."+trunkRef).Output()
	if err != nil {
		return out
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil {
		out.Reading = n
	}
	return out
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// OpenFixer reports whether an unfinished generated trunk fixer (fixer-main-*) exists.
// finished names the item states that count as done.
func OpenFixer(r *store.Reader, finished func(state string) bool) (bool, error) {
	rows, err := r.Query(`SELECT state FROM items WHERE item_id LIKE 'fixer-main-%'`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			return false, err
		}
		if !finished(state) {
			return true, nil
		}
	}
	return false, rows.Err()
}
