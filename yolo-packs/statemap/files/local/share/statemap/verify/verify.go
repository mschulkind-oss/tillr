package verify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

// Config defines repository-level statemap verification rules, typically loaded
// from .statemap.json at the repository root or via --config.
type Config struct {
	LegacyRouters []string     `json:"legacy_routers,omitempty"`
	Liveness      bool         `json:"liveness,omitempty"`
	Exclude       []string     `json:"exclude,omitempty"`
	Roots         []string     `json:"roots,omitempty"`
	MDDir         string       `json:"md_dir,omitempty"`
	MDSuffix      string       `json:"md_suffix,omitempty"`
	GoFile        string       `json:"go_file,omitempty"`
	Template      string       `json:"template,omitempty"`
	Discover      *bool        `json:"discover,omitempty"`
	Specs         []SpecConfig `json:"specs,omitempty"`
}

// SpecConfig configures verification and output targets for a single .sm spec.
type SpecConfig struct {
	Strict        bool                `json:"strict,omitempty"`
	LiveConsumers *LiveConsumerConfig `json:"live_consumers,omitempty"`
	Spec          string              `json:"spec"`
	MD            string              `json:"md,omitempty"`
	Template      string              `json:"template,omitempty"`
	Go            string              `json:"go,omitempty"`
	Pkg           string              `json:"pkg,omitempty"`
	Prefix        string              `json:"prefix,omitempty"`
	SQL           string              `json:"sql,omitempty"`
	JSON          string              `json:"json,omitempty"`
	SkipMD        bool                `json:"skip_md,omitempty"`
	SkipGo        bool                `json:"skip_go,omitempty"`
	SkipSQL       bool                `json:"skip_sql,omitempty"`
	SkipJSON      bool                `json:"skip_json,omitempty"`
}

// Options configures a repository-wide verification run.
type Options struct {
	StrictEnrollment bool
	LiveConsumers    bool
	Liveness         bool
	Root             string
	ConfigPath       string
	Exclude          []string
	MDDir            string
	GoFile           string
}

// Finding represents a single spec defect or output drift finding.
type Finding struct {
	Spec    string `json:"spec"`
	Target  string `json:"target,omitempty"`
	Message string `json:"message"`
}

// String formats the finding for human-readable CLI output.
func (f Finding) String() string {
	if f.Target != "" {
		return fmt.Sprintf("%s -> %s: %s", f.Spec, f.Target, f.Message)
	}
	return fmt.Sprintf("%s: %s", f.Spec, f.Message)
}

// Result holds the outcome of a repository-wide verification run.
type Result struct {
	OK       bool      `json:"ok"`
	Specs    []string  `json:"specs"`
	Findings []Finding `json:"findings,omitempty"`
}

// ResolveRoot returns opts.Root if non-empty, or the git top-level directory
// for the current working directory, falling back to ".".
func ResolveRoot(root string) string {
	if root != "" {
		return root
	}
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err == nil {
		if top := strings.TrimSpace(string(out)); top != "" {
			return top
		}
	}
	return "."
}

