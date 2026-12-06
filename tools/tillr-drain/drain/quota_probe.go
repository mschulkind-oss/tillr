package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr/store"
)

// A continuation or restart tests its recorded backend, not the seat's choices.
func (l *Loop) recordedBackendOpen(ctx context.Context, backend string) (bool, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	open := false
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		shut, err := readQuotaShutBackends(r, l.cfg.Now(), l.currentPolicy())
		open = err == nil && backend != "" && !shut[backend]
		return err
	})
	return open, err
}
