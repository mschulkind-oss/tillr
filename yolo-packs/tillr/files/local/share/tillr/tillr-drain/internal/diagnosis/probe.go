package diagnosis

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

const diagnosisTicketUpdatedKind = "drain.diagnosis-ticket-updated"

// ProbeSpec describes the lane configuration and environment to check before
// admitting a lane under an unseen inputs_hash or when T3 trips.
type ProbeSpec struct {
	InputsHash   string
	Model        string
	Provider     string
	EnvKeys      []string
	Tools        []string
	BaseTip      string
	GateIdentity string
	Root         string

	// Optional overrides for testing and custom environments.
	ResolveModel func(provider, model string) error
	HasEnv       func(key string) bool
	LookPath     func(tool string) (string, error)
}

// ProbeResult is the outcome of running Tier 1 agentless pre-admission probes.
type ProbeResult struct {
	Passed            bool     `json:"passed"`
	InputsHash        string   `json:"inputs_hash,omitempty"`
	Fingerprint       string   `json:"fingerprint,omitempty"`
	Cause             string   `json:"cause,omitempty"`
	QuotedEvidence    string   `json:"quoted_evidence,omitempty"`
	ImplicatedInputs  []string `json:"implicated_inputs,omitempty"`
	ClearingCondition string   `json:"clearing_condition,omitempty"`
	Remedy            string   `json:"remedy,omitempty"`
}

// RequiredCredentialKeys returns the environment variable key names required
// for the given provider/model, combining explicit keys with known provider
// defaults. Only key names are returned; values are never read or stored.
func RequiredCredentialKeys(provider, model string, explicit []string) []string {
	keys := append([]string(nil), explicit...)
	m := strings.ToLower(strings.TrimSpace(model))
	p := strings.ToLower(strings.TrimSpace(provider))
	switch {
	case strings.HasPrefix(m, "anthropic/") || p == "anthropic":
		keys = append(keys, "ANTHROPIC_API_KEY")
	case strings.HasPrefix(m, "openai/") || p == "openai":
		keys = append(keys, "OPENAI_API_KEY")
	case strings.HasPrefix(m, "google/") || strings.HasPrefix(m, "gemini/") || p == "google" || p == "gemini":
		keys = append(keys, "GEMINI_API_KEY")
	}
	return NormalizedEnvKeys(keys)
}

func defaultLookPath(root, tool string) (string, error) {
	if tool == "" {
		return "", fmt.Errorf("empty tool name")
	}
	return setupcheck.CheckAdapter(root, tool)
}

func failProbe(ih, cause, evidence string, implicated []string, clearing, remedy string) ProbeResult {
	fp := Fingerprint("pre-admission-probe", []string{cause, evidence})
	return ProbeResult{
		Passed:            false,
		InputsHash:        ih,
		Fingerprint:       fp,
		Cause:             cause,
		QuotedEvidence:    evidence,
		ImplicatedInputs:  implicated,
		ClearingCondition: clearing,
		Remedy:            remedy,
	}
}