// Run verifies all configured or discovered .sm specs in a repository or directory.
func Run(opts Options) (Result, error) {
	root := ResolveRoot(opts.Root)

	cfg, err := loadConfig(root, opts.ConfigPath)
	if err != nil {
		return Result{}, err
	}

	excludes := make([]string, 0, len(cfg.Exclude)+len(opts.Exclude))
	excludes = append(excludes, cfg.Exclude...)
	excludes = append(excludes, opts.Exclude...)

	mdDir := opts.MDDir
	if mdDir == "" {
		mdDir = cfg.MDDir
	}
	goFile := opts.GoFile
	if goFile == "" {
		goFile = cfg.GoFile
	}
	if goFile == "" {
		goFile = "zz_generated_transitions.go"
	}

	specConfigs := make(map[string]SpecConfig, len(cfg.Specs))
	for _, sc := range cfg.Specs {
		rel := filepath.ToSlash(filepath.Clean(sc.Spec))
		sc.Spec = rel
		specConfigs[rel] = sc
	}
	specList, err := canonicalSpecs(root, cfg, excludes)
	if err != nil {
		return Result{}, err
	}

	hasDocsRefDir := dirExists(filepath.Join(root, "docs", "reference"))

	var findings []Finding
	legacy := make(map[string]bool, len(cfg.LegacyRouters))
	if opts.StrictEnrollment {
		if cfg.Discover == nil || !*cfg.Discover {
			findings = append(findings, Finding{Spec: ".statemap.json", Message: "strict enrollment requires discover: true"})
		}
		for _, path := range cfg.LegacyRouters {
			rel := filepath.ToSlash(filepath.Clean(path))
			if _, dup := legacy[rel]; dup {
				findings = append(findings, Finding{Spec: rel, Message: "duplicate legacy router entry"})
			}
			legacy[rel] = false
		}
	}
	var canonical []*spec.Machine
	specByFile := make(map[string]string, len(specList))
	owner := make(map[string]string, len(specList))
	for _, rel := range specList {
		sc := specConfigs[rel]
		abs := filepath.Join(root, filepath.FromSlash(rel))
		m, err := spec.ParseFile(abs)
		if err != nil {
			findings = append(findings, Finding{
				Spec:    rel,
				Message: fmt.Sprintf("parse error: %v", err),
			})
			continue
		}
		if prev, dup := owner[m.Name]; dup {
			findings = append(findings, Finding{
				Spec:    rel,
				Message: fmt.Sprintf("duplicate canonical machine %q also declared by %s", m.Name, prev),
			})
			continue
		}
		m.Strict = m.Strict || sc.Strict
		if m.Storage != nil && m.Strict {
			findings = append(findings, Finding{Spec: rel, Message: "storage machines cannot enroll as strict routers"})
		}
		if opts.StrictEnrollment && m.Storage == nil {
			if m.Strict {
				if sc.LiveConsumers == nil || len(sc.LiveConsumers.Commands) == 0 {
					findings = append(findings, Finding{Spec: rel, Message: "strict router requires live consumer commands"})
				}
			} else if _, allowed := legacy[rel]; allowed {
				legacy[rel] = true
			} else {
				findings = append(findings, Finding{Spec: rel, Message: "router is not enrolled in strict checking"})
			}
		}
		owner[m.Name] = rel
		canonical = append(canonical, m)
		specByFile[m.File] = rel
		res := check.CheckWithOptions(m, check.Options{Liveness: opts.Liveness || cfg.Liveness || m.Strict})
		if !res.OK {
			for _, d := range res.Diagnostics {
				findings = append(findings, Finding{
					Spec:    rel,
					Message: d.String(),
				})
			}
			continue
		}

		if !sc.SkipGo || (opts.LiveConsumers && sc.LiveConsumers != nil) {
			goRel := sc.Go
			if goRel == "" {
				targetGoFile := goFile
				if m.Storage != nil {
					targetGoFile = "zz_generated_" + strings.ReplaceAll(m.Name, "-", "_") + "_machine.go"
				}
				goRel = filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(rel)), targetGoFile))
			} else {
				goRel = filepath.ToSlash(filepath.Clean(goRel))
			}
			if opts.LiveConsumers && sc.LiveConsumers != nil {
				findings = append(findings, liveConsumerFindings(root, rel, goRel, m, sc.LiveConsumers)...)
			}
			if !sc.SkipGo {
				goAbs := filepath.Join(root, filepath.FromSlash(goRel))
				pkg := sc.Pkg
				if pkg == "" {
					pkg = m.Package
				}
				_, goStatErr := os.Stat(goAbs)
				if sc.Go != "" || pkg != "" || goStatErr == nil {
					generated, err := codegen.GenerateGo(m, codegen.Options{Package: pkg, Prefix: sc.Prefix})
					if err != nil {
						findings = append(findings, Finding{
							Spec:    rel,
							Message: fmt.Sprintf("gen --go: %v", err),
						})
					} else if err := codegen.CheckDrift(goAbs, generated); err != nil {
						findings = append(findings, Finding{
							Spec:    rel,
							Target:  goRel,
							Message: err.Error(),
						})
					}
				}
			}
		}

		if m.Storage != nil && !sc.SkipSQL {
			sqlRel := sc.SQL
			if sqlRel == "" {
				stem := strings.TrimSuffix(filepath.Base(filepath.FromSlash(rel)), ".sm")
				sqlRel = filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(rel)), stem+".sql"))
			} else {
				sqlRel = filepath.ToSlash(filepath.Clean(sqlRel))
			}
			sqlAbs := filepath.Join(root, filepath.FromSlash(sqlRel))
			generatedSQL, err := codegen.GenerateSQL(m)
			if err != nil {
				findings = append(findings, Finding{
					Spec:    rel,
					Message: fmt.Sprintf("gen --sql: %v", err),
				})
			} else if err := codegen.CheckDrift(sqlAbs, generatedSQL); err != nil {
				findings = append(findings, Finding{
					Spec:    rel,
					Target:  sqlRel,
					Message: err.Error(),
				})
			}
		}

		if !sc.SkipMD {
			mdRel := resolveMarkdownTarget(root, rel, sc, mdDir, cfg.MDSuffix, hasDocsRefDir)
			if mdRel != "" {
				mdAbs := filepath.Join(root, filepath.FromSlash(mdRel))
				tmplPath := sc.Template
				if tmplPath == "" {
					tmplPath = cfg.Template
				}
				if tmplPath != "" && !filepath.IsAbs(tmplPath) {
					tmplPath = filepath.Join(root, filepath.FromSlash(tmplPath))
				}
				rendered, err := export.RenderMarkdown(m, export.Options{TemplatePath: tmplPath})
				if err != nil {
					findings = append(findings, Finding{
						Spec:    rel,
						Message: fmt.Sprintf("export --md: %v", err),
					})
				} else if err := export.CheckDrift(mdAbs, rendered); err != nil {
					findings = append(findings, Finding{
						Spec:    rel,
						Target:  mdRel,
						Message: err.Error(),
					})
				}
			}
		}

		if sc.JSON != "" && !sc.SkipJSON {
			jsonRel := filepath.ToSlash(filepath.Clean(sc.JSON))
			jsonAbs := filepath.Join(root, filepath.FromSlash(jsonRel))
			rendered, err := export.RenderJSON(m)
			if err != nil {
				findings = append(findings, Finding{
					Spec:    rel,
					Target:  jsonRel,
					Message: fmt.Sprintf("export --json: %v", err),
				})
			} else if err := export.CheckDrift(jsonAbs, rendered); err != nil {
				findings = append(findings, Finding{
					Spec:    rel,
					Target:  jsonRel,
					Message: err.Error(),
				})
			}
		}
	}

	for rel, stillLegacy := range legacy {
		if !stillLegacy {
			findings = append(findings, Finding{Spec: rel, Message: "remove stale legacy router entry"})
		}
	}
	for _, d := range check.CheckComposition(canonical) {
		spec := specByFile[d.File]
		if spec == "" {
			spec = d.File
		}
		findings = append(findings, Finding{Spec: spec, Message: d.String()})
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Spec != findings[j].Spec {
			return findings[i].Spec < findings[j].Spec
		}
		if findings[i].Target != findings[j].Target {
			return findings[i].Target < findings[j].Target
		}
		return findings[i].Message < findings[j].Message
	})

	return Result{
		OK:       len(findings) == 0,
		Specs:    specList,
		Findings: findings,
	}, nil
}

