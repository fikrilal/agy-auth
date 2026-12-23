package agy

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fikrilal/agy-auth/internal/backup"
	keyring "github.com/zalando/go-keyring"
)

const (
	KeyringService     = "gemini"
	KeyringUser        = "antigravity"
	UnifiedKeyringUser = "antigravity-unified"

	keyringTimeout = 5 * time.Second
)

var (
	ErrNoCredentials = errors.New("no Antigravity credentials found")
	ErrBackup        = errors.New("credential backup failed")
)

// Slot identifies which of agy 1.6+'s two credential slots is active or targeted.
type Slot string

const (
	SlotLegacy  Slot = "legacy"
	SlotUnified Slot = "unified"
)

// SlotMode controls whether slot selection follows agy's session markers or is
// forced by AGY_AUTH_UNIFIED.
type SlotMode string

const (
	SlotAuto     SlotMode = ""
	SlotForceOff SlotMode = "0"
	SlotForceOn  SlotMode = "1"
)

// ParseSlotMode parses AGY_AUTH_UNIFIED. Only "1" and "0" force a slot; all
// other values keep automatic session-marker selection.
func ParseSlotMode(value string) SlotMode {
	switch strings.TrimSpace(value) {
	case "1":
		return SlotForceOn
	case "0":
		return SlotForceOff
	default:
		return SlotAuto
	}
}

// SlotTarget describes the concrete keyring service, account, file path, and
// session marker path for a resolved credential slot.
type SlotTarget struct {
	Slot            Slot
	KeyringService  string
	KeyringUser     string
	FilePath        string
	SessionFlagPath string
}

// Storage reads and writes the slotted credential store agy uses.
//
// agy 1.6+ keeps two slots — legacy ("antigravity" / antigravity-oauth-token)
// and unified ("antigravity-unified" / antigravity-oauth-token-unified) — and
// selects between them via a session marker file
// (~/.gemini/antigravity-unified-session in normal mode, or
// <tokenFile>-unified-session when agy bypasses the OS keyring). agy-auth
// mirrors writes to both the OS keyring and file fallback within the target
// slot and keeps the session marker aligned with the active credential.
type Storage struct {
	Service string
	// User is the legacy keyring account name (default "antigravity").
	User string
	// UnifiedUser is the unified keyring account name (default "antigravity-unified").
	UnifiedUser string
	// FilePath is the legacy fallback token file path.
	FilePath string
	// UnifiedFilePath is the unified fallback token file path (default FilePath + "-unified").
	UnifiedFilePath string
	// SessionFlagPath is the primary unified session marker (~/.gemini/antigravity-unified-session).
	// When empty (isolated AGY_AUTH_AGY_TOKEN_FILE overrides or unit tests),
	// FileSessionFlagPath is used so host ~/.gemini is never touched.
	SessionFlagPath string
	// FileSessionFlagPath is the keyring-bypassed unified session marker
	// (default FilePath + "-unified-session").
	FileSessionFlagPath string
	DesktopFilePath     string
	SettingsPath        string
	SlotMode            SlotMode
	NoKeyring           bool
	Backup              *backup.Store

	// KeyringBypassed reports whether agy itself bypasses the OS keyring in this
	// environment (selecting FileSessionFlagPath instead of SessionFlagPath).
	// Distinct from NoKeyring (AGY_AUTH_STORAGE=file), which only controls
	// whether agy-auth calls the OS keyring.
	KeyringBypassed func() bool
	// DarwinSSH reports whether this process is running over SSH on macOS,
	// enabling a fallback to FileSessionFlagPath when SessionFlagPath does not
	// exist (preserved across subsequent unified writes).
	DarwinSSH func() bool

	// Optional hooks for unit tests so tests never touch the real OS keyring
	// and can inject marker-write failures portably.
	keyringGetFn    func(service, user string) (string, error)
	keyringSetFn    func(service, user, secret string) error
	keyringDeleteFn func(service, user string) error
	ensureFlagFn    func(path string) error
}

func DefaultStorage() *Storage {
	return defaultStorageFromEnv(os.Getenv, os.UserHomeDir)
}

