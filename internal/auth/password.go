package auth

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
)

// Password hashes use the format scrypt$N$r$p$salt$derived-key. The parser
// enforces bounded parameters so an operator-controlled hash cannot make a
// login request consume unbounded CPU or memory.
func VerifyPasswordHash(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	n, errN := strconv.Atoi(parts[1])
	r, errR := strconv.Atoi(parts[2])
	p, errP := strconv.Atoi(parts[3])
	if errN != nil || errR != nil || errP != nil || n < 16384 || n > 65536 || n&(n-1) != 0 || r != 8 || p != 1 {
		return false
	}
	salt, err := base64.RawURLEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 16 || len(salt) > 32 {
		return false
	}
	want, err := base64.RawURLEncoding.DecodeString(parts[5])
	if err != nil || len(want) != 32 {
		return false
	}
	got, err := scrypt.Key([]byte(password), salt, n, r, p, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func ValidatePasswordHash(encoded string) error {
	if strings.TrimSpace(encoded) == "" {
		return errors.New("owner password hash is required")
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return errors.New("owner password hash must use the supported scrypt format")
	}
	n, errN := strconv.Atoi(parts[1])
	r, errR := strconv.Atoi(parts[2])
	p, errP := strconv.Atoi(parts[3])
	if errN != nil || errR != nil || errP != nil || n < 16384 || n > 65536 || n&(n-1) != 0 || r != 8 || p != 1 {
		return errors.New("owner password hash parameters are outside the supported range")
	}
	salt, errSalt := base64.RawURLEncoding.DecodeString(parts[4])
	derived, errDerived := base64.RawURLEncoding.DecodeString(parts[5])
	if errSalt != nil || len(salt) < 16 || len(salt) > 32 || errDerived != nil || len(derived) != 32 {
		return errors.New("owner password hash salt or derived key is invalid")
	}
	return nil
}
