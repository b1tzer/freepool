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
	// WebDAV (v0.6.0). The password is stored encrypted, like the
	// OAuth client secrets.
	keyDavEnabled           = "dav.enabled"
	keyDavUsername          = "dav.username"
	keyDavPassword          = "dav.password"
	keyDavBackend           = "dav.backend"
	keyDavMaxUploadBytes    = "dav.max_upload_bytes"
	keyDavLockTimeoutSecond = "dav.lock_timeout_seconds"
	keyDavMaxDepth          = "dav.max_depth"
	// Username/password login (v0.14.0). The bcrypt hash is stored
	// encrypted, like the OAuth client secrets; an empty hash means
	// "no password set yet" and the bootstrap rule applies (the API
	// token is the password, username "admin" unless changed).
	keyAuthUsername     = "auth.username"
	keyAuthPasswordHash = "auth.password_hash"
)

// Defaults: the values a fresh install behaves with before anything
// is saved. The allowlist defaults are the owner's own accounts.
const (
	defaultWriteStopFraction  = 0.85
	defaultTrashRetentionDays = 7
	defaultAllowGitHub        = "b1tzer"
	defaultAllowGoogle        = "wk983843@gmail.com"
	// WebDAV defaults (v0.6.0): off until enabled in Settings.
	defaultDavUsername          = "dav"
	defaultDavMaxUploadBytes    = 5 * 1024 * 1024 * 1024 // 5 GiB, like the browser single-PUT limit
	defaultDavLockTimeoutSecond = 3600
	defaultDavMaxDepth          = 1
	// Username/password login (v0.14.0): the bootstrap username
	// before any username change.
	defaultAuthUsername = "admin"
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
	// WebDAV (v0.6.0). DavPassword is decrypted; never serialized
	// to an API response. DavBackend "" means best-fit placement
	// like the REST API; a backend name pins WebDAV uploads to it.
	DavEnabled           bool
	DavUsername          string
	DavPassword          string
	DavBackend           string
	DavMaxUploadBytes    int64
	DavLockTimeoutSecond int
	DavMaxDepth          int
	// Username/password login (v0.14.0). AuthPasswordHash is the
	// bcrypt hash, decrypted; never serialized to an API response
	// (only password_set is exposed). Empty means no password has
	// been set yet — the bootstrap rule applies (see auth.go).
	AuthUsername     string
	AuthPasswordHash string
}