// RunProbe runs the agentless Tier 1 pre-admission checks:
//  1. The lane model string resolves.
//  2. The required provider credential is present in the child's environment
//     (checking key names only, never logging or storing values).
//  3. The tools a lane calls exist.
func RunProbe(spec ProbeSpec) ProbeResult {
	// 1. Model string resolution.
	model := strings.TrimSpace(spec.Model)
	if model == "" {
		return failProbe(
			spec.InputsHash,
			"lane model string is empty and cannot resolve",
			fmt.Sprintf("model=%q provider=%q", spec.Model, spec.Provider),
			[]string{"model", "backend_policy"},
			"field:backend_policy@unset",
			"set a valid, resolvable model string for the seat's backend in the backend policy",
		)
	}
	if strings.HasPrefix(model, "example-") || strings.HasPrefix(model, "example-vendor/") || strings.ContainsAny(model, " \t\r\n") {
		return failProbe(
			spec.InputsHash,
			fmt.Sprintf("lane model string %q does not resolve", model),
			fmt.Sprintf("model=%q provider=%q", model, spec.Provider),
			[]string{"model", "backend_policy"},
			fmt.Sprintf("field:model@%s", model),
			"replace the placeholder or invalid model string in the backend policy with a resolvable model",
		)
	}
	if spec.ResolveModel != nil {
		if err := spec.ResolveModel(spec.Provider, model); err != nil {
			return failProbe(
				spec.InputsHash,
				fmt.Sprintf("lane model string %q failed to resolve", model),
				err.Error(),
				[]string{"model", "provider"},
				fmt.Sprintf("field:model@%s", model),
				"configure a valid model string for the provider in the backend policy",
			)
		}
	}

	// 2. Required provider credential presence (key names only; never log or store values).
	hasEnv := spec.HasEnv
	if hasEnv == nil {
		hasEnv = func(k string) bool {
			v, ok := os.LookupEnv(k)
			return ok && v != ""
		}
	}
	for _, key := range RequiredCredentialKeys(spec.Provider, model, spec.EnvKeys) {
		if !hasEnv(key) {
			return failProbe(
				spec.InputsHash,
				fmt.Sprintf("required provider credential %s is missing from child environment", key),
				fmt.Sprintf("env key %s is unset or empty for provider %q", key, spec.Provider),
				[]string{"env_keys", "provider"},
				fmt.Sprintf("field:env_key_%s@missing", key),
				fmt.Sprintf("export %s in the drain/child environment or update the provider configuration", key),
			)
		}
	}

	// 3. Tools a lane calls exist.
	lookPath := spec.LookPath
	if lookPath == nil {
		lookPath = func(tool string) (string, error) {
			return defaultLookPath(spec.Root, tool)
		}
	}
	for _, tool := range spec.Tools {
		tool = strings.TrimSpace(tool)
		if tool == "" {
			continue
		}
		if _, err := lookPath(tool); err != nil {
			return failProbe(
				spec.InputsHash,
				fmt.Sprintf("required lane tool %q does not exist", tool),
				err.Error(),
				[]string{"provider", "tools"},
				fmt.Sprintf("field:tool_%s@missing", tool),
				fmt.Sprintf("install %q on PATH or fix the adapter/tool path in the backend policy", tool),
			)
		}
	}

	return ProbeResult{
		Passed:     true,
		InputsHash: spec.InputsHash,
	}
}

const probeCacheMaxEntries = 4096

// ProbeCache caches Tier 1 probe results per inputs_hash and tracks T3 re-probes
// so probes run once per unseen inputs_hash and once whenever T3 trips.
type ProbeCache struct {
	mu       sync.Mutex
	byHash   map[string]ProbeResult
	t3Probed map[string]bool
}

// NewProbeCache returns an empty ProbeCache.
func NewProbeCache() *ProbeCache {
	return &ProbeCache{
		byHash:   make(map[string]ProbeResult),
		t3Probed: make(map[string]bool),
	}
}

var sessionProbeCaches sync.Map

// CacheFor returns the process-wide ProbeCache for the given session/store key,
// creating it if absent.
func CacheFor(key string) *ProbeCache {
	if key == "" {
		return NewProbeCache()
	}
	if v, ok := sessionProbeCaches.Load(key); ok {
		return v.(*ProbeCache)
	}
	c := NewProbeCache()
	actual, _ := sessionProbeCaches.LoadOrStore(key, c)
	return actual.(*ProbeCache)
}

// CheckUnseen runs fn once per unseen inputs_hash and caches the result.
func (c *ProbeCache) CheckUnseen(spec ProbeSpec, fn func(ProbeSpec) ProbeResult) ProbeResult {
	if fn == nil {
		fn = RunProbe
	}
	if c == nil || spec.InputsHash == "" {
		return fn(spec)
	}
	c.mu.Lock()
	if res, ok := c.byHash[spec.InputsHash]; ok {
		c.mu.Unlock()
		return res
	}
	c.mu.Unlock()

	res := fn(spec)
	c.mu.Lock()
	if existing, ok := c.byHash[spec.InputsHash]; ok {
		c.mu.Unlock()
		return existing
	}
	if len(c.byHash) >= probeCacheMaxEntries {
		clear(c.byHash)
	}
	c.byHash[spec.InputsHash] = res
	c.mu.Unlock()
	return res
}

