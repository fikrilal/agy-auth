package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/fikrilal/agy-auth/internal/backup"
)

type mockKeyring struct {
	mu        sync.Mutex
	items     map[string]string
	getErr    map[string]error
	setErr    map[string]error
	deleteErr map[string]error
	getCalls  int
}

func newMockKeyring() *mockKeyring {
	return &mockKeyring{
		items:     map[string]string{},
		getErr:    map[string]error{},
		setErr:    map[string]error{},
		deleteErr: map[string]error{},
	}
}

func (m *mockKeyring) key(service, user string) string { return service + "/" + user }

func (m *mockKeyring) get(service, user string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getCalls++
	k := m.key(service, user)
	if err := m.getErr[k]; err != nil {
		return "", err
	}
	v, ok := m.items[k]
	if !ok {
		return "", ErrNoCredentials
	}
	return v, nil
}

func (m *mockKeyring) set(service, user, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(service, user)
	if err := m.setErr[k]; err != nil {
		return err
	}
	m.items[k] = secret
	return nil
}

func (m *mockKeyring) del(service, user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(service, user)
	if err := m.deleteErr[k]; err != nil {
		return err
	}
	if _, ok := m.items[k]; !ok {
		return ErrNoCredentials
	}
	delete(m.items, k)
	return nil
}

func (m *mockKeyring) attach(s *Storage) {
	s.keyringGetFn = m.get
	s.keyringSetFn = m.set
	s.keyringDeleteFn = m.del
}

