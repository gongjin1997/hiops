package agentproto

// HeartbeatPath marks a node as online without claiming work. The agent sends it while a
// long operation keeps it from polling, so the node is not judged offline meanwhile.
const HeartbeatPath = APIPrefix + "/heartbeat"
