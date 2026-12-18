// Package fromtests implements an offline, read-only static test extractor
// that discovers upstream test cases across TS/JS, Python, Rust, and Go
// sources, applies deterministic reservoir sampling, and emits structured
// pig-porter case/suite JSON.
//
// Deterministic reservoir sampling (Algorithm R with splitmix64) is adapted
// from boracomet/go-anything (github.com/boracomet/go-anything, commit
// ce1aa28efa, MIT, internal/fromtests/reservoir.go).
package fromtests

import "hash/fnv"

// ReservoirSample deterministically selects up to maxCases items from items
// using Algorithm R seeded by seed (using FNV-1a + splitmix64). When maxCases
// <= 0 or len(items) <= maxCases, all items are returned in input order.
func ReservoirSample[T any](items []T, maxCases int, seed int64) []T {
	if maxCases <= 0 || len(items) <= maxCases {
		out := make([]T, len(items))
		copy(out, items)
		return out
	}

	s := mixSeed(seed)
	slots := make([]T, maxCases)
	copy(slots, items[:maxCases])

	for idx := maxCases; idx < len(items); idx++ {
		seen := uint64(idx + 1)
		pick := splitmix64(s^seen) % seen
		if pick < uint64(maxCases) {
			slots[pick] = items[idx]
		}
	}
	return slots
}

func mixSeed(seed int64) uint64 {
	if seed != 0 {
		return splitmix64(uint64(seed))
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte("pig-porter-fromtests-default")) // best-effort: hash.Hash.Write never fails
	return h.Sum64()
}

func splitmix64(x uint64) uint64 {
	z := x + 0x9E3779B97F4A7C15
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}