func makeUnifiedTokenFile(t *testing.T, email, sub, refresh, expiry string) []byte {
	t.Helper()
	raw := makeTokenFile(t, email, sub, refresh, expiry)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["unified"] = true
	doc["id_token_email"] = email
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

func TestParseSlotMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want SlotMode
	}{
		{"", SlotAuto},
		{"1", SlotForceOn},
		{" 1 ", SlotForceOn},
		{"0", SlotForceOff},
		{" 0 ", SlotForceOff},
		{"true", SlotAuto},
		{"false", SlotAuto},
		{"invalid", SlotAuto},
	} {
		if got := ParseSlotMode(tc.in); got != tc.want {
			t.Errorf("ParseSlotMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStorageNilSafety(t *testing.T) {
	var nilStorage *Storage
	if got := nilStorage.KeyringAccount(); got != KeyringUser {
		t.Fatalf("nil KeyringAccount = %q, want %q", got, KeyringUser)
	}
	if slot, err := nilStorage.ActiveSlot(); err != nil || slot != SlotLegacy {
		t.Fatalf("nil ActiveSlot = (%q, %v), want (%q, nil)", slot, err, SlotLegacy)
	}
	if target := nilStorage.Target(SlotLegacy); target.KeyringService != KeyringService || target.KeyringUser != KeyringUser {
		t.Fatalf("nil Target = %+v", target)
	}
	if nilStorage.KeyringAvailable() {
		t.Fatal("nil KeyringAvailable should be false")
	}
	if _, err := nilStorage.Read(); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("nil Read err = %v, want ErrNoCredentials", err)
	}
	if _, _, kErr, fErr := nilStorage.ReadBoth(); !errors.Is(kErr, ErrNoCredentials) || !errors.Is(fErr, ErrNoCredentials) {
		t.Fatalf("nil ReadBoth errs = (%v, %v)", kErr, fErr)
	}
	if state, err := nilStorage.ReadActiveState(); err != nil || !errors.Is(state.CurrentErr, ErrNoCredentials) {
		t.Fatalf("nil ReadActiveState = (%+v, %v)", state, err)
	}
	if rep := nilStorage.Write([]byte(`{"token":{"refresh_token":"r"}}`)); rep.OK() || rep.Error() == nil {
		t.Fatalf("nil Write = %+v", rep)
	}
	if err := nilStorage.Delete(); err != nil {
		t.Fatalf("nil Delete = %v", err)
	}
	if err := nilStorage.SnapshotCurrent(); err != nil {
		t.Fatalf("nil SnapshotCurrent = %v", err)
	}
	if got := nilStorage.SettingsFile(); got != "" {
		t.Fatalf("nil SettingsFile = %q, want empty", got)
	}
	if err := nilStorage.SyncSettings(AuthMethodGCP, "proj-1", RegionGlobal); err != nil {
		t.Fatalf("nil SyncSettings = %v", err)
	}
}

func TestDefaultStorageFromEnvIsolation(t *testing.T) {
	home := filepath.Join(t.TempDir(), "fakehome")
	userHome := func() (string, error) { return home, nil }

	// Normal environment uses ~/.gemini/antigravity-unified-session and default paths.
	normal := defaultStorageFromEnv(mapEnv(map[string]string{}), userHome)
	wantLegacy := filepath.Join(home, ".gemini", "antigravity-cli", LegacyTokenFileName)
	wantUnified := wantLegacy + UnifiedSuffix
	wantPrimaryFlag := filepath.Join(home, ".gemini", UnifiedSessionFileName)
	wantFileFlag := wantLegacy + UnifiedSessionSuffix
	if normal.FilePath != wantLegacy || normal.UnifiedFilePath != wantUnified || normal.SessionFlagPath != wantPrimaryFlag || normal.FileSessionFlagPath != wantFileFlag {
		t.Fatalf("normal paths = %+v", normal)
	}
	if normal.NoKeyring || normal.SlotMode != SlotAuto || normal.DesktopFilePath == "" {
		t.Fatalf("normal flags = NoKeyring:%t SlotMode:%q Desktop:%q", normal.NoKeyring, normal.SlotMode, normal.DesktopFilePath)
	}

	// AGY_AUTH_AGY_TOKEN_FILE isolates host ~/.gemini and Desktop token path.
	customToken := filepath.Join(t.TempDir(), "isolated", "token")
	isolated := defaultStorageFromEnv(mapEnv(map[string]string{
		"AGY_AUTH_AGY_TOKEN_FILE": customToken,
		EnvUnified:                "1",
	}), userHome)
	if isolated.SessionFlagPath != "" {
		t.Fatalf("isolated SessionFlagPath = %q, want empty", isolated.SessionFlagPath)
	}
	if isolated.FilePath != customToken || isolated.UnifiedFilePath != customToken+UnifiedSuffix || isolated.FileSessionFlagPath != customToken+UnifiedSessionSuffix {
		t.Fatalf("isolated derived paths = %+v", isolated)
	}
	if isolated.ActiveSessionFlagPath() != customToken+UnifiedSessionSuffix {
		t.Fatalf("isolated ActiveSessionFlagPath = %q", isolated.ActiveSessionFlagPath())
	}
	if isolated.DesktopFilePath != "" || isolated.SlotMode != SlotForceOn || isolated.DarwinSSH != nil {
		t.Fatalf("isolated settings = Desktop:%q SlotMode:%q DarwinSSHSet:%t", isolated.DesktopFilePath, isolated.SlotMode, isolated.DarwinSSH != nil)
	}

	// AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1|true sets NoKeyring without AGY_AUTH_STORAGE=file.
	for _, val := range []string{"1", "true", "TRUE"} {
		forcedFile := defaultStorageFromEnv(mapEnv(map[string]string{EnvForceFileTokenStorage: val}), userHome)
		if !forcedFile.NoKeyring {
			t.Errorf("AGY_CLI_FORCE_FILE_TOKEN_STORAGE=%q should set NoKeyring=true", val)
		}
	}
	fileStorage := defaultStorageFromEnv(mapEnv(map[string]string{"AGY_AUTH_STORAGE": "file"}), userHome)
	if !fileStorage.NoKeyring {
		t.Fatal("AGY_AUTH_STORAGE=file should set NoKeyring=true")
	}
}

func TestActiveSlotAndTargetResolution(t *testing.T) {
	dir := t.TempDir()
	legacyFile := filepath.Join(dir, "cli", LegacyTokenFileName)
	unifiedFile := filepath.Join(dir, "cli", UnifiedTokenFileName)
	primaryFlag := filepath.Join(dir, UnifiedSessionFileName)
	fileFlag := filepath.Join(dir, "cli", FileUnifiedSessionFileName)

	newStorage := func(bypassed, darwinSSH bool, mode SlotMode) *Storage {
		return &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            legacyFile,
			UnifiedFilePath:     unifiedFile,
			SessionFlagPath:     primaryFlag,
			FileSessionFlagPath: fileFlag,
			SlotMode:            mode,
			NoKeyring:           true,
			KeyringBypassed:     func() bool { return bypassed },
			DarwinSSH:           func() bool { return darwinSSH },
		}
	}

	// Normal mode: no flags -> legacy.
	s := newStorage(false, false, SlotAuto)
	target, err := s.ActiveTarget()
	if err != nil || target.Slot != SlotLegacy || target.KeyringUser != KeyringUser || target.FilePath != legacyFile || target.SessionFlagPath != primaryFlag {
		t.Fatalf("normal no-flag target = %+v, err = %v", target, err)
	}

	// File-adjacent flag alone does NOT activate unified in normal mode.
	if err := os.MkdirAll(filepath.Dir(fileFlag), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileFlag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	target, err = s.ActiveTarget()
	if err != nil || target.Slot != SlotLegacy {
		t.Fatalf("normal mode should ignore file-adjacent flag, got %+v, err=%v", target, err)
	}

	// Keyring-bypassed mode sees file-adjacent flag -> unified.
	bypassed := newStorage(true, false, SlotAuto)
	target, err = bypassed.ActiveTarget()
	if err != nil || target.Slot != SlotUnified || target.KeyringUser != UnifiedKeyringUser || target.FilePath != unifiedFile || target.SessionFlagPath != fileFlag {
		t.Fatalf("bypassed mode target = %+v, err = %v", target, err)
	}

	// Darwin + SSH read fallback sees file-adjacent flag when primary flag is absent,
	// and writing another unified token keeps using the file-adjacent flag without creating primary.
	darwinSSH := newStorage(false, true, SlotAuto)
	target, err = darwinSSH.ActiveTarget()
	if err != nil || target.Slot != SlotUnified || target.FilePath != unifiedFile || target.SessionFlagPath != fileFlag {
		t.Fatalf("darwin+SSH fallback target = %+v, err = %v", target, err)
	}
	darwinSSHUnified := makeUnifiedTokenFile(t, "ssh-uni@example.com", "sub-ssh-u", "ref-ssh-u", time.Now().Add(time.Hour).Format(time.RFC3339Nano))
	if rep := darwinSSH.Write(darwinSSHUnified); !rep.OK() || rep.Slot != SlotUnified {
		t.Fatalf("darwin+SSH unified write = %+v, err=%v", rep, rep.Error())
	}
	if _, err := os.Lstat(primaryFlag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("darwin+SSH write must not create primary flag when file-adjacent flag was active: %v", err)
	}

	// Primary flag present -> normal mode and darwin+SSH both see primary flag -> unified.
	if err := os.WriteFile(primaryFlag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	target, err = s.ActiveTarget()
	if err != nil || target.Slot != SlotUnified || target.KeyringUser != UnifiedKeyringUser || target.FilePath != unifiedFile || target.SessionFlagPath != primaryFlag {
		t.Fatalf("normal primary-flag target = %+v, err = %v", target, err)
	}
	target, err = darwinSSH.ActiveTarget()
	if err != nil || target.Slot != SlotUnified || target.SessionFlagPath != primaryFlag {
		t.Fatalf("darwin+SSH primary-flag target = %+v, err = %v", target, err)
	}

	// AGY_AUTH_UNIFIED=0 forces legacy (both keyring user AND file path) despite primary flag.
	forcedOff := newStorage(false, false, SlotForceOff)
	target, err = forcedOff.ActiveTarget()
	if err != nil || target.Slot != SlotLegacy || target.KeyringUser != KeyringUser || target.FilePath != legacyFile {
		t.Fatalf("forced legacy target = %+v, err = %v", target, err)
	}

	// Remove both flags; AGY_AUTH_UNIFIED=1 forces unified (both keyring user AND file path).
	_ = os.Remove(primaryFlag)
	_ = os.Remove(fileFlag)
	forcedOn := newStorage(false, false, SlotForceOn)
	target, err = forcedOn.ActiveTarget()
	if err != nil || target.Slot != SlotUnified || target.KeyringUser != UnifiedKeyringUser || target.FilePath != unifiedFile {
		t.Fatalf("forced unified target = %+v, err = %v", target, err)
	}
}

func TestSlottedWriteTransitionsWithMockKeyring(t *testing.T) {
	dir := t.TempDir()
	legacyFile := filepath.Join(dir, "cli", LegacyTokenFileName)
	unifiedFile := filepath.Join(dir, "cli", UnifiedTokenFileName)
	primaryFlag := filepath.Join(dir, UnifiedSessionFileName)
	fileFlag := filepath.Join(dir, "cli", FileUnifiedSessionFileName)
	backups := backup.New(filepath.Join(dir, "backups"))
	kr := newMockKeyring()

	storage := &Storage{
		Service:             KeyringService,
		User:                KeyringUser,
		UnifiedUser:         UnifiedKeyringUser,
		FilePath:            legacyFile,
		UnifiedFilePath:     unifiedFile,
		SessionFlagPath:     primaryFlag,
		FileSessionFlagPath: fileFlag,
		Backup:              backups,
		KeyringBypassed:     func() bool { return false },
	}
	kr.attach(storage)

	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	legacy1 := makeTokenFile(t, "legacy1@example.com", "sub-l1", "ref-l1", expiry)
	unified1 := makeUnifiedTokenFile(t, "unified1@example.com", "sub-u1", "ref-u1", expiry)
	unified2 := makeUnifiedTokenFile(t, "unified2@example.com", "sub-u2", "ref-u2", expiry)
	legacy2 := makeTokenFile(t, "legacy2@example.com", "sub-l2", "ref-l2", expiry)

	// 1. Initial Legacy write.
	rep := storage.Write(legacy1)
	if !rep.OK() || rep.Slot != SlotLegacy || rep.Error() != nil {
		t.Fatalf("legacy1 write = %+v, err=%v", rep, rep.Error())
	}
	if _, err := os.Lstat(primaryFlag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("primary flag should not exist after legacy write: %v", err)
	}
	read, err := storage.Read()
	if err != nil || read.Slot != SlotLegacy || !bytes.Equal(read.Raw, legacy1) {
		t.Fatalf("read after legacy1 = %+v, err=%v", read, err)
	}

	// 2. Legacy -> Unified: backs up legacy1, writes unified keyring+file, creates primary flag only, leaves legacy intact.
	rep = storage.Write(unified1)
	if !rep.OK() || rep.Slot != SlotUnified || rep.Error() != nil {
		t.Fatalf("unified1 write = %+v, err=%v", rep, rep.Error())
	}
	if _, err := os.Lstat(primaryFlag); err != nil {
		t.Fatalf("primary flag missing after unified write: %v", err)
	}
	if _, err := os.Lstat(fileFlag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inactive file-adjacent flag must not be created in normal mode: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(primaryFlag)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("primary flag mode = %o, err=%v", info.Mode().Perm(), err)
		}
	}
	// Legacy slot untouched (Desktop 2.x compatibility).
	if got, err := os.ReadFile(legacyFile); err != nil || !bytes.Equal(got, legacy1) {
		t.Fatalf("legacy file should remain intact on Legacy->Unified: err=%v", err)
	}
	if got, err := kr.get(KeyringService, KeyringUser); err != nil || got != string(legacy1) {
		t.Fatalf("legacy keyring should remain intact on Legacy->Unified: err=%v", err)
	}
	// Active Read() sees unified1 immediately on the SAME Storage instance (switch --live safe).
	read, err = storage.Read()
	if err != nil || read.Slot != SlotUnified || read.Source != SourceKeyring || !bytes.Equal(read.Raw, unified1) {
		t.Fatalf("read after unified1 = %+v, err=%v", read, err)
	}
	if got, err := os.ReadFile(unifiedFile); err != nil || !bytes.Equal(got, unified1) {
		t.Fatalf("unified file mismatch: err=%v", err)
	}

	// 3. Unified -> Unified (idempotent then new): backs up unified1, replaces unified slot.
	managedBefore, _ := backups.Managed(backup.Active)
	if rep := storage.Write(unified1); !rep.OK() {
		t.Fatalf("idempotent unified write failed: %v", rep.Error())
	}
	managedAfterIdem, _ := backups.Managed(backup.Active)
	if len(managedAfterIdem) != len(managedBefore) {
		t.Fatalf("idempotent unified write created extra backup: %d -> %d", len(managedBefore), len(managedAfterIdem))
	}
	if rep := storage.Write(unified2); !rep.OK() || rep.Slot != SlotUnified {
		t.Fatalf("unified2 write = %+v, err=%v", rep, rep.Error())
	}
	read, err = storage.Read()
	if err != nil || read.Slot != SlotUnified || !bytes.Equal(read.Raw, unified2) {
		t.Fatalf("read after unified2 = %+v, err=%v", read, err)
	}

	// Plant a stale file-adjacent flag too so we verify Unified -> Legacy clears BOTH flags and unified slot.
	if err := os.WriteFile(fileFlag, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Unified -> Legacy: backs up unified2, writes legacy2, removes BOTH markers, deletes unified keyring+file.
	rep = storage.Write(legacy2)
	if !rep.OK() || rep.Slot != SlotLegacy || rep.Error() != nil {
		t.Fatalf("legacy2 write = %+v, err=%v", rep, rep.Error())
	}
	for _, flag := range []string{primaryFlag, fileFlag} {
		if _, err := os.Lstat(flag); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("flag %s still exists after Unified->Legacy: %v", flag, err)
		}
	}
	if _, err := os.Stat(unifiedFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unified file should be removed after Unified->Legacy: %v", err)
	}
	if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("unified keyring entry should be removed after Unified->Legacy: %v", err)
	}
	read, err = storage.Read()
	if err != nil || read.Slot != SlotLegacy || !bytes.Equal(read.Raw, legacy2) {
		t.Fatalf("read after legacy2 = %+v, err=%v", read, err)
	}
	// Verify unified2 AND legacy1 (overwritten targetSlot on Unified->Legacy) were backed up.
	managed, err := backups.Managed(backup.Active)
	if err != nil || len(managed) < 3 {
		t.Fatalf("expected backups of legacy1, unified1, unified2; got %d (err=%v)", len(managed), err)
	}
	foundUnified2 := false
	foundLegacy1 := false
	for _, path := range managed {
		raw, err := os.ReadFile(path)
		if err == nil && bytes.Equal(raw, unified2) {
			foundUnified2 = true
		}
		if err == nil && bytes.Equal(raw, legacy1) {
			foundLegacy1 = true
		}
	}
	if !foundUnified2 || !foundLegacy1 {
		t.Fatalf("expected backups of unified2 (%t) and legacy1 (%t)", foundUnified2, foundLegacy1)
	}

	// 5. Legacy -> Legacy with stale unified artifacts cleans up stale unified slot and backs up legacy2 + stale unified.
	staleUnified := makeUnifiedTokenFile(t, "stale@example.com", "sub-stale", "ref-stale", expiry)
	if err := os.WriteFile(unifiedFile, staleUnified, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = kr.set(KeyringService, UnifiedKeyringUser, string(staleUnified))
	legacy3 := makeTokenFile(t, "legacy3@example.com", "sub-l3", "ref-l3", expiry)
	rep = storage.Write(legacy3)
	if !rep.OK() || rep.Slot != SlotLegacy || rep.Error() != nil {
		t.Fatalf("legacy3 write = %+v, err=%v", rep, rep.Error())
	}
	if _, err := os.Stat(unifiedFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale unified file should be removed on Legacy->Legacy: %v", err)
	}
	if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("stale unified keyring should be removed on Legacy->Legacy: %v", err)
	}
	// Verify staleUnified was backed up before cleanup.
	managed, _ = backups.Managed(backup.Active)
	foundStale := false
	for _, path := range managed {
		if raw, err := os.ReadFile(path); err == nil && bytes.Equal(raw, staleUnified) {
			foundStale = true
			break
		}
	}
	if !foundStale {
		t.Fatal("stale unified credential was not backed up on Legacy->Legacy cleanup")
	}
}

