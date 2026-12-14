// Package filestore manages named, environment-bound S3 integrations.
// Neither agent requests nor collection callers choose the physical store.
package filestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

const (
	Kind     = "named_object_store"
	Function = "file_collect"
)

// Keep credentials in env_integrations for existing rotation and verification.
// The new kind is deliberately absent from the singleton CRUD API. Bindings
// and retained objects reference exact revisions. Unbinding retains the counter.
const Schema = `
ALTER TABLE env_integrations DROP CONSTRAINT IF EXISTS env_integrations_kind_check;
ALTER TABLE env_integrations ADD CONSTRAINT env_integrations_kind_check
 CHECK (kind IN ('object_store','software_object_store','oci_registry','delivery_storage','upstream_defaults','k8s_cluster','named_object_store'));

CREATE TABLE IF NOT EXISTS env_file_stores (
 id text PRIMARY KEY,
 env_id text NOT NULL REFERENCES env_environments(id),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128 AND name=btrim(name)),
 revision bigint NOT NULL CHECK (revision>0),
 scope text UNIQUE NOT NULL,
 kind text NOT NULL DEFAULT 'named_object_store' CHECK (kind='named_object_store'),
 FOREIGN KEY (scope,kind) REFERENCES env_integrations(scope,kind),
 UNIQUE(env_id,id,revision)
);
CREATE UNIQUE INDEX IF NOT EXISTS env_file_stores_name_idx ON env_file_stores(env_id,lower(name));

CREATE TABLE IF NOT EXISTS env_storage_bindings (
 env_id text NOT NULL REFERENCES env_environments(id) ON DELETE CASCADE,
 function text NOT NULL CHECK (function='file_collect'),
 revision bigint NOT NULL CHECK (revision>0),
 store_id text,
 store_revision bigint,
 PRIMARY KEY (env_id,function),
 CHECK ((store_id IS NULL)=(store_revision IS NULL)),
 FOREIGN KEY (env_id,store_id,store_revision) REFERENCES env_file_stores(env_id,id,revision)
);

CREATE TABLE IF NOT EXISTS ops_collection_objects (
 env_id text NOT NULL,
 job text NOT NULL,
 target_id text NOT NULL,
 store_id text NOT NULL,
 store_revision bigint NOT NULL,
 object_key text NOT NULL UNIQUE CHECK (object_key ~ '^collect/[0-9a-f]{32}$'),
 archive_pin text NOT NULL CHECK (archive_pin ~ '^[0-9a-f]{64}$'),
 expires_at timestamptz NOT NULL,
 last_failure_at timestamptz,
 PRIMARY KEY (env_id,job),
 UNIQUE (env_id,target_id),
 FOREIGN KEY (env_id,store_id,store_revision) REFERENCES env_file_stores(env_id,id,revision)
);
CREATE INDEX IF NOT EXISTS ops_collection_objects_expiry_idx ON ops_collection_objects(expires_at,env_id,job);
CREATE INDEX IF NOT EXISTS ops_collection_objects_usage_idx ON ops_collection_objects(env_id,store_id,store_revision);
`

type FileStoreConfig struct {
	Endpoint         string `json:"endpoint" label:"对象存储端点地址" required:"true"`
	Bucket           string `json:"bucket" label:"存储桶名称" required:"true"`
	Region           string `json:"region,omitempty" label:"存储区域"`
	SignatureVersion string `json:"signatureVersion" label:"签名版本" enum:"v4"`
}

type FileStoreCredentials struct {
	AccessKey string `json:"accessKey" label:"访问密钥标识" writeOnly:"true" required:"true"`
	SecretKey string `json:"secretKey" label:"访问密钥值" writeOnly:"true" required:"true"`
}

type FileStoreSummary struct {
	ID       string `json:"id" required:"true"`
	Name     string `json:"name" required:"true"`
	Revision int64  `json:"revision" required:"true"`
}

type FileStoreEntry struct {
	FileStoreSummary
	Env            string          `json:"envId" required:"true"`
	Config         FileStoreConfig `json:"config" required:"true"`
	HasCredentials bool            `json:"hasCredentials" required:"true"`
}

