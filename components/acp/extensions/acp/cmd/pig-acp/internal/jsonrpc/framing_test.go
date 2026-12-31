package jsonrpc

import (
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReadLineSplitsOnlyOnNewline(t *testing.T) {
	r, w := io.Pipe()
	var mu sync.Mutex
	var methods []string
	c := New(r, io.Discard, func(req *Request) (any, error) {
		mu.Lock()
		methods = append(methods, req.Method)
		mu.Unlock()
		return map[string]any{}, nil
	})
	msg := `{"jsonrpc":"2.0","id":1,"method":"test/\u2028method","params":{"text":"a\u2029b"}}`
	_, _ = w.Write([]byte(msg + "\n"))
	_ = w.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(methods)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 1 || !strings.Contains(methods[0], "\u2028") {
		t.Fatalf("methods = %q", methods)
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Error("connection did not end")
	}
}
