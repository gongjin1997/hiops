package cli_test

import (
	"os"
	"strings"
	"testing"
)

func clearHiopsEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		k, _, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(k, "HIOPS_") && !strings.HasPrefix(k, "HIOPS_TEST_") {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
}
