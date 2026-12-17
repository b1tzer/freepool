// Settings: the values the Settings tab edits, cached in memory.
//
// The cache is loaded once at startup (seeded from the environment
// when a key is still empty) and reloaded on every save, so request
// paths never touch the store for settings — effectiveCapacity,
// the trash retention and the verify toggle all read the cache.
// The store is the source of truth; the cache is a read mirror.
//
// Secrets (OAuth client secrets) are stored encrypted (AES-256-GCM,
// see crypto.go) and decrypted only into the cache. The cache never
// leaves the process; GET /api/settings only ever returns masked
// secrets (has_secret + last 4 chars).

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Setting keys in the store.
const (
	keyGitHubEnabled      = "oauth.github.enabled"
	keyGitHubClientID     = "oauth.github.client_id"
	keyGitHubClientSecret = "oauth.github.client_secret"
	keyGoogleEnabled      = "oauth.google.enabled"
	keyGoogleClientID     = "oauth.google.client_id"
	keyGoogleClientSecret = "oauth.google.client_secret"
	keyAllowGitHub        = "allowlist.github"
	keyAllowGoogle        = "allowlist.google"
	keyVerifyOnComplete   = "verify_on_complete"
	keyWriteStopFraction  = "write_stop_fraction"
	keyTrashRetentionDays = "trash_retention_days"
)

// Defaults: the values a fresh install behaves with before anything
// is saved. The allowlist defaults are the owner's own accounts.
const (
	defaultWriteStopFraction  = 0.85
	defaultTrashRetentionDays = 7
	defaultAllowGitHub        = "b1tzer"
	defaultAllowGoogle        = "wk983843@gmail.com"
)

type Settings struct {
	GitHubEnabled      bool
	GitHubClientID     string
	GitHubClientSecret string // decrypted; never serialized to an API response
	GoogleEnabled      bool
	GoogleClientID     string
	GoogleClientSecret string   // decrypted; never serialized to an API response
	AllowGitHub        []string // GitHub logins, lowercased
	AllowGoogle        []string // Google emails, lowercased
	VerifyOnComplete   bool
	WriteStopFraction  float64
	TrashRetentionDays int
}

func defaultSettings() Settings {
	return Settings{
		AllowGitHub:        []string{defaultAllowGitHub},
		AllowGoogle:        []string{defaultAllowGoogle},
		VerifyOnComplete:   true,
		WriteStopFraction:  defaultWriteStopFraction,
		TrashRetentionDays: defaultTrashRetentionDays,
	}
}

var settingsCache struct {
	sync.RWMutex
	s Settings
}

func init() { settingsCache.s = defaultSettings() }

// getSettings returns a copy of the cached settings.
func getSettings() Settings {
	settingsCache.RLock()
	defer settingsCache.RUnlock()
	return settingsCache.s
}

// writeStopFraction is what effectiveCapacity and /api/quota use.
func writeStopFraction() float64 {
	return getSettings().WriteStopFraction
}

// trashRetentionSeconds is what /api/reconcile uses for the purge cut-off.
func trashRetentionSeconds() int64 {
	return int64(getSettings().TrashRetentionDays) * 24 * 3600
}

// verifyOnCompleteEnabled is what /api/complete uses for HEAD verification.
func verifyOnCompleteEnabled() bool {
	return getSettings().VerifyOnComplete
}

// splitAllowlist parses a comma-separated allowlist: trim, drop
// empties, lowercase (GitHub logins and emails compare
// case-insensitively).
func splitAllowlist(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func joinAllowlist(list []string) string { return strings.Join(list, ",") }

// getSettingOr returns the stored value, or def when the key is
// missing. Any other error is returned; callers fail startup on it.
func getSettingOr(s Store, key, def string) (string, error) {
	v, err := s.GetSetting(key)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return def, nil
		}
		return "", err
	}
	return v, nil
}

