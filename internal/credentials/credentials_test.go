package credentials

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestFileStore(t *testing.T) {
	// Any use of the keychain fails the test.
	keyring.MockInitWithError(errors.New("the keychain was used"))
	dir := filepath.Join(t.TempDir(), "sparkle")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	if value, _, err := s.Get(TestKey); value != "" || err != nil {
		t.Errorf("an empty store has %q, %v", value, err)
	}
	path, err := s.Set(TestKey, "spk_test_1")
	if err != nil {
		t.Fatal(err)
	}
	if value, place, err := s.Get(TestKey); value != "spk_test_1" || place != path || err != nil {
		t.Errorf("got %q from %q, %v", value, place, err)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the file is %v, %v", info.Mode(), err)
	}

	first, err := s.Secret()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Secret(); again != first || err != nil {
		t.Errorf("the signing secret changed from %q to %q, %v", first, again, err)
	}

	if found, err := s.Delete(TestKey); !found || err != nil {
		t.Errorf("delete: %v, %v", found, err)
	}
	if found, err := s.Delete(TestKey); found || err != nil {
		t.Errorf("delete again: %v, %v", found, err)
	}
}

func TestKeychainStore(t *testing.T) {
	s := &Store{path: filepath.Join(t.TempDir(), "credentials.json"), keychain: true}

	// Saved while the keychain was unavailable, as over SSH.
	keyring.MockInitWithError(errors.New("locked"))
	if place, err := s.Set(TestKey, "spk_test_old"); place != s.path || err != nil {
		t.Fatalf("kept in %q, %v", place, err)
	}
	if value, _, err := s.Get(TestKey); value != "spk_test_old" || err != nil {
		t.Errorf("got %q, %v", value, err)
	}

	keyring.MockInit()
	if place, err := s.Set(TestKey, "spk_test_new"); place != "the OS keychain" || err != nil {
		t.Fatalf("kept in %q, %v", place, err)
	}
	if value, _, err := s.Get(TestKey); value != "spk_test_new" || err != nil {
		t.Errorf("got %q, %v", value, err)
	}
	if values, err := s.read(); len(values) != 0 || err != nil {
		t.Errorf("the file still holds %v, %v", values, err)
	}
	if found, err := s.Delete(TestKey); !found || err != nil {
		t.Errorf("delete: %v, %v", found, err)
	}
	if value, _, err := s.Get(TestKey); value != "" || err != nil {
		t.Errorf("after the delete, got %q, %v", value, err)
	}
}