func defaultStorageFromEnv(getenv func(string) string, userHome func() (string, error)) *Storage {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	probe := defaultBypassProbe()
	probe.getenv = getenv

	tokenFile := tokenFilePathFromEnv(getenv, userHome)
	isolatedFile := getenv("AGY_AUTH_AGY_TOKEN_FILE") != ""
	var sessionFlag string
	var darwinSSHFn func() bool
	if !isolatedFile {
		sessionFlag = sessionFlagPathFromHome(userHome)
		darwinSSHFn = probe.isDarwinSSH
	}
	settingsPath := getenv("AGY_AUTH_AGY_SETTINGS_FILE")
	if settingsPath == "" {
		settingsPath = filepath.Join(filepath.Dir(tokenFile), "settings.json")
	}
	return &Storage{
		Service:             KeyringService,
		User:                KeyringUser,
		UnifiedUser:         UnifiedKeyringUser,
		FilePath:            tokenFile,
		UnifiedFilePath:     unifiedTokenFilePath(tokenFile),
		SessionFlagPath:     sessionFlag,
		FileSessionFlagPath: fileSessionFlagPath(tokenFile),
		DesktopFilePath:     desktopTokenFilePathFromEnv(getenv, userHome),
		SettingsPath:        settingsPath,
		SlotMode:            ParseSlotMode(getenv(EnvUnified)),
		NoKeyring:           getenv("AGY_AUTH_STORAGE") == "file" || ForceFileTokenStorageFromEnv(getenv),
		KeyringBypassed:     probe.keyringBypassed,
		DarwinSSH:           darwinSSHFn,
	}
}

func (s *Storage) serviceName() string {
	if s == nil || s.Service == "" {
		return KeyringService
	}
	return s.Service
}

func (s *Storage) legacyKeyringUser() string {
	if s == nil || s.User == "" {
		return KeyringUser
	}
	return s.User
}

func (s *Storage) unifiedKeyringUser() string {
	if s == nil {
		return UnifiedKeyringUser
	}
	if s.UnifiedUser != "" {
		return s.UnifiedUser
	}
	legacy := s.legacyKeyringUser()
	if legacy == KeyringUser {
		return UnifiedKeyringUser
	}
	return legacy + UnifiedSuffix
}

func (s *Storage) legacyFilePath() string {
	if s == nil {
		return ""
	}
	return s.FilePath
}

func (s *Storage) unifiedFilePath() string {
	if s == nil {
		return ""
	}
	if s.UnifiedFilePath != "" {
		return s.UnifiedFilePath
	}
	return unifiedTokenFilePath(s.FilePath)
}

func (s *Storage) fileSessionFlagPath() string {
	if s == nil {
		return ""
	}
	if s.FileSessionFlagPath != "" {
		return s.FileSessionFlagPath
	}
	return fileSessionFlagPath(s.FilePath)
}

func (s *Storage) effectiveSlotMode() SlotMode {
	if s == nil {
		return SlotAuto
	}
	return ParseSlotMode(string(s.SlotMode))
}

func (s *Storage) isKeyringBypassed() bool {
	if s == nil || s.KeyringBypassed == nil {
		return false
	}
	return s.KeyringBypassed()
}

// ActiveSessionFlagPath returns the unified session marker path agy checks in
// the current environment.
func (s *Storage) ActiveSessionFlagPath() string {
	if s == nil {
		return ""
	}
	if s.SessionFlagPath == "" || s.isKeyringBypassed() {
		return s.fileSessionFlagPath()
	}
	return s.SessionFlagPath
}

// Target returns the keyring service, account, fallback file path, and active
// session marker path for slot.
func (s *Storage) Target(slot Slot) SlotTarget {
	if slot == SlotUnified {
		return SlotTarget{
			Slot:            SlotUnified,
			KeyringService:  s.serviceName(),
			KeyringUser:     s.unifiedKeyringUser(),
			FilePath:        s.unifiedFilePath(),
			SessionFlagPath: s.ActiveSessionFlagPath(),
		}
	}
	return SlotTarget{
		Slot:            SlotLegacy,
		KeyringService:  s.serviceName(),
		KeyringUser:     s.legacyKeyringUser(),
		FilePath:        s.legacyFilePath(),
		SessionFlagPath: s.ActiveSessionFlagPath(),
	}
}

