package drain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	auxiliaryAttemptKind = internalplanner.AuxiliaryAttemptKind
	auxSplitCall         = "split-call"
	auxRewriteCall       = "rewrite-call"
	auxFilingRead        = "filing-read"
	auxRepeatedUnfixed   = "repeated-unfixed"
	auxOutcomeFailure    = "failure"
	auxOutcomeMalformed  = "malformed"
	auxOutcomeEscalation = "escalation"
)

type auxiliaryAttempt struct {
	Family      string `json:"family"`
	Fingerprint string `json:"fingerprint"`
	Outcome     string `json:"outcome"`
	RunID       string `json:"run_id,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

func auxiliaryHash(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func splitCallFingerprint(sc item.SplitCall) string {
	if sc.CallID != 0 {
		return auxiliaryHash("split", fmt.Sprint(sc.CallID), sc.DonorSHA)
	}
	return auxiliaryHash("split", sc.RunID, sc.DonorSHA)
}

func rewriteCallFingerprint(rc item.RewriteCall) string {
	return auxiliaryHash("rewrite", rc.CallID, rc.Caller, rc.Evidence, strings.Join(rc.Flaws, "\x00"))
}

func filingReadFingerprint(row itemRow, words string) string {
	return auxiliaryHash("filing-read", row.Title, words)
}

func repeatedUnfixedFingerprint(ru verifyRepeatedUnfixed) string {
	type criterionFate struct {
		Criterion string `json:"criterion"`
		Finding   string `json:"finding,omitempty"`
	}
	fates := make([]criterionFate, 0, len(ru.NotFixedFates))
	for _, fate := range ru.NotFixedFates {
		fates = append(fates, criterionFate{Criterion: fate.CriterionID, Finding: fate.Finding})
	}
	raw, _ := json.Marshal(struct {
		Finding string          `json:"finding"`
		Fates   []criterionFate `json:"not_fixed_fates,omitempty"`
	}{strings.TrimSpace(ru.RepeatedFinding), fates})
	return auxiliaryHash("repeated-unfixed", string(raw))
}

func (l *Loop) recordAuxiliaryAttempt(ctx context.Context, itemID, family, fingerprint, outcome, runID, detail string, at time.Time) error {
	if fingerprint == "" {
		fingerprint = auxiliaryHash(family, itemID)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, auxiliaryAttemptKind, itemID, auxiliaryAttempt{
			Family: family, Fingerprint: fingerprint, Outcome: outcome, RunID: runID, Detail: detail,
		}, at)
	})
}

func auxiliaryCapHold(p *planner, itemID, family, fingerprint string, limits ...string) Decision {
	d := Decision{ItemID: itemID, Seat: "whale", From: "held", Action: ActionHold,
		Reason: "retry-circuit-breaker: " + family + " exceeded its conservative retry ceiling", AuxiliaryFingerprint: fingerprint}
	for _, limit := range limits {
		details := strings.SplitN(limit, "=", 2)
		if len(details) != 2 {
			continue
		}
		var ceiling int
		_, _ = fmt.Sscan(details[1], &ceiling)
		if p.AuxiliaryCapReached(itemID, family, fingerprint, details[0], ceiling) {
			identifyDecision(&d)
			return d
		}
	}
	return Decision{}
}
