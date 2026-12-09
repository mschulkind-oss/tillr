//go:build sh_syntax_standalone

package main

import "os"

func main() {
	os.Exit(cmdShSyntax(os.Args[1:]))
}
