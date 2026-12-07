CREATE TABLE liveops_basic_jobs (
 job text PRIMARY KEY REFERENCES ops_job_t(job_oid) ON DELETE CASCADE,
 kind text NOT NULL CHECK(kind IN ('sendfile','pushfile','runscript')),
 parameters jsonb NOT NULL,
 payload bytea,
 digest text,
 size_bytes bigint,
 requester text NOT NULL,
 request_key text,
 fingerprint text NOT NULL,
 deadline timestamptz NOT NULL,
 UNIQUE(requester,request_key)
);
CREATE TABLE liveops_basic_targets (
 id text PRIMARY KEY,
 job text NOT NULL REFERENCES liveops_basic_jobs(job) ON DELETE CASCADE,
 task text NOT NULL REFERENCES ops_task_t(id) ON DELETE CASCADE,
 node_id text NOT NULL,
 node_name text NOT NULL,
 address text NOT NULL,
 environment text NOT NULL,
 credential_hash text NOT NULL,
 ordinal integer NOT NULL,
 status text NOT NULL CHECK(status IN ('queued','running','success','fail','canceled')),
 lease_hash text,
 receipt jsonb,
 finished_at timestamptz,
 UNIQUE(job,node_id)
);
CREATE INDEX liveops_basic_targets_node ON liveops_basic_targets(node_id,status,ordinal);
CREATE INDEX liveops_basic_targets_job ON liveops_basic_targets(job,ordinal);
