package platform

// NodeRoleProvisionSchema extends local candidate and receipt isolation to the
// two deployed role services. Each directory role carries its own identity.
const NodeRoleProvisionSchema = `
ALTER TABLE relay_node_agent_candidates ADD COLUMN role text NOT NULL DEFAULT 'agent' CHECK(role IN ('agent','master','router'));
ALTER TABLE relay_node_agent_candidates DROP CONSTRAINT relay_node_agent_candidates_pkey;
ALTER TABLE relay_node_agent_candidates ADD PRIMARY KEY(node_id,role,version);
ALTER TABLE relay_node_agent_installs ADD COLUMN role text NOT NULL DEFAULT 'agent' CHECK(role IN ('agent','master','router'));
ALTER TABLE relay_node_agent_installs ADD COLUMN role_config jsonb;
ALTER TABLE relay_node_agent_installs ADD CONSTRAINT relay_node_role_config CHECK((role='agent')=(role_config IS NULL));
ALTER TABLE relay_node_agent_boot_observations ADD COLUMN role text NOT NULL DEFAULT 'agent' CHECK(role IN ('agent','master','router'));
CREATE TABLE relay_node_role_active (
 project_id text NOT NULL REFERENCES projects(id),
 node_id text NOT NULL REFERENCES nodes(id),
 role text NOT NULL CHECK(role IN ('master','router')),
 app_id text NOT NULL,
 directory_id integer NOT NULL,
 config jsonb NOT NULL,
 version text NOT NULL,
 digest text NOT NULL CHECK(length(digest)=64),
 observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project_id,role,directory_id),
 UNIQUE(node_id,role)
);
CREATE INDEX relay_node_role_by_parent ON relay_node_role_active(project_id,app_id,((config->>'parentId')::integer));
CREATE TABLE relay_node_role_events (
 id text PRIMARY KEY CHECK(length(id)=64),
 project_id text NOT NULL REFERENCES projects(id),
 child_node text NOT NULL REFERENCES nodes(id),
 child_role text NOT NULL CHECK(child_role IN ('master','router')),
 child_nonce text NOT NULL CHECK(length(child_nonce)=64),
 parent_node text NOT NULL REFERENCES nodes(id),
 parent_directory integer NOT NULL,
 expires_at timestamptz NOT NULL DEFAULT clock_timestamp()+interval '60 seconds',
 received_at timestamptz
);
CREATE INDEX relay_node_role_pending ON relay_node_role_events(child_node,child_role,expires_at);
`
