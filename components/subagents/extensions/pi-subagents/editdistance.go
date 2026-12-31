package pi_subagents

import "strings"

// The original's shared/edit-distance.ts: the nearest candidate that is a likely typo, used for agent name and
// settings-field suggestions (`Did you mean 'model'?`).

func editDistance(left, right string) int {
	l, r := []rune(left), []rune(right)
	previous := make([]int, len(r)+1)
	for i := range previous {
		previous[i] = i
	}
	for li := 1; li <= len(l); li++ {
		diagonal := previous[0]
		previous[0] = li
		for ri := 1; ri <= len(r); ri++ {
			above := previous[ri]
			if l[li-1] == r[ri-1] {
				previous[ri] = diagonal
			} else {
				m := diagonal
				if above < m {
					m = above
				}
				if previous[ri-1] < m {
					m = previous[ri-1]
				}
				previous[ri] = m + 1
			}
			diagonal = above
		}
	}
	return previous[len(r)]
}

func hasSingleAdjacentTransposition(left, right string) bool {
	l, r := []rune(left), []rune(right)
	if len(l) != len(r) {
		return false
	}
	mismatch := -1
	for i := 0; i < len(l); i++ {
		if l[i] != r[i] {
			mismatch = i
			break
		}
	}
	if mismatch < 0 || mismatch+1 >= len(l) {
		return false
	}
	if l[mismatch] != r[mismatch+1] || l[mismatch+1] != r[mismatch] {
		return false
	}
	for i := mismatch + 2; i < len(l); i++ {
		if l[i] != r[i] {
			return false
		}
	}
	return true
}

func closestMatch(requested string, candidates []string) string {
	lower := strings.ToLower(requested)
	best := ""
	bestDistance := -1
	for _, candidate := range candidates {
		candidateLower := strings.ToLower(candidate)
		distance := editDistance(lower, candidateLower)
		threshold := len([]rune(candidate)) / 4
		if threshold < 1 {
			threshold = 1
		}
		if distance > threshold && !hasSingleAdjacentTransposition(lower, candidateLower) {
			continue
		}
		if bestDistance < 0 || distance < bestDistance || (distance == bestDistance && localeLess(candidate, best)) {
			best, bestDistance = candidate, distance
		}
	}
	return best
}
