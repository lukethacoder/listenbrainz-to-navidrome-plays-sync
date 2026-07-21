package match

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	// featPattern matches common "featuring" variants in track/artist names.
	featPattern = regexp.MustCompile(`(?i)\s*[\(\[]?\s*f(?:ea)?t\.?\s+[^\)\]]*[\)\]]?`)

	// punctPattern strips punctuation except spaces.
	punctPattern = regexp.MustCompile(`[^\w\s]`)

	// multiSpace collapses multiple spaces into one.
	multiSpace = regexp.MustCompile(`\s{2,}`)
)

// Normalize prepares a string for fuzzy comparison:
// lowercases, removes "feat." variants, strips punctuation, collapses whitespace.
func Normalize(s string) string {
	s = strings.ToLower(s)
	s = featPattern.ReplaceAllString(s, "")
	s = punctPattern.ReplaceAllString(s, "")
	s = multiSpace.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	// Remove non-ASCII characters that may differ between sources
	var b strings.Builder
	for _, r := range s {
		if r <= unicode.MaxASCII {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// NormalizeArtists joins a slice of artist names into a single normalized string.
func NormalizeArtists(artists []string) string {
	if len(artists) == 0 {
		return ""
	}
	return Normalize(artists[0])
}
