// Package panelauth keeps panel password initialization out of Agent processes
// that only need signed requests.
package panelauth

import (
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const (
	minPasswordBytes = 12
	maxPasswordBytes = 72
	passwordCost     = 12
	dummySeed        = "qcontrolhub-login-timing-equalizer"
)

// ValidatePassword applies the panel's password policy before hashing. The
// upper bound is bcrypt's input limit and prevents silently hashing a prefix.
func ValidatePassword(password string) error {
	if !utf8.ValidString(password) {
		return errors.New("password must be valid UTF-8")
	}
	length := len([]byte(password))
	if length < minPasswordBytes {
		return errors.New("password must be at least 12 bytes")
	}
	if length > maxPasswordBytes {
		return errors.New("password must be at most 72 bytes")
	}
	return nil
}

func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), passwordCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

func CheckPassword(hash, password string) bool {
	if strings.TrimSpace(hash) == "" || password == "" {
		return false
	}
	// bcrypt comparison accepts suffixes beyond its 72-byte input limit.
	// Still pay the comparison cost, but never accept a truncated password.
	// Do not apply the current creation minimum to historical login records.
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil && len(password) <= maxPasswordBytes
}

// compareBcrypt isolates the comparison primitive so tests can count the exact
// number of bcrypt operations a login path performs without relying on a
// wall-clock threshold.
var compareBcrypt = bcrypt.CompareHashAndPassword

// dummyHash is generated once at package init so the first unknown-username
// login after a process restart pays exactly one bcrypt comparison, matching a
// wrong-password login. Generating it lazily inside a once block would make the
// very first request pay two bcrypt operations and stay distinguishable by
// timing.
var dummyHash = func() string {
	hash, err := bcrypt.GenerateFromPassword([]byte(dummySeed), passwordCost)
	if err != nil {
		panic("authn: build dummy password hash: " + err.Error())
	}
	return string(hash)
}()

// CheckPasswordDummy spends the same bcrypt cost as CheckPassword against a
// throwaway hash so callers can keep the response time of an unknown username
// indistinguishable from a wrong password. The comparison result is discarded
// and the function always reports failure.
func CheckPasswordDummy(password string) {
	if password == "" {
		return
	}
	_ = compareBcrypt([]byte(dummyHash), []byte(password))
}

func NormalizeUsername(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "", errors.New("username is required")
	}
	if len(value) > 64 {
		return "", errors.New("username must be at most 64 bytes")
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '.' || character == '_' || character == '-' {
			continue
		}
		return "", errors.New("username may contain only lowercase letters, numbers, dot, underscore, and hyphen")
	}
	return value, nil
}
