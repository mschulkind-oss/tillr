package stager

import (
	"context"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"strings"
)

// forkCheckoutUnretainedError is a staging fault the operator can repair, not
// an infrastructure failure that another attempt could resolve.
type ForkCheckoutUnretainedError struct {
	Checkout, Head, Tip string
}

func (e *ForkCheckoutUnretainedError) Error() string {
	return fmt.Sprintf("fork checkout %s has unretained commits at %s; staging will not reset it to %s. Preserve the commits on a branch and reset the checkout to the delivered tip", e.Checkout, e.Head, e.Tip)
}

// forkCheckoutRefusalError is a fork-checkout staging refusal the operator must
// repair before this item can stage, not an infrastructure failure.
type ForkCheckoutRefusalError struct {
	*drainmodel.ExitError
}

func (e *ForkCheckoutRefusalError) Unwrap() error { return e.ExitError }

func ForkCheckoutRefusalf(format string, args ...any) error {
	return &ForkCheckoutRefusalError{
		ExitError: &drainmodel.ExitError{Code: record.ExitExternal, Msg: fmt.Sprintf(format, args...)},
	}
}

func WasDeliveredForkHead(ctx context.Context, git func(context.Context, string, ...string) (string, error), root, ref, head string) (bool, error) {
	name, ok := strings.CutPrefix(ref, ForkPatchPrefix)
	if !ok || name == "" || strings.Contains(name, "/") {
		return false, nil
	}
	// A private lane commit need not exist in the delivery repository at all.
	if _, err := git(ctx, root, "--no-replace-objects", "cat-file", "-e", head+"^{commit}"); err != nil {
		return false, ctx.Err()
	}
	refs, err := git(ctx, root, "--no-replace-objects", "for-each-ref", "--contains", head,
		"--count=1", "--format=%(refname)", "refs/tillr/patch-history/"+name+"/")
	return strings.TrimSpace(refs) != "", err
}

// forkCommitsKind records finished commits a fork checkout held that no ref other than
// its own main branch contained when staging was about to move main off them.
const ForkCommitsKind = "drain.fork-commits-held"

func init() {
	if err := event.Register(ForkCommitsKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}
