package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/record"
)

const whaleContractVersion = 1

type contractAuthority struct {
	Tiers         map[string]string `json:"tiers"`
	OwnerAskRules []string          `json:"owner_ask_rules"`
}

type contractTriageStep struct {
	Step    int    `json:"step"`
	Target  string `json:"target"`
	Summary string `json:"summary"`
}

type contractPriorityRules struct {
	Precedence      []string `json:"precedence"`
	CapacityScaling []string `json:"capacity_scaling"`
}

type contractDirectVsFile struct {
	ActDirectly []string `json:"act_directly"`
	FileItem    []string `json:"file_item"`
}

type contractOwnerEscalation struct {
	Triggers     []string `json:"triggers"`
	Prohibitions []string `json:"prohibitions"`
}

type contractInvariant struct {
	ID   string `json:"id"`
	Rule string `json:"rule"`
}

type operatorContractBody struct {
	ContractVersion    int                     `json:"contract_version"`
	Authority          contractAuthority       `json:"authority"`
	TriageOrder        []contractTriageStep    `json:"triage_order"`
	PriorityRules      contractPriorityRules   `json:"priority_rules"`
	DirectVsFile       contractDirectVsFile    `json:"direct_vs_file"`
	OwnerEscalation    contractOwnerEscalation `json:"owner_escalation"`
	StandingInvariants []contractInvariant     `json:"standing_invariants"`
}

type operatorContract struct {
	ContractVersion    int                     `json:"contract_version"`
	TillrBuildSHA      string                  `json:"tillr_build_sha"`
	ContentHash        string                  `json:"content_hash"`
	Authority          contractAuthority       `json:"authority"`
	TriageOrder        []contractTriageStep    `json:"triage_order"`
	PriorityRules      contractPriorityRules   `json:"priority_rules"`
	DirectVsFile       contractDirectVsFile    `json:"direct_vs_file"`
	OwnerEscalation    contractOwnerEscalation `json:"owner_escalation"`
	StandingInvariants []contractInvariant     `json:"standing_invariants"`
}

func runOperator(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "tillr operator: a face is required; name one of: brief, contract")
		return record.ExitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, "Usage: tillr operator <face> [flags]\n\nFaces:\n  brief      emit the unified read-only whale briefing snapshot\n  contract   emit the versioned, repo-agnostic whale operating contract")
		return record.ExitOK
	case "brief":
		return runOperatorBrief(args[1:], stdout, stderr)
	case "contract":
		return runOperatorContract(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tillr operator: %q is not a face; name one of: brief, contract\n", args[0])
		return record.ExitUsage
	}
}

func runOperatorContract(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr operator contract", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "emit machine-readable JSON")

	if parseErr := fs.Parse(args); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr operator contract [--json]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr operator contract: %v\n", parseErr)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr operator contract: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}

	contract, err := buildOperatorContract()
	if err != nil {
		fmt.Fprintf(stderr, "tillr operator contract: %v\n", err)
		return record.ExitInternal
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(contract); err != nil {
			fmt.Fprintf(stderr, "tillr operator contract: encode json: %v\n", err)
			return record.ExitInternal
		}
		return record.ExitOK
	}

	renderOperatorContractText(stdout, contract)
	return record.ExitOK
}

