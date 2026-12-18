package delivery

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestBudgetManager_PassThroughAndTruncationAndQuery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "delivery")
	mgr := NewBudgetManager(dir, DefaultMaxBytes)

	// 1. Payload <= 32 KiB passes through untouched.
	small := `{"ok":true,"msg":"hello"}`
	resSmall := mgr.Budget("small-1", small)
	if resSmall.Truncated || resSmall.Payload != small {
		t.Fatalf("expected small payload pass-through, got %+v", resSmall)
	}

	// 2. Payload > 32 KiB is persisted and returns truncated JSON summary.
	type entry struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	items := make([]entry, 0, 220)
	pad := strings.Repeat("a", 180)
	for i := 0; i < 220; i++ {
		st := "pass"
		if i%10 == 0 {
			st = "fail"
		}
		items = append(items, entry{
			ID:     fmt.Sprintf("case-%03d", i),
			Status: st,
			Detail: fmt.Sprintf("detail/%d %s", i, pad),
		})
	}
	bigObj := map[string]any{
		"suite": "demo",
		"meta":  map[string]any{"a/b~c": "tilde-slash-ok"},
		"cases": items,
	}
	raw, err := json.Marshal(bigObj)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= DefaultMaxBytes {
		t.Fatalf("expected payload > %d bytes, got %d", DefaultMaxBytes, len(raw))
	}

	resBig := mgr.Budget("", string(raw))
	if !resBig.Truncated || resBig.ResultID == "" || resBig.TotalBytes != len(raw) {
		t.Fatalf("expected truncated summary, got %+v", resBig)
	}
	if len(resBig.Payload) > DefaultMaxBytes {
		t.Fatalf("summary payload %d exceeds budget %d", len(resBig.Payload), DefaultMaxBytes)
	}
	if !strings.Contains(resBig.Payload, "porter_result") {
		t.Fatalf("expected hint mentioning porter_result in summary: %s", resBig.Payload)
	}

	// 3. RFC 6901 JSON Pointer traversal including ~1 and ~0 unescaping.
	gotEsc, err := mgr.Query(resBig.ResultID, "/meta/a~1b~0c", "", 0, 0)
	if err != nil || gotEsc != "tilde-slash-ok" {
		t.Fatalf("escaped JSON pointer query = (%q, %v)", gotEsc, err)
	}
	gotItem, err := mgr.Query(resBig.ResultID, "/cases/15/id", "", 0, 0)
	if err != nil || gotItem != "case-015" {
		t.Fatalf("array item pointer query = (%q, %v)", gotItem, err)
	}

	// 4. Match filtering + offset/limit on JSON array.
	gotFailSlice, err := mgr.Query(resBig.ResultID, "/cases", "status=fail", 1, 2)
	if err != nil {
		t.Fatalf("array match+slice query: %v", err)
	}
	if !strings.Contains(gotFailSlice, "case-010") || !strings.Contains(gotFailSlice, "case-020") || strings.Contains(gotFailSlice, "case-000") || strings.Contains(gotFailSlice, "case-030") {
		t.Fatalf("unexpected array slice result:\n%s", gotFailSlice)
	}

	// 5. Text payload match filtering and byte offset/limit slicing.
	var lines []string
	for i := 0; i < 1500; i++ {
		tag := "INFO"
		if i == 777 {
			tag = "NEEDLE"
		}
		lines = append(lines, fmt.Sprintf("line-%04d %s %s", i, tag, strings.Repeat("z", 30)))
	}
	textPayload := strings.Join(lines, "\n")
	resText := mgr.Budget("text-big", textPayload)
	if !resText.Truncated {
		t.Fatalf("expected text payload truncation")
	}
	matchedLine, err := mgr.Query("text-big", "", "NEEDLE", 0, 0)
	if err != nil || !strings.Contains(matchedLine, "line-0777 NEEDLE") || strings.Contains(matchedLine, "line-0776") {
		t.Fatalf("text match query = (%q, %v)", matchedLine, err)
	}
	byteSlice, err := mgr.Query("text-big", "", "", 10, 25)
	if err != nil || byteSlice != textPayload[10:35] {
		t.Fatalf("text byte slice = (%q, %v), want %q", byteSlice, err, textPayload[10:35])
	}

	// 6. Path traversal resultId rejection.
	if _, err := mgr.Query("../evil", "", "", 0, 0); err == nil {
		t.Fatalf("expected error on path traversal resultId")
	}
}
