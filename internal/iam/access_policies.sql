CREATE TABLE liveops_access_roles (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, env text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 code varchar(32) NOT NULL, name varchar(32) NOT NULL, description text NOT NULL DEFAULT '', enabled boolean NOT NULL DEFAULT true,
 creator text NOT NULL, updater text NOT NULL, created timestamptz NOT NULL DEFAULT now(), updated timestamptz NOT NULL DEFAULT now(),
 UNIQUE(env,id), UNIQUE(env,code), UNIQUE(env,name));
CREATE TABLE liveops_access_permissions (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, env text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 code varchar(32) NOT NULL, name varchar(32) NOT NULL, description text NOT NULL DEFAULT '', url text NOT NULL DEFAULT '', kind text NOT NULL DEFAULT '',
 controlled boolean NOT NULL DEFAULT true, creator text NOT NULL, updater text NOT NULL, created timestamptz NOT NULL DEFAULT now(), updated timestamptz NOT NULL DEFAULT now(),
 UNIQUE(env,id), UNIQUE(env,code), UNIQUE(env,name));
CREATE TABLE liveops_access_role_permissions (
 env text NOT NULL, role_id bigint NOT NULL, perm_id bigint NOT NULL, PRIMARY KEY(env,role_id,perm_id),
 FOREIGN KEY(env,role_id) REFERENCES liveops_access_roles(env,id) ON DELETE CASCADE,
 FOREIGN KEY(env,perm_id) REFERENCES liveops_access_permissions(env,id));
CREATE INDEX liveops_access_grants_by_perm ON liveops_access_role_permissions(env,perm_id,role_id);
CREATE TABLE liveops_access_members (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, env text NOT NULL, user_id text NOT NULL, role_id bigint NOT NULL,
 description text NOT NULL DEFAULT '', creator text NOT NULL, updater text NOT NULL,
 created timestamptz NOT NULL DEFAULT now(), updated timestamptz NOT NULL DEFAULT now(),
 UNIQUE(env,user_id,role_id), FOREIGN KEY(env,user_id) REFERENCES memberships(project_id,user_id) ON DELETE CASCADE,
 FOREIGN KEY(env,role_id) REFERENCES liveops_access_roles(env,id) ON DELETE CASCADE);
CREATE TABLE liveops_access_rules (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, env text NOT NULL, perm_id bigint NOT NULL, uri varchar(256) NOT NULL, method text NOT NULL,
 creator text NOT NULL, updater text NOT NULL, created timestamptz NOT NULL DEFAULT now(), updated timestamptz NOT NULL DEFAULT now(),
 UNIQUE(env,method,uri,perm_id), FOREIGN KEY(env,perm_id) REFERENCES liveops_access_permissions(env,id));
CREATE TABLE liveops_environment_bindings (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, env text NOT NULL REFERENCES projects(id) ON DELETE CASCADE, source varchar(64) NOT NULL,
 source_name varchar(64) NOT NULL, name varchar(64) NOT NULL, enabled boolean NOT NULL, creator text NOT NULL, updater text NOT NULL,
 created timestamptz NOT NULL DEFAULT now(), updated timestamptz NOT NULL DEFAULT now(), UNIQUE(env,source));
CREATE VIEW liveops_effective_permissions AS
 SELECT DISTINCT m.env,m.user_id,p.id AS perm_id,p.code
 FROM liveops_access_members m JOIN liveops_access_roles r ON (r.env,r.id)=(m.env,m.role_id)
 JOIN liveops_access_role_permissions g ON (g.env,g.role_id)=(r.env,r.id)
 JOIN liveops_access_permissions p ON (p.env,p.id)=(g.env,g.perm_id)
 WHERE r.enabled;
