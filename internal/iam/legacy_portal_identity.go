package iam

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
