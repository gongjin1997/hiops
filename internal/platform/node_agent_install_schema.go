package platform

// NodeAgentInstallSchema records candidates that a local supervisor has
// verified and durable requests bound to the current registered node.
const NodeAgentInstallSchema = `
CREATE TABLE relay_node_agent_candidates (
 node_id text NOT NULL REFERENCES nodes(id),
 project_id text NOT NULL REFERENCES projects(id),
 token_hash text NOT NULL,
 version text NOT NULL,
 digest text NOT NULL CHECK(length(digest)=64),
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(node_id,version)
);
CREATE TABLE relay_node_agent_installs (
 id text PRIMARY KEY,
 node_id text NOT NULL REFERENCES nodes(id),
 project_id text NOT NULL REFERENCES projects(id),
 actor text NOT NULL REFERENCES users(id),
 node_name text NOT NULL,
 node_address text NOT NULL,
 node_environment text NOT NULL,
 node_token_hash text NOT NULL,
 action text NOT NULL CHECK(action IN ('install','upgrade','uninstall')),
 version text,
 digest text CHECK(digest IS NULL OR length(digest)=64),
 status text NOT NULL CHECK(status IN ('queued','leased','succeeded','failed','rolled_back','expired')),
 lease_hash text,
 lease_until timestamptz,
 observed_digest text CHECK(observed_digest IS NULL OR length(observed_digest)=64),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 claimed_at timestamptz,
 finished_at timestamptz,
 CHECK((action='uninstall')=(version IS NULL AND digest IS NULL))
);
CREATE UNIQUE INDEX relay_node_agent_install_current ON relay_node_agent_installs(node_id) WHERE status IN ('queued','leased');
CREATE INDEX relay_node_agent_install_project ON relay_node_agent_installs(project_id,created_at DESC,id);
CREATE TABLE relay_node_agent_boot_observations (
 node_id text NOT NULL REFERENCES nodes(id),
 project_id text NOT NULL REFERENCES projects(id),
 token_hash text NOT NULL,
 nonce_hash text NOT NULL CHECK(length(nonce_hash)=64),
 digest text NOT NULL CHECK(length(digest)=64),
 observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(node_id,nonce_hash)
);
`
