// Package reviewrules loads compliance rulebooks (built into tillr or owned by the
// repository tillr runs in) and routes a gated candidate to the readers it needs. It is
// the deterministic half of the review rules design: no model runs here.
package reviewrules

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/pelletier/go-toml/v2"
)

// The two commit points a rulebook can apply at.
const (
	StageEarlyCut   = "early_cut"
	StageFinalMerge = "final_merge"
)

// DefaultRepairActor repairs an objection when a rulebook names none.
const DefaultRepairActor = "worker"

// Origins of a loaded rulebook.
const (
	OriginBuiltin    = "builtin"
	OriginRepository = "repository"
)

// Rule is one quotable rule of a rulebook.
type Rule struct {
	ID   string `toml:"id"`
	Text string `toml:"text"`
}

// Rulebook is one compliance policy. Include and Exclude are repository-relative path
// globs (see settings.MatchPath). Stages lists the commit points it applies at and is
// both when empty. Sources name the documents that carry the rule text: for a
// repository rulebook they are repository paths that must exist; for a built-in one
// they are names such as skills. DocStages and ExcludeDocStages optionally gate a
// Markdown file on its frontmatter stage value.
type Rulebook struct {
	ID               string   `toml:"id"`
	Summary          string   `toml:"summary"`
	Include          []string `toml:"include"`
	Exclude          []string `toml:"exclude"`
	Stages           []string `toml:"stages"`
	Sources          []string `toml:"sources"`
	RepairActor      string   `toml:"repair_actor"`
	DocStages        []string `toml:"doc_stages"`
	ExcludeDocStages []string `toml:"exclude_doc_stages"`
	// StageExempt lists globs of included paths that match whatever their frontmatter
	// stage is: the doc_stages and exclude_doc_stages gates do not apply to them.
	StageExempt []string `toml:"doc_stage_exempt"`
	Rules       []Rule   `toml:"rules"`

	// Origin and File are set by the loader, never read from TOML.
	Origin string `toml:"-"`
	File   string `toml:"-"`
}

//go:embed all:rules
var builtinFS embed.FS

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// LoadLayered returns the built-in rulebooks layered with the repository's own
// <root>/<complianceDir>/*.toml files, sorted by id. A repository rulebook with a
// built-in's id replaces it; any other id adds a policy. A missing complianceDir is
// not an error; malformed TOML, an invalid rulebook, a duplicate id inside the
// repository layer and a repository `sources` path that does not exist are.
func LoadLayered(root, complianceDir string) ([]Rulebook, error) {
	sub, err := fs.Sub(builtinFS, "rules")
	if err != nil {
		return nil, err
	}
	return loadLayered(sub, root, complianceDir)
}

func loadLayered(builtin fs.FS, root, complianceDir string) ([]Rulebook, error) {
	if complianceDir == "" {
		complianceDir = settings.DefaultComplianceDir
	}
	byID := map[string]Rulebook{}
	builtinFiles, err := tomlFiles(builtin, ".")
	if err != nil {
		return nil, fmt.Errorf("built-in rulebooks: %w", err)
	}
	for _, name := range builtinFiles {
		raw, err := fs.ReadFile(builtin, name)
		if err != nil {
			return nil, fmt.Errorf("built-in rulebook %s: %w", name, err)
		}
		rb, err := parse(raw, "builtin:"+name, OriginBuiltin)
		if err != nil {
			return nil, err
		}
		if prior, dup := byID[rb.ID]; dup {
			return nil, fmt.Errorf("built-in rulebook %s: id %q already defined in %s", name, rb.ID, prior.File)
		}
		byID[rb.ID] = rb
	}
	dir := filepath.Join(root, filepath.FromSlash(complianceDir))
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		return nil, fmt.Errorf("%s: expected a directory of rulebooks", dir)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("%s: %w", dir, err)
	} else if err == nil {
		files, err := tomlFiles(os.DirFS(dir), ".")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		seen := map[string]string{}
		for _, name := range files {
			file := filepath.Join(dir, name)
			raw, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", file, err)
			}
			rb, err := parse(raw, file, OriginRepository)
			if err != nil {
				return nil, err
			}
			if prior, dup := seen[rb.ID]; dup {
				return nil, fmt.Errorf("%s: id %q already defined in %s", file, rb.ID, prior)
			}
			seen[rb.ID] = file
			for _, src := range rb.Sources {
				if err := checkSource(root, src); err != nil {
					return nil, fmt.Errorf("%s: sources: %w", file, err)
				}
			}
			byID[rb.ID] = rb
		}
	}
	out := make([]Rulebook, 0, len(byID))
	for _, rb := range byID {
		out = append(out, rb)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func tomlFiles(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".toml") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func checkSource(root, src string) error {
	if !filepath.IsLocal(src) || strings.HasPrefix(src, ".git/") || src == ".git" {
		return fmt.Errorf("%q: expected a repository-relative path outside .git", src)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(src))); err != nil {
		return fmt.Errorf("%q: source path does not exist in the repository", src)
	}
	return nil
}

