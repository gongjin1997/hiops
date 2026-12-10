package kitting

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"strings"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

type sameStoreCopy struct {
	Binding string          `json:"binding"`
	Files   []sameStoreFile `json:"files"`
}

type sameStoreFile struct {
	Key        string               `json:"key"`
	Target     string               `json:"target"`
	SourceETag string               `json:"sourceETag,omitempty"`
	Digest     string               `json:"sha256,omitempty"`
	Size       int64                `json:"size,omitempty"`
	Prior      *middleTargetVersion `json:"prior,omitempty"`
	Done       bool                 `json:"done,omitempty"`
}

func sameStoreReceiptField(j packageJob) string {
	if j.kind != "copy" {
		return ""
	}
	return sameStoreWorkField(j.field)
}

func sameStoreWorkField(field string) string {
	if field == "ismidpackexist" {
		return httpx.LegacySameStoreMiddleField
	}
	return httpx.LegacySameStoreCurrentField
}

func queueSameStoreCopy(ctx context.Context, tx *sql.Tx, item, field, source, target, binding string) (bool, error) {
	prefix := strings.HasSuffix(source, "/")
	if !wire.ValidTemplatePath(strings.TrimSuffix(source, "/")) || !wire.ValidTemplatePath(strings.TrimSuffix(target, "/")) || prefix != strings.HasSuffix(target, "/") {
		return false, wire.RuleArgumentError("同仓库搬运路径无效")
	}
	res, err := tx.ExecContext(ctx, `WITH queued AS (
INSERT INTO `+store.LegacyTablePrefix+`package_work(item,field,kind,source_path,target_path)
VALUES($1,$2,'copy',$3,$4) ON CONFLICT(item,field) DO NOTHING RETURNING item)
UPDATE `+store.LegacyTablePrefix+`package_items i SET metadata=metadata||jsonb_build_object($2::text,'3',$5::text,$6::jsonb)
FROM queued WHERE i.id=queued.item`, item, field, source, target, sameStoreWorkField(field), wire.Document(sameStoreCopy{Binding: binding}))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func loadSameStoreCopy(ctx context.Context, tx *sql.Tx, j packageJob) (*sameStoreCopy, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT metadata->$2 FROM "+store.LegacyTablePrefix+"package_items WHERE id=$1", j.item, sameStoreWorkField(j.field)).Scan(&raw); err != nil || raw == nil {
		return nil, err
	}
	var work sameStoreCopy
	if json.Unmarshal(raw, &work) != nil || work.Binding == "" || work.Binding != j.stores.binding ||
		!j.stores.source.SameRemoteRepository(j.stores.target) || j.sourceDir != "" || j.stores.targetDir != "" {
		return &work, errors.New("已登记同仓库的搬运来源或目标发生变化")
	}
	return &work, nil
}

func (j packageJob) saveSameStoreWork(ctx context.Context, db *sql.DB) error {
	result, err := db.ExecContext(ctx, `WITH leased AS (
SELECT item FROM `+store.LegacyTablePrefix+`package_work WHERE item=$1 AND field=$2 AND claim=$3 AND expires>clock_timestamp() FOR UPDATE)
UPDATE `+store.LegacyTablePrefix+`package_items i SET metadata=jsonb_set(i.metadata,ARRAY[$4::text],$5::jsonb)
FROM leased WHERE i.id=leased.item AND i.metadata->$4->>'binding'=$6`,
		j.item, j.field, j.token, sameStoreWorkField(j.field), wire.Document(j.sameStore), j.sameStore.Binding)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("同仓库搬运租约已失效")
	}
	return nil
}

func (j packageJob) executeSameStoreCopy(ctx context.Context, db *sql.DB) error {
	if j.sameStore.Files == nil {
		keys := []string{j.src}
		if strings.HasSuffix(j.src, "/") {
			if j.stores.from == j.stores.to && (strings.HasPrefix(j.dst, j.src) || strings.HasPrefix(j.src, j.dst)) && j.src != j.dst {
				return errors.New("同桶目录的源与目标发生重叠")
			}
			var err error
			keys, err = j.stores.source.ListCopyPrefix(ctx, j.stores.from, j.src)
			if err != nil {
				return errors.New("源仓库目录未完成枚举")
			}
		}
		// An empty slice records that the entire prefix was enumerated.
		j.sameStore.Files = make([]sameStoreFile, 0, len(keys))
		for _, key := range keys {
			target := j.dst
			if strings.HasSuffix(j.src, "/") {
				target += strings.TrimPrefix(key, j.src)
			}
			if !wire.ValidTemplatePath(key) || !wire.ValidTemplatePath(target) {
				return errors.New("同仓库目录内的制品路径无效")
			}
			j.sameStore.Files = append(j.sameStore.Files, sameStoreFile{Key: key, Target: target})
		}
		if err := j.saveSameStoreWork(ctx, db); err != nil {
			return err
		}
	}
	for i := range j.sameStore.Files {
		file := &j.sameStore.Files[i]
		if file.Done {
			continue
		}
		if err := j.copySameStoreFile(ctx, db, file); err != nil {
			return err
		}
		file.Done = true
		if err := j.saveSameStoreWork(ctx, db); err != nil {
			return errArtifactReceiptUnconfirmed
		}
	}
	return nil
}

