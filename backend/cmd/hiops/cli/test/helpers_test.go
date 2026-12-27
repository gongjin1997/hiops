package cli_test

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"hiops/cmd/hiops/cli"
	"hiops/internal/app"
	"hiops/internal/conf"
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

func run(args []string, stdout io.Writer) error { return cli.Run(args, stdout) }
func configuredPlatform(cfg conf.Config, sec conf.Secrets) (app.Options, error) {
	return cli.ConfiguredPlatformForTest(cfg, sec)
}
func newSubnetListener(l net.Listener, subnet *net.IPNet) net.Listener {
	return cli.NewSubnetListenerForTest(l, subnet)
}
