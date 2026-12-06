// Package redcap re-exports github.com/mschulkind-oss/tillr/redcap for existing tillr-drain callers.
package redcap

import "github.com/mschulkind-oss/tillr/redcap"

const (
	GreenRef = redcap.GreenRef
	Reason   = redcap.Reason
)

type (
	GatePolicy   = redcap.GatePolicy
	Hold         = redcap.Hold
	LandedCommit = redcap.LandedCommit
	Reader       = redcap.Reader
	RedCapPolicy = redcap.RedCapPolicy
)

var (
	Check          = redcap.Check
	CheckRepo      = redcap.CheckRepo
	CheckScoped    = redcap.CheckScoped
	Exempt         = redcap.Exempt
	ReadGatePolicy = redcap.ReadGatePolicy
)
