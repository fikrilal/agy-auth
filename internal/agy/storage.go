package agy

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/fikrilal/agy-auth/internal/backup"
	keyring "github.com/zalando/go-keyring"
)

const (
	KeyringService = "gemini"
	KeyringUser    = "antigravity"

	unifiedKeyringUser = "antigravity-unified"
	keyringTimeout     = 5 * time.Second
)

var (
	ErrNoCredentials = errors.New("no Antigravity credentials found")
	ErrBackup        = errors.New("credential backup failed")
)

// Storage reads and writes the credential document agy itself uses.
//
// agy prefers the OS keyring and falls back to a plain file when the keyring is
// unavailable. agy-auth mirrors writes to both locations so switching works in
// desktop and headless environments.
type Storage struct {
	Service string
	// User is the initial keyring account when configured explicitly. Callers
	// should read the active slot via KeyringAccount() so lazy macOS selection
	// is respected consistently across reads, writes, and deletes.
	User            string
	FilePath        string
	DesktopFilePath string
	SettingsPath    string
	NoKeyring       bool
	Backup          *backup.Store

	userOnce     sync.Once
	resolvedUser string
	resolveUser  func() string

	probeMu   sync.Mutex
	hasProbed bool
	probedVal string
	probedErr error
}

func DefaultStorage() *Storage {
	tokenFile := defaultTokenFilePath()
	override := strings.TrimSpace(os.Getenv("AGY_AUTH_UNIFIED"))
	storage := &Storage{
		Service:         KeyringService,
		FilePath:        tokenFile,
		DesktopFilePath: defaultDesktopTokenFilePath(),
		SettingsPath:    defaultSettingsFilePath(tokenFile),
		NoKeyring:       os.Getenv("AGY_AUTH_STORAGE") == "file",
	}
	if override == "1" || override == "0" || runtime.GOOS != "darwin" {
		storage.User = selectKeyringUser(runtime.GOOS, override, false, nil)
	} else {
		storage.resolveUser = func() string {
			return selectKeyringUser(runtime.GOOS, override, storage.KeyringAvailable(), storage.probeUnifiedKeyring)
		}
	}
	return storage
}

func (s *Storage) probeUnifiedKeyring() error {
	service := s.Service
	if service == "" {
		service = KeyringService
	}
	value, err := keyringGet(service, unifiedKeyringUser)
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNoCredentials
	}
	// Cache the probed result once for the first readKeyring() call so macOS
	// auto mode does not pay a duplicate Keychain read/prompt/timeout.
	s.probeMu.Lock()
	s.hasProbed = true
	s.probedVal = value
	s.probedErr = err
	s.probeMu.Unlock()
	return err
}

func (s *Storage) consumeProbedKeyring(account string) (string, error, bool) {
	if account != unifiedKeyringUser {
		return "", nil, false
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	if !s.hasProbed {
		return "", nil, false
	}
	val, err := s.probedVal, s.probedErr
	s.hasProbed = false
	s.probedVal = ""
	s.probedErr = nil
	return val, err, true
}

func (s *Storage) clearProbedKeyring() {
	s.probeMu.Lock()
	s.hasProbed = false
	s.probedVal = ""
	s.probedErr = nil
	s.probeMu.Unlock()
}

// KeyringAccount returns the selected OS keyring account name for this Storage,
// resolving at most once so reads, writes, and deletes always target the same
// slot while commands that never touch the keyring avoid probing.
func (s *Storage) KeyringAccount() string {
	if s == nil {
		return KeyringUser
	}
	s.userOnce.Do(func() {
		if s.User != "" {
			s.resolvedUser = s.User
			return
		}
		if s.resolveUser != nil {
			s.resolvedUser = s.resolveUser()
		}
		if s.resolvedUser == "" {
			s.resolvedUser = KeyringUser
		}
	})
	return s.resolvedUser
}

// Select a single slot per invocation so reads, writes, and deletes agree.
func selectKeyringUser(goos, override string, available bool, probeUnified func() error) string {
	switch strings.TrimSpace(override) {
	case "1":
		return unifiedKeyringUser
	case "0":
		return KeyringUser
	}
	if goos == "darwin" && available && probeUnified != nil {
		// An inaccessible slot may still be the one agy reads. Only a definite
		// miss permits falling back to the legacy slot.
		if err := probeUnified(); !errors.Is(err, ErrNoCredentials) {
			return unifiedKeyringUser
		}
	}
	return KeyringUser
}

func defaultTokenFilePath() string {
	if override := os.Getenv("AGY_AUTH_AGY_TOKEN_FILE"); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".gemini", "antigravity-cli", "antigravity-oauth-token")
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

// defaultDesktopTokenFilePath resolves the standalone file fallback used by
// Antigravity Desktop's embedded language_server. When AGY_AUTH_AGY_TOKEN_FILE
// is overridden without AGY_AUTH_DESKTOP_TOKEN_FILE, it returns empty so
// isolated CLI testing does not touch the user's real home directory.
func defaultDesktopTokenFilePath() string {
	if override := os.Getenv("AGY_AUTH_DESKTOP_TOKEN_FILE"); override != "" {
		return override
	}
	if os.Getenv("AGY_AUTH_AGY_TOKEN_FILE") != "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".gemini", "jetski-standalone-oauth-token")
	}
	return filepath.Join(home, ".gemini", "jetski-standalone-oauth-token")
}

