package main

import (
	"fmt"
	"io"

	"github.com/mschulkind-oss/tillr/tools/statemap/discovery"
)

const docsUsage = "usage: statemap docs [--output json] [--reference]"

// runDocs prints the grouped command index. It reads nothing and writes only to stdout.
func runDocs(args []string, stdout, stderr io.Writer) int {
	asJSON, reference := false, false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "-h", "--help":
			fmt.Fprintln(stdout, docsUsage)
			return 0
		case "--reference":
			reference = true
		case "--output":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "statemap docs: --output needs a value (json|table)")
				return 2
			}
			i++
			switch args[i] {
			case "json":
				asJSON = true
			case "table", "text":
			default:
				fmt.Fprintf(stderr, "statemap docs: unknown --output %q (json|table)\n", args[i])
				return 2
			}
		case "--output=json":
			asJSON = true
		case "--output=table", "--output=text":
		default:
			fmt.Fprintf(stderr, "statemap docs: unexpected argument %q\n%s\n", a, docsUsage)
			return 2
		}
	}
	s := statemapSchema()
	var err error
	switch {
	case asJSON:
		err = discovery.WriteDocsJSON(stdout, s)
	case reference:
		err = discovery.WriteDocsReference(stdout, s)
	default:
		err = discovery.WriteDocs(stdout, s)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}
