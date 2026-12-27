package agentproto

import "time"

// HeartbeatPath marks a node as online without claiming work. The agent sends it while a
// long operation keeps it from polling, so the node is not judged offline meanwhile.
const HeartbeatPath = APIPrefix + "/heartbeat"

// OnlineWindow is how recently a node must have polled or sent a heartbeat to
// count as online. Every online check uses it, in Go and in SQL.
const OnlineWindow = 2 * time.Minute

// OnlineWindowSQL is OnlineWindow as a PostgreSQL interval literal, for use in
// queries such as `last_seen >= clock_timestamp() - ` + OnlineWindowSQL.
const OnlineWindowSQL = "interval '2 minutes'"
