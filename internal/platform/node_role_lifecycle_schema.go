package platform

const nodeRoleLifecycleSchemaVersion = 88

const nodeRoleLifecycleSchema = `
ALTER TABLE relay_node_agent_installs DROP CONSTRAINT relay_node_agent_installs_action_check;
ALTER TABLE relay_node_agent_installs DROP CONSTRAINT relay_node_agent_installs_status_check;
ALTER TABLE relay_node_agent_installs
 ADD COLUMN lifecycle_binding jsonb,
 ADD COLUMN lifecycle_request_key text,
 ADD COLUMN lifecycle_log_id integer,
 ADD COLUMN lifecycle_stop_nonce text,
 ADD COLUMN lifecycle_receipt_hash text,
 ADD COLUMN lifecycle_message text,
 ADD CONSTRAINT relay_node_agent_installs_action_check CHECK(action IN ('install','upgrade','uninstall','start','stop')),
 ADD CONSTRAINT relay_node_agent_installs_status_check CHECK(status IN ('queued','leased','succeeded','failed','rolled_back','expired','unknown')),
 ADD CONSTRAINT relay_node_role_lifecycle_binding CHECK (
  (action IN ('start','stop'))=(lifecycle_binding IS NOT NULL AND lifecycle_log_id IS NOT NULL)
  AND (lifecycle_binding IS NULL OR (version IS NOT NULL AND digest IS NOT NULL))
 );
CREATE UNIQUE INDEX relay_node_role_lifecycle_request ON relay_node_agent_installs(project_id,actor,lifecycle_request_key)
 WHERE lifecycle_request_key IS NOT NULL;
CREATE INDEX relay_node_provision_installed ON relay_node_agent_installs(node_id,role,finished_at DESC NULLS LAST,id DESC)
 WHERE action IN ('install','upgrade','uninstall') AND status IN ('succeeded','rolled_back');
CREATE INDEX relay_node_provision_latest_boot ON relay_node_agent_boot_observations(node_id,role,token_hash,observed_at DESC,nonce_hash DESC);
ALTER TABLE relay_node_role_active ADD COLUMN stopped_at timestamptz;
`