func TestSlottedWriteMarkerFailureRollsBackAndAborts(t *testing.T) {
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	legacyRaw := makeTokenFile(t, "legacy@example.com", "sub-l", "ref-l", expiry)
	unifiedRaw := makeUnifiedTokenFile(t, "unified@example.com", "sub-u", "ref-u", expiry)

	t.Run("Legacy->Unified rolls back unified slot if flag creation fails", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)

		if rep := storage.Write(legacyRaw); !rep.OK() {
			t.Fatalf("seed legacy failed: %v", rep.Error())
		}
		storage.ensureFlagFn = func(string) error {
			return errors.New("disk full")
		}

		rep := storage.Write(unifiedRaw)
		if rep.OK() {
			t.Fatal("expected Write to fail when session flag cannot be created")
		}
		// Newly written unified slot must be rolled back.
		if _, err := os.Stat(storage.UnifiedFilePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unified file should be rolled back: %v", err)
		}
		if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
			t.Fatalf("unified keyring should be rolled back: %v", err)
		}
		// Legacy credential remains active and untouched.
		read, err := storage.Read()
		if err != nil || read.Slot != SlotLegacy || !bytes.Equal(read.Raw, legacyRaw) {
			t.Fatalf("expected legacy credential preserved, got %+v, err=%v", read, err)
		}
	})

	t.Run("Unified->Legacy fails when flag cannot be removed", func(t *testing.T) {
		dir := t.TempDir()
		primaryFlagDir := filepath.Join(dir, UnifiedSessionFileName)
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     primaryFlagDir,
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		// Seed unified credential directly, then place a non-empty directory at
		// the active flag path so os.Stat succeeds (unified active) while os.Remove fails.
		if err := os.MkdirAll(filepath.Dir(storage.UnifiedFilePath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(storage.UnifiedFilePath, unifiedRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = kr.set(KeyringService, UnifiedKeyringUser, string(unifiedRaw))
		if err := os.MkdirAll(primaryFlagDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(primaryFlagDir, "child"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}

		rep := storage.Write(legacyRaw)
		if rep.OK() {
			t.Fatal("expected Unified->Legacy to fail when session flag cannot be removed")
		}
		// Unified slot must NOT have been deleted since flag still points to it.
		if _, err := kr.get(KeyringService, UnifiedKeyringUser); err != nil {
			t.Fatalf("unified keyring should remain intact when flag unlink fails: %v", err)
		}
	})

	t.Run("Legacy write warns instead of aborting when only inactive secondary flag fails removal", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		inactiveFlagDir := filepath.Join(dir, "cli", FileUnifiedSessionFileName)
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: inactiveFlagDir,
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		// Make inactive file-adjacent flag a non-empty directory.
		if err := os.MkdirAll(inactiveFlagDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inactiveFlagDir, "child"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}

		rep := storage.Write(legacyRaw)
		if !rep.OK() || rep.Slot != SlotLegacy {
			t.Fatalf("expected legacy write to succeed when active flag was removed, got %+v", rep)
		}
		if rep.Error() == nil {
			t.Fatal("expected warning error for failed inactive flag removal")
		}
		if _, err := os.Stat(storage.SessionFlagPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("active primary flag should be removed: %v", err)
		}
		if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
			t.Fatalf("stale unified keyring should still be cleaned up: %v", err)
		}
	})

	t.Run("SlotForceOn rolls back newly written unified slot if flag creation fails", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			SlotMode:            SlotForceOn,
			KeyringBypassed:     func() bool { return false },
			ensureFlagFn:        func(string) error { return errors.New("permission denied") },
		}
		kr.attach(storage)

		rep := storage.Write(unifiedRaw)
		if rep.OK() {
			t.Fatal("expected SlotForceOn write to fail when flag creation fails")
		}
		if _, err := os.Stat(storage.UnifiedFilePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unified file should be rolled back in SlotForceOn: %v", err)
		}
		if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
			t.Fatalf("unified keyring should be rolled back in SlotForceOn: %v", err)
		}
	})

	t.Run("Unified write rejects empty flag path before writing", func(t *testing.T) {
		kr := newMockKeyring()
		storage := &Storage{
			Service:         KeyringService,
			User:            KeyringUser,
			UnifiedUser:     UnifiedKeyringUser,
			KeyringBypassed: func() bool { return false },
		}
		kr.attach(storage)
		rep := storage.Write(unifiedRaw)
		if rep.OK() || rep.Error() == nil {
			t.Fatalf("expected empty flag path to fail write, got %+v", rep)
		}
		if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
			t.Fatalf("keyring should not be written when flag path is empty: %v", err)
		}
	})
}

