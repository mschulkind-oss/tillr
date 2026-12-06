package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// SeatCatalogRel is where a repository keeps its canonical seat catalog, relative to the
// repository root (D-DSP1).
const SeatCatalogRel = "config/tillr/seats.json"

// SeatCatalog is the repository's canonical read_only_seats and seat_purposes. When a
// repository carries one, every policy loaded against that root takes both from it and
// ignores any inline copy, so profiles cannot drift from the seats the repository defines.
type SeatCatalog struct {
	ReadOnlySeats []string          `json:"read_only_seats"`
	SeatPurposes  map[string]string `json:"seat_purposes"`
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
