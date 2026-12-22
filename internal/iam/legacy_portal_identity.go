package iam

import _ "embed"

// These statements are frozen upgrade inputs. No legacy policy routes are mounted.
//
//go:embed access_policies.sql
var accessPoliciesSchema string

const appAccessSchema = `
ALTER TABLE project_apps ADD COLUMN restricted boolean NOT NULL DEFAULT false;
CREATE TABLE app_deploy_grants(project_id text NOT NULL,application text NOT NULL,user_id text NOT NULL,
 PRIMARY KEY(project_id,application,user_id),FOREIGN KEY(project_id,application) REFERENCES project_apps(project_id,slug),
 FOREIGN KEY(project_id,user_id) REFERENCES memberships(project_id,user_id) ON DELETE CASCADE);
`

// The historical migration checksum is retained for installed databases.
const legacyPortalIdentitySchema = `
CREATE TABLE IF NOT EXISTS legacy_portal_identity_key(
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 private_key bytea NOT NULL
);
CREATE TABLE IF NOT EXISTS legacy_portal_project_apps(
 project_id text PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
 app_oid integer GENERATED ALWAYS AS IDENTITY (START WITH 50000) UNIQUE
);
CREATE OR REPLACE FUNCTION legacy_portal_identify_project() RETURNS trigger LANGUAGE plpgsql AS $function$
BEGIN
 INSERT INTO legacy_portal_project_apps(project_id) VALUES(NEW.id);
 RETURN NEW;
END;
$function$;
DROP TRIGGER IF EXISTS legacy_portal_identify_project ON projects;
CREATE TRIGGER legacy_portal_identify_project
 AFTER INSERT ON projects FOR EACH ROW EXECUTE FUNCTION legacy_portal_identify_project();
INSERT INTO legacy_portal_project_apps(project_id) SELECT id FROM projects ORDER BY id ON CONFLICT DO NOTHING;
`