func TestSlottedForcedModesAndPartialWrites(t *testing.T) {
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	legacyRaw := makeTokenFile(t, "legacy@example.com", "sub-l", "ref-l", expiry)
	unifiedRaw := makeUnifiedTokenFile(t, "unified@example.com", "sub-u", "ref-u", expiry)

	t.Run("SlotForceOn writes legacy token into unified slot and ensures flag", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			SlotMode:            SlotForceOn,
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)

		rep := storage.Write(legacyRaw)
		if !rep.OK() || rep.Slot != SlotUnified || rep.Error() != nil {
			t.Fatalf("SlotForceOn write = %+v, err=%v", rep, rep.Error())
		}
		if _, err := os.Stat(storage.UnifiedFilePath); err != nil {
			t.Fatalf("expected unified file written: %v", err)
		}
		if _, err := os.Stat(storage.SessionFlagPath); err != nil {
			t.Fatalf("expected session flag ensured: %v", err)
		}
		if _, err := os.Stat(storage.FilePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy file should not be written in SlotForceOn: %v", err)
		}
	})

	t.Run("SlotForceOff writes unified token into legacy slot, clears both flags, keeps unified slot", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if err := os.WriteFile(storage.FileSessionFlagPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}

		storage.SlotMode = SlotForceOff
		rep := storage.Write(unifiedRaw)
		if !rep.OK() || rep.Slot != SlotLegacy || rep.Error() != nil {
			t.Fatalf("SlotForceOff write = %+v, err=%v", rep, rep.Error())
		}
		for _, p := range []string{storage.SessionFlagPath, storage.FileSessionFlagPath} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("flag %s should be cleared in SlotForceOff: %v", p, err)
			}
		}
		// Forced legacy does not delete SlotUnified credentials.
		if _, err := os.Stat(storage.UnifiedFilePath); err != nil {
			t.Fatalf("unified file should be preserved in SlotForceOff: %v", err)
		}
	})

	t.Run("KeyringBypassed writes file-adjacent flag only and prefers file over stale keyring on Read", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return true },
		}
		kr.attach(storage)

		rep := storage.Write(unifiedRaw)
		if !rep.OK() || rep.Slot != SlotUnified {
			t.Fatalf("bypassed write = %+v, err=%v", rep, rep.Error())
		}
		if _, err := os.Stat(storage.FileSessionFlagPath); err != nil {
			t.Fatalf("file-adjacent flag missing: %v", err)
		}
		if _, err := os.Stat(storage.SessionFlagPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("primary flag must not be created when bypassed: %v", err)
		}
		// Put a different stale credential in the keyring; bypassed Read must prefer the live file!
		staleKeyring := makeUnifiedTokenFile(t, "stale-kr@example.com", "sub-kr", "ref-kr", expiry)
		_ = kr.set(KeyringService, UnifiedKeyringUser, string(staleKeyring))
		read, err := storage.Read()
		if err != nil || read.Source != SourceFile || !bytes.Equal(read.Raw, unifiedRaw) {
			t.Fatalf("bypassed Read = (%+v, %v), want live file credential", read, err)
		}
	})

	t.Run("Partial mirror write and stale unified cleanup errors surface without failing OK write", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		// Keyring set fails for legacy, file succeeds; unified keyring delete also fails.
		kr.setErr[kr.key(KeyringService, KeyringUser)] = errors.New("keyring locked")
		kr.deleteErr[kr.key(KeyringService, UnifiedKeyringUser)] = errors.New("cleanup locked")
		rep := storage.Write(legacyRaw)
		if !rep.OK() || rep.Slot != SlotLegacy || rep.Error() == nil {
			t.Fatalf("partial write = %+v, err=%v", rep, rep.Error())
		}
		if len(rep.Written) != 1 || rep.Written[0] != SourceFile {
			t.Fatalf("written = %v, want [file]", rep.Written)
		}
		// Also test keyring-only success when file path is blocked by a directory.
		delete(kr.setErr, kr.key(KeyringService, KeyringUser))
		delete(kr.deleteErr, kr.key(KeyringService, UnifiedKeyringUser))
		blockedDir := filepath.Join(dir, "blocked-file")
		if err := os.MkdirAll(blockedDir, 0o700); err != nil {
			t.Fatal(err)
		}
		storage.FilePath = blockedDir
		rep = storage.Write(legacyRaw)
		if !rep.OK() || len(rep.Written) != 1 || rep.Written[0] != SourceKeyring || rep.Error() == nil {
			t.Fatalf("keyring-only write = %+v, err=%v", rep, rep.Error())
		}
	})

	t.Run("ReadActiveState performs a single keyring read", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		kr.getCalls = 0
		state, err := storage.ReadActiveState()
		if err != nil || state.CurrentErr != nil || state.Target.Slot != SlotUnified || state.Target.KeyringService != KeyringService {
			t.Fatalf("ReadActiveState = (%+v, %v)", state, err)
		}
		if kr.getCalls != 1 {
			t.Fatalf("keyring get calls = %d, want 1", kr.getCalls)
		}
	})
}

