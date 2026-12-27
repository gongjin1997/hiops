package peerprobe

// NodePeerProbeSchema is applied in the control database with node identities.
const NodePeerProbeSchema = `
CREATE TABLE relay_node_peer_permits (
 project_id text NOT NULL REFERENCES projects(id),
 source_node text NOT NULL REFERENCES nodes(id),
 target_node text NOT NULL REFERENCES nodes(id),
 target_port integer NOT NULL CHECK(target_port BETWEEN 1 AND 65535),
 target_address inet NOT NULL,
 created_by text NOT NULL REFERENCES users(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project_id,source_node,target_node,target_port),
 CHECK(source_node<>target_node)
);
CREATE TABLE relay_node_peer_probes (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id),
 actor text NOT NULL REFERENCES users(id),
 source_node text NOT NULL REFERENCES nodes(id),
 source_token_hash text NOT NULL,
 source_address inet NOT NULL,
 source_environment text NOT NULL,
 target_node text NOT NULL REFERENCES nodes(id),
 target_address inet NOT NULL,
 target_port integer NOT NULL CHECK(target_port BETWEEN 1 AND 65535),
 status text NOT NULL CHECK(status IN ('queued','leased','reachable','unreachable','refused','expired')),
 lease_hash text, lease_until timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 CHECK(source_node<>target_node)
);
CREATE INDEX relay_node_peer_probe_pending ON relay_node_peer_probes(source_node,created_at,id)
 WHERE status IN ('queued','leased');
CREATE INDEX relay_node_peer_probe_history ON relay_node_peer_probes(project_id,created_at DESC,id);
`
