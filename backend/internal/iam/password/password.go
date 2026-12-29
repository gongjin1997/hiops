package password

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	argon2MemoryKiB   = 19456 // 19 MiB (OWASP recommended minimum for Argon2id)
	argon2Iterations  = 2
	argon2Parallelism = 1
	argon2SaltLen     = 16
	argon2KeyLen      = 32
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
// temporary passwords administrators hand out (DESIGN.md「一次性凭证」、页面设计「首次改密」) and the passwords
// printed by "hiops admin init" / "hiops admin reset-password".
func Generate(length int) (string, error) {
	if length < 12 || length > 128 {
		return "", errors.New("生成的密码长度必须在 12 到 128 之间")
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
		return "", errors.New("生成的密码不符合密码策略")
	}
	return string(buf), nil
}

// Local credentials and password history use the same Argon2id profile.
var header = fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$", argon2.Version, argon2MemoryKiB, argon2Iterations, argon2Parallelism)

func encode(password string, salt []byte) string {
	key := argon2.IDKey([]byte(password), salt, argon2Iterations, argon2MemoryKiB, argon2Parallelism, argon2KeyLen)
	enc := base64.RawStdEncoding
	return header + enc.EncodeToString(salt) + "$" + enc.EncodeToString(key)
}

func Hash(password string) (string, error) {
	var salt [argon2SaltLen]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	return encode(password, salt[:]), nil
}

// Matches verifies the exact format Hash writes. Work factors come from the
// local profile, never from the stored value.
func Matches(hash, password string) bool {
	enc := base64.RawStdEncoding
	rest, ok := strings.CutPrefix(hash, header)
	if !ok || len(password) > 512 || len(rest) != enc.EncodedLen(argon2SaltLen)+1+enc.EncodedLen(argon2KeyLen) {
		return false
	}
	raw, _, ok := strings.Cut(rest, "$")
	if !ok || len(raw) != enc.EncodedLen(argon2SaltLen) {
		return false
	}
	salt, err := enc.Strict().DecodeString(raw)
	if err != nil || len(salt) != argon2SaltLen {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hash), []byte(encode(password, salt))) == 1
}
