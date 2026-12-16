// Package checkloop runs declarative workflow checks outside worker sessions.
// It owns generic verdict handling, retries, convergence detection, ordered
// findings, and optional sandbox hooks; domain-specific execution is supplied
// through callbacks.
//
// tillr-arch: layer=8 imports=
package checkloop
