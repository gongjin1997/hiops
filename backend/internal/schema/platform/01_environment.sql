-- 环境、环境里的应用、连接和集成，以及全平台的设置。

-- 这个库是用哪一版建库脚本建的，只有一行。
CREATE TABLE schema_version (
 version integer PRIMARY KEY,
 checksum text NOT NULL,
 applied_at timestamptz NOT NULL DEFAULT now()
);

-- 环境。删除只打标记，名称可以再用。
CREATE TABLE env_environments (
 id text PRIMARY KEY,
 name text NOT NULL,
 environment_class text NOT NULL DEFAULT 'custom' CHECK (environment_class IN ('development','staging','production','custom')),
 environment_description text NOT NULL DEFAULT '',
 environment_revision integer NOT NULL DEFAULT 1 CHECK (environment_revision > 0),
 environment_default_target text CHECK (environment_default_target IN ('development','staging','production','default')),
 local_deployment_parameters boolean NOT NULL DEFAULT false,
 default_target_protected boolean NOT NULL DEFAULT false,
 maintenance_readonly boolean NOT NULL DEFAULT false,
 stage_root text NOT NULL DEFAULT '/var/lib/hiops/stage',
 deleted_at timestamptz,
 deleted_by text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX projects_name_key ON env_environments (name) WHERE deleted_at IS NULL;

-- 环境里的部署目标。
CREATE TABLE env_targets (
 project_id text REFERENCES env_environments,
 slug text,
 name text NOT NULL,
 protected boolean NOT NULL,
 revision integer NOT NULL DEFAULT 1,
 PRIMARY KEY (project_id, slug)
);

-- 每个环境的业务数据放在哪个 schema。
CREATE TABLE env_storages (
 environment_id text PRIMARY KEY REFERENCES env_environments,
 namespace text NOT NULL UNIQUE
);

-- 环境里的应用。
CREATE TABLE env_apps (
 project_id text REFERENCES env_environments,
 slug text,
 name text NOT NULL,
 description text NOT NULL DEFAULT '',
 archived boolean NOT NULL DEFAULT false,
 revision integer NOT NULL DEFAULT 1,
 restricted boolean NOT NULL DEFAULT false,
 PRIMARY KEY (project_id, slug)
);

-- 数据库连接，口令加密。
CREATE TABLE env_database_connections (
 id text PRIMARY KEY,
 env_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128 AND btrim(name) = name),
 dbname text NOT NULL,
 sealed bytea NOT NULL CHECK (octet_length(sealed) > 0),
 revision bigint NOT NULL CHECK (revision > 0),
 last_test jsonb,
 updated_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL
);
CREATE UNIQUE INDEX env_database_connections_name_idx ON env_database_connections (env_id, lower(name));

-- 集成配置：对象存储、镜像仓库、K8s 集群等；scope 是 platform 或环境编号。
CREATE TABLE env_integrations (
 scope text,
 kind text CHECK (kind IN ('object_store','software_object_store','oci_registry','delivery_storage','upstream_defaults','k8s_cluster','named_object_store')),
 enabled boolean NOT NULL DEFAULT true,
 config jsonb NOT NULL DEFAULT '{}',
 secret_enc bytea,
 last_test_status text NOT NULL DEFAULT 'untested' CHECK (last_test_status IN ('untested','passed','failed')),
 last_test_message text NOT NULL DEFAULT '',
 last_tested_at timestamptz,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (scope, kind)
);
CREATE INDEX ON env_integrations (kind, scope);

-- 有名字的对象存储。
CREATE TABLE env_file_stores (
 id text PRIMARY KEY,
 env_id text NOT NULL REFERENCES env_environments,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128 AND name = btrim(name)),
 revision bigint NOT NULL CHECK (revision > 0),
 scope text NOT NULL UNIQUE,
 kind text NOT NULL DEFAULT 'named_object_store' CHECK (kind = 'named_object_store'),
 UNIQUE (env_id, id, revision),
 FOREIGN KEY (scope, kind) REFERENCES env_integrations
);
CREATE UNIQUE INDEX ON env_file_stores (env_id, lower(name));

-- 环境的镜像仓库。
CREATE TABLE env_registries (
 environment_id text PRIMARY KEY REFERENCES env_environments ON DELETE CASCADE,
 registry_url text NOT NULL,
 registry_namespace text NOT NULL,
 token_realm text NOT NULL,
 auth_mode text NOT NULL CHECK (auth_mode IN ('anonymous','basic','bearer')),
 sealed_credentials bytea,
 revision integer NOT NULL CHECK (revision > 0),
 ca_cert_pem text NOT NULL DEFAULT '',
 allow_insecure_http boolean NOT NULL DEFAULT false,
 CHECK ((auth_mode = 'anonymous' AND sealed_credentials IS NULL) OR (auth_mode <> 'anonymous' AND sealed_credentials IS NOT NULL))
);

-- 某项功能用哪个对象存储。
CREATE TABLE env_storage_bindings (
 env_id text REFERENCES env_environments ON DELETE CASCADE,
 function text CHECK (function = 'file_collect'),
 revision bigint NOT NULL CHECK (revision > 0),
 store_id text,
 store_revision bigint,
 PRIMARY KEY (env_id, function),
 FOREIGN KEY (env_id, store_id, store_revision) REFERENCES env_file_stores(env_id, id, revision),
 CHECK ((store_id IS NULL) = (store_revision IS NULL))
);

-- 运行中能改的平台设置。
CREATE TABLE system_settings (
 key text PRIMARY KEY,
 category text NOT NULL,
 value jsonb NOT NULL,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON system_settings (category, key);

CREATE FUNCTION initialize_project_environments() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.environment_default_target IS NOT NULL THEN
  INSERT INTO env_targets(project_id,slug,name,protected)
  VALUES(NEW.id,NEW.environment_default_target,NEW.name,NEW.environment_class='production');
 ELSE
  INSERT INTO env_targets(project_id,slug,name,protected)
  VALUES(NEW.id,'production','生产环境',true),(NEW.id,'staging','预发布',false),(NEW.id,'development','开发环境',false)
  ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER initialize_env_targets AFTER INSERT ON env_environments FOR EACH ROW EXECUTE FUNCTION initialize_project_environments();
