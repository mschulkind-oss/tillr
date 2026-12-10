package discovery

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// MetaDocs is the subcommand that prints the grouped command index.
const MetaDocs = "docs"

// ungrouped is the heading for commands that name no Group.
const ungrouped = "Commands"

// docsIndex is the JSON shape of `docs --output json`: a command index.
type docsIndex struct {
	Commands []Command `json:"commands"`
}

// groups returns the commands of s in first-seen group order.
func groups(s Schema) (names []string, byGroup map[string][]Command) {
	byGroup = map[string][]Command{}
	for _, c := range s.Commands {
		g := c.Group
		if g == "" {
			g = ungrouped
		}
		if _, ok := byGroup[g]; !ok {
			names = append(names, g)
		}
		byGroup[g] = append(byGroup[g], c)
	}
	return names, byGroup
}

// WriteDocs writes the grouped plain-text command index for s to w. With
// reference set it also prints each command's usage and examples. It never
// writes ANSI escape sequences.
func WriteDocs(w io.Writer, s Schema, reference bool) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s\n", s.Name, s.Description)
	names, byGroup := groups(s)
	for _, g := range names {
		fmt.Fprintf(&b, "\n%s:\n", g)
		for _, c := range byGroup[g] {
			fmt.Fprintf(&b, "  %-14s %s\n", c.Name, c.Short)
			if reference {
				fmt.Fprintf(&b, "      Usage: %s\n", c.Usage)
				if c.Example != "" {
					b.WriteString("      Examples:\n")
					for _, line := range strings.Split(c.Example, "\n") {
						fmt.Fprintf(&b, "        %s\n", strings.TrimSpace(line))
					}
				}
			}
		}
	}
	b.WriteString("\nRun '" + s.Name + " <command> --help' for command flags.\n")
	_, err := io.WriteString(w, b.String())
	return err
}

// WriteDocsJSON writes the command index of s as indented JSON, with no HTML
// escaping and no ANSI escape sequences.
func WriteDocsJSON(w io.Writer, s Schema) error {
	cmds := s.Commands
	if cmds == nil {
		cmds = []Command{}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(docsIndex{Commands: cmds})
}

// HandleDocs serves `<tool> docs [--output table|json] [--reference]`. When
// args (the arguments after the program name) start with MetaDocs it writes
// the index and returns handled=true with the exit code: 0 on success, 2 for
// an invalid flag or value (message and usage on stderr), 1 on a write error.
// Otherwise it does nothing and returns handled=false. It has no side effects
// beyond writing to stdout or stderr.
func HandleDocs(args []string, stdout, stderr io.Writer, s Schema) (handled bool, code int) {
	if len(args) == 0 || args[0] != MetaDocs {
		return false, 0
	}
	output, reference := "table", false
	rest := args[1:]
	usage := "usage: " + s.Name + " docs [--output table|json] [--reference]\n"
	fail := func(msg string) (bool, int) {
		_, _ = io.WriteString(stderr, "error: "+msg+"\n"+usage)
		return true, 2
	}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--reference" || a == "-reference":
			reference = true
		case a == "--output" || a == "-output":
			if i+1 >= len(rest) {
				return fail("flag needs an argument: --output")
			}
			i++
			output = rest[i]
		case strings.HasPrefix(a, "--output="):
			output = strings.TrimPrefix(a, "--output=")
		case a == "--help" || a == "-h":
			_, _ = io.WriteString(stdout, usage)
			return true, 0
		default:
			return fail("unknown argument: " + a)
		}
	}
	var err error
	switch output {
	case "table":
		err = WriteDocs(stdout, s, reference)
	case "json":
		err = WriteDocsJSON(stdout, s)
	default:
		return fail("invalid --output " + output + ": want table or json")
	}
	if err != nil {
		_, _ = io.WriteString(stderr, "error: "+err.Error()+"\n")
		return true, 1
	}
	return true, 0
}
