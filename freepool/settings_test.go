package main

// Settings, encryption and session-key tests.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
)

// testSecretKey generates a random 32-byte key and installs it as
// the master key (test-only value, never a real credential).
func testSecretKey(t *testing.T) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FREEPOOL_SECRET_KEY", hex.EncodeToString(key))
	t.Setenv("FREEPOOL_SECRET_KEY_FILE", filepath.Join(t.TempDir(), "secret.key"))
	if err := initSecretKey(); err != nil {
		t.Fatalf("initSecretKey: %v", err)
	}
}

func TestSecretKeyGenerateAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.key")
	t.Setenv("FREEPOOL_SECRET_KEY", "")
	t.Setenv("FREEPOOL_SECRET_KEY_FILE", path)
	if err := initSecretKey(); err != nil {
		t.Fatalf("initSecretKey: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("key file not created: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("key file mode %o, want 0600", info.Mode().Perm())
	}
	first := masterKey
	// A second init loads the same key from the file.
	if err := initSecretKey(); err != nil {
		t.Fatalf("second initSecretKey: %v", err)
	}
	if hex.EncodeToString(first) != hex.EncodeToString(masterKey) {
		t.Fatal("second init loaded a different key")
	}
	// A bad env key is fatal, not silently ignored.
	t.Setenv("FREEPOOL_SECRET_KEY", "not-a-key")
	if err := initSecretKey(); err == nil {
		t.Fatal("bad FREEPOOL_SECRET_KEY should fail")
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	testSecretKey(t)
	secret := "gho_test-secret-value-1234"
	enc, err := encryptSecret(secret)
	if err != nil {
		t.Fatalf("encryptSecret: %v", err)
	}
	if enc == secret || !strings.HasPrefix(enc, "enc:v1:") {
		t.Fatalf("encrypted form wrong: %q", enc)
	}
	plain, err := decryptSecret(enc)
	if err != nil || plain != secret {
		t.Fatalf("decryptSecret: got %q err %v", plain, err)
	}
	// Tampered ciphertext must not decrypt.
	bad := enc[:len(enc)-2] + "xx"
	if _, err := decryptSecret(bad); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
	// A different master key must not decrypt it.
	other := make([]byte, 32)
	rand.Read(other)
	saved := encryptKey
	encryptKey = deriveKey("freepool-encrypt-v1", other)
	if _, err := decryptSecret(enc); err == nil {
		t.Fatal("ciphertext decrypted under a different key")
	}
	encryptKey = saved
	// Plaintext values (no prefix) pass through, for migration.
	if got, err := decryptSecret("plain-old-value"); err != nil || got != "plain-old-value" {
		t.Fatalf("plaintext passthrough: got %q err %v", got, err)
	}
	if got, err := encryptSecret(""); err != nil || got != "" {
		t.Fatalf("empty secret should stay empty: got %q err %v", got, err)
	}
}

func TestMaskSecret(t *testing.T) {
	if has, last := maskSecret(""); has || last != "" {
		t.Fatalf("empty: has=%v last=%q", has, last)
	}
	if has, last := maskSecret("abcdefgh"); !has || last != "efgh" {
		t.Fatalf("abcdefgh: has=%v last=%q", has, last)
	}
	if has, last := maskSecret("abc"); !has || last != "****" {
		t.Fatalf("short: has=%v last=%q", has, last)
	}
}

func TestSettingsValidate(t *testing.T) {
	st := defaultSettings()
	if err := validateSettings(st); err != nil {
		t.Fatalf("defaults should validate: %v", err)
	}
	st.WriteStopFraction = 0.4
	if err := validateSettings(st); err == nil {
		t.Fatal("fraction 0.4 should fail")
	}
	st = defaultSettings()
	st.WriteStopFraction = 1.01
	if err := validateSettings(st); err == nil {
		t.Fatal("fraction 1.01 should fail")
	}
	st = defaultSettings()
	st.TrashRetentionDays = 0
	if err := validateSettings(st); err == nil {
		t.Fatal("0 days should fail")
	}
	st = defaultSettings()
	st.TrashRetentionDays = 91
	if err := validateSettings(st); err == nil {
		t.Fatal("91 days should fail")
	}
	st = defaultSettings()
	st.AllowGitHub = []string{"bad name"}
	if err := validateSettings(st); err == nil {
		t.Fatal("github entry with a space should fail")
	}
	st = defaultSettings()
	st.AllowGoogle = []string{"not-an-email"}
	if err := validateSettings(st); err == nil {
		t.Fatal("google entry without @ should fail")
	}
}

// resetSettingsCache restores the default settings cache when the
// test ends. The cache is a process-global; a test that saves a
// 0.9 write-stop fraction must not leak it into other tests.
func resetSettingsCache(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		settingsCache.Lock()
		settingsCache.s = defaultSettings()
		settingsCache.Unlock()
	})
}

