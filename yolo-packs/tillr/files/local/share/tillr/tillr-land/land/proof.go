package land

import (
	"context"
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr/store"
)

// Proof is what the landing of one trunk commit proved: the tree the gate judged and the
// tree the landing produced. The repository roller credits a module's gate only when the
// two are the same non-empty tree.
type Proof struct {
	TrunkAfter string `json:"trunk_after"`
	GatedTree  string `json:"gated_tree"`
	LandedTree string `json:"landed_tree"`
}

// ErrNoLanding answers a commit no landed row names.
var ErrNoLanding = errors.New("no landing is recorded for the commit")

// ReadProof reads the landed row whose trunk_after is commit. It opens the store read-only.
func ReadProof(ctx context.Context, path, commit string) (Proof, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return Proof{}, err
	}
	defer s.Close()
	p := Proof{TrunkAfter: commit}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var gated, landed sql.NullString
		if err := r.QueryRow(`SELECT gated_tree, landed_tree FROM landings WHERE trunk_after = ? AND result = ?`,
			commit, ResultLanded).Scan(&gated, &landed); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNoLanding
			}
			return err
		}
		p.GatedTree, p.LandedTree = gated.String, landed.String
		return nil
	})
	return p, err
}