// loadSettings reads every setting from the store, decrypts secrets,
// and applies defaults. Env seeding runs first: on a fresh install
// (or a fresh store) any key that is still empty is seeded from the
// environment, so FREEPOOL_GITHUB_CLIENT_ID/SECRET and friends keep
// working as bootstrap values and the Settings tab can take over
// from there. Env never overrides a saved value.
func loadSettings(s Store) (Settings, error) {
	seed := map[string]string{
		keyGitHubClientID:     os.Getenv("FREEPOOL_GITHUB_CLIENT_ID"),
		keyGitHubClientSecret: os.Getenv("FREEPOOL_GITHUB_CLIENT_SECRET"),
		keyGoogleClientID:     os.Getenv("FREEPOOL_GOOGLE_CLIENT_ID"),
		keyGoogleClientSecret: os.Getenv("FREEPOOL_GOOGLE_CLIENT_SECRET"),
		keyAllowGitHub:        os.Getenv("FREEPOOL_ALLOWED_GITHUB_USERS"),
		keyAllowGoogle:        os.Getenv("FREEPOOL_ALLOWED_GOOGLE_EMAILS"),
	}
	// Env secrets are stored encrypted, like UI-saved ones.
	for key, val := range seed {
		if val == "" {
			continue
		}
		if _, err := s.GetSetting(key); err == nil {
			continue // already saved: env must not override it
		} else if !errors.Is(err, ErrNotFound) {
			return Settings{}, err
		}
		toStore := val
		if key == keyGitHubClientSecret || key == keyGoogleClientSecret {
			enc, err := encryptSecret(val)
			if err != nil {
				return Settings{}, err
			}
			toStore = enc
		}
		if err := s.SetSetting(key, toStore); err != nil {
			return Settings{}, err
		}
	}

	out := defaultSettings()
	var err error
	enabled, err := getSettingOr(s, keyGitHubEnabled, "")
	if err != nil {
		return Settings{}, err
	}
	out.GitHubEnabled = enabled == "1"
	if out.GitHubClientID, err = getSettingOr(s, keyGitHubClientID, ""); err != nil {
		return Settings{}, err
	}
	ghSecret, err := getSettingOr(s, keyGitHubClientSecret, "")
	if err != nil {
		return Settings{}, err
	}
	if out.GitHubClientSecret, err = decryptSecret(ghSecret); err != nil {
		return Settings{}, fmt.Errorf("decrypt github secret: %v", err)
	}
	enabled, err = getSettingOr(s, keyGoogleEnabled, "")
	if err != nil {
		return Settings{}, err
	}
	out.GoogleEnabled = enabled == "1"
	if out.GoogleClientID, err = getSettingOr(s, keyGoogleClientID, ""); err != nil {
		return Settings{}, err
	}
	gSecret, err := getSettingOr(s, keyGoogleClientSecret, "")
	if err != nil {
		return Settings{}, err
	}
	if out.GoogleClientSecret, err = decryptSecret(gSecret); err != nil {
		return Settings{}, fmt.Errorf("decrypt google secret: %v", err)
	}
	allowGH, err := getSettingOr(s, keyAllowGitHub, defaultAllowGitHub)
	if err != nil {
		return Settings{}, err
	}
	out.AllowGitHub = splitAllowlist(allowGH)
	allowG, err := getSettingOr(s, keyAllowGoogle, defaultAllowGoogle)
	if err != nil {
		return Settings{}, err
	}
	out.AllowGoogle = splitAllowlist(allowG)
	// FREEPOOL_VERIFY keeps its old meaning at seed time: unset
	// means verify on; "0" means off. A saved setting wins over env.
	verifyDef := "1"
	if os.Getenv("FREEPOOL_VERIFY") == "0" {
		verifyDef = "0"
	}
	verify, err := getSettingOr(s, keyVerifyOnComplete, verifyDef)
	if err != nil {
		return Settings{}, err
	}
	out.VerifyOnComplete = verify != "0"
	fracStr, err := getSettingOr(s, keyWriteStopFraction, "")
	if err != nil {
		return Settings{}, err
	}
	if fracStr != "" {
		f, err := strconv.ParseFloat(fracStr, 64)
		if err != nil || f < 0.5 || f > 0.95 {
			return Settings{}, fmt.Errorf("stored %s=%q is out of range 0.5-0.95", keyWriteStopFraction, fracStr)
		}
		out.WriteStopFraction = f
	}
	daysStr, err := getSettingOr(s, keyTrashRetentionDays, "")
	if err != nil {
		return Settings{}, err
	}
	if daysStr != "" {
		d, err := strconv.Atoi(daysStr)
		if err != nil || d < 1 || d > 90 {
			return Settings{}, fmt.Errorf("stored %s=%q is out of range 1-90", keyTrashRetentionDays, daysStr)
		}
		out.TrashRetentionDays = d
	}
	return out, nil
}

// initSettings loads the settings from the store into the cache.
// Called once at startup, after initSecretKey and openStore.
func initSettings(s Store) error {
	st, err := loadSettings(s)
	if err != nil {
		return err
	}
	settingsCache.Lock()
	settingsCache.s = st
	settingsCache.Unlock()
	return nil
}

// validateSettings checks a Settings value the same way for UI saves
// and for startup loads (ranges, formats). It does not check whether
// a secret is present — an enabled provider with empty credentials
// simply cannot start a login; the login endpoint reports that.
func validateSettings(st Settings) error {
	if st.WriteStopFraction < 0.5 || st.WriteStopFraction > 0.95 {
		return fmt.Errorf("write_stop_fraction must be 0.5-0.95")
	}
	if st.TrashRetentionDays < 1 || st.TrashRetentionDays > 90 {
		return fmt.Errorf("trash_retention_days must be 1-90")
	}
	for _, id := range []string{st.GitHubClientID, st.GoogleClientID} {
		if id != "" && (strings.ContainsAny(id, " \t\r\n") || len(id) < 5 || len(id) > 200) {
			return fmt.Errorf("client_id looks invalid: %q", id)
		}
	}
	for _, entry := range st.AllowGitHub {
		if strings.ContainsAny(entry, " \t\r\n@") {
			return fmt.Errorf("github allowlist entry looks invalid: %q", entry)
		}
	}
	for _, entry := range st.AllowGoogle {
		if !strings.Contains(entry, "@") || strings.ContainsAny(entry, " \t\r\n") {
			return fmt.Errorf("google allowlist entry must be an email: %q", entry)
		}
	}
	return nil
}

