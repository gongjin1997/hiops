package agentproto

// N-03: an idle claim answer lists which other kinds of work wait for the
// node, so the agent only asks for those instead of polling every claim
// path each round. Old servers send no list; the agent then polls all of
// them as before. The agent still polls all of them now and then, because
// those claims also expire stale leases.
const (
	PendingLifecycle         = "lifecycle"
	PendingInstalledServices = "installed-services"
	PendingPeerProbes        = "peer-probes"
)

// FullPollEvery is how often an idle agent polls every claim path even when
// the server reports nothing pending for it.
const FullPollEvery = 10
