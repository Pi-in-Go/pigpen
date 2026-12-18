package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContentAddressedCacheInvalidation(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.WriteFile(filepath.Join(srcDir, "a.go"), []byte("package a\n"), 0o644)

	digests1, err := HashDir(srcDir, []string{".go"})
	if err != nil {
		t.Fatal(err)
	}
	key1 := CacheKey(KeyInputs{
		UpstreamRev:   "abc123",
		SourceDigests: digests1,
		BinaryDigest:  "bin1",
		SDKVersion:    "v0.9.5",
	})

	store := NewStore(filepath.Join(dir, "cache"))
	if _, ok := store.Lookup(key1); ok {
		t.Fatalf("expected cache miss before Store")
	}
	if err := store.Store(key1, map[string]any{"passed": true}, map[string]string{"repo": "demo"}); err != nil {
		t.Fatalf("Store: %v", err)
	}
	if e, ok := store.Lookup(key1); !ok || e.Key != key1 {
		t.Fatalf("expected cache hit for key1")
	}

	// Mutate any input -> automatic invalidation via new key!
	_ = os.WriteFile(filepath.Join(srcDir, "a.go"), []byte("package a // changed\n"), 0o644)
	digests2, _ := HashDir(srcDir, []string{".go"})
	key2 := CacheKey(KeyInputs{
		UpstreamRev:   "abc123",
		SourceDigests: digests2,
		BinaryDigest:  "bin1",
		SDKVersion:    "v0.9.5",
	})
	if key2 == key1 {
		t.Fatalf("expected different cache key after source change")
	}
	if _, ok := store.Lookup(key2); ok {
		t.Fatalf("expected cache miss for mutated key2")
	}
}
