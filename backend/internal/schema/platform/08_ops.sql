-- 运维作业里全平台共用的部分。

-- 执行账号：作业在主机上用哪个系统用户跑。
CREATE TABLE ops_execution_accounts (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 name text NOT NULL,
 username text NOT NULL,
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 deleted_at timestamptz,
 deleted_by text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX ON ops_execution_accounts (environment_id, name) WHERE deleted_at IS NULL;
CREATE INDEX ON ops_execution_accounts (environment_id, created_at DESC);

-- 允许收集文件的目录。
CREATE TABLE ops_collection_directories (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
 name text NOT NULL CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 128),
 root_path text NOT NULL CHECK (root_path LIKE '/%' AND char_length(root_path) <= 1024),
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 created_by text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 revoked_by text,
 revoked_at timestamptz,
 CHECK ((revoked_by IS NULL) = (revoked_at IS NULL))
);
CREATE UNIQUE INDEX ON ops_collection_directories (environment_id, lower(name)) WHERE revoked_at IS NULL;
CREATE UNIQUE INDEX ON ops_collection_directories (environment_id, root_path) WHERE revoked_at IS NULL;

-- 收集结果存在哪、什么时候过期。
CREATE TABLE ops_collection_objects (
 environment_id text,
 job text,
 target_id text NOT NULL,
 store_id text NOT NULL,
 store_revision bigint NOT NULL,
 reserved_parts bigint NOT NULL DEFAULT 0 CHECK (reserved_parts>=0),
 object_key text NOT NULL UNIQUE CHECK (object_key ~ '^collect/[0-9a-f]{32}$'),
 archive_pin text NOT NULL CHECK (archive_pin ~ '^[0-9a-f]{64}$'),
 expires_at timestamptz NOT NULL,
 last_failure_at timestamptz,
 PRIMARY KEY (environment_id, job),
 UNIQUE (environment_id, target_id),
 FOREIGN KEY (environment_id, store_id, store_revision) REFERENCES env_file_stores(environment_id, id, revision)
);
CREATE INDEX ON ops_collection_objects (expires_at, environment_id, job);
CREATE INDEX ON ops_collection_objects (environment_id, store_id, store_revision);
