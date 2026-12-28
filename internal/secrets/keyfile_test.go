package secrets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureFileKeyCreatesAndReloads(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nested", "cronpad.db")
	key1, path1, created1, err := EnsureFileKey(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !created1 || path1 != filepath.Join(filepath.Dir(dbPath), "encryption.key") {
		t.Fatalf("created=%v path=%s", created1, path1)
	}
	info, err := os.Stat(path1)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode=%o, want 0600", info.Mode().Perm())
	}
	if _, err := New(key1, nil); err != nil {
		t.Fatalf("generated key invalid: %v", err)
	}
	key2, path2, created2, err := EnsureFileKey(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if created2 || path2 != path1 || key2 != key1 {
		t.Fatalf("reload mismatch: created=%v key1=%q key2=%q", created2, key1, key2)
	}
}

func TestEnsureFileKeyRejectsCorruptFileAndMemoryDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cronpad.db")
	if err := os.WriteFile(filepath.Join(filepath.Dir(dbPath), "encryption.key"), []byte("not-valid-base64\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := EnsureFileKey(dbPath); err == nil {
		t.Fatal("expected error for corrupt key file")
	}
	if _, _, _, err := EnsureFileKey(":memory:"); err == nil {
		t.Fatal("expected error for in-memory database")
	}
}
