package configcenter

import (
	"hiops/internal/store"
)

const ConfigSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `config_file(id text PRIMARY KEY,appid text NOT NULL,group_name text NOT NULL,file_name text NOT NULL,description text,current_version integer NOT NULL,created_by text,updated_by text,created_at timestamptz NOT NULL DEFAULT now(),updated_at timestamptz NOT NULL DEFAULT now(),UNIQUE(appid,group_name,file_name));
CREATE TABLE ` + store.BootstrapTablePrefix + `config_revision(file_id text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `config_file(id) ON DELETE CASCADE,revision integer NOT NULL,contents bytea NOT NULL,created_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(file_id,revision));
CREATE INDEX ` + store.BootstrapTablePrefix + `config_file_app ON ` + store.BootstrapTablePrefix + `config_file(appid,created_at DESC,id);
CREATE TABLE ` + store.BootstrapTablePrefix + `config_client(user_id text PRIMARY KEY,api_secret bytea NOT NULL);
CREATE TABLE ` + store.BootstrapTablePrefix + `config_credit(digest text PRIMARY KEY,user_id text NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `config_client(user_id) ON DELETE CASCADE,appid text NOT NULL,group_name text NOT NULL,expires_at timestamptz NOT NULL);
CREATE INDEX ` + store.BootstrapTablePrefix + `config_credit_expiry ON ` + store.BootstrapTablePrefix + `config_credit(expires_at);`
