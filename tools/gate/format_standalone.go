//go:build format_standalone

package main

import "os"

func main() {
	os.Exit(cmdFormat(os.Args[1:]))
}
