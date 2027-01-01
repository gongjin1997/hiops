package filestore

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

type ArtifactStorage struct {
	Revision int64  `json:"revision" required:"true"`
	StoreID  string `json:"storeId" required:"true"`
}

// ArtifactBucket resolves only a platform bucket. No environment credential
// can be used for an artifact, even if somebody supplies a collection store ID.
func ArtifactBucket(ctx context.Context, q store.Queryer, id, key string) (objectstore.Store, error) {
	rows, err := store.Rows(ctx, q, scan, selectEntry+" WHERE id=$1 AND for_artifacts", id)
	if err != nil {
		return objectstore.Store{}, err
	}
	if len(rows) != 1 {
		return objectstore.Store{}, errInvalid
	}
	return rows[0].remote(key)
}

func artifactStorage(ctx context.Context, tx *sql.Tx) (ArtifactStorage, error) {
	var out ArtifactStorage
	err := tx.QueryRowContext(ctx, `SELECT revision,coalesce(store_id,'') FROM artifact_storage WHERE singleton`).Scan(&out.Revision, &out.StoreID)
	return out, err
}

// Test the exact permissions used by transfers, including conditionally writing
// a content-addressed probe and reading its pinned version. No object is removed.
func checkBucket(ctx context.Context, client objectstore.Store) error {
	if err := client.RequireVersioning(ctx); err != nil {
		return err
	}
	probe := []byte("HiOps artifact storage probe\n")
	digest := store.SHA256Hex(probe)
	name := "hiops/artifacts/probe/" + digest
	v, err := client.PutBlock(ctx, name, probe)
	if err != nil {
		return err
	}
	_, err = client.ReadBlock(ctx, name, v, len(probe), digest)
	return err
}

func probeFailure(err error) (int, string) {
	if errors.Is(err, objectstore.ErrCapacity) {
		return http.StatusInsufficientStorage, objectstore.ErrCapacity.Error()
	}
	for _, problem := range []error{objectstore.ErrAccess, objectstore.ErrVersioning, objectstore.ErrConditionUnsupported, objectstore.ErrIntegrity} {
		if errors.Is(err, problem) {
			return http.StatusConflict, problem.Error()
		}
	}
	return http.StatusConflict, "对象存储测试失败，请核对端点、桶名和访问权限"
}

func (a API) selectArtifacts(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	var in CollectionBindingInput
	if !httpx.DecodeLimit(w, r, &in, 4096) {
		return nil, nil
	}
	if in.Revision == nil || *in.Revision <= 0 || in.StoreID == nil || in.StoreRevision == nil || (*in.StoreID == "" && *in.StoreRevision != 0) || (*in.StoreID != "" && *in.StoreRevision <= 0) {
		httpx.FailField(w, "storeId", "请选择平台制品桶或内置存储，并提供当前修订")
		return nil, nil
	}
	ctx := r.Context()
	id, rev := *in.StoreID, *in.StoreRevision
	if id != "" {
		s, err := load(ctx, tx, id, "FOR SHARE")
		if err != nil {
			return nil, err
		}
		if s.Env != "" || s.Revision != rev {
			return nil, errConflict
		}
		client, err := s.remote(a.Key)
		if err != nil {
			return nil, err
		}
		probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err = checkBucket(probeCtx, client); err != nil {
			return nil, httpx.Reject(probeFailure(err))
		}
	}
	out := ArtifactStorage{StoreID: id}
	err := tx.QueryRowContext(ctx, `UPDATE artifact_storage SET store_id=nullif($1,''),revision=revision+1
 WHERE singleton AND revision=$2 RETURNING revision`, id, *in.Revision).Scan(&out.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errConflict
	}
	if err != nil {
		return nil, err
	}
	err = audit.RecordPlatform(ctx, tx, audit.Event{ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actor.Username,
		Action: "system.integration.store.artifacts", ResourceType: "integration", ResourceID: "artifacts", Outcome: "success",
		Detail: map[string]any{"revision": out.Revision, "storeId": id, "storeRevision": rev}})
	return out, err
}

func checkChange(ctx context.Context, tx *sql.Tx, id string, next *FileStoreConfig, old FileStoreConfig) error {
	if next != nil && *next == old {
		return nil
	}
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_storage WHERE store_id=$1)
 OR EXISTS(SELECT 1 FROM artifact_files WHERE store_id=$1)`, id).Scan(&used); err != nil {
		return err
	}
	if used {
		return httpx.Reject(409, "此存储已选为制品桶或仍有文件引用，只能修改名称和凭据")
	}
	return nil
}
