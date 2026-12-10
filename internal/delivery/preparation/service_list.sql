CREATE TABLE legacy_deploy_service_list (
   "id" varchar(64) NOT NULL,
   "service_name" varchar(64) NOT NULL,
   "service_level" varchar(64),
   "app_id" varchar(64),
   "template_match" varchar(64),
   "deploy_type" varchar(64),
   "test_type" varchar(64),
   "test_script_id" varchar(64),
   "created_by" varchar(64),
   "created_time" timestamp,
   "last_updated_by" varchar(64),
   "last_updated_time" timestamp,
   "description" varchar(255),
   "start_delay" int4,
   "start_interval" int4,
   "start_timeout" int4,
   "test_delay" int4,
   "test_interval" int4,
   "test_maxtime" int4,
   CONSTRAINT legacy_deploy_service_list_pk PRIMARY KEY (id)

);
CREATE INDEX legacy_deploy_service_key ON legacy_deploy_service_list(service_name,app_id,template_match);
