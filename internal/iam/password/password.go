package password

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

const (
	Argon2Prefix       = "$argon2id$v=19$"
	argon2MemoryKiB    = 19456 // 19 MiB (OWASP recommended minimum for Argon2id)
	argon2Iterations   = 2
	argon2Parallelism  = 1
	argon2SaltLen      = 16
	argon2KeyLen       = 32
	LegacyPBKDF2Prefix = "$pbkdf2-sha256$600000$"
)

// ValidPolicy enforces 方案 7.2: at least 12 characters (up to 128),
// containing at least 3 of 4 character classes (uppercase, lowercase, digit, symbol/other).
func ValidPolicy(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}
	n := utf8.RuneCountInString(v)
	if n < 12 || n > 128 || strings.TrimSpace(v) == "" {
		return false
	}
	var hasUpper, hasLower, hasDigit, hasOther bool
	for _, r := range v {
		switch {
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsDigit(r):
			hasDigit = true
		case !unicode.IsSpace(r):
			hasOther = true
		}
	}
	classes := 0
	for _, ok := range []bool{hasUpper, hasLower, hasDigit, hasOther} {
		if ok {
			classes++
		}
	}
	return classes >= 3
}

// Character sets for generated passwords: no look-alikes (I, O, l, o, 0, 1) so a
// password read off the screen or a terminal can be typed back without guessing.
const (
	genUpper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	genLower  = "abcdefghijkmnpqrstuvwxyz"
	genDigit  = "23456789"
	genSymbol = "!#%+=?@^_-"
)

// Generate returns a random password of the given length (12–128) that contains all
// four character classes, so it always satisfies ValidPolicy. It backs both the
// temporary passwords administrators hand out (DESIGN.md 5.21, 7.9) and the passwords
// printed by "hiops admin init" / "hiops admin reset-password".
func Generate(length int) (string, error) {
	if length < 12 || length > 128 {
		return "", errors.New("generated password length must be between 12 and 128")
	}
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	sets := []string{genUpper, genLower, genDigit, genSymbol}
	all := strings.Join(sets, "")
	buf := make([]byte, length)
	for i := range buf {
		set := all
		if i < len(sets) {
			set = sets[i]
		}
		c, err := pick(set)
		if err != nil {
			return "", err
		}
		buf[i] = c
	}
	// Fisher–Yates shuffle so the class-guaranteed characters are not always first.
	for i := len(buf) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		buf[i], buf[j.Int64()] = buf[j.Int64()], buf[i]
	}
	if !ValidPolicy(string(buf)) {
		return "", errors.New("generated password does not satisfy the password policy")
	}
	return string(buf), nil
}

// Hash hashes password using Argon2id.
func Hash(password string) (string, error) {
	var salt [argon2SaltLen]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt[:], argon2Iterations, argon2MemoryKiB, argon2Parallelism, argon2KeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%sm=%d,t=%d,p=%d$%s$%s",
		Argon2Prefix, argon2MemoryKiB, argon2Iterations, argon2Parallelism,
		enc.EncodeToString(salt[:]), enc.EncodeToString(key)), nil
}

// NeedsRehash reports whether hash uses a legacy format rather than Argon2id.
func NeedsRehash(hash string) bool {
	return !strings.HasPrefix(hash, Argon2Prefix)
}

// Matches verifies password against Argon2id, legacy PBKDF2-SHA256, or bcrypt hashes.
func Matches(hash, password string) bool {
	if len(password) > 512 {
		return false
	}
	if strings.HasPrefix(hash, Argon2Prefix) {
		return matchesArgon2id(hash, password)
	}
	if strings.HasPrefix(hash, LegacyPBKDF2Prefix) {
		s, k, ok := strings.Cut(strings.TrimPrefix(hash, LegacyPBKDF2Prefix), "$")
		if !ok {
			return false
		}
		salt, e := base64.RawStdEncoding.DecodeString(s)
		if e != nil || len(salt) != 16 {
			return false
		}
		stored, e := base64.RawStdEncoding.DecodeString(k)
		if e != nil || len(stored) != 32 {
			return false
		}
		computed, e := pbkdf2.Key(sha256.New, password, salt, 600000, 32)
		return e == nil && subtle.ConstantTimeCompare(stored, computed) == 1
	}
	return len(password) <= 72 && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func matchesArgon2id(hash, password string) bool {
	rest := strings.TrimPrefix(hash, Argon2Prefix)
	parts := strings.Split(rest, "$")
	if len(parts) != 3 {
		return false
	}
	var mem uint32
	var iter uint32
	var threads uint8
	for _, kv := range strings.Split(parts[0], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return false
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return false
		}
		switch k {
		case "m":
			mem = uint32(n)
		case "t":
			iter = uint32(n)
		case "p":
			if n == 0 || n > 255 {
				return false
			}
			threads = uint8(n)
		}
	}
	if mem == 0 || iter == 0 || threads == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[1])
	if err != nil || len(salt) < 8 {
		return false
	}
	stored, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(stored) < 16 {
		return false
	}
	computed := argon2.IDKey([]byte(password), salt, iter, mem, threads, uint32(len(stored)))
	return subtle.ConstantTimeCompare(stored, computed) == 1
}
