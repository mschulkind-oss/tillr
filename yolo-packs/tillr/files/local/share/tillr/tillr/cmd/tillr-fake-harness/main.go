package main

import (
	"os"

	"github.com/mschulkind-oss/tillr/fakes"
)

func main() {
	os.Exit(fakes.RunCLI(os.Args[0], os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
