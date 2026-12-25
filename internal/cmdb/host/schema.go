package host

// HostAggregationControlSchema registers control-plane schema extensions for unified
// host identity, 1:1 Go node linking, and host-scoped resource requests (方案 6.1).
const HostAggregationControlSchema = `
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS host_asset_id text NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS retired_at timestamptz;
CREATE INDEX IF NOT EXISTS nodes_project_host_asset ON nodes(project_id, host_asset_id) WHERE host_asset_id <> '';
ALTER TABLE inventory_requests DROP CONSTRAINT IF EXISTS inventory_requests_project_id_asset_id_fkey;
ALTER TABLE inventory_requests ADD COLUMN IF NOT EXISTS asset_name text NOT NULL DEFAULT '';
`

// HostAggregationEnvSchema drops the obsolete master-data-to-CMDB push queue (方案 6.13, P4-04).
const HostAggregationEnvSchema = `
DROP TABLE IF EXISTS legacy_cmdb_push;
`
