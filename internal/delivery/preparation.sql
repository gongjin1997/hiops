CREATE TABLE legacy_deploy_config (
    id varchar(64) PRIMARY KEY,
    pid varchar(64),
    type varchar(64) NOT NULL,
    key_name varchar(64) NOT NULL,
    value text,
    ext_value1 text,
    ext_value2 text,
    ext_value3 text,
    description varchar(255),
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp
);
CREATE INDEX legacy_deploy_config_key ON legacy_deploy_config(key_name);
CREATE INDEX legacy_deploy_config_parent ON legacy_deploy_config(pid);

CREATE TABLE legacy_deploy_parameter_version (
    id varchar(64) PRIMARY KEY,
    key_name varchar(64) NOT NULL,
    key_value text,
    encrypt_tag varchar(64),
    parameter_type varchar(64) NOT NULL,
    appid varchar(64),
    mapping varchar(64),
    version_tag varchar(64) NOT NULL,
    version_time bigint NOT NULL,
    batch_id varchar(64),
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255)
);
CREATE INDEX legacy_parameter_current ON legacy_deploy_parameter_version(parameter_type,version_tag,mapping,key_name);
CREATE INDEX legacy_parameter_snapshot ON legacy_deploy_parameter_version(version_tag,batch_id,parameter_type);

CREATE TABLE legacy_deploy_service_specification (
    id varchar(64) PRIMARY KEY,
    service_name varchar(64) NOT NULL,
    app_id varchar(64),
    template_match varchar(64),
    parameter_name varchar(64) NOT NULL,
    cpu_apply varchar(64) NOT NULL,
    cpu_limit varchar(64) NOT NULL,
    memory_apply varchar(64) NOT NULL,
    memory_limit varchar(64) NOT NULL,
    node_apply bigint NOT NULL,
    description varchar(255),
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp
);
CREATE INDEX legacy_service_log_template ON legacy_deploy_service_log(project_id, service_id);
CREATE INDEX legacy_service_history_lookup ON legacy_deploy_service_history(project_id, service_id, created_time DESC);