// ActiveSlot resolves which credential slot is currently active according to
// SlotMode and agy's session marker file.
func (s *Storage) ActiveSlot() (Slot, error) {
	slot, _, err := s.resolveActiveSlot()
	return slot, err
}

// ActiveTarget resolves the currently active slot and its concrete paths.
func (s *Storage) ActiveTarget() (SlotTarget, error) {
	slot, flagPath, err := s.resolveActiveSlot()
	if err != nil {
		return s.Target(SlotLegacy), err
	}
	target := s.Target(slot)
	if flagPath != "" {
		target.SessionFlagPath = flagPath
	}
	return target, nil
}

func (s *Storage) resolveActiveSlot() (Slot, string, error) {
	if s == nil {
		return SlotLegacy, "", nil
	}
	activeFlag := s.ActiveSessionFlagPath()
	switch s.effectiveSlotMode() {
	case SlotForceOn:
		return SlotUnified, activeFlag, nil
	case SlotForceOff:
		return SlotLegacy, activeFlag, nil
	}
	if activeFlag == "" {
		return SlotLegacy, "", nil
	}
	exists, err := flagExists(activeFlag)
	if err != nil {
		return "", activeFlag, fmt.Errorf("check unified session flag %s: %w", activeFlag, err)
	}
	if exists {
		return SlotUnified, activeFlag, nil
	}
	if s.DarwinSSH != nil && s.DarwinSSH() && !s.isKeyringBypassed() {
		if fileFlag := s.fileSessionFlagPath(); fileFlag != "" && fileFlag != activeFlag {
			fileExists, fileErr := flagExists(fileFlag)
			if fileErr != nil {
				return "", fileFlag, fmt.Errorf("check unified session flag %s: %w", fileFlag, fileErr)
			}
			if fileExists {
				return SlotUnified, fileFlag, nil
			}
		}
	}
	return SlotLegacy, activeFlag, nil
}

// KeyringAccount returns the keyring account name for the currently active
// slot, falling back to the legacy account if the session marker cannot be
// inspected.
func (s *Storage) KeyringAccount() string {
	target, err := s.ActiveTarget()
	if err != nil {
		return s.legacyKeyringUser()
	}
	return target.KeyringUser
}

func defaultTokenFilePath() string {
	return tokenFilePathFromEnv(os.Getenv, os.UserHomeDir)
}

