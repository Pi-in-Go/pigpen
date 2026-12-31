package pi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// MetadataStore persists host-owned session metadata (read/archive flags) under
// <ahpDir>/metadata/session/<sha256(id)>/<key>.json, isolated from Pi's JSONL sessions.
type MetadataStore struct{ root string }

// NewMetadataStore creates the metadata store rooted at ahpDir.
func NewMetadataStore(ahpDir string) (*MetadataStore, error) {
	if ahpDir == "" {
		return nil, errors.New("metadata needs an explicit AHP directory")
	}
	return &MetadataStore{root: filepath.Join(ahpDir, "metadata", "session")}, nil
}

func validMetadataKey(key string) bool { return key == "read" || key == "archive" }

func (m *MetadataStore) dir(id string) (string, error) {
	if m == nil {
		return "", errors.New("metadata store is not configured")
	}
	if id == "" {
		return "", errors.New("metadata needs an ID")
	}
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(m.root, hex.EncodeToString(sum[:])), nil
}

func (m *MetadataStore) path(id, key string) (string, error) {
	if !validMetadataKey(key) {
		return "", fmt.Errorf("unknown metadata key: session/%s", key)
	}
	dir, err := m.dir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, key+".json"), nil
}

// SessionFlag reports a persisted session flag; missing or malformed metadata is false.
func (m *MetadataStore) SessionFlag(id, key string) bool {
	path, err := m.path(id, key)
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var record struct {
		Namespace string `json:"namespace"`
		ID        string `json:"id"`
		Key       string `json:"key"`
		Value     *bool  `json:"value"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return false
	}
	if record.Namespace != "session" || record.ID != id || record.Key != key || record.Value == nil {
		return false
	}
	return *record.Value
}

// SessionFlags returns both persisted session flags.
func (m *MetadataStore) SessionFlags(id string) (read, archive bool) {
	return m.SessionFlag(id, "read"), m.SessionFlag(id, "archive")
}

// SetSessionFlag atomically persists a session flag. A nil store is a no-op (in-memory only).
func (m *MetadataStore) SetSessionFlag(id, key string, value bool) error {
	if m == nil {
		return nil
	}
	path, err := m.path(id, key)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]any{"namespace": "session", "id": id, "key": key, "value": value})
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, key+".json.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// DeleteSession removes every metadata record for a session.
func (m *MetadataStore) DeleteSession(id string) error {
	if m == nil {
		return nil
	}
	dir, err := m.dir(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}
