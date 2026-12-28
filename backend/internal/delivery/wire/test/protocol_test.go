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
	for _, c := range []struct {
		value                     string
		sensitive                 bool
		owner, key, want, problem string
	}{
		{"8080", false, owner, key, "8080", ""},
		{stored, true, owner, key, "p@ss", ""},
		{stored, false, owner, key, "p@ss", ""},
		{stored, true, "delivery_parameter:p2", key, "", "无法读取加密参数"},
		{stored, true, owner, strings.Repeat("6b", 32), "", "无法读取加密参数"},
		{recordformat.ParameterPrefix + "***", true, owner, key, "", "参数密文格式无效"},
		{"bad-data", true, owner, key, "", "参数密文格式无效"},
	} {
		if got, problem := wire.VisibleParameterValue(c.value, c.sensitive, c.owner, c.key); got != c.want || problem != c.problem {
			t.Errorf("%q/%t: got %q %q, want %q %q", c.value, c.sensitive, got, problem, c.want, c.problem)
		}
	}
}
