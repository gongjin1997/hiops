-- 资产里全平台共用的部分。

-- 按网段、主机名或标签把主机归到区域。
CREATE TABLE cmdb_region_rules (
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
 name text NOT NULL,
 priority integer NOT NULL DEFAULT 100 CHECK (priority BETWEEN 1 AND 100000),
 enabled boolean NOT NULL DEFAULT true,
 cidrs jsonb NOT NULL DEFAULT '[]',
 hostname_patterns jsonb NOT NULL DEFAULT '[]',
 labels jsonb NOT NULL DEFAULT '{}',
 target_region text NOT NULL DEFAULT '',
 target_security_zone text NOT NULL DEFAULT '',
 target_topology_node text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON cmdb_region_rules (project_id, enabled, priority, created_at, id);

-- 资产写操作的重复提交判断。
CREATE TABLE cmdb_command_keys (
 project_id text REFERENCES env_environments,
 actor text,
 intent_key text,
 fingerprint text NOT NULL,
 result text NOT NULL,
 PRIMARY KEY (project_id, actor, intent_key)
);

-- 主机的使用登记。
CREATE TABLE approval_resource_requests (
 project_id text REFERENCES env_environments,
 id text,
 asset_id text NOT NULL,
 requester text NOT NULL REFERENCES iam_users,
 purpose text NOT NULL,
 state text NOT NULL CHECK (state IN ('requested','assigned','rejected','returned','withdrawn')),
 revision integer NOT NULL DEFAULT 1,
 actor text NOT NULL,
 reason text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 asset_name text NOT NULL DEFAULT '',
 PRIMARY KEY (project_id, id)
);
CREATE UNIQUE INDEX ON approval_resource_requests (project_id, asset_id) WHERE state = 'assigned';
CREATE UNIQUE INDEX ON approval_resource_requests (project_id, asset_id, requester) WHERE state = 'requested';
