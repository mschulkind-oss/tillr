package drain

import "github.com/mschulkind-oss/tillr-drain/internal/diagnosis"

type (
	DiagnosisInputs             = diagnosis.Inputs
	DiagnosisClassificationTier = diagnosis.ClassificationTier
	DiagnosisAction             = diagnosis.Action
	DiagnosisLiteralCauseRule   = diagnosis.LiteralCauseRule
	DiagnosisPriorFailure       = diagnosis.PriorFailure
	DiagnosisClassifyInput      = diagnosis.ClassifyInput
	DiagnosisClassifyResult     = diagnosis.ClassifyResult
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
