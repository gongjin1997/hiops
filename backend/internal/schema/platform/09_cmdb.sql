-- 资产里全平台共用的部分。

-- 按网段、主机名或标签把主机归到区域。
CREATE TABLE cmdb_region_rules (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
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
CREATE INDEX ON cmdb_region_rules (environment_id, enabled, priority, created_at, id);

-- 主机的使用登记。
CREATE TABLE cmdb_host_usages (
 environment_id text REFERENCES env_environments,
 id text,
 host_id text NOT NULL,
 user_id text NOT NULL REFERENCES iam_users,
 purpose text NOT NULL,
 state text NOT NULL CHECK (state IN ('assigned','returned')),
 revision integer NOT NULL DEFAULT 1,
 actor text NOT NULL,
 reason text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 host_name text NOT NULL,
 PRIMARY KEY (environment_id, id)
);
CREATE UNIQUE INDEX ON cmdb_host_usages (environment_id, host_id) WHERE state = 'assigned';
CREATE INDEX ON cmdb_host_usages (environment_id, host_id, updated_at DESC, id);
