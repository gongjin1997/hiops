package password_test

import (
	"strings"
	"testing"

	"hiops/internal/iam/password"
)

// Generated passwords (temporary passwords and the CLI's admin passwords) must always
// satisfy the policy, use every character class and avoid look-alike characters.
func TestGenerateSatisfiesPolicyAndAvoidsLookAlikes(t *testing.T) {
	for _, n := range []int{12, 16, 24, 128} {
		for range 50 {
			pw, err := password.Generate(n)
			if err != nil {
				t.Fatalf("Generate(%d): %v", n, err)
			}
			if len(pw) != n || !password.ValidPolicy(pw) {
				t.Fatalf("Generate(%d) = %q: wrong length or fails the policy", n, pw)
			}
			if !strings.ContainsAny(pw, "ABCDEFGHJKLMNPQRSTUVWXYZ") || !strings.ContainsAny(pw, "abcdefghijkmnpqrstuvwxyz") ||
				!strings.ContainsAny(pw, "23456789") || !strings.ContainsAny(pw, "!#%+=?@^_-") {
				t.Fatalf("Generate(%d) = %q: missing a character class", n, pw)
			}
			if strings.ContainsAny(pw, "IOlo01") {
				t.Fatalf("Generate(%d) = %q: contains a look-alike character", n, pw)
			}
		}
	}
	for _, n := range []int{0, 11, 129} {
		if _, err := password.Generate(n); err == nil {
			t.Fatalf("Generate(%d) should be refused", n)
		}
	}
}
