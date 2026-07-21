package match

import "math"

// jaroWinkler returns a similarity score in [0, 1] between two strings.
// It uses the Jaro-Winkler metric with a prefix scaling factor of 0.1.
func jaroWinkler(s1, s2 string) float64 {
	if s1 == s2 {
		return 1.0
	}
	if len(s1) == 0 || len(s2) == 0 {
		return 0.0
	}

	jaro := jaroSimilarity(s1, s2)

	// Winkler prefix bonus: up to 4 common prefix characters
	prefix := 0
	limit := min(len(s1), len(s2), 4)
	for i := 0; i < limit; i++ {
		if s1[i] == s2[i] {
			prefix++
		} else {
			break
		}
	}

	return jaro + float64(prefix)*0.1*(1.0-jaro)
}

func jaroSimilarity(s1, s2 string) float64 {
	r1, r2 := []rune(s1), []rune(s2)
	l1, l2 := len(r1), len(r2)

	matchWindow := max(l1, l2)/2 - 1
	if matchWindow < 0 {
		matchWindow = 0
	}

	s1Matched := make([]bool, l1)
	s2Matched := make([]bool, l2)

	matches := 0
	for i := 0; i < l1; i++ {
		start := max(0, i-matchWindow)
		end := min(i+matchWindow+1, l2)
		for j := start; j < end; j++ {
			if s2Matched[j] || r1[i] != r2[j] {
				continue
			}
			s1Matched[i] = true
			s2Matched[j] = true
			matches++
			break
		}
	}

	if matches == 0 {
		return 0.0
	}

	transpositions := 0
	k := 0
	for i := 0; i < l1; i++ {
		if !s1Matched[i] {
			continue
		}
		for !s2Matched[k] {
			k++
		}
		if r1[i] != r2[k] {
			transpositions++
		}
		k++
	}

	m := float64(matches)
	return (m/float64(l1) + m/float64(l2) + (m-float64(transpositions)/2)/m) / 3.0
}

// ScoreCandidate is the exported form of scoreCandidate for use outside this package.
func ScoreCandidate(c *Candidate, title, artist string, durationMs int) float64 {
	return scoreCandidate(c, title, artist, durationMs)
}

// scoreCandidate computes a combined score for a candidate against a query.
// title and artist are pre-normalized. durationSecs is the Spotify track duration.
func scoreCandidate(c *Candidate, title, artist string, durationMs int) float64 {
	return scoreCandidateNorm(Normalize(c.Title), Normalize(c.Artist), c.Duration, title, artist, durationMs)
}

// scoreCandidateNorm is the core scorer operating entirely on pre-normalized
// strings, so bulk matching never re-normalizes the candidate per query.
// candTitle/candArtist are the normalized candidate fields; title/artist are
// the normalized query fields.
func scoreCandidateNorm(candTitle, candArtist string, candDuration float64, title, artist string, durationMs int) float64 {
	titleScore := jaroWinkler(title, candTitle)
	artistScore := jaroWinkler(artist, candArtist)

	// Weighted combination: title is more discriminating than artist
	combined := titleScore*0.6 + artistScore*0.4

	// Duration tiebreaker: boost score if within ±3 seconds
	if durationMs > 0 && candDuration > 0 {
		spotifySecs := float64(durationMs) / 1000.0
		diff := math.Abs(spotifySecs - candDuration)
		if diff <= 3.0 {
			combined = math.Min(1.0, combined+0.05)
		} else if diff > 10.0 {
			// Penalise large duration mismatches to break false ties
			combined = math.Max(0.0, combined-0.05)
		}
	}

	return combined
}

func min(a, b int, rest ...int) int {
	m := a
	if b < m {
		m = b
	}
	for _, v := range rest {
		if v < m {
			m = v
		}
	}
	return m
}

func max(a, b int, rest ...int) int {
	m := a
	if b > m {
		m = b
	}
	for _, v := range rest {
		if v > m {
			m = v
		}
	}
	return m
}