func tokenFilePathFromEnv(getenv func(string) string, userHome func() (string, error)) string {
	if getenv != nil {
		if override := getenv("AGY_AUTH_AGY_TOKEN_FILE"); override != "" {
			return override
		}
	}
	if userHome == nil {
		return filepath.Join(".gemini", "antigravity-cli", LegacyTokenFileName)
	}
	home, err := userHome()
	if err != nil || home == "" {
		return filepath.Join(".gemini", "antigravity-cli", LegacyTokenFileName)
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", LegacyTokenFileName)
}

// defaultDesktopTokenFilePath resolves the standalone file fallback used by
// Antigravity Desktop's embedded language_server. When AGY_AUTH_AGY_TOKEN_FILE
// is overridden without AGY_AUTH_DESKTOP_TOKEN_FILE, it returns empty so
// isolated CLI testing does not touch the user's real home directory.
func defaultDesktopTokenFilePath() string {
	return desktopTokenFilePathFromEnv(os.Getenv, os.UserHomeDir)
}

func desktopTokenFilePathFromEnv(getenv func(string) string, userHome func() (string, error)) string {
	if getenv != nil {
		if override := getenv("AGY_AUTH_DESKTOP_TOKEN_FILE"); override != "" {
			return override
		}
		if getenv("AGY_AUTH_AGY_TOKEN_FILE") != "" {
			return ""
		}
	}
	if userHome == nil {
		return filepath.Join(".gemini", "jetski-standalone-oauth-token")
	}
	home, err := userHome()
	if err != nil || home == "" {
		return filepath.Join(".gemini", "jetski-standalone-oauth-token")
	}
	return filepath.Join(home, ".gemini", "jetski-standalone-oauth-token")
}

func sessionFlagPathFromHome(userHome func() (string, error)) string {
	if userHome == nil {
		return filepath.Join(".gemini", UnifiedSessionFileName)
	}
	home, err := userHome()
	if err != nil || home == "" {
		return filepath.Join(".gemini", UnifiedSessionFileName)
	}
	return filepath.Join(home, ".gemini", UnifiedSessionFileName)
}

type Source string

const (
	SourceKeyring Source = "keyring"
	SourceFile    Source = "file"
)

type ReadResult struct {
	Raw    []byte
	Source Source
	Slot   Slot
}

// ActiveState captures a single consistent snapshot of the active slot, its
// selected credential, and both underlying stores (keyring and file mirror).
type ActiveState struct {
	Target     SlotTarget
	Current    ReadResult
	CurrentErr error
	KeyringRaw []byte
	FileRaw    []byte
	KeyringErr error
	FileErr    error
}

// ReadActiveState resolves ActiveTarget once and reads both stores once,
// avoiding repeated keyring calls and cross-slot races in status inspection.
func (s *Storage) ReadActiveState() (ActiveState, error) {
	target, err := s.ActiveTarget()
	if err != nil {
		return ActiveState{}, err
	}
	keyringRaw, fileRaw, keyringErr, fileErr := s.readSlotBoth(target)
	res, readErr := selectSlotRead(target.Slot, s.isKeyringBypassed(), keyringRaw, fileRaw, keyringErr, fileErr)
	return ActiveState{
		Target:     target,
		Current:    res,
		CurrentErr: readErr,
		KeyringRaw: keyringRaw,
		FileRaw:    fileRaw,
		KeyringErr: keyringErr,
		FileErr:    fileErr,
	}, nil
}

func (s *Storage) Read() (ReadResult, error) {
	state, err := s.ReadActiveState()
	if err != nil {
		return ReadResult{}, err
	}
	return state.Current, state.CurrentErr
}

func selectSlotRead(slot Slot, preferFile bool, keyringRaw, fileRaw []byte, keyringErr, fileErr error) (ReadResult, error) {
	checkKeyring := func() (ReadResult, bool) {
		if keyringErr != nil {
			return ReadResult{}, false
		}
		if _, err := ParseTokenFile(keyringRaw); err == nil {
			return ReadResult{Raw: keyringRaw, Source: SourceKeyring, Slot: slot}, true
		} else {
			keyringErr = fmt.Errorf("keyring credential is invalid: %w", err)
			return ReadResult{}, false
		}
	}
	checkFile := func() (ReadResult, bool) {
		if fileErr != nil {
			return ReadResult{}, false
		}
		if _, err := ParseTokenFile(fileRaw); err == nil {
			return ReadResult{Raw: fileRaw, Source: SourceFile, Slot: slot}, true
		} else {
			fileErr = fmt.Errorf("file credential is invalid: %w", err)
			return ReadResult{}, false
		}
	}

	if preferFile {
		if res, ok := checkFile(); ok {
			return res, nil
		}
		if res, ok := checkKeyring(); ok {
			return res, nil
		}
	} else {
		if res, ok := checkKeyring(); ok {
			return res, nil
		}
		if res, ok := checkFile(); ok {
			return res, nil
		}
	}
	if errors.Is(keyringErr, ErrNoCredentials) && errors.Is(fileErr, ErrNoCredentials) {
		return ReadResult{}, ErrNoCredentials
	}
	return ReadResult{}, fmt.Errorf("read credentials: keyring: %v; file: %v", keyringErr, fileErr)
}

// ReadBoth returns both stores for the currently active slot without choosing
// one. It is used by status to detect drift between the keyring and file mirror.
func (s *Storage) ReadBoth() (keyringRaw, fileRaw []byte, keyringErr, fileErr error) {
	target, err := s.ActiveTarget()
	if err != nil {
		return nil, nil, err, err
	}
	return s.readSlotBoth(target)
}

func (s *Storage) readSlotBoth(target SlotTarget) (keyringRaw, fileRaw []byte, keyringErr, fileErr error) {
	keyringRaw, keyringErr = s.readKeyringUser(target.KeyringUser)
	fileRaw, fileErr = readTokenFile(target.FilePath)
	return
}

type WriteReport struct {
	Slot    Slot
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

func (s *Storage) targetSlotForWrite(tf *TokenFile) Slot {
	if s == nil {
		return SlotLegacy
	}
	switch s.effectiveSlotMode() {
	case SlotForceOn:
		return SlotUnified
	case SlotForceOff:
		return SlotLegacy
	default:
		if tf != nil && tf.Unified {
			return SlotUnified
		}
		return SlotLegacy
	}
}

func (s *Storage) Write(raw []byte) WriteReport {
	if s == nil {
		return WriteReport{Errors: []error{errors.New("storage is nil")}}
	}
	tf, err := ParseTokenFile(raw)
	if err != nil {
		return WriteReport{Errors: []error{err}}
	}
	prevSlot, prevFlag, err := s.resolveActiveSlot()
	if err != nil {
		return WriteReport{Errors: []error{err}}
	}
	mode := s.effectiveSlotMode()
	targetSlot := s.targetSlotForWrite(tf)

	var unifiedFlagPath string
	var hadUnifiedFlag bool
	if targetSlot == SlotUnified {
		unifiedFlagPath = s.ActiveSessionFlagPath()
		if prevSlot == SlotUnified && prevFlag != "" {
			unifiedFlagPath = prevFlag
		}
		if unifiedFlagPath == "" {
			return WriteReport{Slot: targetSlot, Errors: []error{errors.New("unified session flag: path is empty")}}
		}
		if s.ensureFlagFn == nil {
			if linfo, lerr := os.Lstat(unifiedFlagPath); lerr == nil && linfo.IsDir() {
				return WriteReport{Slot: targetSlot, Errors: []error{fmt.Errorf("unified session flag: path is a directory: %s", unifiedFlagPath)}}
			} else if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
				return WriteReport{Slot: targetSlot, Errors: []error{fmt.Errorf("unified session flag: %w", lerr)}}
			}
		}
		exists, ferr := flagExists(unifiedFlagPath)
		if ferr != nil {
			return WriteReport{Slot: targetSlot, Errors: []error{fmt.Errorf("unified session flag: %w", ferr)}}
		}
		hadUnifiedFlag = exists
	}

	backupSlots := []Slot{prevSlot, targetSlot}
	if mode == SlotAuto && targetSlot == SlotLegacy {
		backupSlots = append(backupSlots, SlotUnified)
	}
	if err := s.snapshotSlotsExcept(backupSlots, raw); err != nil {
		return WriteReport{Errors: []error{fmt.Errorf("%w: %w", ErrBackup, err)}}
	}

	target := s.Target(targetSlot)
	report := WriteReport{Slot: targetSlot}
	if s.KeyringAvailable() {
		if err := s.writeKeyringUser(target.KeyringUser, raw); err != nil {
			report.Errors = append(report.Errors, fmt.Errorf("keyring: %w", err))
		} else {
			report.Written = append(report.Written, SourceKeyring)
		}
	}
	if target.FilePath != "" {
		if err := writeFileAtomic(target.FilePath, raw, 0o600); err != nil {
			report.Errors = append(report.Errors, fmt.Errorf("file: %w", err))
		} else {
			report.Written = append(report.Written, SourceFile)
		}
	}
	if !report.OK() {
		return report
	}

	if targetSlot == SlotUnified {
		ensure := ensureFlagFile
		if s.ensureFlagFn != nil {
			ensure = s.ensureFlagFn
		}
		if err := ensure(unifiedFlagPath); err != nil {
			if !hadUnifiedFlag {
				_ = s.deleteSlot(s.Target(SlotUnified))
			}
			report.Written = nil
			report.Errors = append(report.Errors, fmt.Errorf("unified session flag: %w", err))
			return report
		}
		return report
	}

	// Target is legacy: clear the active unified session marker(s) first so agy
	// points at the newly written legacy slot; abort if an active marker cannot
	// be removed. Then clear any remaining inactive marker best-effort, and in
	// auto mode clean up stale unified artifacts (matching agy's removeUnified).
	activeFlags, secondaryFlags := s.legacyClearFlagPaths(prevSlot, prevFlag)
	if err := removeFlagFiles(activeFlags); err != nil {
		report.Written = nil
		report.Errors = append(report.Errors, fmt.Errorf("remove unified session flag: %w", err))
		return report
	}
	if err := removeFlagFiles(secondaryFlags); err != nil {
		report.Errors = append(report.Errors, fmt.Errorf("remove inactive unified session flag: %w", err))
	}
	if mode == SlotAuto {
		if err := s.deleteSlot(s.Target(SlotUnified)); err != nil {
			report.Errors = append(report.Errors, fmt.Errorf("cleanup unified slot: %w", err))
		}
	}
	return report
}

func (s *Storage) legacyClearFlagPaths(prevSlot Slot, prevFlag string) (active []string, secondary []string) {
	if s == nil {
		return nil, nil
	}
	seen := make(map[string]bool, 2)
	addActive := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		active = append(active, path)
	}
	if prevSlot == SlotUnified && prevFlag != "" {
		addActive(prevFlag)
	}
	addActive(s.ActiveSessionFlagPath())
	for _, path := range s.allSessionFlagPaths() {
		if path != "" && !seen[path] {
			seen[path] = true
			secondary = append(secondary, path)
		}
	}
	return active, secondary
}

