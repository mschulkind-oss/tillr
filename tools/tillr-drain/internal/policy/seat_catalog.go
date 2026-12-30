package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	workflowir "github.com/mschulkind-oss/tillr/workflow"
)

// SeatCatalogRel is where a repository keeps its canonical seat catalog, relative to the
// repository root (D-DSP1).
const SeatCatalogRel = "config/tillr/seats.json"

// SeatCatalog is the repository's canonical read_only_seats and seat_purposes. When a
// repository carries one, every policy loaded against that root takes both from it and
// ignores any inline copy, so profiles cannot drift from the seats the repository defines.
type SeatCatalog struct {
	ReadOnlySeats []string                `json:"read_only_seats"`
	SeatPurposes  map[string]string       `json:"seat_purposes"`
	Contracts     map[string]SeatContract `json:"contracts,omitempty"`
}

// SeatCatalogPath is the catalog file for a repository root.
func SeatCatalogPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(SeatCatalogRel))
}

// LoadSeatCatalog reads <root>/config/tillr/seats.json. It answers nil, nil when root is
// empty or the file does not exist (the legacy inline fallback), and a usage refusal when
// the file exists and is unreadable, malformed, or declares no seat_purposes.
func LoadSeatCatalog(root string) (*SeatCatalog, error) {
	if root == "" {
		return nil, nil
	}
	path := SeatCatalogPath(root)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, drainmodel.Usagef("reading the seat catalog %s: %v", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c SeatCatalog
	if err := dec.Decode(&c); err != nil {
		return nil, drainmodel.Usagef("reading the seat catalog %s: %v", path, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, drainmodel.Usagef("reading the seat catalog %s: must be a single JSON object", path)
	}
	if len(c.SeatPurposes) == 0 {
		return nil, drainmodel.Usagef("the seat catalog %s declares no seat_purposes", path)
	}
	for seat, contract := range c.Contracts {
		if contract.Version < 1 || contract.MaxInputs < 1 || contract.MaxWritePaths < 0 || len(contract.Outputs) == 0 || len(contract.Proof) == 0 || (seat == "review" && contract.MaxWritePaths != 0) {
			return nil, drainmodel.Usagef("invalid seat contract for %s in %s", seat, path)
		}
	}
	return &c, nil
}

// applySeatCatalog replaces the policy's inline read_only_seats and seat_purposes with the
// catalog's and records that the policy is catalog-backed.
func (p *Policy) applySeatCatalog(c *SeatCatalog) {
	p.ReadOnlySeats = append([]string(nil), c.ReadOnlySeats...)
	p.SeatPurposes = make(map[string]string, len(c.SeatPurposes))
	for seat, purpose := range c.SeatPurposes {
		p.SeatPurposes[seat] = purpose
	}
	p.catalogBacked = true
	p.SeatContracts = c.Contracts
}

// UnusedSeats lists the seats a catalog-backed policy maps that the catalog does not
// declare. They are allowed, nothing dispatches to them, and profile show reports them.
// A policy with inline seat_purposes has no catalog to be extra to, so it reports none.
func (p *Policy) UnusedSeats() []string {
	if p == nil || !p.catalogBacked {
		return nil
	}
	var out []string
	for _, seat := range p.SeatNames() {
		if _, ok := p.SeatPurposes[seat]; !ok {
			out = append(out, seat)
		}
	}
	sort.Strings(out)
	return out
}

func (p *Policy) seatUnused(seat string) bool {
	if p == nil || !p.catalogBacked {
		return false
	}
	_, ok := p.SeatPurposes[seat]
	return !ok
}

// SeatContract bounds declared work independently of runner routing.
type SeatContract struct {
	Version       int      `json:"version"`
	MaxInputs     int      `json:"max_inputs"`
	MaxWritePaths int      `json:"max_write_paths"`
	WritePrefixes []string `json:"write_prefixes,omitempty"`
	Tools         []string `json:"tools"`
	Outputs       []string `json:"outputs"`
	Proof         []string `json:"proof"`
}

// CheckSeatFit uses the actual node inputs and fence, not a second declaration
// that could describe narrower authority than the run receives.
func (p *Policy) CheckSeatFit(seat, access string, inputs int, paths []string, fit *workflowir.SeatFit) error {
	if access == "write" && (seat == "review" || p != nil && slices.Contains(p.ReadOnlySeats, seat)) {
		return fmt.Errorf("%s is read-only", seat)
	}
	if fit == nil && seat != "spike" {
		return nil
	}
	if p == nil || fit == nil {
		return fmt.Errorf("%s requires a versioned seat contract", seat)
	}
	c, ok := p.SeatContracts[seat]
	if !ok || fit.Version != c.Version {
		return fmt.Errorf("%s contract version %d is unavailable", seat, fit.Version)
	}
	if access != "write" && access != "read_only" {
		return fmt.Errorf("%s: invalid contract access %q", seat, access)
	}
	if inputs > c.MaxInputs {
		return fmt.Errorf("%s: %d inputs exceed the contract limit %d", seat, inputs, c.MaxInputs)
	}
	if access == "write" && (len(paths) == 0 || len(paths) > c.MaxWritePaths || !slices.Contains(fit.Tools, "edit")) || access != "write" && len(paths) != 0 {
		return fmt.Errorf("%s: write scope does not fit the contract", seat)
	}
	for _, name := range paths {
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) || path.Clean(name) != strings.TrimSuffix(name, "/") || strings.ContainsAny(name, "*?[]\\\r\n\x00") || strings.TrimSpace(name) != name {
			return fmt.Errorf("%s: invalid contract write path %q", seat, name)
		}
		within := false
		for _, prefix := range c.WritePrefixes {
			if strings.HasPrefix(name, prefix) {
				within = true
				break
			}
		}
		if (len(c.WritePrefixes) != 0 && !within) || (strings.HasSuffix(name, "/") && !within) {
			return fmt.Errorf("%s: write path %q is too broad or outside its contract", seat, name)
		}
	}
	for _, tool := range fit.Tools {
		if !slices.Contains(c.Tools, tool) || access == "read_only" && tool == "edit" || seat == "spike" && access == "read_only" && tool != "read" {
			return fmt.Errorf("%s: tool %q is outside its contract", seat, tool)
		}
	}
	if !slices.Contains(c.Outputs, fit.Output) || !slices.Equal(c.Proof, fit.Proof) {
		return fmt.Errorf("%s: output or proof does not fit its contract", seat)
	}
	return nil
}
