package platform

const nodeEnrollmentSchema = `
CREATE TABLE relay_node_enrollments (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id),
 node_id text NOT NULL REFERENCES nodes(id),
 actor text NOT NULL REFERENCES users(id),
 actor_version text NOT NULL,
 membership_version text NOT NULL,
 project_revision integer NOT NULL,
 target_revision integer NOT NULL,
 node_version text NOT NULL,
 node_name text NOT NULL,
 node_address text NOT NULL,
 node_environment text NOT NULL,
 cmdb_app text NOT NULL DEFAULT '',
 cmdb_asset text NOT NULL DEFAULT '',
 token_hash text NOT NULL CHECK (token_hash ~ '^[0-9a-f]{64}$'),
 agent_sha256 text NOT NULL CHECK (agent_sha256 ~ '^[0-9a-f]{64}$'),
 credential_hash text CHECK (credential_hash ~ '^[0-9a-f]{64}$'),
 status text NOT NULL DEFAULT 'issued' CHECK (status IN ('issued','claimed','online','revoked','expired')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 expires_at timestamptz NOT NULL DEFAULT (clock_timestamp()+interval '15 minutes'),
 claimed_at timestamptz,
 observed_at timestamptz,
 revoked_at timestamptz,
 CHECK ((cmdb_app='')=(cmdb_asset='')),
 CHECK (status NOT IN ('claimed','online') OR credential_hash IS NOT NULL),
 CHECK (status<>'online' OR observed_at IS NOT NULL)
);
CREATE INDEX relay_node_enrollments_project ON relay_node_enrollments(project_id,created_at DESC,id);
CREATE INDEX relay_node_enrollments_node ON relay_node_enrollments(node_id,created_at DESC,id);
CREATE INDEX relay_node_enrollments_actor ON relay_node_enrollments(actor);
CREATE UNIQUE INDEX relay_node_enrollments_active ON relay_node_enrollments(node_id) WHERE status IN ('issued','claimed');
`
