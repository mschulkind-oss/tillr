package graphpolicy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// FactsJSON is the closed foreign-policy facts vocabulary. Omission means zero.
type FactsJSON struct {
	BackendReopens       map[string]string              `json:"backend_reopens,omitempty"`
	NextBackend          map[string]string              `json:"next_backend,omitempty"`
	SessionUnavailable   map[graphstore.NodeID]string   `json:"session_unavailable,omitempty"`
	RedChecks            map[string]string              `json:"red_checks,omitempty"`
	RevertedLandings     map[graphstore.NodeID]string   `json:"reverted_landings,omitempty"`
	ChangedDocumentPaths map[graphstore.NodeID][]string `json:"changed_document_paths,omitempty"`
	ItemsLanded          []string                       `json:"items_landed,omitempty"`
	QuestionsAnswered    []string                       `json:"questions_answered,omitempty"`
	QueueEdges           []string                       `json:"queue_edges,omitempty"`
	IntakeFinding        string                         `json:"intake_finding,omitempty"`
	OwnerRelease         string                         `json:"owner_release,omitempty"`
	NoDocumentDeclares   bool                           `json:"no_document_declares,omitempty"`
	JudgeRequested       bool                           `json:"judge_requested,omitempty"`
	TrunkMoved           bool                           `json:"trunk_moved,omitempty"`
}

func (f Facts) JSON() FactsJSON {
	return FactsJSON{BackendReopens: f.BackendReopens, NextBackend: f.NextBackend, SessionUnavailable: f.SessionUnavailable, RedChecks: f.RedChecks, RevertedLandings: f.RevertedLandings, ChangedDocumentPaths: f.ChangedDocumentPaths, ItemsLanded: f.ItemsLanded, QuestionsAnswered: f.QuestionsAnswered, QueueEdges: f.QueueEdges, IntakeFinding: f.IntakeFinding, OwnerRelease: f.OwnerRelease, NoDocumentDeclares: f.NoDocumentDeclares, JudgeRequested: f.JudgeRequested, TrunkMoved: f.TrunkMoved}
}

func (f FactsJSON) Facts() Facts {
	return Facts{BackendReopens: f.BackendReopens, NextBackend: f.NextBackend, SessionUnavailable: f.SessionUnavailable, RedChecks: f.RedChecks, RevertedLandings: f.RevertedLandings, ChangedDocumentPaths: f.ChangedDocumentPaths, ItemsLanded: f.ItemsLanded, QuestionsAnswered: f.QuestionsAnswered, QueueEdges: f.QueueEdges, IntakeFinding: f.IntakeFinding, OwnerRelease: f.OwnerRelease, NoDocumentDeclares: f.NoDocumentDeclares, JudgeRequested: f.JudgeRequested, TrunkMoved: f.TrunkMoved}
}

type ForeignRequest struct {
	Graph graphstore.Graph `json:"graph"`
	Facts FactsJSON        `json:"facts"`
}

type TransformationJSON struct {
	Rule        string              `json:"rule"`
	Facts       []string            `json:"facts"`
	Add         []graphstore.Node   `json:"add"`
	AddEdges    []graphstore.Edge   `json:"add_edges"`
	Remove      []graphstore.NodeID `json:"remove"`
	RemoveEdges []graphstore.Edge   `json:"remove_edges"`
}

func (t TransformationJSON) Request() graphstore.TransformRequest {
	return graphstore.TransformRequest{Rule: t.Rule, Facts: t.Facts, Add: t.Add, AddEdges: t.AddEdges, Remove: t.Remove, RemoveEdges: t.RemoveEdges}
}

type WaitJSON struct {
	Reason string            `json:"reason"`
	Mover  string            `json:"mover"`
	Node   graphstore.NodeID `json:"node"`
	Detail string            `json:"detail,omitempty"`
}

type ForeignResponse struct {
	Transformation TransformationJSON `json:"transformation"`
	Waits          []WaitJSON         `json:"waits"`
}

func (r ForeignResponse) PolicyWaits() []Wait {
	waits := make([]Wait, len(r.Waits))
	for i, w := range r.Waits {
		waits[i] = Wait{Reason: w.Reason, Mover: w.Mover, Node: w.Node, Detail: w.Detail}
	}
	return waits
}

func DecodeForeignRequest(data []byte) (ForeignRequest, error) {
	var r ForeignRequest
	err := decodeForeign(data, &r)
	return r, err
}

func DecodeForeignResponse(data []byte) (ForeignResponse, error) {
	var r ForeignResponse
	if err := decodeForeign(data, &r); err != nil {
		return r, err
	}
	t := r.Transformation
	if strings.TrimSpace(t.Rule) == "" && (len(t.Add)+len(t.AddEdges)+len(t.Remove)+len(t.RemoveEdges) != 0) {
		return r, fmt.Errorf("transformation.rule must name a rule for changes")
	}
	if err := CheckFactNames(t.Facts); err != nil {
		return r, err
	}
	for i, w := range r.Waits {
		switch w.Reason {
		case WaitBackend, WaitItem, WaitCheck, WaitOwner, WaitIntake, WaitTooling:
		default:
			return r, fmt.Errorf("waits[%d]: invalid reason %q", i, w.Reason)
		}
		if strings.TrimSpace(w.Mover) == "" {
			return r, fmt.Errorf("waits[%d]: mover must be nonblank", i)
		}
	}
	return r, nil
}

// decodeForeign checks the wire shape before decoding: encoding/json alone accepts
// duplicate keys, null scalars and missing required fields.
func decodeForeign(data []byte, dst any) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("expected UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	value, err := readForeignValue(d)
	if err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON value, no trailing data")
	}
	if err := checkForeignShape(value, reflect.TypeOf(dst).Elem(), "$"); err != nil {
		return err
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

func readForeignValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := map[string]any{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("expected object key")
			}
			if _, exists := object[name]; exists {
				return nil, fmt.Errorf("duplicate field %q", name)
			}
			value, err := readForeignValue(d)
			if err != nil {
				return nil, err
			}
			object[name] = value
		}
		_, err := d.Token()
		return object, err
	case json.Delim('['):
		array := []any{}
		for d.More() {
			value, err := readForeignValue(d)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		_, err := d.Token()
		return array, err
	default:
		return token, nil
	}
}

func checkForeignShape(value any, typ reflect.Type, path string) error {
	if value == nil {
		return fmt.Errorf("%s: null is not allowed", path)
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Struct:
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: expected object", path)
		}
		fields := map[string]bool{}
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			tag := strings.Split(field.Tag.Get("json"), ",")
			name := tag[0]
			fields[name] = true
			v, exists := object[name]
			if !exists {
				if len(tag) == 1 {
					return fmt.Errorf("%s.%s: required field missing", path, name)
				}
				continue
			}
			if err := checkForeignShape(v, field.Type, path+"."+name); err != nil {
				return err
			}
		}
		for name := range object {
			if !fields[name] {
				return fmt.Errorf("%s: unknown field %q", path, name)
			}
		}
	case reflect.Map:
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: expected object", path)
		}
		for name, v := range object {
			if err := checkForeignShape(v, typ.Elem(), path+"."+name); err != nil {
				return err
			}
		}
	case reflect.Slice:
		array, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s: expected array", path)
		}
		for i, v := range array {
			if err := checkForeignShape(v, typ.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil // The typed decoder checks scalar types and numeric ranges.
}
