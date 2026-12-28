-- 部署：模板、运行组、组件和交付参数。

-- 模板归属在创建后固定。只有产品同步能写 source_version_id。
CREATE TABLE deploy_templates (
 id text PRIMARY KEY CHECK (btrim(id)<>''),
 app_id text NOT NULL CHECK (btrim(app_id)<>''),
 source_version_id text CHECK (btrim(source_version_id)<>''),
 seq bigint GENERATED ALWAYS AS IDENTITY
);
CREATE INDEX ON deploy_templates (app_id, seq DESC, id);

-- 每次保存生成独立修订。版本号可在归档后重用，旧堆栈按修订查询。
CREATE TABLE deploy_template_versions (
 template_id text NOT NULL REFERENCES deploy_templates(id),
 version text NOT NULL CHECK (btrim(version)<>'' AND char_length(version)<=64),
 revision text NOT NULL DEFAULT encode(sha256(gen_random_uuid()::text::bytea),'hex'),
 name text NOT NULL CHECK (btrim(name)<>''),
 description text NOT NULL DEFAULT '',
 parameters jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(parameters)='array'),
 steps jsonb NOT NULL CHECK (jsonb_typeof(steps)='array'),
 created_by text NOT NULL,
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 is_current boolean NOT NULL DEFAULT true,
 archived_at timestamptz,
 PRIMARY KEY (template_id,revision),
 CHECK (NOT is_current OR archived_at IS NULL)
);
CREATE UNIQUE INDEX ON deploy_template_versions (template_id) WHERE is_current;
CREATE UNIQUE INDEX ON deploy_template_versions (template_id,version) WHERE archived_at IS NULL;

-- 组件以可插入的步骤数组保存。停用保留编码和名称，删除保留审计信息并释放名称。
CREATE TABLE deploy_components (
 id text PRIMARY KEY,
 environment_id text NOT NULL,
 app_id text NOT NULL,
 name text NOT NULL CHECK (btrim(name) <> ''),
 code text NOT NULL CHECK (btrim(code) <> ''),
 category text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 disabled boolean NOT NULL DEFAULT false,
 steps jsonb NOT NULL CHECK (jsonb_typeof(steps)='array' AND jsonb_array_length(steps)>0),
 revision bigint NOT NULL DEFAULT 1 CHECK (revision>0),
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 deleted_by text,
 deleted_at timestamptz,
 seq bigint GENERATED ALWAYS AS IDENTITY,
 CHECK ((deleted_at IS NULL)=(deleted_by IS NULL))
);
CREATE UNIQUE INDEX deploy_components_code ON deploy_components (environment_id,app_id,code) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX deploy_components_name ON deploy_components (environment_id,app_id,name) WHERE deleted_at IS NULL;
CREATE INDEX ON deploy_components (environment_id,app_id,seq DESC) WHERE deleted_at IS NULL;

-- 模板步骤里的主机用户口令。步骤里只写编号；step_digest 是步骤、用户和主机的摘要，换了其中一样就要重新填。
CREATE TABLE deploy_template_passwords (
 id text PRIMARY KEY,
 template_id text NOT NULL,
 step_digest text NOT NULL,
 sealed bytea NOT NULL
);
CREATE INDEX ON deploy_template_passwords (template_id);

-- 模板给组件准备的常用命令。
CREATE TABLE deploy_template_stack_commands (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 template_id text NOT NULL,
 template_version text NOT NULL DEFAULT '',
 command_name text NOT NULL,
 script_id text NOT NULL,
 script_name text NOT NULL DEFAULT '',
 param_mappings jsonb NOT NULL DEFAULT '{}',
 timeout_seconds integer NOT NULL DEFAULT 300 CHECK (timeout_seconds > 0 AND timeout_seconds <= 86400),
 exec_user text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE (app_id, template_id, template_version, command_name)
);
CREATE INDEX ON deploy_template_stack_commands (app_id, template_id, template_version);

-- 模板给组件准备的检查。
CREATE TABLE deploy_template_stack_checks (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 template_id text NOT NULL,
 template_version text NOT NULL DEFAULT '',
 name text NOT NULL,
 check_type text NOT NULL CHECK (check_type IN ('http','tcp','process','script')),
 config jsonb NOT NULL DEFAULT '{}',
 timeout_seconds integer NOT NULL DEFAULT 15 CHECK (timeout_seconds > 0 AND timeout_seconds <= 300),
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE (app_id, template_id, template_version, name)
);
CREATE INDEX ON deploy_template_stack_checks (app_id, template_id, template_version);

-- 运行组共用名称和修订。每个可启动版本独立保存对应的成员关系。
CREATE TABLE deploy_run_groups (
 id text PRIMARY KEY CHECK (btrim(id)<>''),
 app_id text NOT NULL CHECK (btrim(app_id)<>''),
 name text NOT NULL CHECK (btrim(name)<>''),
 current_version text NOT NULL DEFAULT 'v1',
 revision text NOT NULL DEFAULT encode(sha256(gen_random_uuid()::text::bytea),'hex'),
 seq bigint GENERATED ALWAYS AS IDENTITY,
 deleted_at timestamptz,
 deleted_by text,
 CHECK ((deleted_at IS NULL)=(deleted_by IS NULL))
);
CREATE INDEX ON deploy_run_groups (app_id,seq DESC,id) WHERE deleted_at IS NULL;

