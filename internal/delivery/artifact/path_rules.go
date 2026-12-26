package artifact

import (
	_ "embed"

	hiopsstore "hiops/internal/store"
)

//go:embed path_rules_data.sql
var rulesSeed string

var RulesSchema = `CREATE TABLE ` + hiopsstore.BootstrapTablePrefix + `path_ruleset (
 family text NOT NULL, id text NOT NULL, name text NOT NULL, description text, creator text NOT NULL, updater text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(family,id), UNIQUE(family,name)
);
CREATE TABLE ` + hiopsstore.BootstrapTablePrefix + `path_rule (
 family text NOT NULL, id text NOT NULL, ruleset_id text NOT NULL, name text NOT NULL, name_cn text, ` + hiopsstore.BootstrapStoreRule + ` text, ` + hiopsstore.BootstrapRegistryRule + ` text, variables jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(variables)='array'),
 creator text NOT NULL, updater text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(family,id), FOREIGN KEY(family,ruleset_id) REFERENCES ` + hiopsstore.BootstrapTablePrefix + `path_ruleset(family,id) ON DELETE CASCADE,
 UNIQUE(family,ruleset_id,name)
);
CREATE INDEX ` + hiopsstore.BootstrapTablePrefix + `path_rule_time ON ` + hiopsstore.BootstrapTablePrefix + `path_rule(family,ruleset_id,updated_at,id);` + rulesSeed
