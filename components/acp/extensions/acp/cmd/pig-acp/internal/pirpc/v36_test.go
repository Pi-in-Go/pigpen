package pirpc

import (
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestJSONLFramingU2028(t *testing.T) {
	r, w := io.Pipe()
	proc := NewProcess(nopWriteCloser{}, r, func() {})
	var mu sync.Mutex
	var events []map[string]any
	proc.OnEvent(func(e map[string]any) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	})
	text := "before\u2028middle\u2029after"
	b, _ := json.Marshal(map[string]any{"type": "probe", "text": text})
	// Split the line into small chunks so multi-byte characters cross chunk boundaries.
	for i := 0; i < len(b); i += 3 {
		end := i + 3
		if end > len(b) {
			end = len(b)
		}
		if _, err := w.Write(b[i:end]); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = w.Write([]byte("\r\n{\"type\":\"last\"}"))
	_ = w.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0]["text"] != text || events[1]["type"] != "last" {
		t.Fatalf("events = %#v", events)
	}
}

func TestEarlyEventsWaitForFirstListener(t *testing.T) {
	r, w := io.Pipe()
	proc := NewProcess(nopWriteCloser{}, r, func() {})
	for i := 1; i <= 2; i++ {
		b, _ := json.Marshal(map[string]any{"type": "message_end", "n": i})
		_, _ = w.Write(append(b, '\n'))
	}
	time.Sleep(20 * time.Millisecond)
	var mu sync.Mutex
	var events []map[string]any
	proc.OnEvent(func(e map[string]any) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	})
	b, _ := json.Marshal(map[string]any{"type": "message_end", "n": 3})
	_, _ = w.Write(append(b, '\n'))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	var got []any
	for _, e := range events {
		got = append(got, e["n"])
	}
	if len(got) != 3 || got[0] != 1.0 || got[1] != 2.0 || got[2] != 3.0 {
		t.Fatalf("events = %#v", events)
	}
	_ = w.Close()
}

func TestPromptDisposition(t *testing.T) {
	for data, want := range map[string]string{
		`{"disposition":"handled"}`: "handled",
		`{"disposition":"started"}`: "started",
		`{"disposition":"queued"}`:  "queued",
		`{"disposition":"unknown"}`: "",
		`{}`:                        "",
	} {
		c := newFakeChild()
		type res struct {
			d   string
			err error
		}
		done := make(chan res, 1)
		go func() {
			d, err := c.proc.Prompt("hello", nil)
			done <- res{d, err}
		}()
		sent := c.sent(t, 0)
		c.send(map[string]any{"type": "response", "id": sent["id"], "command": "prompt", "success": true, "data": json.RawMessage(data)})
		r := <-done
		if r.err != nil || r.d != want {
			t.Errorf("%s: got %q, %v", data, r.d, r.err)
		}
	}
}

func TestSteerAndClearQueueRequests(t *testing.T) {
	var got []map[string]any
	p := &Process{requestFn: func(cmd map[string]any, _ time.Duration) (Response, error) {
		got = append(got, cmd)
		return Response{Success: true}, nil
	}}
	if err := p.Steer("go", nil); err != nil {
		t.Fatal(err)
	}
	clearDone := p.StartClearQueue()
	<-clearDone
	if len(got) != 2 || got[0]["type"] != "steer" || got[1]["type"] != "clear_queue" {
		t.Fatalf("commands = %v", got)
	}
	if imgs, ok := got[0]["images"].([]map[string]any); !ok || len(imgs) != 0 {
		t.Errorf("images = %v", got[0]["images"])
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

var _ = strings.TrimSpace
