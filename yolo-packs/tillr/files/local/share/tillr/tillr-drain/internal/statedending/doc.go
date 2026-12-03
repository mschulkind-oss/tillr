// tillr-arch: layer=1 imports=drainmodel

// Package statedending validates stated node endings against graphstore's closed
// cause lists, extracts endings from structured adapter records (never log-tail
// regexes), and separates machinery exceptions from node endings.
package statedending
