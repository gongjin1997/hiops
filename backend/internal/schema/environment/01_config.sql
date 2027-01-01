-- 配置、字典、基础数据和软件仓库。

-- 数据字典。
CREATE TABLE config_dictionaries (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 namespace text NOT NULL CHECK (namespace IN ('platform','delivery')),
 parent_code varchar(512),
 item_type text NOT NULL DEFAULT '',
 code varchar(512) NOT NULL CHECK (code NOT IN ('','0')),
 name varchar(255) NOT NULL DEFAULT '',
 value text,
 order_num integer,
 description text,
 ext_value1 text,
 ext_value2 text,
 ext_value3 text,
 ext_value4 text,
 remark text,
 created_by text,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text,
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, namespace, code),
 CHECK (parent_code IS DISTINCT FROM code),
 FOREIGN KEY (environment_id, namespace, parent_code) REFERENCES config_dictionaries (environment_id, namespace, code)
   ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
 PRIMARY KEY (environment_id, id)
);
CREATE INDEX ON config_dictionaries (environment_id, namespace, parent_code);
CREATE INDEX ON config_dictionaries (environment_id, namespace, order_num DESC NULLS LAST, created_at DESC, code);

-- 基础数据：企业下有区域，区域下有安全域。
CREATE TABLE config_master_data (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 parent_id text,
 level text NOT NULL CHECK (level IN ('enterprise','region','security_domain')),
 name text NOT NULL,
 code text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 CHECK ((level = 'enterprise') = (parent_id IS NULL)),
 UNIQUE (environment_id, id, parent_id),
 CONSTRAINT config_master_data_name UNIQUE NULLS NOT DISTINCT (environment_id, parent_id, name),
 PRIMARY KEY (environment_id, id),
 FOREIGN KEY (environment_id, parent_id) REFERENCES config_master_data ON DELETE RESTRICT
);
CREATE UNIQUE INDEX config_master_data_code ON config_master_data (environment_id, parent_id, code) NULLS NOT DISTINCT WHERE code <> '';

-- 标签用于显式覆盖。服务参数和环境参数不带标签。
CREATE TABLE config_labels (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 name text NOT NULL,
 description text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, id),
 CONSTRAINT config_labels_name UNIQUE (environment_id, name)
);

-- 配置项。敏感的值只存密文。
CREATE TABLE config_items (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 label_id text,
 service_name text NOT NULL DEFAULT '' CHECK (length(service_name)<=128 AND (service_name='' OR label_id IS NULL)),
 key text NOT NULL,
 value text NOT NULL DEFAULT '',
 secret bytea,
 sensitive boolean NOT NULL DEFAULT false,
 description text NOT NULL DEFAULT '',
 revision integer NOT NULL DEFAULT 1 CHECK (revision>0),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 CHECK (CASE WHEN sensitive THEN value = '' AND secret IS NOT NULL ELSE secret IS NULL END),
 CONSTRAINT config_items_key UNIQUE NULLS NOT DISTINCT (environment_id, label_id, service_name, key),
 PRIMARY KEY (environment_id, id),
 CONSTRAINT config_items_label_id_fkey FOREIGN KEY (environment_id, label_id) REFERENCES config_labels ON DELETE RESTRICT
);

-- 配置项的每次修改，只能加不能改。敏感的值不进历史。
CREATE TABLE config_item_revisions (
 environment_id text NOT NULL REFERENCES env_environments,
 item_id text,
 revision integer CHECK (revision>0),
 label_name text NOT NULL,
 service_name text NOT NULL,
 key text NOT NULL,
 value text NOT NULL,
 sensitive boolean NOT NULL CHECK (NOT sensitive OR value=''),
 description text NOT NULL,
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL,
 PRIMARY KEY (environment_id, item_id, revision)
);

-- 配置文件。
CREATE TABLE config_files (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 application text NOT NULL DEFAULT '',
 file_name text NOT NULL,
 current_version integer NOT NULL CHECK (current_version > 0),
 created_by text,
 updated_by text,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 CONSTRAINT config_files_file_name_key UNIQUE (environment_id, file_name),
 PRIMARY KEY (environment_id, id)
);
CREATE INDEX ON config_files (environment_id, application, file_name);