// CheckOnT3 re-probes spec once for the (t3Fingerprint, inputs_hash) trip,
// returning (result, true) if a probe ran and (ProbeResult{}, false) if already probed.
func (c *ProbeCache) CheckOnT3(t3Fingerprint string, spec ProbeSpec, fn func(ProbeSpec) ProbeResult) (ProbeResult, bool) {
	if fn == nil {
		fn = RunProbe
	}
	tripKey := t3Fingerprint + "\x00" + spec.InputsHash
	if c != nil && spec.InputsHash != "" {
		c.mu.Lock()
		if c.t3Probed[tripKey] {
			c.mu.Unlock()
			return ProbeResult{}, false
		}
		c.mu.Unlock()
	}

	res := fn(spec)
	if c != nil && spec.InputsHash != "" {
		c.mu.Lock()
		if c.t3Probed[tripKey] {
			c.mu.Unlock()
			return ProbeResult{}, false
		}
		if len(c.t3Probed) >= probeCacheMaxEntries {
			clear(c.t3Probed)
		}
		if len(c.byHash) >= probeCacheMaxEntries {
			clear(c.byHash)
		}
		c.t3Probed[tripKey] = true
		c.byHash[spec.InputsHash] = res
		c.mu.Unlock()
	}
	return res, true
}

// RecordProbeFailureTx writes a complete diagnosis ticket directly for a failed
// Tier 1 probe with zero agent run dispatched.
func RecordProbeFailureTx(tx *store.Tx, itemID, drainSessionID string, res ProbeResult, now time.Time) (string, error) {
	if res.Passed || res.Fingerprint == "" {
		return "", nil
	}
	implicatedJSON, err := json.Marshal(res.ImplicatedInputs)
	if err != nil {
		return "", err
	}
	cond := ""
	if ParseCondition(res.ClearingCondition).Kind != ConditionUnstated {
		cond = strings.TrimSpace(res.ClearingCondition)
	}
	var existingStatus string
	err = tx.QueryRow(`SELECT status FROM diagnosis_tickets WHERE fingerprint = ?`, res.Fingerprint).Scan(&existingStatus)
	isNew := err != nil

	ts := now.Unix()
	if _, err := tx.Exec(
		`INSERT INTO diagnosis_tickets(fingerprint, status, cause, quoted_evidence, implicated_inputs, clearing_condition, remedy, inputs_hash, opened_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(fingerprint) DO UPDATE SET status = excluded.status, cause = excluded.cause, quoted_evidence = excluded.quoted_evidence, implicated_inputs = excluded.implicated_inputs, clearing_condition = excluded.clearing_condition, remedy = excluded.remedy, inputs_hash = excluded.inputs_hash, updated_at = excluded.updated_at, closed_at = NULL`,
		res.Fingerprint, TicketStatusOpen, res.Cause, res.QuotedEvidence, string(implicatedJSON), cond, res.Remedy, res.InputsHash, ts, ts,
	); err != nil {
		return "", err
	}

	kind := diagnosisTicketOpenedKind
	if !isNew && existingStatus == TicketStatusOpen {
		kind = diagnosisTicketUpdatedKind
	}
	objType := "item"
	objID := itemID
	if objID == "" {
		objType = "drain"
		objID = drainSessionID
	}
	if objID == "" {
		objID = res.Fingerprint
	}
	return res.Fingerprint, appendEvent(tx, kind, objType, objID, map[string]any{
		"fingerprint":        res.Fingerprint,
		"item_id":            itemID,
		"inputs_hash":        res.InputsHash,
		"cause":              res.Cause,
		"clearing_condition": cond,
	}, now)
}
