package agentproto

// HeartbeatPath marks a node as online without claiming work. The agent sends it while a
// long operation keeps it from polling, so the node is not judged offline meanwhile.
const HeartbeatPath = APIPrefix + "/heartbeat"

// OnlineWindowSQL is the common PostgreSQL heartbeat window. Compare it
// with the database time used to record the heartbeat.
const OnlineWindowSQL = "interval '2 minutes'"
