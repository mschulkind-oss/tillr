// Command install-prefix builds the standard tillr <prefix> tree from a source checkout.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr/installprefix"
)

func main() {
	fs := flag.NewFlagSet("install-prefix", flag.ContinueOnError)
	prefix := fs.String("prefix", "", "install prefix, for example ~/.local (required unless --tarball is set)")
	root := fs.String("root", "", "tillr source checkout (default: the checkout holding the working directory)")
	tarball := fs.String("tarball", "", "write a gzipped tar archive of the <prefix> tree to this path instead of installing to --prefix")
	goos := fs.String("goos", "", "target GOOS for cross-compilation (default: current GOOS)")
	goarch := fs.String("goarch", "", "target GOARCH for cross-compilation (default: current GOARCH)")
	strip := fs.Bool("strip", false, "pass -s -w in -ldflags (always enabled when --tarball is set)")
	requireObservatory := fs.Bool("require-observatory", false, "fail if tools/tillr-view/web/dist/index.html is absent")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if *prefix == "" && *tarball == "" {
		fmt.Fprintln(os.Stderr, "install-prefix: --prefix or --tarball is required")
		os.Exit(2)
	}
	if *prefix != "" && *tarball != "" {
		fmt.Fprintln(os.Stderr, "install-prefix: specify either --prefix or --tarball, not both")
		os.Exit(2)
	}
	checkout := *root
	if checkout == "" {
		found, err := findCheckout()
		if err != nil {
			fmt.Fprintln(os.Stderr, "install-prefix:", err)
			os.Exit(1)
		}
		checkout = found
	}
	if err := installprefix.Install(installprefix.Options{
		Root:               checkout,
		Prefix:             *prefix,
		Tarball:            *tarball,
		GOOS:               *goos,
		GOARCH:             *goarch,
		Strip:              *strip,
		RequireObservatory: *requireObservatory,
		Stdout:             os.Stdout,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "install-prefix:", err)
		os.Exit(1)
	}
}

func findCheckout() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "tools", "tillr-cli", "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no tillr source checkout holds the working directory; pass --root")
		}
		dir = parent
	}
}
