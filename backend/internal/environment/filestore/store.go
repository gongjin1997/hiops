// Package filestore manages named S3 stores for artifacts and file collection. Neither agent
// requests nor collection callers choose the physical store.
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

const Function = "file_collect"

type FileStoreConfig struct {
	Endpoint string `json:"endpoint" label:"对象存储端点地址" required:"true"`
	Bucket   string `json:"bucket" label:"存储桶名称" required:"true"`
	Region   string `json:"region" label:"存储区域" required:"true"`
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
	Env    string          `json:"envId" required:"true"`
	Config FileStoreConfig `json:"config" required:"true"`
}

type row struct {
	FileStoreEntry
	sealed []byte
}

var errInvalid = errors.New("对象存储配置或凭据不可用")
var errConflict = errors.New("对象存储已变更或正在使用")

// SecretOwner binds the account to the store, its environment and its address:
// the account is never sent to an address that was edited in the table.
func SecretOwner(id, env, endpoint, bucket, region string) string {
	data, _ := json.Marshal([]string{id, env, endpoint, bucket, region})
	return "file-store/" + store.TokenDigest(string(data))
}

func (s FileStoreEntry) owner() string {
	return SecretOwner(s.ID, s.Env, s.Config.Endpoint, s.Config.Bucket, s.Config.Region)
}

func (s row) credentials(key string) (FileStoreCredentials, error) {
	var c FileStoreCredentials
	plain, err := keyring.OpenCredential(key, s.owner(), s.sealed)
	if err != nil || json.Unmarshal([]byte(plain), &c) != nil {
		return FileStoreCredentials{}, errInvalid
	}
	return c, nil
}

func (s row) remote(key string) (objectstore.Store, error) {
	c, err := s.credentials(key)
	if err != nil {
		return objectstore.Store{}, err
	}
	return s.Config.store(c), nil
}

func (c FileStoreConfig) store(account FileStoreCredentials) objectstore.Store {
	return objectstore.Store{Endpoint: c.Endpoint, Bucket: c.Bucket, Region: c.Region, AccessKey: account.AccessKey, SecretKey: account.SecretKey}
}

const selectEntry = `SELECT id,coalesce(environment_id,''),name,revision,endpoint,bucket,region,sealed FROM env_file_stores`

func scan(r *sql.Rows, s *row) error {
	return r.Scan(&s.ID, &s.Env, &s.Name, &s.Revision, &s.Config.Endpoint, &s.Config.Bucket, &s.Config.Region, &s.sealed)
}

// load reads one store with a row lock: "FOR SHARE" to use it, "FOR UPDATE" to
// change it.
func load(ctx context.Context, tx *sql.Tx, id, lock string) (row, error) {
	found, err := store.Rows(ctx, tx, scan, selectEntry+" WHERE id=$1 "+lock, id)
	if err != nil {
		return row{}, err
	}
	if len(found) == 0 {
		return row{}, sql.ErrNoRows
	}
	return found[0], nil
}

type Ref struct {
	ID       string
	Revision int64
}

func (ref Ref) Resolve(ctx context.Context, tx *sql.Tx, env, key string) (objectstore.Store, error) {
	s, err := load(ctx, tx, ref.ID, "FOR SHARE")
	if err != nil {
		return objectstore.Store{}, err
	}
	if s.Env != env || s.Revision != ref.Revision {
		return objectstore.Store{}, errConflict
	}
	return s.remote(key)
}

// Selection returns the store that new collections of env use. A shared lock
// is held through admission of every target.
func Selection(ctx context.Context, tx *sql.Tx, env, key string) (Ref, error) {
	var ref Ref
	err := tx.QueryRowContext(ctx, `SELECT store_id,store_revision FROM env_storage_bindings
 WHERE environment_id=$1 AND function=$2 AND store_id IS NOT NULL FOR SHARE`, env, Function).Scan(&ref.ID, &ref.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Ref{}, errInvalid
	}
	if err != nil {
		return Ref{}, err
	}
	_, err = ref.Resolve(ctx, tx, env, key)
	return ref, err
}
