package cmdb

// InventorySchema 对应建旧资产清单的迁移，已冻结。这些表后来删掉了，只留下使用登记和请求键两张。
const InventorySchema = `
CREATE TABLE IF NOT EXISTS inventory_groups(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,tree text NOT NULL CHECK(tree IN('business','resource')),
 parent_id text,name text NOT NULL,revision integer NOT NULL DEFAULT 1,PRIMARY KEY(project_id,id),
 UNIQUE(project_id,id,tree),FOREIGN KEY(project_id,parent_id,tree) REFERENCES inventory_groups(project_id,id,tree),
 CHECK(parent_id IS NULL OR parent_id<>id)
);
CREATE UNIQUE INDEX IF NOT EXISTS inventory_sibling_name ON inventory_groups(project_id,tree,COALESCE(parent_id,''),lower(name));
CREATE TABLE IF NOT EXISTS inventory_models(project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,name text NOT NULL,
 fields jsonb NOT NULL,PRIMARY KEY(project_id,id),UNIQUE(project_id,name));
CREATE TABLE IF NOT EXISTS inventory_assets(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,model_id text NOT NULL,name text NOT NULL,external_key text NOT NULL,
 environment text NOT NULL,business_group text NOT NULL,resource_group text NOT NULL,
 business_tree text GENERATED ALWAYS AS ('business'::text) STORED,resource_tree text GENERATED ALWAYS AS ('resource'::text) STORED,
 node_id text REFERENCES nodes(id),attrs jsonb NOT NULL,revision integer NOT NULL DEFAULT 1,retired_at timestamptz,
 PRIMARY KEY(project_id,id),UNIQUE(project_id,external_key),UNIQUE(project_id,node_id),
 FOREIGN KEY(project_id,model_id) REFERENCES inventory_models(project_id,id),
 FOREIGN KEY(project_id,business_group,business_tree) REFERENCES inventory_groups(project_id,id,tree),
 FOREIGN KEY(project_id,resource_group,resource_tree) REFERENCES inventory_groups(project_id,id,tree));
CREATE INDEX IF NOT EXISTS inventory_assets_project_model ON inventory_assets(project_id,model_id);
CREATE TABLE IF NOT EXISTS inventory_requests(
 project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,asset_id text NOT NULL,requester text NOT NULL REFERENCES users(id),
 purpose text NOT NULL,state text NOT NULL CHECK(state IN('requested','assigned','rejected','returned','withdrawn')),
 revision integer NOT NULL DEFAULT 1,actor text NOT NULL,reason text NOT NULL,created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,asset_id) REFERENCES inventory_assets(project_id,id));
CREATE UNIQUE INDEX IF NOT EXISTS inventory_exclusive_assignment ON inventory_requests(project_id,asset_id) WHERE state='assigned';
CREATE UNIQUE INDEX IF NOT EXISTS inventory_one_pending ON inventory_requests(project_id,asset_id,requester) WHERE state='requested';
CREATE TABLE IF NOT EXISTS inventory_commands(project_id text NOT NULL,actor text NOT NULL,intent_key text NOT NULL, fingerprint text NOT NULL,result text NOT NULL,
 PRIMARY KEY(project_id,actor,intent_key),FOREIGN KEY(project_id) REFERENCES projects(id));
CREATE TABLE IF NOT EXISTS inventory_history(seq bigserial PRIMARY KEY,project_id text NOT NULL REFERENCES projects(id), object_id text NOT NULL, actor text NOT NULL,action text NOT NULL,reason text NOT NULL,revision integer NOT NULL,at timestamptz NOT NULL DEFAULT now());
CREATE INDEX IF NOT EXISTS inventory_history_object ON inventory_history(project_id,object_id,seq);
`
