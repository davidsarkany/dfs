// Package password checks and hashes the passwords Users sign in with, and Download
// Passwords. Both share the same memory.
package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// A User's password has MinLength to MaxLength characters. A Download Password has the
// same maximum, but its minimum is a setting.
const (
	MinLength = 12
	MaxLength = 128
)

// The memory use is set by the spec: 19 MB per check, at most two checks at
// once. Two passes and one thread is what OWASP recommends for that much memory.
const (
	memoryKiB = 19 * 1024
	passes    = 2
	threads   = 1
	saltBytes = 16
	keyBytes  = 32

	maxConcurrent = 2
)

// ErrLength means that a new password is too short or too long.
var ErrLength = errors.New("the password is too short or too long")

// profile starts every stored hash, in the usual notation.
var profile = fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$", argon2.Version, memoryKiB, passes, threads)

var slots = make(chan struct{}, maxConcurrent)

// Hash returns the Argon2id hash of a new password, which must have at least minLength
// characters: the profile, the salt and the key.
func Hash(ctx context.Context, password string, minLength int) (string, error) {
	if n := utf8.RuneCountInString(password); n < minLength || n > MaxLength {
		return "", fmt.Errorf("%w: it must have %d to %d characters", ErrLength, minLength, MaxLength)
	}
	salt := make([]byte, saltBytes)
	rand.Read(salt) // never fails, see crypto/rand
	key, err := derive(ctx, password, salt)
	if err != nil {
		return "", err
	}
	return profile + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key), nil
}

// Matches reports whether password belongs to hash. An empty hash stands for a
// User who does not exist: it never matches, but takes as long as a real check,
// so that the response time does not reveal which usernames exist. Any other
// hash that does not come from Hash is an error.
func Matches(ctx context.Context, password, hash string) (bool, error) {
	if utf8.RuneCountInString(password) > MaxLength {
		return false, nil // nobody has such a password, so do not hash it
	}
	if hash == "" {
		_, err := derive(ctx, password, make([]byte, saltBytes))
		return false, err
	}
	rest, ok := strings.CutPrefix(hash, profile)
	saltText, keyText, _ := strings.Cut(rest, "$")
	salt, saltErr := base64.RawStdEncoding.DecodeString(saltText)
	want, keyErr := base64.RawStdEncoding.DecodeString(keyText)
	if !ok || saltErr != nil || keyErr != nil || len(salt) != saltBytes || len(want) != keyBytes {
		return false, errors.New("the stored password hash is damaged")
	}
	got, err := derive(ctx, password, salt)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// derive waits for a free slot, or until ctx is done.
func derive(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return argon2.IDKey([]byte(password), salt, passes, memoryKiB, threads, keyBytes), nil
}