func loadConfig(root, configPath string) (Config, error) {
	var cfg Config
	if configPath != "" {
		path := configPath
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("read config %s: %w", configPath, err)
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return cfg, fmt.Errorf("parse config %s: %w", configPath, err)
		}
		return cfg, nil
	}

	for _, candidate := range []string{".statemap.json", "statemap.json"} {
		path := filepath.Join(root, candidate)
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return cfg, fmt.Errorf("read config %s: %w", candidate, err)
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return cfg, fmt.Errorf("parse config %s: %w", candidate, err)
		}
		return cfg, nil
	}
	return cfg, nil
}

func discoverSpecs(root string, excludes []string) ([]string, error) {
	if isGitWorkTree(root) {
		out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.sm").Output()
		if err == nil {
			var specs []string
			for _, raw := range bytes.Split(out, []byte{0}) {
				if len(raw) == 0 {
					continue
				}
				rel := filepath.ToSlash(string(raw))
				if isSkippedSpec(rel, excludes) {
					continue
				}
				specs = append(specs, rel)
			}
			return specs, nil
		}
	}

	var specs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "vendor" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			if strings.HasPrefix(name, ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(name) != ".sm" {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if isSkippedSpec(rel, excludes) {
			return nil
		}
		specs = append(specs, rel)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	return specs, nil
}

func isGitWorkTree(root string) bool {
	cmd := exec.Command("git", "-C", root, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func isSkippedSpec(rel string, excludes []string) bool {
	if strings.HasPrefix(rel, "testdata/") || strings.Contains(rel, "/testdata/") {
		return true
	}
	for _, ex := range excludes {
		ex = filepath.ToSlash(strings.TrimSpace(ex))
		if ex == "" {
			continue
		}
		trimmed := strings.TrimSuffix(ex, "/")
		if rel == trimmed || strings.HasPrefix(rel, trimmed+"/") {
			return true
		}
		if matched, _ := filepath.Match(ex, rel); matched {
			return true
		}
	}
	return false
}

func resolveMarkdownTarget(root, specRel string, sc SpecConfig, mdDir, mdSuffix string, hasDocsRefDir bool) string {
	if sc.MD != "" {
		return filepath.ToSlash(filepath.Clean(sc.MD))
	}
	if mdDir != "" {
		suffix := mdSuffix
		if suffix == "" {
			suffix = ".md"
		}
		return docPathInDir(mdDir, suffix, specRel)
	}
	// Convention check: sibling <stem>.md if it exists on disk.
	stem := strings.TrimSuffix(filepath.Base(filepath.FromSlash(specRel)), ".sm")
	sibling := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(specRel)), stem+".md"))
	if fileExists(filepath.Join(root, filepath.FromSlash(sibling))) {
		return sibling
	}
	// Fallback convention: docs/reference/<stem>-transitions.md if docs/reference exists.
	if hasDocsRefDir {
		return docPathInDir("docs/reference", "-transitions.md", specRel)
	}
	return ""
}

func docPathInDir(dir, suffix, specRel string) string {
	stem := strings.TrimSuffix(filepath.Base(filepath.FromSlash(specRel)), ".sm")
	trimSuffix := strings.TrimSuffix(suffix, ".md")
	var name string
	if trimSuffix != "" && strings.HasSuffix(stem, trimSuffix) {
		name = stem + ".md"
	} else {
		name = stem + suffix
	}
	return filepath.ToSlash(filepath.Join(filepath.FromSlash(dir), name))
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// inRoots reports whether rel lies under one of roots. An empty roots list
// admits every spec.
func inRoots(rel string, roots []string) bool {
	if len(roots) == 0 {
		return true
	}
	for _, r := range roots {
		r = strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(r)), "/")
		if r == "" || r == "." || rel == r || strings.HasPrefix(rel, r+"/") {
			return true
		}
	}
	return false
}

