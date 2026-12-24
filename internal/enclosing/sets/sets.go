// Package sets builds the fixed sets of names the related-code packages look
// words up in.
package sets

// Of returns the set of names.
func Of(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}

	return m
}