func defaultSettings() Settings {
	return Settings{
		AllowGitHub:          []string{defaultAllowGitHub},
		AllowGoogle:          []string{defaultAllowGoogle},
		VerifyOnComplete:     true,
		WriteStopFraction:    defaultWriteStopFraction,
		TrashRetentionDays:   defaultTrashRetentionDays,
		DavUsername:          defaultDavUsername,
		DavMaxUploadBytes:    defaultDavMaxUploadBytes,
		DavLockTimeoutSecond: defaultDavLockTimeoutSecond,
		DavMaxDepth:          defaultDavMaxDepth,
		AuthUsername:         defaultAuthUsername,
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
	// WebDAV (v0.6.0).
	enabled, err = getSettingOr(s, keyDavEnabled, "")
	if err != nil {
		return Settings{}, err
	}
	out.DavEnabled = enabled == "1"
	if out.DavUsername, err = getSettingOr(s, keyDavUsername, defaultDavUsername); err != nil {
		return Settings{}, err
	}
	davSecret, err := getSettingOr(s, keyDavPassword, "")
	if err != nil {
		return Settings{}, err
	}
	if out.DavPassword, err = decryptSecret(davSecret); err != nil {
		return Settings{}, fmt.Errorf("decrypt dav password: %v", err)
	}
	if out.DavBackend, err = getSettingOr(s, keyDavBackend, ""); err != nil {
		return Settings{}, err
	}
	maxUpStr, err := getSettingOr(s, keyDavMaxUploadBytes, "")
	if err != nil {
		return Settings{}, err
	}
	if maxUpStr != "" {
		n, err := strconv.ParseInt(maxUpStr, 10, 64)
		if err != nil || n < 1<<20 || n > 5<<30 {
			return Settings{}, fmt.Errorf("stored %s=%q is out of range 1MiB-5GiB", keyDavMaxUploadBytes, maxUpStr)
		}
		out.DavMaxUploadBytes = n
	}
	lockStr, err := getSettingOr(s, keyDavLockTimeoutSecond, "")
	if err != nil {
		return Settings{}, err
	}
	if lockStr != "" {
		n, err := strconv.Atoi(lockStr)
		if err != nil || n < 60 || n > 86400 {
			return Settings{}, fmt.Errorf("stored %s=%q is out of range 60-86400", keyDavLockTimeoutSecond, lockStr)
		}
		out.DavLockTimeoutSecond = n
	}
	depthStr, err := getSettingOr(s, keyDavMaxDepth, "")
	if err != nil {
		return Settings{}, err
	}
	if depthStr != "" {
		n, err := strconv.Atoi(depthStr)
		if err != nil || (n != 0 && n != 1) {
			return Settings{}, fmt.Errorf("stored %s=%q must be 0 or 1", keyDavMaxDepth, depthStr)
		}
		out.DavMaxDepth = n
	}
	// Username/password login (v0.14.0).
	if out.AuthUsername, err = getSettingOr(s, keyAuthUsername, defaultAuthUsername); err != nil {
		return Settings{}, err
	}
	authHash, err := getSettingOr(s, keyAuthPasswordHash, "")
	if err != nil {
		return Settings{}, err
	}
	if out.AuthPasswordHash, err = decryptSecret(authHash); err != nil {
		return Settings{}, fmt.Errorf("decrypt auth password hash: %v", err)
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
	// WebDAV (v0.6.0).
	if strings.ContainsAny(st.DavUsername, " \t\r\n") || len(st.DavUsername) > 100 {
		return fmt.Errorf("dav username looks invalid: %q", st.DavUsername)
	}
	if st.DavEnabled && (st.DavUsername == "" || st.DavPassword == "") {
		return fmt.Errorf("dav is enabled but username/password are not set")
	}
	if strings.ContainsAny(st.DavBackend, " \t\r\n") {
		return fmt.Errorf("dav backend looks invalid: %q", st.DavBackend)
	}
	if st.DavMaxUploadBytes < 1<<20 || st.DavMaxUploadBytes > 5<<30 {
		return fmt.Errorf("dav max_upload_bytes must be 1MiB-5GiB")
	}
	if st.DavLockTimeoutSecond < 60 || st.DavLockTimeoutSecond > 86400 {
		return fmt.Errorf("dav lock_timeout_seconds must be 60-86400")
	}
	if st.DavMaxDepth != 0 && st.DavMaxDepth != 1 {
		return fmt.Errorf("dav max_depth must be 0 or 1")
	}
	// Username/password login (v0.14.0).
	if err := validateAuthUsername(st.AuthUsername); err != nil {
		return err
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
	// WebDAV (v0.6.0). The password is stored encrypted, like the
	// OAuth secrets; the caller passes the stored password through
	// when the UI left the field blank.
	if err := set(keyDavEnabled, boolStr(st.DavEnabled)); err != nil {
		return nil, err
	}
	if err := set(keyDavUsername, st.DavUsername); err != nil {
		return nil, err
	}
	enc, err = encryptSecret(st.DavPassword)
	if err != nil {
		return nil, err
	}
	if err := set(keyDavPassword, enc); err != nil {
		return nil, err
	}
	if err := set(keyDavBackend, st.DavBackend); err != nil {
		return nil, err
	}
	if err := set(keyDavMaxUploadBytes, strconv.FormatInt(st.DavMaxUploadBytes, 10)); err != nil {
		return nil, err
	}
	if err := set(keyDavLockTimeoutSecond, strconv.Itoa(st.DavLockTimeoutSecond)); err != nil {
		return nil, err
	}
	if err := set(keyDavMaxDepth, strconv.Itoa(st.DavMaxDepth)); err != nil {
		return nil, err
	}
	// Username/password login (v0.14.0). The hash is stored
	// encrypted, like the OAuth secrets; the caller passes the
	// stored hash through when it is not changing it.
	if err := set(keyAuthUsername, st.AuthUsername); err != nil {
		return nil, err
	}
	enc, err = encryptSecret(st.AuthPasswordHash)
	if err != nil {
		return nil, err
	}
	if err := set(keyAuthPasswordHash, enc); err != nil {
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
	add(keyDavEnabled, cur.DavEnabled != st.DavEnabled)
	add(keyDavUsername, cur.DavUsername != st.DavUsername)
	add(keyDavPassword, cur.DavPassword != st.DavPassword)
	add(keyDavBackend, cur.DavBackend != st.DavBackend)
	add(keyDavMaxUploadBytes, cur.DavMaxUploadBytes != st.DavMaxUploadBytes)
	add(keyDavLockTimeoutSecond, cur.DavLockTimeoutSecond != st.DavLockTimeoutSecond)
	add(keyDavMaxDepth, cur.DavMaxDepth != st.DavMaxDepth)
	add(keyAuthUsername, cur.AuthUsername != st.AuthUsername)
	add(keyAuthPasswordHash, cur.AuthPasswordHash != st.AuthPasswordHash)
	return changed, nil
}

// validateAuthUsername checks a login username: 1-64 chars, no
// whitespace or control characters. Shared by validateSettings
// and the change-username handler.
func validateAuthUsername(name string) error {
	if name == "" {
		return fmt.Errorf("username required")
	}
	if len(name) > 64 {
		return fmt.Errorf("username must be at most 64 characters")
	}
	if strings.ContainsAny(name, " \t\r\n\x00") {
		return fmt.Errorf("username must not contain whitespace")
	}
	return nil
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
