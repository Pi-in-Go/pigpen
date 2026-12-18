package gates

import (
	"fmt"
	"math/rand/v2"
	"sort"
)

// PerturbedCase is a single deterministic held-out input variant produced by PerturbArgs.
type PerturbedCase struct {
	Name string         `json:"name"`
	Kind string         `json:"kind"` // boundary | unicode | empty | space-path | reordered | sign-flip
	Args map[string]any `json:"args"`
}

// PerturbArgs generates deterministic held-out test variants from schema and args
// using math/rand/v2 seeded with seed. Covers boundary values, Unicode (emoji/RTL/combining),
// empty strings, space-containing paths, reordered slices, and sign-flipped numbers.
func PerturbArgs(seed int64, schema map[string]any, args map[string]any) []PerturbedCase {
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))

	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var props map[string]any
	if p, ok := schema["properties"].(map[string]any); ok {
		props = p
	}

	unicodeSamples := []string{
		"héllo_🌍_世界",
		"مرحبا_rtl_שלום",
		"e\u0301_combining_𝑛",
	}

	var out []PerturbedCase
	for _, k := range keys {
		v := args[k]
		fieldType := inferSchemaType(props, k, v)

		switch fieldType {
		case "string":
			// 1. Empty string
			cEmpty := cloneArgs(args)
			cEmpty[k] = ""
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:empty", k), Kind: "empty", Args: cEmpty})

			// 2. Unicode variant
			cUni := cloneArgs(args)
			cUni[k] = unicodeSamples[rng.IntN(len(unicodeSamples))]
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:unicode", k), Kind: "unicode", Args: cUni})

			// 3. Space-containing path variant
			cSpace := cloneArgs(args)
			cSpace[k] = "dir with spaces/file name (1).txt"
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:space-path", k), Kind: "space-path", Args: cSpace})

		case "integer", "number":
			// 1. Boundary (0)
			cZero := cloneArgs(args)
			cZero[k] = 0
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:boundary-zero", k), Kind: "boundary", Args: cZero})

			// 2. Sign-flip
			cFlip := cloneArgs(args)
			cFlip[k] = flipSign(v)
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:sign-flip", k), Kind: "sign-flip", Args: cFlip})

		case "boolean":
			bVal, _ := v.(bool)
			cFlip := cloneArgs(args)
			cFlip[k] = !bVal
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:bool-flip", k), Kind: "bool-flip", Args: cFlip})

		case "array":
			if sl, ok := toAnySlice(v); ok && len(sl) > 1 {
				reordered := append([]any(nil), sl...)
				rng.Shuffle(len(reordered), func(i, j int) {
					reordered[i], reordered[j] = reordered[j], reordered[i]
				})
				// Ensure at least one swap if shuffle landed on identity.
				if slicesIdentical(sl, reordered) {
					reordered[0], reordered[len(reordered)-1] = reordered[len(reordered)-1], reordered[0]
				}
				cRe := cloneArgs(args)
				cRe[k] = reordered
				out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:reordered", k), Kind: "reordered", Args: cRe})
			}
			cEmptyArr := cloneArgs(args)
			cEmptyArr[k] = []any{}
			out = append(out, PerturbedCase{Name: fmt.Sprintf("%s:boundary-empty", k), Kind: "boundary", Args: cEmptyArr})
		}
	}

	return out
}

func inferSchemaType(props map[string]any, key string, val any) string {
	if props != nil {
		if pm, ok := props[key].(map[string]any); ok {
			if t, ok := pm["type"].(string); ok && t != "" {
				return t
			}
		}
	}
	switch val.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case int, int32, int64, float32, float64:
		return "number"
	case []any, []string:
		return "array"
	default:
		return ""
	}
}

func cloneArgs(m map[string]any) map[string]any {
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}

func flipSign(v any) any {
	switch n := v.(type) {
	case int:
		if n == 0 {
			return -1
		}
		return -n
	case int64:
		if n == 0 {
			return int64(-1)
		}
		return -n
	case float64:
		if n == 0 {
			return -1.0
		}
		return -n
	default:
		return -1
	}
}

func toAnySlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, true
	case []string:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out, true
	default:
		return nil, false
	}
}

func slicesIdentical(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if fmt.Sprint(a[i]) != fmt.Sprint(b[i]) {
			return false
		}
	}
	return true
}
