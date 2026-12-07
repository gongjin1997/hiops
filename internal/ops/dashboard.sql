CREATE TABLE ops_job_t (
  "job_oid" varchar(64) NOT NULL,
  "job_name" varchar(128),
  "appid" varchar(100) NOT NULL,
  "job_group" varchar(64),
  "status" varchar(32) NOT NULL,
  "exce_app" varchar(20),
  "content" text,
  "timeout" int4 NOT NULL,
  "start_time" timestamp(6),
  "created_by" varchar(32),
  "created_date" timestamp(6),
  "last_updated_by" varchar(50),
  "last_updated_date" timestamp(6),
  "nodes" text,
  "edges" text,
  "global_params" text,
  "apply_type" int2 NOT NULL,
  "four_name" varchar(50),
 PRIMARY KEY(job_oid)
);
CREATE TABLE ops_script_t (
  "id" varchar(128) NOT NULL,
  "script_name" varchar(32),
  "script_desc" text,
  "script_owner" varchar(32),
  "authority" int4,
  "appid" varchar(100),
  "group_id" int4,
  "type" varchar(32),
  "content" text,
  "script_status" varchar(32),
  "parameters" text,
  "grade" varchar(32),
  "created_date" timestamp(6),
  "created_by" varchar(32),
  "last_updated_by" varchar(32),
  "last_updated_date" timestamp(6),
 PRIMARY KEY(id)
);
CREATE INDEX liveops_job_app_date ON ops_job_t(appid,created_date DESC);
CREATE TABLE liveops_deployment_doc (
 family text NOT NULL, id text NOT NULL, payload jsonb NOT NULL CHECK(jsonb_typeof(payload)='object'), seq bigint GENERATED ALWAYS AS IDENTITY, PRIMARY KEY(family,id)
);
CREATE INDEX liveops_deployment_app_date ON liveops_deployment_doc(family,(payload->>'appId'),(payload->>'createDate') DESC);
CREATE INDEX liveops_deployment_job_ref ON liveops_deployment_doc(family,(payload->>'jobId'));
CREATE INDEX liveops_deployment_task_ref ON liveops_deployment_doc(family,(payload->>'taskId'));
