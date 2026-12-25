package main

import (
	"flag"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/storepath"
)

// requireStore refuses a store-requiring face whose --store is still empty after discovery,
// naming the repository's expected <repo-root>/.tillr/state.db (or the lack of a repository).
// It runs after parseFlags, before the face derives any store path of its own, because a
// derived path would hide the refusal. When the store came from discovery and the face's
// --root was left at its default, root becomes the discovered repository root, so a working
// directory below the repository reads the same settings and lane root as the repository.
func requireStore(fs *flag.FlagSet, root *string) error {
	if err := storepath.Require(fs); err != nil {
		return drain.Usagef("%v", err)
	}
	store := fs.Lookup("store")
	if root == nil || store == nil || flagSetOnCommandLine(fs, "store") || flagSetOnCommandLine(fs, "root") {
		return nil
	}
	if path := store.Value.String(); path != "" {
		*root = filepath.Dir(filepath.Dir(path))
	}
	return nil
}

// flagSetOnCommandLine answers whether a flag was set on the command line. Discovery fills a
// flag's value without marking it set, so this tells an explicit --store from a discovered one.
func flagSetOnCommandLine(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}
