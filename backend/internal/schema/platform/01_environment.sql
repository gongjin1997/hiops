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
 maintenance_readonly boolean NOT NULL DEFAULT false,
 stage_root text NOT NULL DEFAULT '/var/lib/hiops/stage',
 deleted_at timestamptz,
 deleted_by text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX env_environments_name_key ON env_environments (name) WHERE deleted_at IS NULL;

-- 环境里的应用。
CREATE TABLE env_apps (
 environment_id text REFERENCES env_environments,
 slug text,
 name text NOT NULL,
 description text NOT NULL DEFAULT '',
 archived boolean NOT NULL DEFAULT false,
 revision integer NOT NULL DEFAULT 1,
 PRIMARY KEY (environment_id, slug)
);

-- 数据库连接，口令加密。
CREATE TABLE env_database_connections (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128 AND btrim(name) = name),
 dbname text NOT NULL,
 sealed bytea NOT NULL CHECK (octet_length(sealed) > 0),
 revision bigint NOT NULL CHECK (revision > 0),
 last_test jsonb,
 updated_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL,
 UNIQUE (environment_id,id)
);
CREATE UNIQUE INDEX env_database_connections_name_idx ON env_database_connections (environment_id, lower(name));

-- 集成配置：镜像仓库、上游服务模板、K8s 集群；scope 是 platform 或环境编号。
CREATE TABLE env_integrations (
 scope text,
 kind text CHECK (kind IN ('oci_registry','upstream_defaults','k8s_cluster')),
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

-- 对象存储。环境负责收集的文件，平台负责交付制品，访问账号加密。
CREATE TABLE env_file_stores (
 id text PRIMARY KEY,
 environment_id text REFERENCES env_environments,
 for_artifacts boolean GENERATED ALWAYS AS (environment_id IS NULL) STORED,
 UNIQUE (id, for_artifacts),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128 AND name = btrim(name)),
 revision bigint NOT NULL CHECK (revision > 0),
 endpoint text NOT NULL,
 bucket text NOT NULL,
 region text NOT NULL DEFAULT '',
 sealed bytea NOT NULL CHECK (octet_length(sealed) > 0),
 UNIQUE (environment_id, id, revision)
);
CREATE UNIQUE INDEX ON env_file_stores (environment_id, lower(name)) NULLS NOT DISTINCT;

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
 environment_id text REFERENCES env_environments ON DELETE CASCADE,
 function text CHECK (function = 'file_collect'),
 revision bigint NOT NULL CHECK (revision > 0),
 store_id text,
 store_revision bigint,
 PRIMARY KEY (environment_id, function),
 FOREIGN KEY (environment_id, store_id, store_revision) REFERENCES env_file_stores(environment_id, id, revision),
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

-- 现场证书的到期时间。
CREATE TABLE config_certificates (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 name text NOT NULL,
 service_name text NOT NULL DEFAULT '',
 subject text NOT NULL DEFAULT '',
 expires_at timestamptz NOT NULL,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, name)
);
