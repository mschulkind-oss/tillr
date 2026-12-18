package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-trace/yardstick"
)

func runYardstickCommand(args []string) int {
	var outPath string
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, val, hasEq := splitFlagEq(arg)
		needVal := func() (string, bool) {
			if hasEq {
				return val, true
			}
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "-h", "--help":
			fmt.Print(subHelp("yardstick"))
			return 0
		case "--out":
			v, ok := needVal()
			if !ok {
				return dieUsage("argument --out: expected one argument")
			}
			outPath = v
		default:
			if len(arg) > 1 && arg[0] == '-' {
				return dieUsage(fmt.Sprintf("unrecognized arguments: %s", arg))
			}
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return dieUsage("the following arguments are required: CASE_JSON")
	}
	if len(pos) > 1 {
		return dieUsage(fmt.Sprintf("unrecognized arguments: %s", pos[1]))
	}
	var (
		data []byte
		err  error
	)
	if pos[0] == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(pos[0])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}
	result, err := yardstick.Compare(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
		return 1
	}
	if outPath != "" {
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
			return 1
		}
		if err := os.WriteFile(outPath, result, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-trace: error: %v\n", err)
			return 1
		}
		return 0
	}
	_, _ = os.Stdout.Write(result)
	return 0
}
