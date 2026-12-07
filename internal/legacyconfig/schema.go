package legacyconfig

// Schema is the PostgreSQL migration for the legacy configuration tables.
// History has no foreign key to the current rows because it survives deletion.
// The source installation creates an openGauss B database, where bare timestamp
// is a timestamp with time zone at whole-second precision.
const Schema = `
CREATE TABLE config_cfg (
    id varchar(64) PRIMARY KEY,
    name varchar(255) NOT NULL,
    code varchar(255) NOT NULL,
    description varchar(255),
    type varchar(255),
    appid varchar(255),
    config text NOT NULL,
    version varchar(255),
    created_by varchar(64),
    created_time timestamptz(0),
    last_updated_by varchar(64),
    last_updated_time timestamptz(0)
);
CREATE TABLE config_cfg_history (
    id varchar(64) PRIMARY KEY,
    c_id varchar(64) NOT NULL,
    name varchar(255) NOT NULL,
    code varchar(255) NOT NULL,
    description varchar(255),
    type varchar(255),
    appid varchar(255),
    config text NOT NULL,
    version varchar(255) NOT NULL,
    created_by varchar(64),
    created_time timestamptz(0),
    last_updated_by varchar(64),
    last_updated_time timestamptz(0)
);
CREATE TABLE config_env (
    id varchar(64) PRIMARY KEY,
    name varchar(255) NOT NULL,
    code varchar(255) NOT NULL,
    description varchar(255),
    appid varchar(255),
    config_list text,
    version integer,
    is_pushed integer,
    created_by varchar(64),
    created_time timestamptz(0),
    last_updated_by varchar(64),
    last_updated_time timestamptz(0)
);
CREATE TABLE config_env_history (
    id varchar(64) PRIMARY KEY,
    e_id varchar(64) NOT NULL,
    name varchar(255) NOT NULL,
    code varchar(255) NOT NULL,
    description varchar(255),
    appid varchar(255),
    config_list text,
    version integer,
    is_pushed integer,
    created_by varchar(64),
    created_time timestamptz(0),
    last_updated_by varchar(64),
    last_updated_time timestamptz(0)
);
`