func TestFlagAndAtomicWriteSymlinkSafety(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	dir := t.TempDir()
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	legacyRaw := makeTokenFile(t, "legacy@example.com", "sub-l", "ref-l", expiry)
	unifiedRaw := makeUnifiedTokenFile(t, "unified@example.com", "sub-u", "ref-u", expiry)

	storage := &Storage{
		FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
		UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
		SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
		FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
		NoKeyring:           true,
		KeyringBypassed:     func() bool { return false },
	}
	if rep := storage.Write(legacyRaw); !rep.OK() {
		t.Fatal(rep.Error())
	}

	// Dangling symlink at SessionFlagPath: os.Stat sees ENOENT -> ActiveSlot is legacy (matches agy 1.6.3).
	if err := os.Symlink(filepath.Join(dir, "does-not-exist"), storage.SessionFlagPath); err != nil {
		t.Fatal(err)
	}
	slot, err := storage.ActiveSlot()
	if err != nil || slot != SlotLegacy {
		t.Fatalf("dangling symlink ActiveSlot = (%q, %v), want legacy", slot, err)
	}
	// Writing unified replaces the dangling symlink with a real regular 0600 file.
	if rep := storage.Write(unifiedRaw); !rep.OK() {
		t.Fatalf("write over dangling symlink flag failed: %v", rep.Error())
	}
	info, err := os.Lstat(storage.SessionFlagPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("flag after write = mode %v, err=%v", info.Mode(), err)
	}

	// Symlink to an existing file with identical content must be atomically replaced, not followed.
	outsideTarget := filepath.Join(dir, "outside-empty")
	if err := os.WriteFile(outsideTarget, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(storage.SessionFlagPath)
	if err := os.Symlink(outsideTarget, storage.SessionFlagPath); err != nil {
		t.Fatal(err)
	}
	if err := ensureFlagFile(storage.SessionFlagPath); err != nil {
		t.Fatalf("ensureFlagFile over symlink: %v", err)
	}
	info, err = os.Lstat(storage.SessionFlagPath)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected symlink flag to be replaced by regular file, got mode %v (err=%v)", info.Mode(), err)
	}

	// writeFileAtomic over symlink with identical bytes replaces symlink rather than following it.
	tokenLink := filepath.Join(dir, "token-link")
	tokenTarget := filepath.Join(dir, "token-target")
	if err := os.WriteFile(tokenTarget, legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tokenTarget, tokenLink); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(tokenLink, legacyRaw, 0o600); err != nil {
		t.Fatalf("writeFileAtomic over symlink: %v", err)
	}
	info, err = os.Lstat(tokenLink)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected writeFileAtomic to replace symlink with regular file, got %v (err=%v)", info.Mode(), err)
	}

	// ensureFlagFile rejects directories, and Write aborts before mutating SlotUnified
	// when the target unified session flag path is a directory.
	flagDir := filepath.Join(dir, "flag-is-dir")
	if err := os.MkdirAll(flagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureFlagFile(flagDir); err == nil {
		t.Fatal("expected ensureFlagFile to reject a directory")
	}
	dirFlagKr := newMockKeyring()
	dirFlagStorage := &Storage{
		Service:             KeyringService,
		User:                KeyringUser,
		UnifiedUser:         UnifiedKeyringUser,
		FilePath:            filepath.Join(dir, "dirflag-cli", LegacyTokenFileName),
		UnifiedFilePath:     filepath.Join(dir, "dirflag-cli", UnifiedTokenFileName),
		SessionFlagPath:     flagDir,
		FileSessionFlagPath: filepath.Join(dir, "dirflag-cli", FileUnifiedSessionFileName),
		KeyringBypassed:     func() bool { return false },
	}
	dirFlagKr.attach(dirFlagStorage)
	if rep := dirFlagStorage.Write(unifiedRaw); rep.OK() || rep.Error() == nil {
		t.Fatalf("expected Write to reject directory flag path, got %+v", rep)
	}
	if _, err := os.Stat(dirFlagStorage.UnifiedFilePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unified file must not be written when flag path is a directory: %v", err)
	}
	if _, err := dirFlagKr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("unified keyring must not be written when flag path is a directory: %v", err)
	}
}