func buildOperatorContract() (operatorContract, error) {
	body := operatorContractBody{
		ContractVersion: whaleContractVersion,
		Authority: contractAuthority{
			Tiers: map[string]string{
				"mechanical":      "The drain acts on recorded facts; the whale does not intervene.",
				"whale_delegated": "Reversible, bounded operational actions recorded via tillr CLI with reason and evidence.",
				"owner_only":      "Irreversible loss, external spend or access, external publication, policy/risk/priority overrides, and seat or model changes.",
			},
			OwnerAskRules: []string{
				"Never emit approval-monkey prompts asking the owner to run a command on the whale's behalf.",
				"Every owner ask must present primary evidence and concrete, real options.",
			},
		},
		TriageOrder: []contractTriageStep{
			{Step: 1, Target: "escalate_meta_alarms", Summary: "Handle escalate meta-alarms (loop, store, backend, worktree, trunk proof)."},
			{Step: 2, Target: "trunk_and_fixers", Summary: "Check trunk health and active express fixers (fixer-main-*)."},
			{Step: 3, Target: "owner_waits", Summary: "Surface structured owner_waits with primary evidence and options; never guess."},
			{Step: 4, Target: "whale_actions", Summary: "Execute whale_actions (invariant remedies, re-woken auto-item alerts, patch moves)."},
			{Step: 5, Target: "queue_bottlenecks", Summary: "Inspect queue bottlenecks and repeated refusals (split diverged items, file defects)."},
			{Step: 6, Target: "capacity_scaling", Summary: "Manage lane feeding and capacity scaling."},
		},
		PriorityRules: contractPriorityRules{
			Precedence: []string{
				"Trunk repair (fixer-main-*, rank 000, express capacity) outranks all other work.",
				"Loop, store, or tooling defects blocking the drain outrank ordinary queue items.",
				"Ordinary queue items execute in owner-assigned rank order.",
				"Asynchronous drift maintenance (slow-check-*, ordinary rank) yields to ordinary work.",
			},
			CapacityScaling: []string{
				"Scale lane count only by wasted work (refusals, conflicts, red trunk), never by idle time.",
				"Never drop lane count below an owner-set limit.",
			},
		},
		DirectVsFile: contractDirectVsFile{
			ActDirectly: []string{
				"Start, stop, restart, or scale the drain loop.",
				"Execute documented invariant remedy commands for stuck runtime states.",
				"Clear faults once the clearing fact is recorded.",
				"Retry authorized holds and acknowledge patch moves.",
			},
			FileItem: []string{
				"File a queue item for every code, test, watch-rule, or design defect.",
				"Verify the defect against the current trunk tip before filing.",
				"Scope each item to the smallest landable change; never patch directly on trunk.",
			},
		},
		OwnerEscalation: contractOwnerEscalation{
			Triggers: []string{
				"Escalate to the owner only for owner-only authority classes (irreversible loss, external access or spend, external publication, policy/priority overrides, seat/model changes).",
				"Escalate when an out-of-band meta-alarm reaches Rung 3 (direct owner-only obstacle, or zero progress past wall-clock bounds with no whale attached).",
			},
			Prohibitions: []string{
				"Never report work as waiting on the owner when the whale can act in the same turn.",
				"Never emit approval-monkey prompts; always present primary evidence and real options.",
			},
		},
		StandingInvariants: []contractInvariant{
			{ID: "cli-only-store", Rule: "Access the tillr store exclusively through tillr CLI commands; never open .tillr/state.db directly."},
			{ID: "no-silent-fallbacks", Rule: "Never add silent fallbacks or guess missing configuration; surface errors explicitly."},
			{ID: "diagnose-not-wait", Rule: "Diagnose failures from recorded facts; never paper over them with retry, cooldown, or timeout band-aids."},
			{ID: "no-expected-dismissal", Rule: "Never dismiss a watch alert as expected; investigate, fix, or refine the watch rule."},
			{ID: "no-pattern-kills", Rule: "Never kill processes by name or pattern and never signal tillr-run."},
			{ID: "no-directive-edits", Rule: "Never add or edit item-declaration directives outside saved idea intake and document triage."},
			{ID: "no-scratch-citations", Rule: "Never cite ephemeral or durable scratch paths in tracked documentation."},
		},
	}

	canonical, err := json.Marshal(body)
	if err != nil {
		return operatorContract{}, fmt.Errorf("marshal contract body: %w", err)
	}
	sum := sha256.Sum256(canonical)
	contentHash := "sha256:" + hex.EncodeToString(sum[:])

	stamp := buildstamp.Read()
	buildSHA := stamp.Revision
	if buildSHA == "" {
		buildSHA = stamp.GreenCommit
	}
	if buildSHA == "" {
		buildSHA = "unknown"
	}

	return operatorContract{
		ContractVersion:    body.ContractVersion,
		TillrBuildSHA:      buildSHA,
		ContentHash:        contentHash,
		Authority:          body.Authority,
		TriageOrder:        body.TriageOrder,
		PriorityRules:      body.PriorityRules,
		DirectVsFile:       body.DirectVsFile,
		OwnerEscalation:    body.OwnerEscalation,
		StandingInvariants: body.StandingInvariants,
	}, nil
}

func renderOperatorContractText(w io.Writer, c operatorContract) {
	fmt.Fprintf(w, "Whale Operating Contract (contract_version=%d, tillr_build_sha=%s, content_hash=%s)\n\n",
		c.ContractVersion, c.TillrBuildSHA, c.ContentHash)

	fmt.Fprintln(w, "## authority")
	for _, tier := range []string{"mechanical", "whale_delegated", "owner_only"} {
		fmt.Fprintf(w, "  - %s: %s\n", tier, c.Authority.Tiers[tier])
	}
	for _, rule := range c.Authority.OwnerAskRules {
		fmt.Fprintf(w, "  - ask_rule: %s\n", rule)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "## triage_order")
	for _, step := range c.TriageOrder {
		fmt.Fprintf(w, "  %d. [%s] %s\n", step.Step, step.Target, step.Summary)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "## priority_rules")
	for _, rule := range c.PriorityRules.Precedence {
		fmt.Fprintf(w, "  - precedence: %s\n", rule)
	}
	for _, rule := range c.PriorityRules.CapacityScaling {
		fmt.Fprintf(w, "  - capacity: %s\n", rule)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "## direct_vs_file")
	for _, rule := range c.DirectVsFile.ActDirectly {
		fmt.Fprintf(w, "  - act_directly: %s\n", rule)
	}
	for _, rule := range c.DirectVsFile.FileItem {
		fmt.Fprintf(w, "  - file_item: %s\n", rule)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "## owner_escalation")
	for _, trig := range c.OwnerEscalation.Triggers {
		fmt.Fprintf(w, "  - trigger: %s\n", trig)
	}
	for _, proh := range c.OwnerEscalation.Prohibitions {
		fmt.Fprintf(w, "  - prohibition: %s\n", proh)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "## standing_invariants")
	for _, inv := range c.StandingInvariants {
		fmt.Fprintf(w, "  - %s: %s\n", inv.ID, inv.Rule)
	}
}
