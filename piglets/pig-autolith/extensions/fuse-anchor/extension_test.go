package fuseanchor

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type wireEnv struct {
	Type     string          `json:"type"`
	Register json.RawMessage `json:"register,omitempty"`
	Ready    json.RawMessage `json:"ready,omitempty"`
	Shutdown json.RawMessage `json:"shutdown,omitempty"`
}

func readFrame(t *testing.T, conn net.Conn) wireEnv {
	t.Helper()
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	n := binary.BigEndian.Uint32(hdr[:])
	buf := make([]byte, n)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read frame body: %v", err)
	}
	var env wireEnv
	if err := json.Unmarshal(buf, &env); err != nil {
		t.Fatalf("unmarshal frame: %v", err)
	}
	return env
}

func writeFrame(t *testing.T, conn net.Conn, env wireEnv) {
	t.Helper()
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(data)))
	if _, err := conn.Write(hdr[:]); err != nil {
		t.Fatalf("write frame header: %v", err)
	}
	if _, err := conn.Write(data); err != nil {
		t.Fatalf("write frame body: %v", err)
	}
}

func TestFuseAnchorEmptyContract(t *testing.T) {
	hostConn, extConn := net.Pipe()
	ext := Extension()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ext.RunWithConn(extConn)
	}()

	regEnv := readFrame(t, hostConn)
	if regEnv.Type != "register" {
		t.Fatalf("expected register frame, got %q", regEnv.Type)
	}

	var reg struct {
		Name     string            `json:"name"`
		Tools    []json.RawMessage `json:"tools"`
		Commands []json.RawMessage `json:"commands"`
		Handlers []json.RawMessage `json:"handlers"`
	}
	if err := json.Unmarshal(regEnv.Register, &reg); err != nil {
		t.Fatalf("unmarshal register payload: %v", err)
	}
	if reg.Name != "fuse-anchor" {
		t.Fatalf("expected extension name %q, got %q", "fuse-anchor", reg.Name)
	}
	if len(reg.Tools) != 0 || len(reg.Commands) != 0 || len(reg.Handlers) != 0 {
		t.Fatalf("fuse-anchor must remain an empty Go factory, got tools=%d commands=%d handlers=%d",
			len(reg.Tools), len(reg.Commands), len(reg.Handlers))
	}

	readyPayload, _ := json.Marshal(map[string]any{
		"cwd": t.TempDir(), "mode": "tui", "width": 120, "height": 40,
		"state": map[string]any{"hasUI": false},
	})
	writeFrame(t, hostConn, wireEnv{Type: "ready", Ready: readyPayload})

	shutdownPayload, _ := json.Marshal(map[string]any{"reason": "done"})
	writeFrame(t, hostConn, wireEnv{Type: "shutdown", Shutdown: shutdownPayload})
	_ = hostConn.Close()
	_ = extConn.Close()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RunWithConn returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for fuse-anchor shutdown")
	}
}

func TestBridgeArtifactsAndMissingRuntimeDiagnostics(t *testing.T) {
	asdPath := filepath.Join("..", "autolith-bridge", "autolith-bridge.asd")
	asdRaw, err := os.ReadFile(asdPath)
	if err != nil {
		t.Fatalf("read autolith-bridge.asd: %v", err)
	}
	asd := string(asdRaw)
	if !strings.Contains(asd, `(asdf:defsystem "autolith-bridge"`) || !strings.Contains(asd, `:depends-on ("pig-sdk")`) {
		t.Fatalf("unexpected autolith-bridge.asd content: %q", asd)
	}

	lispPath := filepath.Join("..", "autolith-bridge", "autolith-bridge.lisp")
	lispRaw, err := os.ReadFile(lispPath)
	if err != nil {
		t.Fatalf("read autolith-bridge.lisp: %v", err)
	}
	lisp := string(lispRaw)
	for _, required := range []string{
		`(:tool "autolith_job"`,
		`(:tool "autolith_session"`,
		`(:command "autolith"`,
		`Autolith exited with status ~D and wrote no result.`,
		`Autolith ~A exited with status ~D.`,
		`(defun autolith-cli-style`,
		`(defun job-mode-for-version`,
		`(defun autolith-job-mode`,
		`(defun run-autolith-job-scripted`,
	} {
		if !strings.Contains(lisp, required) {
			t.Fatalf("autolith-bridge.lisp missing expected contract/diagnostic %q", required)
		}
	}

	sbclScriptPath := filepath.Join("..", "..", "..", "..", "scripts", "install-sbcl-linux.sh")
	sbclRaw, err := os.ReadFile(sbclScriptPath)
	if err != nil {
		t.Fatalf("read install-sbcl-linux.sh: %v", err)
	}
	sbcl := string(sbclRaw)
	if !strings.Contains(sbcl, "version=2.6.9") ||
		!strings.Contains(sbcl, "sha=39fac28407405841003e4c2abfbe0d96abd93b7701e8b61cdd35e713943b46d6") ||
		!strings.Contains(sbcl, "sha256sum -c -") {
		t.Fatalf("install-sbcl-linux.sh missing pinned SBCL 2.6.9 checksum verification")
	}
}
