-- 资产：业务拓扑、区域规则、主机、使用登记、进程和动态分组。
-- 主机引用的区域、安全域和业务节点删掉时，只有已删除的主机会被置空：在用的会先挡住删除。

-- 业务拓扑：业务、集群、模块组成的树，主机挂在上面。
CREATE TABLE cmdb_topology_nodes (
 id text PRIMARY KEY,
 parent_id text REFERENCES cmdb_topology_nodes ON DELETE RESTRICT,
 level text NOT NULL CHECK (level IN ('business','cluster','module')),
 name text NOT NULL,
 description text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 CONSTRAINT cmdb_topology_nodes_name UNIQUE NULLS NOT DISTINCT (parent_id, name)
);

-- 按网段、主机名或标签把主机归到区域、安全域和业务节点。
CREATE TABLE cmdb_region_rules (
 id text PRIMARY KEY,
 name text NOT NULL,
 priority integer NOT NULL CHECK (priority BETWEEN 1 AND 100000),
 enabled boolean NOT NULL,
 cidrs text[] NOT NULL DEFAULT '{}',
 hostname_patterns text[] NOT NULL DEFAULT '{}',
 labels jsonb NOT NULL DEFAULT '{}',
 region_id text REFERENCES config_master_data ON DELETE RESTRICT,
 zone_id text,
 topology_node_id text REFERENCES cmdb_topology_nodes ON DELETE RESTRICT,
 description text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 CHECK (region_id IS NOT NULL OR topology_node_id IS NOT NULL),
 CHECK (zone_id IS NULL OR region_id IS NOT NULL),
 FOREIGN KEY (zone_id, region_id) REFERENCES config_master_data (id, parent_id) ON DELETE RESTRICT
);

-- 主机。归属有没有人工定过各记一个开关，人工定过的规则不再改。
-- 接没接入 hiops-agent 看 node_agents.host_asset_id，采集到的内容在 node_reports。
CREATE TABLE cmdb_hosts (
 id text PRIMARY KEY,
 name text NOT NULL,
 address text NOT NULL,
 lifecycle text NOT NULL CHECK (lifecycle IN ('planned','active','maintenance','retired')),
 retired_at timestamptz,
 retire_reason text NOT NULL DEFAULT '',
 deleted_at timestamptz,
 region_id text REFERENCES config_master_data ON DELETE SET NULL,
 zone_id text,
 location_manual boolean NOT NULL DEFAULT false,
 topology_node_id text REFERENCES cmdb_topology_nodes ON DELETE SET NULL,
 topology_manual boolean NOT NULL DEFAULT false,
 rule_id text REFERENCES cmdb_region_rules ON DELETE SET NULL,
 description text NOT NULL DEFAULT '',
 labels jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(labels) = 'object'),
 revision integer NOT NULL DEFAULT 1,
 updated_at timestamptz NOT NULL DEFAULT now(),
 CHECK ((lifecycle = 'retired') = (retired_at IS NOT NULL)),
 CHECK (zone_id IS NULL OR region_id IS NOT NULL),
 FOREIGN KEY (zone_id, region_id) REFERENCES config_master_data (id, parent_id) ON DELETE SET NULL (zone_id)
);
-- 退役或删除以后，名称和地址可以给新机器用。
CREATE UNIQUE INDEX ON cmdb_hosts (name) WHERE lifecycle <> 'retired' AND deleted_at IS NULL;
CREATE UNIQUE INDEX ON cmdb_hosts (address) WHERE lifecycle <> 'retired' AND deleted_at IS NULL;

-- 主机的使用登记。一台主机同时只有一条没归还的。
CREATE TABLE cmdb_host_uses (
 id text PRIMARY KEY,
 host_id text NOT NULL REFERENCES cmdb_hosts,
 user_id text NOT NULL,
 purpose text NOT NULL,
 started_at timestamptz NOT NULL DEFAULT now(),
 returned_at timestamptz,
 return_note text NOT NULL DEFAULT ''
);
CREATE INDEX ON cmdb_host_uses (host_id, started_at DESC);
CREATE UNIQUE INDEX ON cmdb_host_uses (host_id) WHERE returned_at IS NULL;

-- 登记的进程，和它应该跑在哪些主机上。
CREATE TABLE cmdb_processes (
 id text PRIMARY KEY,
 name text NOT NULL,
 process_name text NOT NULL DEFAULT '',
 port integer NOT NULL DEFAULT 0 CHECK (port BETWEEN 0 AND 65535),
 work_dir text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON cmdb_processes (name,id);
CREATE TABLE cmdb_process_hosts (
 process_id text REFERENCES cmdb_processes ON DELETE CASCADE,
 host_id text REFERENCES cmdb_hosts,
 PRIMARY KEY (process_id, host_id)
);
CREATE INDEX ON cmdb_process_hosts (host_id);

-- 动态分组。只存条件，成员每次现算。
CREATE TABLE cmdb_dynamic_groups (
 id text PRIMARY KEY,
 name text NOT NULL,
 conditions jsonb NOT NULL CHECK (jsonb_typeof(conditions) = 'array'),
 description text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
