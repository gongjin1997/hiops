package operation

import (
	"net/http"
	"sync/atomic"

	"hiops/internal/agent/transport"
)

type Runner struct {
	*transport.Client
	// registryTag is the ETag of the script registry this node verified,
	// cached and acknowledged (N-04); empty until the first full sync.
	registryTag  atomic.Value
	registrySync chan struct{}
}

func NewRunner(client *transport.Client) *Runner {
	return &Runner{Client: client, registrySync: make(chan struct{}, 1)}
}

func NewRunnerForTest(opts transport.Options, base string, httpClient *http.Client) *Runner {
	return NewRunner(&transport.Client{Base: base, Opts: opts, HTTP: httpClient})
}