// setWriteStopFraction sets the cached write-stop fraction for a
// test and restores the default when the test ends. Placement tests
// that exercise the 85% cap use this instead of relying on the
// default (which is 95%, i.e. a 5% reserve).
func setWriteStopFraction(t *testing.T, f float64) {
	t.Helper()
	resetSettingsCache(t)
	settingsCache.Lock()
	settingsCache.s.WriteStopFraction = f
	settingsCache.Unlock()
}

func TestSettingsSaveLoadAndCache(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	st := defaultSettings()
	st.GitHubEnabled = true
	st.GitHubClientID = "Ov23testclientid"
	st.GitHubClientSecret = "test-github-secret"
	st.GoogleClientID = "123-test.apps.googleusercontent.com"
	st.GoogleClientSecret = "test-google-secret"
	st.WriteStopFraction = 0.9
	st.TrashRetentionDays = 30
	st.VerifyOnComplete = false
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	// The stored secrets are encrypted, never plaintext.
	raw, err := s.GetSetting(keyGitHubClientSecret)
	if err != nil {
		t.Fatalf("GetSetting: %v", err)
	}
	if !strings.HasPrefix(raw, "enc:v1:") || strings.Contains(raw, "test-github-secret") {
		t.Fatalf("github secret not encrypted at rest: %q", raw)
	}
	// A fresh load decrypts them back.
	loaded, err := loadSettings(s)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if loaded.GitHubClientSecret != "test-github-secret" || loaded.GoogleClientSecret != "test-google-secret" {
		t.Fatalf("secrets did not round-trip: %+v", loaded)
	}
	if loaded.WriteStopFraction != 0.9 || loaded.TrashRetentionDays != 30 || loaded.VerifyOnComplete {
		t.Fatalf("parameters did not round-trip: %+v", loaded)
	}
	// The cache reflects the save (request paths read the cache).
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	if got := writeStopFraction(); got != 0.9 {
		t.Fatalf("cached fraction %v, want 0.9", got)
	}
	if got := trashRetentionSeconds(); got != 30*24*3600 {
		t.Fatalf("cached retention %v, want %v", got, 30*24*3600)
	}
	if verifyOnCompleteEnabled() {
		t.Fatal("cached verify should be false")
	}
	if got := effectiveCapacity(1000); got != 900 {
		t.Fatalf("effectiveCapacity with 0.9: got %d, want 900", got)
	}
}

func TestSettingsEnvSeeding(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	t.Setenv("FREEPOOL_GITHUB_CLIENT_ID", "Ov23seeded")
	t.Setenv("FREEPOOL_GITHUB_CLIENT_SECRET", "seeded-secret")
	t.Setenv("FREEPOOL_ALLOWED_GITHUB_USERS", "SeedUser, OtherUser")
	loaded, err := loadSettings(s)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if loaded.GitHubClientID != "Ov23seeded" || loaded.GitHubClientSecret != "seeded-secret" {
		t.Fatalf("env seeding failed: %+v", loaded)
	}
	if len(loaded.AllowGitHub) != 2 || loaded.AllowGitHub[0] != "seeduser" {
		t.Fatalf("allowlist seeding/normalization failed: %v", loaded.AllowGitHub)
	}
	// Env must not override a saved value.
	st := loaded
	st.GitHubClientID = "Ov23saved"
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	loaded2, err := loadSettings(s)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if loaded2.GitHubClientID != "Ov23saved" {
		t.Fatalf("env overrode saved value: %q", loaded2.GitHubClientID)
	}
}

func TestSettingsRedisRoundTrip(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	defer mr.Close()
	s, err := openRedisStore(mr.Addr())
	if err != nil {
		t.Fatalf("openRedisStore: %v", err)
	}
	defer s.Close()
	st := defaultSettings()
	st.GitHubClientSecret = "redis-secret-value"
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	raw, err := s.GetSetting(keyGitHubClientSecret)
	if err != nil {
		t.Fatalf("GetSetting: %v", err)
	}
	if !strings.HasPrefix(raw, "enc:v1:") {
		t.Fatalf("redis secret not encrypted: %q", raw)
	}
	loaded, err := loadSettings(s)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if loaded.GitHubClientSecret != "redis-secret-value" {
		t.Fatalf("redis secret round-trip failed: %q", loaded.GitHubClientSecret)
	}
}

// TestSettingsConformanceScenario is wired into runConformance via
// the Settings scenario below (see store_conformance_test.go).
func TestSettingsMissingKey(t *testing.T) {
	s := testStore(t)
	if _, err := s.GetSetting("no-such-key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key should be ErrNotFound, got %v", err)
	}
	if err := s.SetSetting("k", "v"); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if got, err := s.GetSetting("k"); err != nil || got != "v" {
		t.Fatalf("GetSetting: got %q err %v", got, err)
	}
	if err := s.SetSetting("k", "v2"); err != nil {
		t.Fatalf("SetSetting overwrite: %v", err)
	}
	if got, _ := s.GetSetting("k"); got != "v2" {
		t.Fatalf("overwrite: got %q", got)
	}
}