// canonicalSpecs lists the canonical spec files of a repository, sorted: the
// configured specs plus, when discovery is on, discovered specs restricted to
// the configured roots and minus the excludes. Verification and the canonical
// loader share this list, so both see the same graph.
func canonicalSpecs(root string, cfg Config, excludes []string) ([]string, error) {
	seen := make(map[string]bool)
	var list []string
	for _, sc := range cfg.Specs {
		rel := filepath.ToSlash(filepath.Clean(sc.Spec))
		if !seen[rel] {
			seen[rel] = true
			list = append(list, rel)
		}
	}
	discover := len(cfg.Specs) == 0
	if cfg.Discover != nil {
		discover = *cfg.Discover
	}
	if discover {
		discovered, err := discoverSpecs(root, excludes)
		if err != nil {
			return nil, err
		}
		for _, rel := range discovered {
			if inRoots(rel, cfg.Roots) && !seen[rel] {
				seen[rel] = true
				list = append(list, rel)
			}
		}
	}
	sort.Strings(list)
	return list, nil
}

// LoadCanonical parses the canonical machine set of a repository: configured
// specs plus discovered specs restricted to the configured roots and minus the
// configured and extra excludes. It fails on parse errors and on duplicate
// canonical machine names, so one graph is shared by verification and export.
func LoadCanonical(root, configPath string, extraExcludes []string) ([]*spec.Machine, error) {
	root = ResolveRoot(root)
	cfg, err := loadConfig(root, configPath)
	if err != nil {
		return nil, err
	}
	excludes := append(append([]string{}, cfg.Exclude...), extraExcludes...)
	list, err := canonicalSpecs(root, cfg, excludes)
	if err != nil {
		return nil, err
	}
	var machines []*spec.Machine
	owner := make(map[string]string)
	for _, rel := range list {
		m, err := spec.ParseFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", rel, err)
		}
		if prev, dup := owner[m.Name]; dup {
			return nil, fmt.Errorf("duplicate canonical machine %q in %s and %s", m.Name, prev, rel)
		}
		owner[m.Name] = rel
		machines = append(machines, m)
	}
	return machines, nil
}
