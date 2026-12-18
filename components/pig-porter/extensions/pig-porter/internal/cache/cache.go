// Package cache implements a content-addressed incremental evidence cache
// keyed on upstream revision, source digests, binary digest, SDK version, and
// suite/fixture digests so any input change automatically invalidates cached results.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// KeyInputs holds all content-addressed inputs hashed into a CacheKey.
type KeyInputs struct {
	UpstreamRev   string            `json:"upstreamRev,omitempty"`
	SourceDigests map[string]string `json:"sourceDigests,omitempty"`
	BinaryDigest  string            `json:"binaryDigest,omitempty"`
	SDKVersion    string            `json:"sdkVersion,omitempty"`
	SuiteDigests  map[string]string `json:"suiteDigests,omitempty"`
}

// CacheKey computes a deterministic SHA-256 hex digest over all fields of in.
// Changing any input (upstream rev, any source file, binary, SDK version, or suite/fixture)
// produces a distinct CacheKey, automatically invalidating stale cache entries.
func CacheKey(in KeyInputs) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "upstream=%s\n", strings.TrimSpace(in.UpstreamRev))
	_, _ = fmt.Fprintf(h, "binary=%s\n", strings.TrimSpace(in.BinaryDigest))
	_, _ = fmt.Fprintf(h, "sdk=%s\n", strings.TrimSpace(in.SDKVersion))
	writeSortedMap(h, "src", in.SourceDigests)
	writeSortedMap(h, "suite", in.SuiteDigests)
	return hex.EncodeToString(h.Sum(nil))
}

func writeSortedMap(w io.Writer, label string, m map[string]string) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(w, "%s:%s=%s\n", label, k, m[k])
	}
}

// HashFile returns the SHA-256 hex digest of the file at path.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashDir hashes all regular files under dir matching exts (or all files if exts is empty).
func HashDir(dir string, exts []string) (map[string]string, error) {
	extSet := make(map[string]bool, len(exts))
	for _, e := range exts {
		extSet[strings.ToLower(e)] = true
	}
	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(extSet) > 0 && !extSet[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		sum, err := HashFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			rel = path
		}
		out[filepath.ToSlash(rel)] = sum
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Entry is a cached verification evidence record stored on disk.
type Entry struct {
	Key       string            `json:"key"`
	CreatedAt time.Time         `json:"createdAt"`
	Meta      map[string]string `json:"meta,omitempty"`
	Payload   json.RawMessage   `json:"payload"`
}

// Store is a directory-backed content-addressed evidence cache.
type Store struct {
	Dir string
}

// NewStore returns a Store rooted at dir.
func NewStore(dir string) *Store {
	return &Store{Dir: dir}
}

// Lookup returns the cached Entry for key if present and valid JSON.
func (s *Store) Lookup(key string) (*Entry, bool) {
	if s == nil || strings.TrimSpace(s.Dir) == "" || !isValidKey(key) {
		return nil, false
	}
	raw, err := os.ReadFile(s.entryPath(key))
	if err != nil {
		return nil, false
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, false
	}
	if e.Key != key {
		return nil, false
	}
	return &e, true
}

// Store writes payload under key atomically (write temp file + rename).
func (s *Store) Store(key string, payload any, meta map[string]string) error {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return fmt.Errorf("cache: store dir is empty")
	}
	if !isValidKey(key) {
		return fmt.Errorf("cache: invalid key %q", key)
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return fmt.Errorf("cache: mkdir %q: %w", s.Dir, err)
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("cache: marshal payload: %w", err)
	}
	e := Entry{
		Key:       key,
		CreatedAt: time.Now().UTC(),
		Meta:      meta,
		Payload:   rawPayload,
	}
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return fmt.Errorf("cache: marshal entry: %w", err)
	}
	target := s.entryPath(key)
	tmp, err := os.CreateTemp(s.Dir, ".cache-tmp-*")
	if err != nil {
		return fmt.Errorf("cache: create temp: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, target)
}

func (s *Store) entryPath(key string) string {
	return filepath.Join(s.Dir, key+".json")
}

func isValidKey(key string) bool {
	if len(key) < 16 || len(key) > 128 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
