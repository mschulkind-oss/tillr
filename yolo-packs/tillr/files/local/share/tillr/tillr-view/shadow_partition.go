package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"

	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr/store"
)

var (
	shadowMu     sync.Mutex
	shadowDigest string
)

// shadowStatePartition evaluates the shared snapshot partition over the reader's one read
// transaction and reports a mismatch as one structured line on stderr whenever the set of
// mismatches changes. It is shadow mode: it reads, it never writes the store, and nothing
// it finds changes the board the caller builds. A failure to evaluate is dropped.
func shadowStatePartition(r *store.Reader, logf func(string)) {
	d, err := shadowpartition.Diagnose(r, "view")
	if err != nil {
		return
	}
	logShadowDiagnostic(d, logf)
}

func shadowStatePartitionForItems(r *store.Reader, itemIDs []string, logf func(string)) {
	d, err := shadowpartition.DiagnoseForItems(r, "view", itemIDs)
	if err != nil {
		return
	}
	logShadowDiagnostic(d, logf)
}

func logShadowDiagnostic(d shadowpartition.Diagnostic, logf func(string)) {
	digest := d.Digest()
	shadowMu.Lock()
	changed := digest != shadowDigest
	shadowDigest = digest
	shadowMu.Unlock()
	if !changed || len(d.Faults) == 0 {
		return
	}
	body, err := json.Marshal(struct {
		Kind string `json:"kind"`
		shadowpartition.Diagnostic
	}{"drain.state-partition-mismatch", d})
	if err != nil {
		return
	}
	logf(string(body))
}

func logShadow(line string) { fmt.Fprintf(os.Stderr, "tillr-view: %s\n", line) }
