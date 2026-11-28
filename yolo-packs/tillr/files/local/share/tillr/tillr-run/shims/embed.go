// Package shims embeds the lane shim framework that tillr-run stages into each run's
// scratch directory: the shared helper library, lane-bash-env.sh, and (as tasks add
// them) the per-tool shims under bin/.
package shims

import "embed"

// FS holds the runtime files. The Go sources and README in this directory are not part
// of it.
//
//go:embed lane-bash-env.sh lib bin
var FS embed.FS
