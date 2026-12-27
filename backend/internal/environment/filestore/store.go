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

// SecretOwner binds the secret of an integration to its scope and kind.
func SecretOwner(scope, kind string) string { return "integration/" + scope + "/" + kind }

func (s row) credentials(key string) (FileStoreCredentials, error) {
	if s.scope != s.ownerScope() || s.Config.SignatureVersion != objectstore.SignatureV4 {
		return FileStoreCredentials{}, errInvalid
	}
	plain, err := keyring.OpenCredential(key, SecretOwner(s.scope, Kind), s.sealed)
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

const selectEntry = `SELECT s.id,s.environment_id,s.name,s.revision,s.scope,i.config,i.secret_enc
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
 WHERE environment_id=$1 AND function=$2 FOR SHARE`, env, Function).Scan(&ref.ID, &ref.Revision)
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