CREATE TABLE deploy_run_group_versions (
 group_id text NOT NULL REFERENCES deploy_run_groups(id),
 version text NOT NULL CHECK (btrim(version)<>'' AND char_length(version)<=64),
 description text NOT NULL DEFAULT '',
 members jsonb NOT NULL CHECK (jsonb_typeof(members)='array' AND jsonb_array_length(members)>0),
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 seq bigint GENERATED ALWAYS AS IDENTITY,
 PRIMARY KEY (group_id,version)
);
CREATE INDEX ON deploy_run_group_versions USING gin (members jsonb_path_ops);
ALTER TABLE deploy_run_groups ADD FOREIGN KEY (id,current_version)
 REFERENCES deploy_run_group_versions(group_id,version) DEFERRABLE INITIALLY DEFERRED;

-- 堆栈记录受理时的快照。一次执行只能属于一个堆栈，历史执行清理后仍保留快照。
CREATE TABLE deploy_stacks (
 id text PRIMARY KEY CHECK (btrim(id)<>''),
 app_id text NOT NULL CHECK (btrim(app_id)<>''),
 execution_run_id text NOT NULL UNIQUE CHECK (btrim(execution_run_id)<>''),
 name text NOT NULL CHECK (btrim(name)<>''),
 service_name text NOT NULL DEFAULT '',
 initial_status text NOT NULL DEFAULT 'pending',
 binding jsonb NOT NULL,
 template_name text NOT NULL DEFAULT '',
 source_version_id text NOT NULL DEFAULT '',
 parameters jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(parameters)='object'),
 version_sql_bindings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(version_sql_bindings)='object'),
 ops_check jsonb CHECK (jsonb_typeof(ops_check)='object'),
 created_by text NOT NULL CHECK (btrim(created_by)<>''),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
 CHECK (jsonb_typeof(binding)='object' AND (
   (binding - ARRAY['templateId','templateVersion','templateRevision']='{}'
    AND jsonb_typeof(binding->'templateId')='string' AND binding->>'templateId'<>''
    AND jsonb_typeof(binding->'templateVersion')='string' AND binding->>'templateVersion'<>''
    AND jsonb_typeof(binding->'templateRevision')='string' AND binding->>'templateRevision'<>'')
   OR
   (binding - ARRAY['runGroupId','runGroupVersion','members']='{}'
    AND jsonb_typeof(binding->'runGroupId')='string' AND binding->>'runGroupId'<>''
    AND jsonb_typeof(binding->'runGroupVersion')='string' AND binding->>'runGroupVersion'<>''
    AND jsonb_typeof(binding->'members')='array' AND jsonb_array_length(binding->'members')>0
    AND template_name='' AND source_version_id=''
    AND NOT jsonb_path_exists(binding,'$.members[*] ? (
      @.type() != "object" || !exists(@.key) || @.key.type() != "string" || @.key == "" ||
      !exists(@.templateId) || @.templateId.type() != "string" || @.templateId == "" ||
      !exists(@.templateVersion) || @.templateVersion.type() != "string" || @.templateVersion == "" ||
      (exists(@.templateName) && @.templateName.type() != "string") ||
      (exists(@.sourceVersionId) && @.sourceVersionId.type() != "string") ||
      !exists(@.templateRevision) || @.templateRevision.type() != "string" || @.templateRevision == "")')
    AND NOT jsonb_path_exists(binding,'$.members[*].keyvalue() ? (
      @.key != "key" && @.key != "templateId" && @.key != "templateVersion" && @.key != "templateRevision"
      && @.key != "templateName" && @.key != "sourceVersionId")'))
 ) IS TRUE)
);
CREATE INDEX ON deploy_stacks (app_id,seq DESC);
CREATE INDEX ON deploy_stacks (app_id,(binding->>'runGroupId'),(binding->>'runGroupVersion')) WHERE binding ? 'runGroupId';

-- 工程参数的版本。
CREATE TABLE delivery_parameter_versions (
 id varchar(64) PRIMARY KEY,
 key_name varchar(64) NOT NULL,
 key_value text,
 encrypt_tag varchar(64),
 parameter_type varchar(64) NOT NULL,
 appid varchar(64),
 mapping varchar(64),
 version_tag varchar(64) NOT NULL,
 version_time bigint NOT NULL,
 created_by varchar(64),
 created_time timestamp,
 last_updated_by varchar(64),
 last_updated_time timestamp,
 description varchar(255)
);
CREATE INDEX ON delivery_parameter_versions (appid, translate(key_name,'.-','__') COLLATE "C", key_name COLLATE "C", last_updated_time DESC NULLS LAST, id) WHERE parameter_type = 'global' AND version_tag = 'last' AND key_value IS NOT NULL;
CREATE INDEX ON delivery_parameter_versions (parameter_type, version_tag, mapping, key_name);

-- 部署步骤能调用的外部接口。
CREATE TABLE env_api_call_rules (
 id text PRIMARY KEY,
 app_id text NOT NULL,
 name text NOT NULL,
 https_prefix text NOT NULL,
 auth_type text NOT NULL CHECK (auth_type IN ('none','bearer','basic','hmac_sha256')),
 credentials_encrypted text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 deleted_at timestamptz,
 deleted_by text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ON env_api_call_rules (app_id, name) WHERE deleted_at IS NULL;
CREATE INDEX ON env_api_call_rules (app_id, https_prefix);
