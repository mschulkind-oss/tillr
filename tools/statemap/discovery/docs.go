package discovery

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// WriteDocs writes a plain-text command index grouped by Command.Group.
// Groups appear in first-seen order; commands keep schema order within a group.
func WriteDocs(w io.Writer, s Schema) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", s.Name, s.Description)
	groups, byGroup := groupCommands(s.Commands)
	for _, g := range groups {
		fmt.Fprintf(&b, "\n%s:\n", g)
		for _, c := range byGroup[g] {
			fmt.Fprintf(&b, "  %-10s %s\n", c.Name, c.Short)
		}
	}
	fmt.Fprintf(&b, "\nRun `%s docs --reference` for usage and examples.\n", s.Name)
	_, err := io.WriteString(w, b.String())
	return err
}

// WriteDocsReference writes the full per-command reference: usage and examples.
func WriteDocsReference(w io.Writer, s Schema) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", s.Name, s.Description)
	groups, byGroup := groupCommands(s.Commands)
	for _, g := range groups {
		fmt.Fprintf(&b, "\n== %s ==\n", g)
		for _, c := range byGroup[g] {
			fmt.Fprintf(&b, "\n%s — %s\n  usage: %s\n", c.Name, c.Short, c.Usage)
			if c.Example != "" {
				fmt.Fprintf(&b, "  examples:\n  %s\n", c.Example)
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// DocsJSON is the machine-readable form of the docs index.
type DocsJSON struct {
	Name        string      `json:"name"`
	Version     string      `json:"version,omitempty"`
	Description string      `json:"description"`
	Groups      []DocsGroup `json:"groups"`
}

// DocsGroup is one task group in DocsJSON.
type DocsGroup struct {
	Name     string    `json:"name"`
	Commands []Command `json:"commands"`
}

// WriteDocsJSON writes the grouped index as indented JSON.
func WriteDocsJSON(w io.Writer, s Schema) error {
	groups, byGroup := groupCommands(s.Commands)
	d := DocsJSON{Name: s.Name, Version: s.Version, Description: s.Description, Groups: []DocsGroup{}}
	for _, g := range groups {
		d.Groups = append(d.Groups, DocsGroup{Name: g, Commands: byGroup[g]})
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(d)
}

func groupCommands(cmds []Command) ([]string, map[string][]Command) {
	by := map[string][]Command{}
	var order []string
	for _, c := range cmds {
		g := c.Group
		if g == "" {
			g = "Commands"
		}
		if _, ok := by[g]; !ok {
			order = append(order, g)
		}
		by[g] = append(by[g], c)
	}
	return order, by
}