func (j packageJob) copySameStoreFile(ctx context.Context, db *sql.DB, file *sameStoreFile) error {
	lock := fnv.New32a()
	_, _ = io.WriteString(lock, j.stores.targetDir+"\x00"+j.stores.target.Endpoint+"\x00"+j.stores.to+"\x00"+file.Target)
	mutex := artifactPublicationLocks[lock.Sum32()%uint32(len(artifactPublicationLocks))]
	select {
	case mutex <- struct{}{}:
		defer func() {
			if mutex != nil {
				<-mutex
			}
		}()
	case <-ctx.Done():
		return ctx.Err()
	}
	target, err := j.readArtifactTarget(ctx, file.Target)
	if err != nil {
		return errArtifactReceiptUnconfirmed
	}
	if file.Digest != "" {
		if target.Exists && target.size == file.Size && hex.EncodeToString(target.SHA256[:]) == file.Digest {
			return nil
		}
		if file.Prior == nil || *file.Prior != middleTargetSnapshot(target) {
			return errors.New("目标制品已变化")
		}
	}
	body, size, etag, err := j.stores.source.OpenObjectWithETag(ctx, j.stores.from, file.Key)
	if err != nil {
		if j.sourcePresence != nil && errors.Is(err, objectstore.ErrObjectNotFound) {
			*j.sourcePresence = "0"
		}
		return errors.New("同仓库源制品读取失败")
	}
	defer body.Close()
	if j.sourcePresence != nil {
		*j.sourcePresence = "1"
	}
	digest, err := artifactHash(ctx, body, size)
	if err != nil {
		return err
	}
	encoded := hex.EncodeToString(digest[:])
	if file.Digest != "" {
		if file.Size != size || file.Digest != encoded || file.SourceETag != etag {
			return errors.New("源制品已变化")
		}
	} else {
		prior := middleTargetSnapshot(target)
		file.Digest, file.Size, file.SourceETag, file.Prior = encoded, size, etag, &prior
	}
	if target.matches(size, digest) {
		return nil
	}
	if err = j.saveSameStoreWork(ctx, db); err != nil {
		return err
	}
	upload, cancel := context.WithTimeout(ctx, 150*time.Second)
	err = j.stores.target.CopyObjectAtVersion(upload, j.stores.from, file.Key, j.stores.to, file.Target, etag, target.ObjectVersion)
	cancel()
	if errors.Is(err, objectstore.ErrObjectConditionUnsupported) {
		// Reuse normal verified byte publication, but only from the saved
		// source snapshot and only if the observed destination still matches.
		<-mutex
		mutex = nil
		part := j
		part.src, part.dst = file.Key, file.Target
		err = part.copyVerifiedArtifact(ctx, func(n int64, sum [sha256.Size]byte, prior artifactTargetVersion) error {
			if n != size || sum != digest || !prior.sameVersion(target) {
				return errors.New("回退搬运的源或目标已变化")
			}
			return nil
		})
		return err
	}
	if errors.Is(err, objectstore.ErrObjectCopyRejected) {
		return errors.New("目标仓库拒绝同仓库搬运")
	}
	actual, readErr := j.readArtifactTarget(ctx, file.Target)
	if readErr != nil {
		return errArtifactReceiptUnconfirmed
	}
	if actual.matches(size, digest) {
		return nil
	}
	if errors.Is(err, objectstore.ErrObjectVersionChanged) || !actual.sameVersion(target) {
		return errors.New("同仓库搬运条件冲突，源或目标已变化")
	}
	if errors.Is(err, objectstore.ErrObjectCopyUnconfirmed) {
		return errArtifactReceiptUnconfirmed
	}
	return errors.New("同仓库搬运未找到匹配的目标字节")
}
