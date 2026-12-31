package ask_user_question

import "testing"

func TestPrepareQuestionArguments(t *testing.T) {
	question := map[string]any{
		"question": "Which format?", "header": "Format",
		"options": []any{map[string]any{"label": "TOML", "description": "toml"}, map[string]any{"label": "YAML", "description": "yaml"}},
	}
	wellFormed := map[string]any{"questions": []any{question}}
	t.Run("returns well-formed arguments unchanged", func(t *testing.T) {
		out, _ := prepareQuestionArguments(wellFormed)
		eq(t, out, wellFormed, "out")
	})
	t.Run("decodes stringified questions, questions items, options, and option items", func(t *testing.T) {
		encoded := `[{"question":"Which format?","header":"Format","options":"[{\"label\":\"TOML\",\"description\":\"toml\"},{\"label\":\"YAML\",\"description\":\"yaml\"}]"}]`
		out, _ := prepareQuestionArguments(map[string]any{"questions": encoded})
		eq(t, out["questions"], wellFormed["questions"], "both levels")
		itemEncoded := map[string]any{"questions": []any{`{"question":"Which format?","header":"Format","options":[{"label":"TOML","description":"toml"},{"label":"YAML","description":"yaml"}]}`}}
		out, _ = prepareQuestionArguments(itemEncoded)
		eq(t, out["questions"], wellFormed["questions"], "item")
		optEncoded := map[string]any{"questions": []any{map[string]any{
			"question": "Which format?", "header": "Format",
			"options": []any{`{"label":"TOML","description":"toml"}`, map[string]any{"label": "YAML", "description": "yaml"}},
		}}}
		out, _ = prepareQuestionArguments(optEncoded)
		eq(t, out["questions"], wellFormed["questions"], "options")
	})
	t.Run("leaves malformed shapes untouched", func(t *testing.T) {
		for _, raw := range []map[string]any{
			{"questions": "[{not json"},
			{"questions": `{"question":"not an array"}`},
			{"questions": []any{"just some text"}},
		} {
			out, _ := prepareQuestionArguments(raw)
			eq(t, out, raw, "unchanged")
		}
	})
}