type Source string

const (
	SourceKeyring Source = "keyring"
	SourceFile    Source = "file"
)

type ReadResult struct {
	Raw    []byte
	Source Source
}

func (s *Storage) Read() (ReadResult, error) {
	keyringRaw, keyringErr := s.readKeyring()
	fileRaw, fileErr := s.readFile()

	if keyringErr == nil {
		if _, err := ParseTokenFile(keyringRaw); err == nil {
			return ReadResult{Raw: keyringRaw, Source: SourceKeyring}, nil
		} else {
			keyringErr = fmt.Errorf("keyring credential is invalid: %w", err)
		}
	}
	if fileErr == nil {
		if _, err := ParseTokenFile(fileRaw); err == nil {
			return ReadResult{Raw: fileRaw, Source: SourceFile}, nil
		} else {
			fileErr = fmt.Errorf("file credential is invalid: %w", err)
		}
	}
	if errors.Is(keyringErr, ErrNoCredentials) && errors.Is(fileErr, ErrNoCredentials) {
		return ReadResult{}, ErrNoCredentials
	}
	if keyringErr == nil || fileErr == nil {
		return ReadResult{}, fmt.Errorf("%w: credential stores are unreadable", ErrNoCredentials)
	}
	return ReadResult{}, fmt.Errorf("read credentials: keyring: %v; file: %v", keyringErr, fileErr)
}

// ReadBoth returns both stores without choosing one. It is used by status to
// detect drift between the keyring and the file mirror.
func (s *Storage) ReadBoth() (keyringRaw, fileRaw []byte, keyringErr, fileErr error) {
	keyringRaw, keyringErr = s.readKeyring()
	fileRaw, fileErr = s.readFile()
	return
}

type WriteReport struct {
	Written []Source
	Errors  []error
}

func (r WriteReport) OK() bool { return len(r.Written) > 0 }

func (r WriteReport) Error() error {
	if len(r.Errors) == 0 {
		return nil
	}
	return errors.Join(r.Errors...)
}

func (s *Storage) Write(raw []byte) WriteReport {
	if _, err := ParseTokenFile(raw); err != nil {
		return WriteReport{Errors: []error{err}}
	}
	if err := s.snapshotCurrentExcept(raw); err != nil {
		return WriteReport{Errors: []error{fmt.Errorf("%w: %v", ErrBackup, err)}}
	}
	var report WriteReport
	if s.KeyringAvailable() {
		if err := s.writeKeyring(raw); err != nil {
			report.Errors = append(report.Errors, fmt.Errorf("keyring: %w", err))
		} else {
			report.Written = append(report.Written, SourceKeyring)
		}
	}
	if err := writeFileAtomic(s.FilePath, raw, 0o600); err != nil {
		report.Errors = append(report.Errors, fmt.Errorf("file: %w", err))
	} else {
		report.Written = append(report.Written, SourceFile)
	}
	return report
}

func (s *Storage) SnapshotCurrent() error {
	return s.snapshotCurrentExcept(nil)
}