type row struct {
	FileStoreEntry
	scope  string
	sealed []byte
}

var errInvalid = errors.New("对象存储配置或凭据不可用")
var errConflict = errors.New("对象存储已变更或正在使用")

// Bind the immutable coordinates to the credential owner, including the
// environment and revision. Never sign a request after an in-place edit.
func (s FileStoreEntry) ownerScope() string {
	data, _ := json.Marshal([]any{s.Env, s.Revision, s.Config})
	return "store/" + s.ID + "/" + store.TokenDigest(string(data))
}

func (s row) credentials(key string) (FileStoreCredentials, error) {
	if s.scope != s.ownerScope() || s.Config.SignatureVersion != objectstore.SignatureV4 {
		return FileStoreCredentials{}, errInvalid
	}
	plain, err := keyring.OpenCredential(key, "integration/"+s.scope+"/"+Kind, s.sealed)
	var c FileStoreCredentials
	if err != nil || json.Unmarshal([]byte(plain), &c) != nil || c.AccessKey == "" || c.SecretKey == "" {
		return FileStoreCredentials{}, errInvalid
	}
	return c, nil
}

func (s row) remote(key string) (objectstore.ObjectStore, error) {
	creds, err := s.credentials(key)
	if err != nil {
		return objectstore.ObjectStore{}, err
	}
	cfg := s.Config
	client := objectstore.ObjectStore{Endpoint: cfg.Endpoint, DefaultBucket: cfg.Bucket, Region: cfg.Region, SignatureVersion: cfg.SignatureVersion, AccessKey: creds.AccessKey, SecretKey: creds.SecretKey}
	if !client.Configured() || client.ValidateOptional("文件收集") != nil {
		return objectstore.ObjectStore{}, errInvalid
	}
	return client, nil
}

const selectEntry = `SELECT s.id,s.env_id,s.name,s.revision,s.scope,i.config,i.secret_enc
 FROM env_file_stores s JOIN env_integrations i USING(scope,kind)
 WHERE i.enabled AND i.kind='named_object_store'`

func scan(r interface{ Scan(...any) error }) (row, error) {
	var s row
	var raw []byte
	err := r.Scan(&s.ID, &s.Env, &s.Name, &s.Revision, &s.scope, &raw, &s.sealed)
	if err != nil {
		return row{}, err
	}
	if json.Unmarshal(raw, &s.Config) != nil || s.scope != s.ownerScope() {
		return row{}, errInvalid
	}
	s.HasCredentials = len(s.sealed) > 0
	return s, nil
}

func load(ctx context.Context, tx *sql.Tx, id string, write bool) (row, error) {
	query := selectEntry + " AND s.id=$1"
	if write {
		query += " FOR UPDATE OF s,i"
	} else {
		query += " FOR SHARE OF s,i"
	}
	return scan(tx.QueryRowContext(ctx, query, id))
}

type Ref struct {
	ID       string
	Revision int64
}

func (ref Ref) Resolve(ctx context.Context, tx *sql.Tx, env, key string) (objectstore.ObjectStore, error) {
	s, err := load(ctx, tx, ref.ID, false)
	if err != nil {
		return objectstore.ObjectStore{}, err
	}
	if s.Env != env || s.Revision != ref.Revision {
		return objectstore.ObjectStore{}, errConflict
	}
	return s.remote(key)
}

// A shared lock is held through admission of every target. A cleared binding
// explicitly stops new admissions and is distinct from a pre-upgrade site.
func Selection(ctx context.Context, tx *sql.Tx, env, key string) (Ref, error) {
	var ref Ref
	err := tx.QueryRowContext(ctx, `SELECT coalesce(store_id,''),coalesce(store_revision,0) FROM env_storage_bindings
 WHERE env_id=$1 AND function=$2 FOR SHARE`, env, Function).Scan(&ref.ID, &ref.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Ref{}, errInvalid
	}
	if err != nil {
		return Ref{}, err
	}
	if ref.ID == "" {
		return Ref{}, errInvalid
	}
	_, err = ref.Resolve(ctx, tx, env, key)
	return ref, err
}
