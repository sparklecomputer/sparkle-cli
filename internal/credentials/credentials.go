// Package credentials keeps the CLI's API keys and webhook signing secret: in the OS keychain, or in a
// file only the user can read where there is none.
package credentials

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/zalando/go-keyring"
)

// What a Store keeps.
const (
	TestKey       = "test-api-key"
	LiveKey       = "live-api-key"
	WebhookSecret = "webhook-secret"
)

const service = "sparkle-cli"

// Store keeps named secrets.
type Store struct {
	path     string
	keychain bool
}

// Open returns the user's store. With dir set, it keeps everything in a file there and never touches
// the keychain.
func Open(dir string) (*Store, error) {
	if dir != "" {
		return &Store{path: filepath.Join(dir, "credentials.json")}, nil
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("find the configuration folder: %w", err)
	}
	return &Store{path: filepath.Join(config, "sparkle-cli", "credentials.json"), keychain: true}, nil
}

// Get returns a secret and where it is kept, or an empty one when there is none.
func (s *Store) Get(name string) (value, place string, err error) {
	var keychainErr error
	if s.keychain {
		value, keychainErr = keyring.Get(service, name)
		if keychainErr == nil {
			return value, "the OS keychain", nil
		}
	}
	values, err := s.read()
	if err != nil {
		return "", "", err
	}
	if values[name] != "" {
		return values[name], s.path, nil
	}
	return "", "", realKeychainError("read", keychainErr)
}

// Set keeps a secret and returns where.
func (s *Store) Set(name, value string) (place string, err error) {
	if s.keychain && keyring.Set(service, name, value) == nil {
		// Left in the file, an older value would come back once the keychain is unavailable.
		return "the OS keychain", s.deleteFromFile(name)
	}
	values, err := s.read()
	if err != nil {
		return "", err
	}
	values[name] = value
	return s.path, s.write(values)
}

// Delete forgets a secret, wherever it is kept, and reports whether there was one.
func (s *Store) Delete(name string) (bool, error) {
	value, _, err := s.Get(name)
	if err != nil || value == "" {
		return false, err
	}
	if err := s.deleteFromFile(name); err != nil {
		return false, err
	}
	if s.keychain {
		if err := realKeychainError("delete from", keyring.Delete(service, name)); err != nil {
			return false, err
		}
	}
	return true, nil
}

// realKeychainError drops the errors that mean there is nothing in the keychain: nothing by that name,
// or on Linux, where a desktop has to provide one, no keychain at all.
func realKeychainError(action string, err error) error {
	if err == nil || errors.Is(err, keyring.ErrNotFound) || runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return nil
	}
	return fmt.Errorf("%s the OS keychain: %w", action, err)
}

// Secret returns the webhook signing secret, making one the first time.
func (s *Store) Secret() (string, error) {
	value, _, err := s.Get(WebhookSecret)
	if err != nil || value != "" {
		return value, err
	}
	random := make([]byte, 20)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	value = "whsec_" + hex.EncodeToString(random)
	_, err = s.Set(WebhookSecret, value)
	return value, err
}

func (s *Store) deleteFromFile(name string) error {
	values, err := s.read()
	if err != nil || values[name] == "" {
		return err
	}
	delete(values, name)
	return s.write(values)
}

func (s *Store) read() (map[string]string, error) {
	values := map[string]string{}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &values); err != nil {
		return nil, fmt.Errorf("%s is damaged, delete it and log in again: %w", s.path, err)
	}
	return values, nil
}

func (s *Store) write(values map[string]string) error {
	b, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A new file, which is created readable by its owner alone, in place of one that might not be.
	f, err := os.CreateTemp(dir, "credentials-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), s.path)
}