func (s *Storage) snapshotCurrentExcept(newRaw []byte) error {
	if s.Backup == nil {
		return nil
	}
	keyringRaw, fileRaw, _, _ := s.ReadBoth()
	for _, current := range [][]byte{keyringRaw, fileRaw} {
		if len(current) == 0 || (newRaw != nil && bytes.Equal(current, newRaw)) {
			continue
		}
		if _, err := ParseTokenFile(current); err != nil {
			continue
		}
		if err := s.Backup.Snapshot(backup.Active, current); err != nil {
			return err
		}
	}
	return nil
}

func (s *Storage) Delete() error {
	if err := s.snapshotCurrentExcept(nil); err != nil {
		return fmt.Errorf("%w: %v", ErrBackup, err)
	}
	var errs []error
	if err := s.deleteKeyring(); err != nil && !errors.Is(err, ErrNoCredentials) {
		errs = append(errs, fmt.Errorf("keyring: %w", err))
	}
	if err := os.Remove(s.FilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("file: %w", err))
	}
	return errors.Join(errs...)
}

// WriteDesktopToken mirrors the validated credential to Antigravity Desktop's
// standalone language_server fallback token file when configured.
func (s *Storage) WriteDesktopToken(raw []byte) error {
	if s == nil || s.DesktopFilePath == "" {
		return nil
	}
	if _, err := ParseTokenFile(raw); err != nil {
		return err
	}
	return writeFileAtomic(s.DesktopFilePath, raw, 0o600)
}

// DeleteDesktopToken removes Antigravity Desktop's standalone fallback token
// file when configured.
func (s *Storage) DeleteDesktopToken() error {
	if s == nil || s.DesktopFilePath == "" {
		return nil
	}
	if err := os.Remove(s.DesktopFilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Storage) KeyringAvailable() bool {
	if s == nil || s.NoKeyring {
		return false
	}
	if runtime.GOOS == "linux" && os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" && os.Getenv("XDG_RUNTIME_DIR") == "" {
		return false
	}
	return true
}

func (s *Storage) readKeyring() ([]byte, error) {
	if !s.KeyringAvailable() {
		return nil, ErrNoCredentials
	}
	account := s.KeyringAccount()
	if value, err, ok := s.consumeProbedKeyring(account); ok {
		if err != nil {
			return nil, err
		}
		return []byte(value), nil
	}
	value, err := keyringGet(s.Service, account)
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return nil, ErrNoCredentials
		}
		return nil, err
	}
	return []byte(value), nil
}

func (s *Storage) writeKeyring(raw []byte) error {
	if !s.KeyringAvailable() {
		return errors.New("OS keyring unavailable")
	}
	account := s.KeyringAccount()
	s.clearProbedKeyring()
	return keyringSet(s.Service, account, string(raw))
}

func (s *Storage) deleteKeyring() error {
	if !s.KeyringAvailable() {
		return ErrNoCredentials
	}
	account := s.KeyringAccount()
	s.clearProbedKeyring()
	err := keyringDelete(s.Service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNoCredentials
	}
	return err
}

func (s *Storage) SettingsFile() string {
	if s.SettingsPath != "" {
		return s.SettingsPath
	}
	return defaultSettingsFilePath(s.FilePath)
}

func (s *Storage) SyncSettings(authMethod, projectID, region string) error {
	return SyncSettings(s.SettingsFile(), authMethod, projectID, region)
}

func (s *Storage) readFile() ([]byte, error) {
	raw, err := os.ReadFile(s.FilePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoCredentials
	}
	return raw, err
}

type keyringResult struct {
	value string
	err   error
}

func keyringGet(service, user string) (string, error) {
	ch := make(chan keyringResult, 1)
	go func() {
		value, err := keyring.Get(service, user)
		ch <- keyringResult{value: value, err: err}
	}()
	select {
	case result := <-ch:
		return result.value, result.err
	case <-time.After(keyringTimeout):
		return "", errors.New("OS keyring timed out")
	}
}

func keyringSet(service, user, secret string) error {
	ch := make(chan error, 1)
	go func() { ch <- keyring.Set(service, user, secret) }()
	select {
	case err := <-ch:
		return err
	case <-time.After(keyringTimeout):
		return errors.New("OS keyring timed out")
	}
}

func keyringDelete(service, user string) error {
	ch := make(chan error, 1)
	go func() { ch <- keyring.Delete(service, user) }()
	select {
	case err := <-ch:
		return err
	case <-time.After(keyringTimeout):
		return errors.New("OS keyring timed out")
	}
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return os.Chmod(path, mode)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}
