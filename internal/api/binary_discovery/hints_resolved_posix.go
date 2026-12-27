//go:build linux || darwin

package binary_discovery

// ResolvedDefaultHints resolves the ordered default catalogue into literal
// directories. The resolver returns an empty result for unsupported hints.
func ResolvedDefaultHints(resolve func(string) string) []string {
	if resolve == nil {
		return nil
	}
	hints := DefaultHints()
	kept := hints[:0]
	for _, template := range hints {
		if path := resolve(template); path != "" {
			kept = append(kept, path)
		}
	}
	return kept
}
