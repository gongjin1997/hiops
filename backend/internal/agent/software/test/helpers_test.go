package software_test

import (
	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
)

func newAgent(opts transport.Options) (*software.Manager, error) {
	c, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	return software.NewManager(c, opts.ServicesFile)
}
