// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 3.1 and Section 4
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/tillr/record"
)

// questionWaitRequest is the body of POST /api/v1/items/{id}/question-wait: one override of
// the questions an item waits on. Op `add` and `drop` need Ref (`<doc>#<id>`); `none` makes
// the item wait on no question. Quote names the prose question of an unmarked `add`.
type questionWaitRequest struct {
	Op     string `json:"op"`
	Ref    string `json:"ref"`
	Reason string `json:"reason"`
	Quote  string `json:"quote"`
}

func parseQuestionWaitRequest(raw []byte) (questionWaitRequest, error) {
	var body questionWaitRequest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil {
		return body, fmt.Errorf("expected one question-wait object: %v", err)
	}
	if d.More() {
		return body, fmt.Errorf("trailing JSON")
	}
	body.Reason = strings.TrimSpace(body.Reason)
	switch body.Op {
	case "add", "drop":
		if !strings.Contains(body.Ref, "#") {
			return body, fmt.Errorf("op %q needs ref as <doc>#<question-id>", body.Op)
		}
	case "none":
		if body.Ref != "" {
			return body, fmt.Errorf("op none takes no ref")
		}
	default:
		return body, fmt.Errorf("op must be add, drop or none")
	}
	if body.Reason == "" {
		return body, fmt.Errorf("reason is required")
	}
	if body.Quote != "" && body.Op != "add" {
		return body, fmt.Errorf("quote belongs to op add")
	}
	return body, nil
}

// questionWaitHandler runs `tillr-item wait-question` for one item. It is a POST, so the
// route table's read-only gate refuses it unless the server runs with --write; the server's
// own store handle never writes.
func (s *server) questionWaitHandler(w http.ResponseWriter, req *http.Request) {
	raw, ok := s.readWriteRequest(w, req)
	if !ok {
		return
	}
	body, err := parseQuestionWaitRequest(raw)
	if err != nil {
		s.writeFailure(w, codeBadRequest, err.Error())
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if req.Context().Err() != nil {
		return
	}
	program, err := resolveItemWriter(s.itemFlag)
	if err != nil {
		s.writeFailure(w, codeWriterUnavailable, "Cannot start tillr-item: "+err.Error()+"; build it beside the server or pass --tillr-item.")
		return
	}
	id := req.PathValue("id")
	args := []string{"wait-question", "--store", s.storePath, "--root", s.root, "--item", id, "--reason", body.Reason, "--by", "owner"}
	switch body.Op {
	case "add":
		args = append(args, "--add", body.Ref)
		if body.Quote != "" {
			args = append(args, "--quote", body.Quote)
		}
	case "drop":
		args = append(args, "--drop", body.Ref)
	default:
		args = append(args, "--none")
	}
	cmd := exec.CommandContext(req.Context(), program, args...)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, runErr := cmd.Output()
	env, decodeErr := record.Decode(out)
	if decodeErr == nil && env.Kind == "item.rejection" {
		var refusal struct {
			Rule   string `json:"rule"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(env.Payload, &refusal) == nil {
			switch refusal.Rule {
			case "item-missing":
				s.writeFailure(w, codeUnknownItem, refusal.Reason)
			case codeStoreBusy:
				s.writeFailure(w, codeStoreBusy, refusal.Reason)
			default:
				s.writeFailure(w, codeBadRequest, refusal.Reason)
			}
			return
		}
	}
	if runErr != nil && decodeErr != nil && strings.Contains(diagnostic.String(), "wait-question") {
		// A usage refusal (a ref that names no question shape) is the caller's, not the writer's.
		s.writeFailure(w, codeBadRequest, strings.TrimSpace(diagnostic.String()))
		return
	}
	if runErr != nil || decodeErr != nil || env.Kind != "item.question-wait" {
		s.writeFailure(w, codeWriterUnavailable, fmt.Sprintf("tillr-item could not record the wait: %v; %s", runErr, diagnostic.String()))
		return
	}
	var result struct {
		ItemID string `json:"item_id"`
		Op     string `json:"op"`
		Ref    string `json:"ref"`
		Reason string `json:"reason"`
		Actor  string `json:"actor"`
	}
	if err := json.Unmarshal(env.Payload, &result); err != nil || result.ItemID != id {
		s.writeFailure(w, codeWriterUnavailable, "tillr-item returned an invalid question-wait result.")
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Snapshot: s.writeSnapshot(), Data: result})
}
