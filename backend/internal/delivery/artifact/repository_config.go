package artifact

import (
	hiopsstore "hiops/internal/store"
)

const RepositorySchema = `CREATE TABLE ops_obsconfig_t(
 id text PRIMARY KEY,name text NOT NULL UNIQUE,host text NOT NULL,access_keyid bytea NOT NULL,secret_accesskey bytea NOT NULL,
 cache_path text NOT NULL,created_by text NOT NULL,created_date timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE ops_project_category_t (
 projectcode text PRIMARY KEY,name text NOT NULL UNIQUE,description text,image_repo text,image_orga text,status text,
 source_bucket text,target_bucket text,` + hiopsstore.BootstrapSourceStore + ` text REFERENCES ops_obsconfig_t(id),` + hiopsstore.BootstrapTargetStore + ` text REFERENCES ops_obsconfig_t(id),
 ruleset_family text NOT NULL DEFAULT 'foundation' CHECK(ruleset_family='foundation'),rulesetid text,
 created_by text,created_date timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY(ruleset_family,rulesetid) REFERENCES ` + hiopsstore.BootstrapTablePrefix + `path_ruleset(family,id)
);`

// RepositorySignatureBackfillSchema normalizes empty historical object-store
// signature_version values to explicit 'v2' and sets 'v2' as the column default (P3-05 audit 5.4 #1).
const RepositorySignatureBackfillSchema = `
UPDATE ops_obsconfig_t SET signature_version = 'v2' WHERE coalesce(trim(signature_version), '') = '';
ALTER TABLE ops_obsconfig_t ALTER COLUMN signature_version SET DEFAULT 'v2';
`
