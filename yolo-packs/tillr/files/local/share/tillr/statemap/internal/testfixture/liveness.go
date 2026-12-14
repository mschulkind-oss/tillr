// Package testfixture shares statemap fixtures across isolated test packages.
package testfixture

import _ "embed"

//go:embed prose-witness.txt
var ProseWitness string
