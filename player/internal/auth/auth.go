// Package auth implements the credential check that separates the Admin
// interface from Simple Mode (SPEC §9).
//
// The threat model is a trusted museum LAN, so this is deliberately modest:
// HTTP Basic authentication against a PBKDF2 hash stored in the player's
// configuration file. What matters for the spec is that destructive and
// system-administration operations require a credential that Simple Mode
// users do not have, and that no plaintext secret is ever written to source
// control or to the config file.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Cost parameters. 200k iterations of PBKDF2-SHA256 takes a few hundred
// milliseconds on a Pi 4, which is a reasonable price for a login that
// happens rarely.
const (
	iterations = 200_000
	saltLen    = 16
	keyLen     = 32
	prefix     = "pbkdf2-sha256"
)

// Hash returns an encoded password hash of the form
// "pbkdf2-sha256$<iterations>$<salt>$<key>", safe to store in the config file.
func Hash(password string) (string, error) {
	if password == "" {
		return "", errors.New("password must not be empty")
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return "", fmt.Errorf("derive key: %w", err)
	}
	return strings.Join([]string{
		prefix,
		strconv.Itoa(iterations),
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	}, "$"), nil
}

// Verify reports whether password matches the encoded hash. A malformed hash
// never verifies.
func Verify(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != prefix {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}
