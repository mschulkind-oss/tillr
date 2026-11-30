// Package competition exposes read-only bundle verification for sibling tillr modules
// such as tillr-view without duplicating the bundle manifest rules.
package competition

import "github.com/mschulkind-oss/tillr-drain/internal/competition"

// Entry is the content of a bundle's entry.json manifest.
type Entry = competition.Entry

// BundleFile is one regular file of a bundle with its content digest.
type BundleFile = competition.BundleFile

// Bundle is a validated bundle directory.
type Bundle = competition.Bundle

// CheckBundle validates the bundle directory at dir and computes its digest.
func CheckBundle(dir string) (Bundle, error) {
	return competition.CheckBundle(dir)
}

// VerifyBundle checks the bundle at dir against a recorded digest and answers its entry.json
// content. It returns fs.ErrNotExist when the directory is gone.
func VerifyBundle(dir, want string) (Bundle, []byte, error) {
	return competition.VerifyBundle(dir, want)
}
