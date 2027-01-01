package api

import (
	"strings"
	"unicode"
)

// The same Unicode simple-fold equivalence used by strings.EqualFold. This
// alias veto never replaces the original spelling or native file qualification.
func foldedIdentityKey(value string) string {
	return strings.Map(func(r rune) rune {
		smallest := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < smallest {
				smallest = next
			}
		}
		return smallest
	}, value)
}
