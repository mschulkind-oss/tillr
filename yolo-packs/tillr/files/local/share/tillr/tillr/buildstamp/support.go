package buildstamp

import (
	_ "embed"
	"strings"
)

// supportArchive is the runtime support-file snapshot that pack-sync writes beside
// tools/tillr/buildstamp/support-revision: a gzip tar of the workflows, backend adapters,
// shims and gate runner, plus the tillr/buildstamp/support-revision file that names them.
//
//go:embed support.tar.gz
var supportArchive []byte

// SupportArchive returns the embedded support archive. Its entries are the files whose
// digest is SupportRevision, so extracting it yields an install root that passes the
// support-revision check for this binary.
func SupportArchive() []byte {
	return supportArchive
}

// SupportRevision returns the support revision this binary was built with: the linker
// override when set, else the embedded support-revision file.
func SupportRevision() string {
	if sr := strings.TrimSpace(supportRevision); sr != "" {
		return sr
	}
	return strings.TrimSpace(embeddedSupportRevision)
}
