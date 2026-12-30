// Secret handling: one master key, two derived keys.
//
// The master key encrypts OAuth client secrets at rest (AES-256-GCM)
// and signs session cookies (HMAC-SHA256). It comes from
// FREEPOOL_SECRET_KEY (64 hex chars or base64, 32 bytes) or from a
// 0600 file (FREEPOOL_SECRET_KEY_FILE, default secret.key) that is
// auto-generated on first start and whose path is logged — the key
// itself is never logged, printed, or returned by any API.
//
// The two uses derive separate keys from the master key, so a
// session signature can never be mistaken for ciphertext and vice
// versa. Settings values are encrypted with the "enc:v1:" prefix;
// anything without the prefix is treated as plaintext (migration
// from an unencrypted value just re-saves encrypted).

package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

var (
	// masterKey is the 32-byte master secret, loaded once at startup.
	masterKey     []byte
	encryptKey    []byte // SHA256("freepool-encrypt-v1" || masterKey)
	sessionKey    []byte // SHA256("freepool-session-v1" || masterKey)
	ticketKey     []byte // SHA256("freepool-ticket-v1" || masterKey)
	secretKeyPath string
)

func deriveKey(label string, master []byte) []byte {
	h := sha256.New()
	h.Write([]byte(label))
	h.Write(master)
	return h.Sum(nil)
}

// parseSecretKey decodes a 32-byte key from hex (64 chars) or base64.
func parseSecretKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if len(s) == 64 {
		b, err := hex.DecodeString(s)
		if err == nil && len(b) == 32 {
			return b, nil
		}
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err == nil && len(b) == 32 {
		return b, nil
	}
	b, err = base64.RawURLEncoding.DecodeString(s)
	if err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, fmt.Errorf("secret key must be 32 bytes as 64 hex chars or base64")
}

// initSecretKey loads the master key from the environment, or from
// the key file, or generates and stores one. It is fatal to run
// without a key: OAuth secrets and sessions cannot be secured
// otherwise, and silently falling back to a random in-memory key
// would log every user out on every restart.
func initSecretKey() error {
	if v := os.Getenv("FREEPOOL_SECRET_KEY"); v != "" {
		b, err := parseSecretKey(v)
		if err != nil {
			return fmt.Errorf("FREEPOOL_SECRET_KEY: %v", err)
		}
		masterKey = b
		secretKeyPath = "(environment)"
	} else {
		path := os.Getenv("FREEPOOL_SECRET_KEY_FILE")
		if path == "" {
			path = "secret.key"
		}
		secretKeyPath = path
		data, err := os.ReadFile(path)
		if err == nil {
			b, perr := parseSecretKey(string(data))
			if perr != nil {
				return fmt.Errorf("secret key file %s: %v", path, perr)
			}
			masterKey = b
		} else if os.IsNotExist(err) {
			key := make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return err
			}
			hexKey := hex.EncodeToString(key)
			if dir := filepath.Dir(path); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0700); err != nil {
					return err
				}
			}
			if err := os.WriteFile(path, []byte(hexKey+"\n"), 0600); err != nil {
				return err
			}
			masterKey = key
			log.Printf("generated a new secret key file at %s (0600) — back it up with the database; losing it invalidates sessions and stored OAuth secrets", path)
		} else {
			return err
		}
	}
	encryptKey = deriveKey("freepool-encrypt-v1", masterKey)
	sessionKey = deriveKey("freepool-session-v1", masterKey)
	ticketKey = deriveKey("freepool-ticket-v1", masterKey)
	return nil
}

// encryptSecret encrypts a plaintext secret for storage. Empty input
// stays empty (an unset secret is not an encrypted empty string).
func encryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	block, err := aes.NewCipher(encryptKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return "enc:v1:" + base64.StdEncoding.EncodeToString(sealed), nil
}

// decryptSecret reverses encryptSecret. Values without the prefix
// are returned as-is, so a plaintext value stored before encryption
// (or seeded by hand) still works and is re-saved encrypted on the
// next settings save.
func decryptSecret(stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	if !strings.HasPrefix(stored, "enc:v1:") {
		return stored, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, "enc:v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(encryptKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", fmt.Errorf("ciphertext too short")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// hmacSign returns the hex HMAC-SHA256 of msg under the session key.
func hmacSign(msg string) string {
	mac := hmac.New(sha256.New, sessionKey)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}