func (s *Storage) allSessionFlagPaths() []string {
	if s == nil {
		return nil
	}
	var paths []string
	if s.SessionFlagPath != "" {
		paths = append(paths, s.SessionFlagPath)
	}
	if fileFlag := s.fileSessionFlagPath(); fileFlag != "" && fileFlag != s.SessionFlagPath {
		paths = append(paths, fileFlag)
	}
	return paths
}

func (s *Storage) SnapshotCurrent() error {
	if s == nil {
		return nil
	}
	activeSlot, err := s.ActiveSlot()
	if err != nil {
		return err
	}
	slots := []Slot{activeSlot}
	if s.effectiveSlotMode() == SlotAuto {
		other := SlotUnified
		if activeSlot == SlotUnified {
			other = SlotLegacy
		}
		slots = append(slots, other)
	}
	if err := s.snapshotSlotsExcept(slots, nil); err != nil {
		return fmt.Errorf("%w: %w", ErrBackup, err)
	}
	return nil
}

func (s *Storage) snapshotSlotsExcept(slots []Slot, newRaw []byte) error {
	if s == nil || s.Backup == nil {
		return nil
	}
	seen := make(map[Slot]bool, len(slots))
	for _, slot := range slots {
		if seen[slot] {
			continue
		}
		seen[slot] = true
		keyringRaw, fileRaw, _, _ := s.readSlotBoth(s.Target(slot))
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
	}
	return nil
}

