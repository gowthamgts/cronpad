package secrets

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const keyFileName = "encryption.key"

// FileKeyPath returns the path to the auto-managed encryption key file beside the control database.
func FileKeyPath(dbPath string) (string, error) {
	if dbPath == "" || dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:") {
		return "", fmt.Errorf("cannot use a file-backed encryption key with an in-memory database; set secrets.encryption_key")
	}
	return filepath.Join(filepath.Dir(dbPath), keyFileName), nil
}

// ReadFileKey reads and validates an existing key file beside dbPath.
// Returns ("", path, false, nil) if the file does not exist.
func ReadFileKey(dbPath string) (string, string, bool, error) {
	path, err := FileKeyPath(dbPath)
	if err != nil {
		return "", "", false, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", path, false, nil
	}
	if err != nil {
		return "", path, false, fmt.Errorf("read encryption key file %s: %w", path, err)
	}
	key := strings.TrimSpace(string(raw))
	b, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(b) != 32 {
		return "", path, false, fmt.Errorf("encryption key file %s must contain 32 base64 encoded bytes", path)
	}
	return key, path, true, nil
}

// EnsureFileKey loads the auto-managed encryption key beside dbPath, or creates one
// atomically with 0600 permissions on first boot.
func EnsureFileKey(dbPath string) (key, path string, created bool, err error) {
	key, path, exists, err := ReadFileKey(dbPath)
	if err != nil {
		return "", path, false, err
	}
	if exists {
		return key, path, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", path, false, fmt.Errorf("create encryption key directory: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", path, false, fmt.Errorf("generate encryption key: %w", err)
	}
	key = base64.StdEncoding.EncodeToString(raw)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		// Another process created the file concurrently; read it back.
		key, path, _, err = ReadFileKey(dbPath)
		return key, path, false, err
	}
	if err != nil {
		return "", path, false, fmt.Errorf("create encryption key file %s: %w", path, err)
	}
	_, writeErr := f.WriteString(key + "\n")
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return "", path, false, fmt.Errorf("write encryption key file %s: %w", path, writeErr)
	}
	if syncErr != nil {
		_ = os.Remove(path)
		return "", path, false, fmt.Errorf("sync encryption key file %s: %w", path, syncErr)
	}
	if closeErr != nil {
		return "", path, false, fmt.Errorf("close encryption key file %s: %w", path, closeErr)
	}
	return key, path, true, nil
}