func TestSlottedDelete(t *testing.T) {
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	legacyRaw := makeTokenFile(t, "legacy@example.com", "sub-l", "ref-l", expiry)
	unifiedRaw := makeUnifiedTokenFile(t, "unified@example.com", "sub-u", "ref-u", expiry)

	t.Run("auto mode backs up and clears both slots and both flags", func(t *testing.T) {
		dir := t.TempDir()
		backups := backup.New(filepath.Join(dir, "backups"))
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			Backup:              backups,
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)

		if rep := storage.Write(legacyRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if err := os.WriteFile(storage.FileSessionFlagPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := storage.Delete(); err != nil {
			t.Fatalf("Delete failed: %v", err)
		}
		for _, path := range []string{storage.FilePath, storage.UnifiedFilePath, storage.SessionFlagPath, storage.FileSessionFlagPath} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s still exists after Delete: %v", path, err)
			}
		}
		for _, user := range []string{KeyringUser, UnifiedKeyringUser} {
			if _, err := kr.get(KeyringService, user); !errors.Is(err, ErrNoCredentials) {
				t.Errorf("keyring %s still exists after Delete: %v", user, err)
			}
		}
	})

	t.Run("auto mode preserves flags if unified keyring delete fails", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		kr.deleteErr[kr.key(KeyringService, UnifiedKeyringUser)] = errors.New("keyring locked")

		if err := storage.Delete(); err == nil {
			t.Fatal("expected Delete to return keyring error")
		}
		if _, err := os.Lstat(storage.SessionFlagPath); err != nil {
			t.Fatalf("session flag should remain when unified delete fails: %v", err)
		}
	})

	t.Run("auto mode preserves flags if legacy keyring delete fails", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(legacyRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		kr.deleteErr[kr.key(KeyringService, KeyringUser)] = errors.New("legacy keyring locked")

		if err := storage.Delete(); err == nil {
			t.Fatal("expected Delete to return legacy keyring error")
		}
		// Keeping session flag prevents agy from silently signing back into stale legacy account.
		if _, err := os.Stat(storage.SessionFlagPath); err != nil {
			t.Fatalf("session flag must remain when legacy delete fails: %v", err)
		}
		if _, err := kr.get(KeyringService, UnifiedKeyringUser); !errors.Is(err, ErrNoCredentials) {
			t.Fatalf("unified keyring should still be deleted: %v", err)
		}
	})

	t.Run("forced mode deletes only the forced slot", func(t *testing.T) {
		dir := t.TempDir()
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(legacyRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if err := os.WriteFile(storage.FileSessionFlagPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}

		storage.SlotMode = SlotForceOn
		if err := storage.Delete(); err != nil {
			t.Fatalf("forced unified Delete failed: %v", err)
		}
		for _, flag := range []string{storage.SessionFlagPath, storage.FileSessionFlagPath} {
			if _, err := os.Stat(flag); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("flag %s should be removed on forced unified Delete: %v", flag, err)
			}
		}
		if _, err := os.Stat(storage.FilePath); err != nil {
			t.Fatalf("legacy file should remain untouched on forced unified Delete: %v", err)
		}
		if _, err := kr.get(KeyringService, KeyringUser); err != nil {
			t.Fatalf("legacy keyring should remain untouched on forced unified Delete: %v", err)
		}

		// Re-seed unified and test SlotForceOff Delete leaves unified slot and marker intact.
		storage.SlotMode = SlotAuto
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		storage.SlotMode = SlotForceOff
		if err := storage.Delete(); err != nil {
			t.Fatalf("forced legacy Delete failed: %v", err)
		}
		if _, err := os.Stat(storage.FilePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy file should be deleted on forced legacy Delete: %v", err)
		}
		if _, err := os.Stat(storage.UnifiedFilePath); err != nil {
			t.Fatalf("unified file should remain untouched on forced legacy Delete: %v", err)
		}
		if _, err := os.Stat(storage.SessionFlagPath); err != nil {
			t.Fatalf("session flag should remain untouched on forced legacy Delete: %v", err)
		}
	})

	t.Run("unrecognized non-empty SlotMode normalizes to SlotAuto for backup and delete", func(t *testing.T) {
		dir := t.TempDir()
		backups := backup.New(filepath.Join(dir, "backups"))
		kr := newMockKeyring()
		storage := &Storage{
			Service:             KeyringService,
			User:                KeyringUser,
			UnifiedUser:         UnifiedKeyringUser,
			FilePath:            filepath.Join(dir, "cli", LegacyTokenFileName),
			UnifiedFilePath:     filepath.Join(dir, "cli", UnifiedTokenFileName),
			SessionFlagPath:     filepath.Join(dir, UnifiedSessionFileName),
			FileSessionFlagPath: filepath.Join(dir, "cli", FileUnifiedSessionFileName),
			Backup:              backups,
			KeyringBypassed:     func() bool { return false },
		}
		kr.attach(storage)
		if rep := storage.Write(legacyRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		if rep := storage.Write(unifiedRaw); !rep.OK() {
			t.Fatal(rep.Error())
		}
		// Clear backups so we prove Delete backs up both slots under unrecognized SlotMode.
		entries, _ := backups.Managed(backup.Active)
		for _, p := range entries {
			_ = os.Remove(p)
		}
		storage.SlotMode = SlotMode("auto")
		if err := storage.Delete(); err != nil {
			t.Fatalf("Delete under SlotMode(\"auto\") failed: %v", err)
		}
		managed, _ := backups.Managed(backup.Active)
		var sawLegacy, sawUnified bool
		for _, p := range managed {
			raw, _ := os.ReadFile(p)
			if bytes.Equal(raw, legacyRaw) {
				sawLegacy = true
			}
			if bytes.Equal(raw, unifiedRaw) {
				sawUnified = true
			}
		}
		if !sawLegacy || !sawUnified {
			t.Fatalf("expected both slots backed up under SlotMode(\"auto\"), legacy=%t unified=%t", sawLegacy, sawUnified)
		}
	})
}

