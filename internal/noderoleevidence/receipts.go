package noderoleevidence

// CurrentRouter selects the registered parent and the boot that can attest to
// its currently active digest. A health observation older than that boot
// cannot attest to the current Router, even within the freshness window.
const CurrentRouter = `SELECT a.project_id,a.app_id,a.directory_id,a.node_id,
 boot.observed_at AS boot_at,
 (CASE WHEN strpos(n.address,':')>0 THEN '['||n.address||']' ELSE n.address END)
 || ':' || (a.config->'ports'->>0) AS endpoint
 FROM relay_node_role_active a
 JOIN nodes n ON n.id=a.node_id AND n.project_id=a.project_id AND n.disabled_at IS NULL
 JOIN LATERAL (SELECT b.token_hash,b.observed_at FROM relay_node_agent_boot_observations b
 WHERE b.node_id=a.node_id AND b.project_id=a.project_id AND b.role='router' AND b.digest=a.digest
 ORDER BY b.observed_at DESC,b.nonce_hash DESC LIMIT 1) boot ON boot.token_hash=n.token_hash
 WHERE a.role='router' AND a.stopped_at IS NULL AND a.observed_at>=statement_timestamp()-interval '2 minutes'
 AND a.observed_at>=boot.observed_at
 AND a.config->>'address'=n.address
 AND EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=a.project_id AND q.node_id=a.node_id
 AND q.role='router' AND q.action IN ('install','upgrade') AND q.digest=a.digest AND q.status='succeeded' AND q.node_environment=n.environment
 AND q.node_address=n.address AND q.node_name=n.name
 AND q.role_config->>'application'=a.app_id AND (q.role_config->>'directoryId')::integer=a.directory_id)`

// LatestChildBoot is used alongside the caller's credential and digest check.
// The aliases in the calling statements name the specific receipt being read.
func LatestChildBoot(boot string) string {
	return `NOT EXISTS(SELECT 1 FROM relay_node_agent_boot_observations newer WHERE newer.node_id=` + boot + `.node_id
 AND newer.project_id=` + boot + `.project_id AND newer.role=` + boot + `.role AND newer.digest=` + boot + `.digest
 AND (newer.observed_at,newer.nonce_hash)>(` + boot + `.observed_at,` + boot + `.nonce_hash))`
}