func parse(raw []byte, file, origin string) (Rulebook, error) {
	var rb Rulebook
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rb); err != nil {
		return Rulebook{}, fmt.Errorf("%s: expected a valid rulebook: %w", file, err)
	}
	rb.Origin, rb.File = origin, file
	if rb.RepairActor == "" {
		rb.RepairActor = DefaultRepairActor
	}
	if err := rb.validate(); err != nil {
		return Rulebook{}, fmt.Errorf("%s: %w", file, err)
	}
	return rb, nil
}

func (rb Rulebook) validate() error {
	if !idPattern.MatchString(rb.ID) {
		return fmt.Errorf("id %q: expected lowercase letters, digits and hyphens starting with a letter", rb.ID)
	}
	if strings.TrimSpace(rb.Summary) == "" {
		return fmt.Errorf("rulebook %s: summary: expected a nonempty string", rb.ID)
	}
	if !idPattern.MatchString(rb.RepairActor) {
		return fmt.Errorf("rulebook %s: repair_actor %q: expected a lowercase actor name", rb.ID, rb.RepairActor)
	}
	if len(rb.Include) == 0 {
		return fmt.Errorf("rulebook %s: include: expected at least one path glob", rb.ID)
	}
	for _, list := range [][]string{rb.Include, rb.Exclude, rb.StageExempt} {
		for _, g := range list {
			if !settings.ValidPathGlob(g) {
				return fmt.Errorf("rulebook %s: %q: expected a clean repository-relative path glob", rb.ID, g)
			}
		}
	}
	for _, st := range rb.Stages {
		if st != StageEarlyCut && st != StageFinalMerge {
			return fmt.Errorf("rulebook %s: stages: %q is neither %s nor %s", rb.ID, st, StageEarlyCut, StageFinalMerge)
		}
	}
	if len(rb.Rules) == 0 && len(rb.Sources) == 0 {
		return fmt.Errorf("rulebook %s: expected at least one rule or source", rb.ID)
	}
	for i, r := range rb.Rules {
		if strings.TrimSpace(r.Text) == "" {
			return fmt.Errorf("rulebook %s: rules[%d].text: expected a nonempty string", rb.ID, i)
		}
	}
	for _, src := range rb.Sources {
		if strings.TrimSpace(src) == "" {
			return fmt.Errorf("rulebook %s: sources: expected nonempty entries", rb.ID)
		}
	}
	return nil
}

// appliesAt reports whether the rulebook runs at the commit point.
func (rb Rulebook) appliesAt(stage string) bool {
	if len(rb.Stages) == 0 {
		return true
	}
	for _, s := range rb.Stages {
		if s == stage {
			return true
		}
	}
	return false
}

// matchesFile applies include, exclude and the frontmatter stage gates.
func (rb Rulebook) matchesFile(p, docStage string) bool {
	if !settings.MatchPath(rb.Include, p) || settings.MatchPath(rb.Exclude, p) {
		return false
	}
	if settings.MatchPath(rb.StageExempt, p) {
		return true
	}
	if len(rb.DocStages) > 0 && !containsFold(rb.DocStages, docStage) {
		return false
	}
	return !containsFold(rb.ExcludeDocStages, docStage)
}

func containsFold(list []string, v string) bool {
	if v == "" {
		return false
	}
	for _, s := range list {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}