func TestSlottedReadDoesNotFallBackAcrossSlots(t *testing.T) {
	dir := t.TempDir()
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	legacyRaw := makeTokenFile(t, "legacy@example.com", "sub-l", "ref-l", expiry)
	unifiedRaw := makeUnifiedTokenFile(t, "unified@example.com", "sub-u", "ref-u", expiry)

	storage := &Storage{
		FilePath:        filepath.Join(dir, "cli", LegacyTokenFileName),
		UnifiedFilePath: filepath.Join(dir, "cli", UnifiedTokenFileName),
		SessionFlagPath: filepath.Join(dir, UnifiedSessionFileName),
		NoKeyring:       true,
		KeyringBypassed: func() bool { return false },
	}
	if err := os.MkdirAll(filepath.Dir(storage.FilePath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Only legacy file present, but unified flag exists -> ErrNoCredentials.
	if err := os.WriteFile(storage.FilePath, legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storage.SessionFlagPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Read(); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("expected ErrNoCredentials with flag + legacy-only file, got %v", err)
	}

	// Only unified file present, no flag -> ErrNoCredentials.
	_ = os.Remove(storage.FilePath)
	_ = os.Remove(storage.SessionFlagPath)
	if err := os.WriteFile(storage.UnifiedFilePath, unifiedRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Read(); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("expected ErrNoCredentials with no flag + unified-only file, got %v", err)
	}
}

func TestFileStorageRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "antigravity-oauth-token")
	storage := &Storage{Service: "test", User: "test", FilePath: path, NoKeyring: true}
	raw := makeTokenFile(t, "user@example.com", "subject-1", "refresh-1", time.Now().Add(time.Hour).Format(time.RFC3339Nano))

	report := storage.Write(raw)
	if !report.OK() {
		t.Fatalf("Write failed: %v", report.Error())
	}
	if len(report.Written) != 1 || report.Written[0] != SourceFile {
		t.Fatalf("written = %v", report.Written)
	}

	read, err := storage.Read()
	if err != nil {
		t.Fatal(err)
	}
	if read.Source != SourceFile {
		t.Errorf("source = %s", read.Source)
	}
	if string(read.Raw) != string(raw) {
		t.Error("round trip content mismatch")
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("permissions = %o", info.Mode().Perm())
		}
	}

	if err := storage.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Read(); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("expected ErrNoCredentials, got %v", err)
	}
}

func TestStorageBacksUpChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	backups := backup.New(filepath.Join(dir, "backups"))
	storage := &Storage{FilePath: path, NoKeyring: true, Backup: backups}
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	first := makeTokenFile(t, "first@example.com", "subject-1", "refresh-1", expiry)
	second := makeTokenFile(t, "second@example.com", "subject-2", "refresh-2", expiry)

	if report := storage.Write(first); !report.OK() {
		t.Fatalf("first write failed: %v", report.Error())
	}
	if report := storage.Write(second); !report.OK() {
		t.Fatalf("second write failed: %v", report.Error())
	}
	managed, err := backups.Managed(backup.Active)
	if err != nil {
		t.Fatal(err)
	}
	if len(managed) != 1 {
		t.Fatalf("backups = %d, want 1", len(managed))
	}
	backedUp, err := os.ReadFile(managed[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backedUp, first) {
		t.Error("backup does not contain the previous credential")
	}

	if report := storage.Write(second); !report.OK() {
		t.Fatalf("idempotent write failed: %v", report.Error())
	}
	managed, err = backups.Managed(backup.Active)
	if err != nil {
		t.Fatal(err)
	}
	if len(managed) != 1 {
		t.Errorf("identical write created a backup: %d", len(managed))
	}

	if err := storage.Delete(); err != nil {
		t.Fatal(err)
	}
	managed, err = backups.Managed(backup.Active)
	if err != nil {
		t.Fatal(err)
	}
	if len(managed) != 2 {
		t.Errorf("backups after delete = %d, want 2", len(managed))
	}
}

func TestBackupFailureStopsWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	backupPath := filepath.Join(dir, "backups")
	if err := os.WriteFile(backupPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	storage := &Storage{FilePath: path, NoKeyring: true, Backup: backup.New(backupPath)}
	expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	first := makeTokenFile(t, "first@example.com", "subject-1", "refresh-1", expiry)
	second := makeTokenFile(t, "second@example.com", "subject-2", "refresh-2", expiry)

	if report := storage.Write(first); !report.OK() {
		t.Fatalf("first write failed: %v", report.Error())
	}
	report := storage.Write(second)
	if report.OK() {
		t.Fatal("expected backup failure")
	}
	if !errors.Is(report.Error(), ErrBackup) {
		t.Fatalf("error = %v, want ErrBackup", report.Error())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, first) {
		t.Error("credential was overwritten despite backup failure")
	}
	if err := storage.Delete(); err == nil || !errors.Is(err, ErrBackup) {
		t.Errorf("delete error = %v, want ErrBackup", err)
	}
	if err := storage.SnapshotCurrent(); err == nil || !errors.Is(err, ErrBackup) {
		t.Errorf("SnapshotCurrent error = %v, want ErrBackup", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("credential was deleted despite backup failure: %v", err)
	}
}

func TestWriteRejectsInvalidDocument(t *testing.T) {
	storage := &Storage{FilePath: filepath.Join(t.TempDir(), "token"), NoKeyring: true}
	report := storage.Write([]byte("not json"))
	if report.OK() {
		t.Error("expected write to fail")
	}
	if _, err := os.Stat(storage.FilePath); !errors.Is(err, os.ErrNotExist) {
		t.Error("invalid document must not be written")
	}
}

func TestReadRejectsCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	storage := &Storage{FilePath: path, NoKeyring: true}
	if _, err := storage.Read(); err == nil {
		t.Fatal("expected corrupt credential error")
	}
}

func TestKeyringAvailableHonorsNoKeyring(t *testing.T) {
	storage := &Storage{NoKeyring: true}
	if storage.KeyringAvailable() {
		t.Error("expected keyring to be disabled")
	}
}

// TestKeyringRoundTrip is opt-in because it writes to the real OS keyring. It
// uses a throwaway service name and never touches agy's own entry.
func TestKeyringRoundTrip(t *testing.T) {
	if os.Getenv("AGY_AUTH_KEYRING_TEST") != "1" {
		t.Skip("set AGY_AUTH_KEYRING_TEST=1 to exercise the OS keyring")
	}
	storage := &Storage{
		Service:  "agy-auth-selftest",
		User:     "selftest",
		FilePath: filepath.Join(t.TempDir(), "token"),
	}
	if !storage.KeyringAvailable() {
		t.Skip("OS keyring unavailable")
	}
	raw := makeTokenFile(t, "test@example.com", "subject-test", "refresh-test", time.Now().Add(time.Hour).Format(time.RFC3339Nano))
	report := storage.Write(raw)
	if !report.OK() {
		t.Fatalf("Write: %v", report.Error())
	}
	hasKeyring := false
	for _, source := range report.Written {
		if source == SourceKeyring {
			hasKeyring = true
		}
	}
	if !hasKeyring {
		t.Fatalf("keyring write failed: %v", report.Error())
	}
	read, err := storage.Read()
	if err != nil {
		t.Fatal(err)
	}
	if read.Source != SourceKeyring {
		t.Errorf("source = %s", read.Source)
	}
	if string(read.Raw) != string(raw) {
		t.Error("keyring round trip mismatch")
	}

	unified := makeUnifiedTokenFile(t, "unified-test@example.com", "subject-u", "refresh-u", time.Now().Add(time.Hour).Format(time.RFC3339Nano))
	report = storage.Write(unified)
	if !report.OK() || report.Slot != SlotUnified {
		t.Fatalf("unified Write: %+v (%v)", report, report.Error())
	}
	read, err = storage.Read()
	if err != nil || read.Slot != SlotUnified || read.Source != SourceKeyring || string(read.Raw) != string(unified) {
		t.Fatalf("unified keyring round trip = (%+v, %v)", read, err)
	}

	if err := storage.Delete(); err != nil {
		t.Fatal(err)
	}
	if err := storage.Delete(); err != nil && !errors.Is(err, ErrNoCredentials) {
		t.Errorf("second delete: %v", err)
	}
}

func TestDesktopTokenFileMirrorRoundTrip(t *testing.T) {
	dir := t.TempDir()
	desktopPath := filepath.Join(dir, "jetski-standalone-oauth-token")
	storage := &Storage{
		Service:         "test",
		User:            "test",
		FilePath:        filepath.Join(dir, "antigravity-oauth-token"),
		DesktopFilePath: desktopPath,
		NoKeyring:       true,
	}
	raw := makeTokenFile(t, "user@example.com", "subject-1", "refresh-1", time.Now().Add(time.Hour).Format(time.RFC3339Nano))

	if err := storage.WriteDesktopToken([]byte("not json")); err == nil {
		t.Fatal("expected invalid token to be rejected")
	}
	if _, err := os.Stat(desktopPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid token must not create desktop token file")
	}

	if err := storage.WriteDesktopToken(raw); err != nil {
		t.Fatalf("WriteDesktopToken: %v", err)
	}
	got, err := os.ReadFile(desktopPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("desktop token content mismatch")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(desktopPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("desktop token permissions = %o, want 0600", info.Mode().Perm())
		}
	}

	if err := storage.DeleteDesktopToken(); err != nil {
		t.Fatalf("DeleteDesktopToken: %v", err)
	}
	if _, err := os.Stat(desktopPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("desktop token still exists after delete: %v", err)
	}
	if err := storage.DeleteDesktopToken(); err != nil {
		t.Fatalf("idempotent DeleteDesktopToken: %v", err)
	}

	// Empty DesktopFilePath is a no-op.
	empty := &Storage{FilePath: filepath.Join(dir, "cli-token"), NoKeyring: true}
	if err := empty.WriteDesktopToken(raw); err != nil {
		t.Fatalf("empty WriteDesktopToken: %v", err)
	}
	if err := empty.DeleteDesktopToken(); err != nil {
		t.Fatalf("empty DeleteDesktopToken: %v", err)
	}
}

func TestDefaultDesktopTokenFilePathIsolation(t *testing.T) {
	t.Setenv("AGY_AUTH_DESKTOP_TOKEN_FILE", "/custom/desktop-token")
	t.Setenv("AGY_AUTH_AGY_TOKEN_FILE", "/custom/cli-token")
	if got := defaultDesktopTokenFilePath(); got != "/custom/desktop-token" {
		t.Fatalf("override desktop path = %q", got)
	}

	t.Setenv("AGY_AUTH_DESKTOP_TOKEN_FILE", "")
	if got := defaultDesktopTokenFilePath(); got != "" {
		t.Fatalf("expected empty desktop path when AGY_AUTH_AGY_TOKEN_FILE is overridden, got %q", got)
	}
}