// saveSettings validates, persists (secrets encrypted) and reloads
// the cache. It returns the changed key names for the audit entry.
// Callers pass the current stored secret through when the UI left
// the secret field blank ("keep the stored one"); an empty secret
// here means "clear the stored secret".
func saveSettings(s Store, st Settings) ([]string, error) {
	if err := validateSettings(st); err != nil {
		return nil, err
	}
	changed, err := diffSettings(s, st)
	if err != nil {
		return nil, err
	}
	set := func(key, val string) error {
		if err := s.SetSetting(key, val); err != nil {
			return err
		}
		return nil
	}
	boolStr := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	if err := set(keyGitHubEnabled, boolStr(st.GitHubEnabled)); err != nil {
		return nil, err
	}
	if err := set(keyGitHubClientID, st.GitHubClientID); err != nil {
		return nil, err
	}
	enc, err := encryptSecret(st.GitHubClientSecret)
	if err != nil {
		return nil, err
	}
	if err := set(keyGitHubClientSecret, enc); err != nil {
		return nil, err
	}
	if err := set(keyGoogleEnabled, boolStr(st.GoogleEnabled)); err != nil {
		return nil, err
	}
	if err := set(keyGoogleClientID, st.GoogleClientID); err != nil {
		return nil, err
	}
	enc, err = encryptSecret(st.GoogleClientSecret)
	if err != nil {
		return nil, err
	}
	if err := set(keyGoogleClientSecret, enc); err != nil {
		return nil, err
	}
	if err := set(keyAllowGitHub, joinAllowlist(st.AllowGitHub)); err != nil {
		return nil, err
	}
	if err := set(keyAllowGoogle, joinAllowlist(st.AllowGoogle)); err != nil {
		return nil, err
	}
	if err := set(keyVerifyOnComplete, boolStr(st.VerifyOnComplete)); err != nil {
		return nil, err
	}
	if err := set(keyWriteStopFraction, strconv.FormatFloat(st.WriteStopFraction, 'f', -1, 64)); err != nil {
		return nil, err
	}
	if err := set(keyTrashRetentionDays, strconv.Itoa(st.TrashRetentionDays)); err != nil {
		return nil, err
	}
	fresh, err := loadSettings(s)
	if err != nil {
		return nil, err
	}
	settingsCache.Lock()
	settingsCache.s = fresh
	settingsCache.Unlock()
	return changed, nil
}

// diffSettings compares the input against the stored values and
// returns the key names that differ. Secret values are compared as
// plaintext in memory only; the diff result carries key names, never
// values.
func diffSettings(s Store, st Settings) ([]string, error) {
	cur, err := loadSettings(s)
	if err != nil {
		return nil, err
	}
	var changed []string
	add := func(key string, diff bool) {
		if diff {
			changed = append(changed, key)
		}
	}
	add(keyGitHubEnabled, cur.GitHubEnabled != st.GitHubEnabled)
	add(keyGitHubClientID, cur.GitHubClientID != st.GitHubClientID)
	add(keyGitHubClientSecret, cur.GitHubClientSecret != st.GitHubClientSecret)
	add(keyGoogleEnabled, cur.GoogleEnabled != st.GoogleEnabled)
	add(keyGoogleClientID, cur.GoogleClientID != st.GoogleClientID)
	add(keyGoogleClientSecret, cur.GoogleClientSecret != st.GoogleClientSecret)
	add(keyAllowGitHub, joinAllowlist(cur.AllowGitHub) != joinAllowlist(st.AllowGitHub))
	add(keyAllowGoogle, joinAllowlist(cur.AllowGoogle) != joinAllowlist(st.AllowGoogle))
	add(keyVerifyOnComplete, cur.VerifyOnComplete != st.VerifyOnComplete)
	add(keyWriteStopFraction, cur.WriteStopFraction != st.WriteStopFraction)
	add(keyTrashRetentionDays, cur.TrashRetentionDays != st.TrashRetentionDays)
	return changed, nil
}

// maskSecret returns the masked form for API output: whether a secret
// is stored, plus its last 4 characters for recognition. The value
// itself never leaves the server.
func maskSecret(secret string) (hasSecret bool, last4 string) {
	if secret == "" {
		return false, ""
	}
	if len(secret) <= 4 {
		return true, "****"
	}
	return true, secret[len(secret)-4:]
}
