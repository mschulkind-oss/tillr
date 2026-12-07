package main

import (
	"encoding/json"
	"os"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

const goBuildEvidenceEnv = "TILLR_GO_BUILD_EVIDENCE_OUT"

// goAffectedEvidenceEnv names the sidecar go-affected writes its evidence JSON to.
const goAffectedEvidenceEnv = "TILLR_GO_AFFECTED_EVIDENCE_OUT"

// GoBuildModule separates module reuse from the Go command's result cache.
type GoBuildModule = gate.GoBuildModule

// GoPackageEvidence records one Go package's test cache status.
type GoPackageEvidence = gate.GoPackageEvidence

func goBuildEvidencePath(dir string) string {
	file, err := os.CreateTemp(dir, "go-build-evidence-*.json")
	if err != nil {
		return ""
	}
	file.Close()
	return file.Name()
}

func readGoBuildEvidence(path string) []GoBuildModule {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var evidence []GoBuildModule
	if json.Unmarshal(body, &evidence) != nil {
		return nil
	}
	return evidence
}

// readGoAffectedEvidence returns the sidecar verbatim when it is a JSON object, else nil.
func readGoAffectedEvidence(path string) json.RawMessage {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(body, &probe) != nil {
		return nil
	}
	return json.RawMessage(body)
}
