package pi_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/agent-host-protocol/clients/go/ahptypes"

	"github.com/MichaelKinsy/pigpen/ahp/internal/pi"
	"github.com/MichaelKinsy/pigpen/ahp/internal/testkit"
	"github.com/MichaelKinsy/pigpen/ahp/internal/wire"
)

func TestMetadataStorePersistsSessionFlags(t *testing.T) {
	dir := t.TempDir()
	a, err := pi.NewMetadataStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := "session-1"
	if a.SessionFlag(id, "read") || a.SessionFlag(id, "archive") {
		t.Fatal("defaults must be false")
	}
	if err := a.SetSessionFlag(id, "read", true); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSessionFlag(id, "archive", true); err != nil {
		t.Fatal(err)
	}
	b, _ := pi.NewMetadataStore(dir)
	if !b.SessionFlag(id, "read") || !b.SessionFlag(id, "archive") {
		t.Fatal("flags must persist across store instances")
	}
	// A recreation only clears the flag it sets.
	if err := b.SetSessionFlag(id, "read", false); err != nil {
		t.Fatal(err)
	}
	if a.SessionFlag(id, "read") || !a.SessionFlag(id, "archive") {
		t.Fatal("flags must be independent")
	}
	if err := a.SetSessionFlag(id, "unknown", true); err == nil {
		t.Fatal("unknown keys must be refused")
	}
	if err := a.DeleteSession(id); err != nil {
		t.Fatal(err)
	}
	if a.SessionFlag(id, "archive") {
		t.Fatal("deleted metadata must be gone")
	}
}

func TestMetadataStoreMalformedRecordFallsBackFalse(t *testing.T) {
	dir := t.TempDir()
	m, _ := pi.NewMetadataStore(dir)
	id := "bad-session"
	if err := m.SetSessionFlag(id, "read", true); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "metadata", "session", "*", "read.json"))
	if len(matches) != 1 {
		t.Fatalf("records = %v", matches)
	}
	if err := os.WriteFile(matches[0], []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.SessionFlag(id, "read") {
		t.Fatal("malformed metadata must read as false")
	}
}

func TestColdArchiveDoesNotMaterializeAndHydratesTheFlag(t *testing.T) {
	root := t.TempDir()
	workspace := t.TempDir()
	id := newID()
	writeSession(t, root, id, workspace, false)
	metadata, _ := pi.NewMetadataStore(t.TempDir())
	starts := 0
	h := startHarness(t, harnessOptions{
		sessionRoot: root, workingDir: workspace, metadata: metadata,
		createBackend: func(*pi.LiveSession) (pi.Backend, error) {
			starts++
			return nil, errors.New("metadata actions must not start an agent")
		},
	})
	client := testkit.Connect(t, h.host)
	t.Cleanup(client.Close)
	client.Initialize(nextClientID(), nil)
	client.Subscribe(wire.RootChannel)
	session, chat := wire.SessionURI(id), wire.ChatURI(id)

	client.Dispatch(session, obj{"type": "session/isArchivedChanged", "isArchived": true})
	client.Ping()
	if !metadata.SessionFlag(id, "archive") || metadata.SessionFlag(id, "read") {
		t.Fatal("archive flag was not persisted, or read changed with it")
	}
	if h.host.Store().Has(session) || h.host.Store().Has(chat) {
		t.Fatal("a cold archive must not materialize the session or its chat")
	}
	if starts != 0 {
		t.Fatal("a cold archive must not start an agent")
	}
	var listed struct {
		Items []struct {
			Resource string
			Status   ahptypes.SessionStatus
		}
	}
	client.Decode(client.Must("listSessions", obj{"channel": wire.RootChannel}), &listed)
	if len(listed.Items) != 1 || listed.Items[0].Resource != session ||
		listed.Items[0].Status != ahptypes.SessionStatusIdle|ahptypes.SessionStatusIsArchived {
		t.Fatalf("listed = %+v", listed.Items)
	}

	sub := client.Subscribe(session)
	if sub.Snapshot == nil {
		t.Fatal("no snapshot")
	}
	var state ahptypes.SessionState
	if err := json.Unmarshal([]byte(testkit.JSON(t, sub.Snapshot.State)), &state); err != nil {
		t.Fatal(err)
	}
	if state.Status != ahptypes.SessionStatusIdle|ahptypes.SessionStatusIsArchived {
		t.Fatalf("hydrated session status = %d", state.Status)
	}
	if starts != 0 {
		t.Fatal("hydrating history for metadata must not start an agent")
	}

	// A live read toggle then persists and mirrors to the chat through one identity.
	client.Dispatch(session, obj{"type": "session/isReadChanged", "isRead": true})
	client.Ping()
	if !metadata.SessionFlag(id, "read") {
		t.Fatal("live read flag was not persisted")
	}
	if got := h.host.Store().Chat(chat); got == nil || got.Status&ahptypes.SessionStatusIsRead == 0 {
		t.Fatalf("chat status = %+v", got)
	}
}

var _ = testkit.Timeout
