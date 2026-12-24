// Package itemid builds human-readable, collision-checked item identifiers.
package itemid

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode"
)

const suffixWidth = 8

// Slug returns at most five short kebab-case words from title.
func Slug(title string) string {
	var words []string
	var word []rune
	flush := func() {
		if len(word) == 0 {
			return
		}
		words = append(words, string(word))
		word = nil
	}
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			word = append(word, r)
			continue
		}
		flush()
	}
	flush()
	if len(words) > 5 {
		words = words[:5]
	}
	slug := strings.Join(words, "-")
	const maxRunes = 48
	runes := []rune(slug)
	if len(runes) > maxRunes {
		slug = strings.TrimRight(string(runes[:maxRunes]), "-")
	}
	return slug
}

// Candidate returns a readable namespace-prefixed id. A suffix of zero is the
// unsuffixed form; positive suffixes are characters of the identity's SHA-256.
func Candidate(prefix, title, fallback, identity string, suffix int) string {
	slug := Slug(title)
	if slug == "" {
		slug = fallback
	}
	id := prefix + slug
	if suffix == 0 {
		return id
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
	if suffix > len(sum) {
		suffix = len(sum)
	}
	return id + "-" + sum[:suffix]
}

// SuffixWidths is the collision retry sequence used after an unsuffixed id is occupied.
func SuffixWidths() []int {
	out := []int{suffixWidth}
	for n := suffixWidth * 2; n <= sha256.Size*2; n += suffixWidth {
		out = append(out, n)
	}
	return out
}
