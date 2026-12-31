package main

import (
	"context"
	"fmt"
	"os"

	"github.com/mschulkind-oss/tillr/bench"
)

func main() {
	a, err := bench.ClosedLoopAdapterFromEnv()
	if err == nil {
		err = a.ServeReviewer(context.Background(), os.Stdin, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