func (s *Storage) Delete() error {
	if s == nil {
		return nil
	}
	activeSlot, err := s.ActiveSlot()
	if err != nil {
		return err
	}
	mode := s.effectiveSlotMode()
	slots := []Slot{activeSlot}
	if mode == SlotAuto {
		other := SlotUnified
		if activeSlot == SlotUnified {
			other = SlotLegacy
		}
		slots = append(slots, other)
	}
	if err := s.snapshotSlotsExcept(slots, nil); err != nil {
		return fmt.Errorf("%w: %w", ErrBackup, err)
	}
	switch mode {
	case SlotForceOn:
		unifiedErr := s.deleteSlot(s.Target(SlotUnified))
		var flagErr error
		if unifiedErr == nil {
			flagErr = removeFlagFiles(s.allSessionFlagPaths())
		}
		return errors.Join(unifiedErr, flagErr)
	case SlotForceOff:
		return s.deleteSlot(s.Target(SlotLegacy))
	default:
		legacyErr := s.deleteSlot(s.Target(SlotLegacy))
		unifiedErr := s.deleteSlot(s.Target(SlotUnified))
		var flagErr error
		// Only remove unified session markers when both slots are cleared; if
		// legacy removal failed, keeping the markers prevents agy from silently
		// signing back into a stale legacy account (matching agy's RemoveToken).
		if legacyErr == nil && unifiedErr == nil {
			flagErr = removeFlagFiles(s.allSessionFlagPaths())
		}
		return errors.Join(legacyErr, unifiedErr, flagErr)
	}
}

