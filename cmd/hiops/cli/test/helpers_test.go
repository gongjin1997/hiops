package cli_test

import (
	"io"
	"net"

	"hiops/cmd/hiops/cli"
	"hiops/internal/app"
	"hiops/internal/conf"
)

func run(args []string, stdout io.Writer) error { return cli.Run(args, stdout) }
func configuredPlatform(cfg conf.Config, sec conf.Secrets) (app.Options, error) {
	return cli.ConfiguredPlatform(cfg, sec)
}
func newSubnetListener(l net.Listener, subnet *net.IPNet) net.Listener {
	return cli.NewSubnetListener(l, subnet)
}
