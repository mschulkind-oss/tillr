package drain

import (
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr/store"
)

type (
	DiagnosisInputs             = diagnosis.Inputs
	DiagnosisClassificationTier = diagnosis.ClassificationTier
	DiagnosisAction             = diagnosis.Action
	DiagnosisLiteralCauseRule   = diagnosis.LiteralCauseRule
	DiagnosisPriorFailure       = diagnosis.PriorFailure
	DiagnosisClassifyInput      = diagnosis.ClassifyInput
	DiagnosisClassifyResult     = diagnosis.ClassifyResult
	DiagnosisProbeSpec          = diagnosis.ProbeSpec
	DiagnosisProbeResult        = diagnosis.ProbeResult
	DiagnosisProbeCache         = diagnosis.ProbeCache
)

func diagnosisFingerprint(stage string, errorLines []string) string {
	return diagnosis.Fingerprint(stage, errorLines)
}

func diagnosisInputsHash(in DiagnosisInputs) string {
	return diagnosis.ComputeInputsHash(in)
}

func classifyFailure(in DiagnosisClassifyInput) DiagnosisClassifyResult {
	return diagnosis.Classify(in)
}

func diagnosisHold(st diagnosis.State, itemID string, in *RunInputs, laneIn DiagnosisInputs, at time.Time, holders map[string]bool) diagnosis.Admission {
	var fields map[string]string
	if in != nil {
		fields = diagnosis.RunFields(in.ItemBlock, in.WorkflowDefinition, in.AllowedPaths, in.BackendPolicy, in.TillrBuild)
	}
	return st.Hold(itemID, diagnosis.Facts{Now: at, Fields: fields, LiveHolders: holders}, diagnosis.ComputeInputsHash(laneIn))
}

type diagnosisState = diagnosis.State

func diagnosisLoad(r *store.Reader, drainSessionID string) (diagnosisState, error) {
	return diagnosis.Load(r, drainSessionID)
}

func migrateLegacyHolds(tx *store.Tx, root string, now time.Time) (int, error) {
	return diagnosis.MigrateLegacyHoldsTx(tx, root, now)
}

func recordDiagnosisFailure(tx *store.Tx, d Decision, at time.Time) error {
	c := d.Cause
	_, err := diagnosis.RecordFailureTx(tx, diagnosis.FailureRecord{RunID: c.RunID, ItemID: d.ItemID, DrainSessionID: d.DiagnosisSession, Stage: c.Stage, ErrorLines: []string{c.Error}, ExitCode: 1, InputsHash: d.DiagnosisInputsHash}, at)
	return err
}

func diagnosisProbeCacheFor(storePath, sessionID string) *DiagnosisProbeCache {
	if storePath == "" {
		return diagnosis.NewProbeCache()
	}
	return diagnosis.CacheFor(storePath + "\x00" + sessionID)
}

func diagnosisPreAdmitProbe(cache *DiagnosisProbeCache, spec DiagnosisProbeSpec, fn func(DiagnosisProbeSpec) DiagnosisProbeResult) DiagnosisProbeResult {
	return cache.CheckUnseen(spec, fn)
}

func diagnosisT3Probe(cache *DiagnosisProbeCache, spec DiagnosisProbeSpec, t3FP string, fn func(DiagnosisProbeSpec) DiagnosisProbeResult) (DiagnosisProbeResult, bool) {
	return cache.CheckOnT3(t3FP, spec, fn)
}

func recordDiagnosisProbeFailure(tx *store.Tx, d Decision, at time.Time) error {
	if d.DiagnosisProbeFailure == nil {
		return nil
	}
	_, err := diagnosis.RecordProbeFailureTx(tx, d.ItemID, d.DiagnosisSession, *d.DiagnosisProbeFailure, at)
	return err
}
