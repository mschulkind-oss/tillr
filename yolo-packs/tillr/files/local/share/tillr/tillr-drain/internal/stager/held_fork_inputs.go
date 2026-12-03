package stager

import (
	"github.com/mschulkind-oss/tillr-drain/remotesync"
)

type HeldForkInputs = remotesync.HeldForkInputs

const HeldForkRefFormat = remotesync.HeldForkRefFormat

func ForkRefLines(refs string) []string {
	return remotesync.ForkRefLines(refs)
}
