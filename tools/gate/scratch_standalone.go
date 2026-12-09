//go:build scratch_standalone

package main

import "os"

func main() {
	os.Exit(cmdScratch(os.Args[1:]))
}
