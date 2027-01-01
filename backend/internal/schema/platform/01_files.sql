-- 平台统一选择新制品的存储。空值为内置分块存储，切换不改已有文件或正在续传的文件。
CREATE TABLE artifact_storage (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 store_id text,
 FOREIGN KEY (store_id, singleton) REFERENCES env_file_stores (id, for_artifacts)
);
INSERT INTO artifact_storage DEFAULT VALUES;

-- 每个文件在开始写入时就确定桶。scope 为空表示产品版本的共享文件。
CREATE TABLE artifact_files (
 id text PRIMARY KEY,
 environment_id text REFERENCES env_environments,
 scope text GENERATED ALWAYS AS (coalesce(environment_id,'')) STORED,
 store_id text,
 target text GENERATED ALWAYS AS (coalesce(store_id,'')) STORED,
 platform_only boolean NOT NULL DEFAULT true CHECK (platform_only),
 FOREIGN KEY (store_id, platform_only) REFERENCES env_file_stores (id, for_artifacts),
 owner_id text NOT NULL,
 purpose text NOT NULL,
 wrapped_key bytea,
 CHECK ((purpose IN ('configuration','container-manifest'))=(wrapped_key IS NOT NULL)),
 CHECK (wrapped_key IS NULL OR (environment_id IS NOT NULL AND octet_length(wrapped_key)>0)),
 expected_size bigint CHECK (expected_size >= 0),
 expected_sha256 text CHECK (expected_sha256 ~ '^[0-9a-f]{64}$'),
 size_bytes bigint NOT NULL DEFAULT 0 CHECK (size_bytes >= 0 AND size_bytes <= expected_size),
 sha256 text CHECK (sha256 ~ '^[0-9a-f]{64}$'),
 sha512 text CHECK (sha512 ~ '^[0-9a-f]{128}$'),
 state256 bytea,
 state512 bytea,
 manifest_probe bytea,
 CHECK (manifest_probe IS NULL OR (purpose='software' AND sealed_at IS NULL)),
 package_format text NOT NULL DEFAULT '' CHECK (package_format IN ('','executable','elasticsearch-tar')),
 archive_sha512 text NOT NULL DEFAULT '' CHECK (archive_sha512 = '' OR archive_sha512 ~ '^[0-9a-f]{128}$'),
 modified_at timestamptz NOT NULL DEFAULT now(),
 sealed_at timestamptz,
 published_at timestamptz,
 retired_at timestamptz,
 text_utf8 boolean NOT NULL DEFAULT true,
 text_nonblank boolean NOT NULL DEFAULT false CHECK (NOT text_nonblank OR text_utf8),
 text_tail bytea CHECK (text_tail IS NULL OR (octet_length(text_tail) BETWEEN 1 AND CASE WHEN wrapped_key IS NULL THEN 3 ELSE 515 END AND text_utf8 AND sealed_at IS NULL)),
 CHECK (published_at IS NULL OR sealed_at IS NOT NULL),
 CHECK ((sealed_at IS NULL) = (sha256 IS NULL) AND (sealed_at IS NULL) = (sha512 IS NULL)),
 CHECK (sealed_at IS NULL OR ((expected_size IS NULL OR expected_size = size_bytes)
       AND (expected_sha256 IS NULL OR expected_sha256 = sha256))),
 UNIQUE (scope,id),
 UNIQUE (scope,target,id)
);
CREATE UNIQUE INDEX ON artifact_files(scope,owner_id,purpose,expected_sha256,expected_size)
 WHERE published_at IS NULL AND expected_sha256 IS NOT NULL;
CREATE INDEX ON artifact_files (modified_at) WHERE published_at IS NULL;
CREATE INDEX ON artifact_files (retired_at) WHERE retired_at IS NOT NULL;
CREATE INDEX ON artifact_files (store_id) WHERE store_id IS NOT NULL;

-- 按内容复用同一作用域、同一存储中的块。远端仅存版本号，桶的 key 可由 scope 和 sha256 还原。
CREATE TABLE artifact_blocks (
 scope text NOT NULL,
 target text NOT NULL,
 sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
 size_bytes integer NOT NULL CHECK (size_bytes BETWEEN 1 AND 4194816),
 version_id text,
 body bytea,
 PRIMARY KEY (scope,target,sha256),
 CHECK ((target = '' AND body IS NOT NULL AND octet_length(body) = size_bytes AND version_id IS NULL)
     OR (target <> '' AND body IS NULL AND version_id IS NOT NULL AND version_id NOT IN ('','null')))
);
ALTER TABLE artifact_blocks ALTER COLUMN body SET STORAGE EXTERNAL;

-- 清单按块存行，避免整份清单、整文件或分片总数受一列或单个 S3 对象约束。
CREATE TABLE artifact_parts (
 file_id text NOT NULL,
 part_no bigint NOT NULL CHECK (part_no >= 0),
 -- 加密配置块的明文长度和摘要用于断点续传，sha256 仍只标识实际存储的块。
 plain_size integer CHECK (plain_size BETWEEN 1 AND 4194304),
 plain_sha256 text CHECK (plain_sha256 ~ '^[0-9a-f]{64}$'),
 CHECK ((plain_sha256 IS NULL)=(plain_size IS NULL)),
 scope text NOT NULL,
 target text NOT NULL,
 sha256 text NOT NULL,
 PRIMARY KEY (file_id,part_no),
 FOREIGN KEY (scope,target,file_id) REFERENCES artifact_files(scope,target,id) ON UPDATE CASCADE ON DELETE CASCADE,
 FOREIGN KEY (scope,target,sha256) REFERENCES artifact_blocks
);
CREATE INDEX ON artifact_parts (scope,target,sha256);
