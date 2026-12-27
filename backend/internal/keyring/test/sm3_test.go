package keyring_test

import (
	"crypto/hmac"
	"encoding/hex"
	"hiops/internal/keyring"
	"testing"
)

func TestSM3OfficialVectorsAndHMAC(t *testing.T) {
	// GB/T 32905-2016 Appendix A.1 ("abc") & A.2 ("abcd" * 16)
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"abc", "abc", "66c7f0f462eeedd9d1f2d46bdc10e4e24167c4875cf2f7a2297da02b8f4ba8e0"},
		{"abcd16", "abcdabcdabcdabcdabcdabcdabcdabcdabcdabcdabcdabcdabcdabcdabcdabcd", "debe9ff92275b8a138604889c18e5a4d6fdb70e5387e5765293dcba39c0c5732"},
	}
	for _, tc := range cases {
		h := keyring.NewSM3()
		_, _ = h.Write([]byte(tc.in))
		got := hex.EncodeToString(h.Sum(nil))
		if got != tc.want {
			t.Fatalf("SM3(%s): got %s want %s", tc.name, got, tc.want)
		}
		// Chunked streaming write must produce identical digest
		h.Reset()
		for i := 0; i < len(tc.in); i += 3 {
			end := i + 3
			if end > len(tc.in) {
				end = len(tc.in)
			}
			_, _ = h.Write([]byte(tc.in[i:end]))
		}
		if got2 := hex.EncodeToString(h.Sum(nil)); got2 != tc.want {
			t.Fatalf("SM3(%s) chunked: got %s want %s", tc.name, got2, tc.want)
		}
	}

	m1 := hmac.New(keyring.NewSM3, []byte("audit-gm-key"))
	_, _ = m1.Write([]byte("audit-event-payload"))
	sig1 := m1.Sum(nil)
	m2 := hmac.New(keyring.NewSM3, []byte("audit-gm-key"))
	_, _ = m2.Write([]byte("audit-event-payload"))
	if len(sig1) != 32 || !hmac.Equal(sig1, m2.Sum(nil)) {
		t.Fatalf("HMAC-SM3 unstable or wrong length: %d", len(sig1))
	}
}