func (s *Storage) deleteSlot(target SlotTarget) error {
	var errs []error
	if err := s.deleteKeyringUser(target.KeyringUser); err != nil && !errors.Is(err, ErrNoCredentials) {
		errs = append(errs, fmt.Errorf("keyring: %w", err))
	}
	if target.FilePath != "" {
		if err := os.Remove(target.FilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("file: %w", err))
		}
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
	if s.keyringGetFn != nil || s.keyringSetFn != nil || s.keyringDeleteFn != nil {
		return true
	}
	if runtime.GOOS == "linux" && defaultBypassProbe().isMissingDBus() {
		return false
	}
	return true
}

func (s *Storage) readKeyringUser(account string) ([]byte, error) {
	if !s.KeyringAvailable() {
		return nil, ErrNoCredentials
	}
	getter := keyringGet
	if s.keyringGetFn != nil {
		getter = s.keyringGetFn
	}
	value, err := getter(s.serviceName(), account)
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) || errors.Is(err, ErrNoCredentials) {
			return nil, ErrNoCredentials
		}
		return nil, err
	}
	return []byte(value), nil
}

func (s *Storage) writeKeyringUser(account string, raw []byte) error {
	if !s.KeyringAvailable() {
		return errors.New("OS keyring unavailable")
	}
	setter := keyringSet
	if s.keyringSetFn != nil {
		setter = s.keyringSetFn
	}
	return setter(s.serviceName(), account, string(raw))
}

func (s *Storage) deleteKeyringUser(account string) error {
	if !s.KeyringAvailable() {
		return ErrNoCredentials
	}
	deleter := keyringDelete
	if s.keyringDeleteFn != nil {
		deleter = s.keyringDeleteFn
	}
	err := deleter(s.serviceName(), account)
	if errors.Is(err, keyring.ErrNotFound) || errors.Is(err, ErrNoCredentials) {
		return ErrNoCredentials
	}
	return err
}

func (s *Storage) SettingsFile() string {
	if s == nil {
		return ""
	}
	if s.SettingsPath != "" {
		return s.SettingsPath
	}
	return defaultSettingsFilePath(s.FilePath)
}

func (s *Storage) SyncSettings(authMethod, projectID, region string) error {
	if s == nil {
		return nil
	}
	return SyncSettings(s.SettingsFile(), authMethod, projectID, region)
}

func readTokenFile(path string) ([]byte, error) {
	if path == "" {
		return nil, ErrNoCredentials
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoCredentials
	}
	return raw, err
}

func flagExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func ensureFlagFile(path string) error {
	if path == "" {
		return errors.New("empty unified session flag path")
	}
	info, err := os.Lstat(path)
	if err == nil {
		if info.IsDir() {
			return fmt.Errorf("path is a directory: %s", path)
		}
		if info.Mode().IsRegular() {
			return os.Chmod(path, 0o600)
		}
		// Replace symlinks or special files atomically with a regular 0600 file.
		return writeFileAtomic(path, nil, 0o600)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeFileAtomic(path, nil, 0o600)
}

func removeFlagFiles(paths []string) error {
	var errs []error
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
	if info, lerr := os.Lstat(path); lerr == nil && info.Mode().IsRegular() {
		if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
			return os.Chmod(path, mode)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
		return lerr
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
