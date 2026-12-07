-- The bootstrap table has the older platform/module/version shape.
-- These additional columns give the released SoftwareVersionMapper its own schema.
ALTER TABLE ops_soft_version_manager_t ADD COLUMN project_id text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN project_name text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN micro_service text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN four_type text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN four_number text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN tag text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN file_name text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN file_url text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN version_type text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN version_no text;
ALTER TABLE ops_soft_version_manager_t ADD COLUMN plan_implementer text;
