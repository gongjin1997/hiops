CREATE TABLE legacy_deploy_project (
    id varchar(64) NOT NULL,
    name varchar(255) NOT NULL,
    "version" varchar(64) NOT NULL,
    "type" varchar(64),
    stage varchar(64),
    stage_status varchar(64),
    status varchar(64),
    begin_time timestamp,
    end_time timestamp,
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    env_config_path varchar(800),
    CONSTRAINT legacy_deploy_project_pkey PRIMARY KEY (id)
) ;

CREATE TABLE legacy_deploy_progress (
    id varchar(64) NOT NULL,
    deploy_preparation text,
    deploy_state text,
    deploy_check text,
    operate_history text,
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    global_param_from text,
    global_param_to text,
    deploy_option_track text,
    CONSTRAINT legacy_deploy_progress_pkey PRIMARY KEY (id)
) ;

CREATE TABLE legacy_deploy_service_log (
    id varchar(64) NOT NULL,
    project_id varchar(64) NOT NULL,
    service_id varchar(64) NOT NULL,
    app_id varchar(64) NOT NULL,
    deploy_type varchar(64) NOT NULL,
    deploy_parameter text,
    batch_id int8 NOT NULL,
    status varchar(64) NOT NULL,
    callback_parameter text,
    deploy_result text,
    deploy_detail text,
    begin_time timestamp,
    end_time timestamp,
    retry_time int8,
    deploy_history text,
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    service_name varchar(255),
    dialing_test text,
    template_name varchar(255),
    stage varchar(64),
    start_result text,
        CONSTRAINT legacy_deploy_service_log_pkey PRIMARY KEY (id)
) ;

CREATE TABLE legacy_deploy_service_history (
    id varchar(64) NOT NULL,
    project_id varchar(64) NOT NULL,
    service_id varchar(64) NOT NULL,
    status varchar(64) NOT NULL,
    deploy_history text,
    created_by varchar(64),
    created_time timestamp,
    last_updated_by varchar(64),
    last_updated_time timestamp,
    description varchar(255),
    CONSTRAINT legacy_deploy_service_history_pkey PRIMARY KEY (id)
) ;
CREATE INDEX legacy_deploy_log_project ON legacy_deploy_service_log(project_id);
CREATE INDEX legacy_deploy_history_project ON legacy_deploy_service_history(project_id);
CREATE TABLE legacy_deploy_schedule (project_id varchar(64) PRIMARY KEY, run_type text NOT NULL);
