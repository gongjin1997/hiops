package wire_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"hiops/internal/recordformat"
)

func TestStoredParameterBecomesReadable(t *testing.T) {
	key, owner := strings.Repeat("5a", 32), "delivery_parameter:p1"
	sealed, err := keyring.SealCredential(key, owner, "p@ss")
	if err != nil {
		t.Fatal(err)
	}
	stored := recordformat.ParameterPrefix + base64.RawStdEncoding.EncodeToString(sealed)
	for _, c := range []struct{ value, tag, owner, key, want, problem string }{
		{"8080", "", owner, key, "8080", ""},
		{stored, "1", owner, key, "p@ss", ""},
		{stored, "", owner, key, "p@ss", ""},
		{stored, "1", "delivery_parameter:p2", key, "", "无法读取加密参数"},
		{stored, "1", owner, strings.Repeat("6b", 32), "", "无法读取加密参数"},
		{recordformat.ParameterPrefix + "***", "1", owner, key, "", "参数密文格式无效"},
		{"old-cipher", "1", owner, key, "", "历史加密参数需先迁入本地密钥"},
	} {
		if got, problem := wire.VisibleParameterValue(c.value, c.tag, c.owner, c.key); got != c.want || problem != c.problem {
			t.Errorf("%q/%q: got %q %q, want %q %q", c.value, c.tag, got, problem, c.want, c.problem)
		}
	}
}
