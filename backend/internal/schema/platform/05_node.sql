-- 执行节点：接入、程序维护和节点之间的连通检查。

-- 装了 hiops-agent 的主机。
CREATE TABLE node_agents (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES env_environments,
 name text NOT NULL,
 environment text NOT NULL,
 address text NOT NULL,
 token_hash text NOT NULL,
 last_seen timestamptz,
 disabled_at timestamptz,
 host_asset_id text NOT NULL DEFAULT '',
 retired_at timestamptz,
 script_signing_key_enc bytea,
 script_signing_key_prev_enc bytea,
 script_signing_key_version integer NOT NULL DEFAULT 0,
 script_signing_key_delivered_at timestamptz,
 script_signing_key_rotated_at timestamptz,
 script_signing_key_rotate_sig text NOT NULL DEFAULT '',
 reported_version text,
 reported_revision text,
 poll_observed_at timestamptz,
 FOREIGN KEY (project_id, environment) REFERENCES env_targets
);
CREATE UNIQUE INDEX ON node_agents (project_id, environment, name);
CREATE INDEX ON node_agents (project_id, id);
CREATE UNIQUE INDEX ON node_agents (project_id, id);
CREATE INDEX ON node_agents (project_id, host_asset_id) WHERE host_asset_id <> '';

-- 主机接入凭证，一次性。
CREATE TABLE node_enrollments (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES env_environments,
 node_id text NOT NULL REFERENCES node_agents,
 actor text NOT NULL REFERENCES iam_users,
 actor_version text NOT NULL,
 membership_version text NOT NULL,
 project_revision integer NOT NULL,
 target_revision integer NOT NULL,
 node_version text NOT NULL,
 node_name text NOT NULL,
 node_address text NOT NULL,
 node_environment text NOT NULL,
 token_hash text NOT NULL CHECK (token_hash ~ '^[0-9a-f]{64}$'),
 agent_sha256 text NOT NULL CHECK (agent_sha256 ~ '^[0-9a-f]{64}$'),
 credential_hash text CHECK (credential_hash ~ '^[0-9a-f]{64}$'),
 status text NOT NULL DEFAULT 'issued' CHECK (status IN ('issued','claimed','online','revoked','expired')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 expires_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '15 minutes',
 claimed_at timestamptz,
 observed_at timestamptz,
 revoked_at timestamptz,
 CHECK (status NOT IN ('claimed','online') OR credential_hash IS NOT NULL),
 CHECK (status <> 'online' OR observed_at IS NOT NULL)
);
CREATE UNIQUE INDEX ON node_enrollments (node_id) WHERE status IN ('issued','claimed');
CREATE INDEX ON node_enrollments (actor);
CREATE INDEX ON node_enrollments (node_id, created_at DESC, id);
CREATE INDEX ON node_enrollments (project_id, created_at DESC, id);

-- 节点收到、等重启生效的新程序。
CREATE TABLE node_agent_candidates (
 node_id text REFERENCES node_agents,
 project_id text NOT NULL REFERENCES env_environments,
 token_hash text NOT NULL,
 version text,
 digest text NOT NULL CHECK (length(digest) = 64),
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (node_id, version)
);

-- 新程序启动后的第一次回报。
CREATE TABLE node_agent_boot_observations (
 node_id text REFERENCES node_agents,
 project_id text NOT NULL REFERENCES env_environments,
 token_hash text NOT NULL,
 nonce_hash text CHECK (length(nonce_hash) = 64),
 digest text NOT NULL CHECK (length(digest) = 64),
 observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (node_id, nonce_hash)
);

-- 从平台发起的安装、升级和卸载。
CREATE TABLE node_agent_installs (
 id text PRIMARY KEY,
 node_id text NOT NULL REFERENCES node_agents,
 project_id text NOT NULL REFERENCES env_environments,
 actor text NOT NULL REFERENCES iam_users,
 node_name text NOT NULL,
 node_address text NOT NULL,
 node_environment text NOT NULL,
 node_token_hash text NOT NULL,
 action text NOT NULL CHECK (action IN ('install','upgrade','uninstall')),
 version text,
 digest text CHECK (digest IS NULL OR length(digest) = 64),
 status text NOT NULL CHECK (status IN ('queued','leased','succeeded','failed','rolled_back','expired')),
 lease_hash text,
 lease_until timestamptz,
 observed_digest text CHECK (observed_digest IS NULL OR length(observed_digest) = 64),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 claimed_at timestamptz,
 finished_at timestamptz,
 CHECK ((action = 'uninstall') = (version IS NULL AND digest IS NULL))
);
CREATE UNIQUE INDEX ON node_agent_installs (node_id) WHERE status IN ('queued','leased');
CREATE INDEX ON node_agent_installs (project_id, created_at DESC, id);

-- 允许哪台节点检查哪台节点的哪个端口。
CREATE TABLE node_peer_permits (
 project_id text REFERENCES env_environments,
 source_node text REFERENCES node_agents,
 target_node text REFERENCES node_agents,
 target_port integer CHECK (target_port BETWEEN 1 AND 65535),
 target_address inet NOT NULL,
 created_by text NOT NULL REFERENCES iam_users,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (project_id, source_node, target_node, target_port),
 CHECK (source_node <> target_node)
);

-- 节点之间的连通检查。
CREATE TABLE node_peer_probes (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES env_environments,
 actor text NOT NULL REFERENCES iam_users,
 source_node text NOT NULL REFERENCES node_agents,
 source_token_hash text NOT NULL,
 source_address inet NOT NULL,
 source_environment text NOT NULL,
 target_node text NOT NULL REFERENCES node_agents,
 target_address inet NOT NULL,
 target_port integer NOT NULL CHECK (target_port BETWEEN 1 AND 65535),
 status text NOT NULL CHECK (status IN ('queued','leased','reachable','unreachable','refused','expired')),
 lease_hash text,
 lease_until timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 finished_at timestamptz,
 CHECK (source_node <> target_node)
);
CREATE INDEX ON node_peer_probes (project_id, created_at DESC, id);
CREATE INDEX ON node_peer_probes (source_node, created_at, id) WHERE status IN ('queued','leased');