-- 配置文件的每个版本。
CREATE TABLE config_file_revisions (
 environment_id text NOT NULL REFERENCES env_environments,
 file_id text,
 revision integer CHECK (revision > 0),
 contents bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 version_id text NOT NULL CHECK (version_id <> ''),
 content_encoding text NOT NULL DEFAULT 'sealed' CHECK (content_encoding IN ('sealed','utf8')),
 created_by text NOT NULL DEFAULT '',
 PRIMARY KEY (environment_id, file_id, revision),
 FOREIGN KEY (environment_id, file_id) REFERENCES config_files ON DELETE CASCADE,
 UNIQUE (environment_id, version_id)
);

-- 软件仓库里的制品，发布用的定下后不能改。
CREATE TABLE software_artifacts (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 artifact_type text NOT NULL CHECK (artifact_type IN ('release','kitting')),
 name text NOT NULL,
 version text NOT NULL,
 filename text NOT NULL,
 digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
 size_bytes bigint NOT NULL CHECK (size_bytes > 0),
 storage_kind text NOT NULL,
 storage_location text NOT NULL DEFAULT '',
 body bytea,
 CONSTRAINT artifact_source CHECK (
    (storage_kind='inline' AND storage_location='' AND body IS NOT NULL AND octet_length(body)=size_bytes)
    OR (storage_kind='local' AND btrim(storage_location)<>'' AND body IS NULL)
 ),
 -- 上传时通过 UTF-8 文本检查的文件记录修改时间。其余文件不能用来分发文本。
 text_mtime_ns bigint,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, id)
);
CREATE INDEX ON software_artifacts (environment_id, artifact_type, created_at DESC, id);
CREATE UNIQUE INDEX ON software_artifacts (environment_id, name, version) WHERE artifact_type = 'release';
CREATE INDEX ON software_artifacts (environment_id,name,version,digest);
CREATE INDEX ON software_artifacts (environment_id,id COLLATE "C")
 WHERE artifact_type='release' AND text_mtime_ns IS NOT NULL;

-- 环境交付文件库。路径指向本环境已提交的制品清单。
CREATE TABLE delivery_files (
 environment_id text NOT NULL REFERENCES env_environments,
 key text COLLATE "C",
 file_id text NOT NULL,
 FOREIGN KEY (environment_id,file_id) REFERENCES artifact_files(scope,id),
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, key)
);

CREATE FUNCTION hiops_deny_config_history_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'immutable config history';
END $$;
CREATE TRIGGER config_item_revisions_frozen BEFORE DELETE OR UPDATE ON config_item_revisions FOR EACH ROW EXECUTE FUNCTION hiops_deny_config_history_overwrite();

CREATE FUNCTION hiops_deny_config_revision_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF current_setting('hiops.key_rotate_rewrap', true) = 'on'
    AND NEW.environment_id = OLD.environment_id
    AND NEW.file_id = OLD.file_id
    AND NEW.revision = OLD.revision
    AND NEW.version_id = OLD.version_id
    AND NEW.content_encoding = OLD.content_encoding
    AND NEW.content_encoding = 'sealed'
    AND NEW.created_by = OLD.created_by
    AND NEW.created_at = OLD.created_at THEN
  RETURN NEW;
 END IF;
 RAISE EXCEPTION 'immutable config revision';
END $$;
CREATE TRIGGER hiops_config_revision_frozen_update BEFORE UPDATE ON config_file_revisions FOR EACH ROW EXECUTE FUNCTION hiops_deny_config_revision_update();

CREATE FUNCTION deny_immutable_release_artifact() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.artifact_type = 'release' THEN
  RAISE EXCEPTION '已固定的版本或决策记录不可覆盖' USING ERRCODE='23514', CONSTRAINT='hiops_immutable_revision';
 END IF;
 IF TG_OP = 'DELETE' THEN
  RETURN OLD;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER immutable_release_software_artifacts BEFORE DELETE OR UPDATE ON software_artifacts FOR EACH ROW EXECUTE FUNCTION deny_immutable_release_artifact();
