package delivery

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/store"
	"strings"
)

type middleImageCopy struct {
	Binding string               `json:"binding"`
	Digest  string               `json:"sha256,omitempty"`
	Size    int64                `json:"size,omitempty"`
	Prior   *middleTargetVersion `json:"prior,omitempty"`
}

type middleTargetVersion struct {
	Exists bool   `json:"exists"`
	ETag   string `json:"etag,omitempty"`
	Digest string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

func middleTargetSnapshot(v artifactTargetVersion) middleTargetVersion {
	return middleTargetVersion{Exists: v.Exists, ETag: v.ETag, Digest: hex.EncodeToString(v.SHA256[:]), Size: v.size}
}

func isFullFoundationImage(version, item object) bool {
	kind := str(version["kittingKind"])
	return str(version["projectcode"]) != "" && (kind == "" || kind == "classic") &&
		str(version["operateType"]) != "revert" && str(item["requiresRestore"]) != "1" &&
		str(item["type"]) == "docker-image" && str(item["heam"]) != "1"
}

func middleStorageBinding(sourceID, targetID string, stores packageStores) string {
	identity := strings.Join([]string{sourceID, stores.source.Endpoint, stores.from, targetID, stores.target.Endpoint, stores.to}, "\x00")
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:])
}

func queueMiddleImageCopy(ctx context.Context, tx *sql.Tx, item, source, target, binding string) (bool, error) {
	if !validTemplatePath(source) || !validTemplatePath(target) {
		return false, ruleArgumentError("镜像中间制品的源或目标路径无效")
	}
	res, err := tx.ExecContext(ctx, `WITH queued AS (
 INSERT INTO `+store.LegacyTablePrefix+`package_work(item,field,kind,source_path,target_path)
 SELECT $1,'ismidpackexist','copy',$2,$3
 WHERE NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`package_work WHERE item=$1 AND field='ismidpackexist')
 ON CONFLICT(item,field) DO NOTHING RETURNING item)
 UPDATE `+store.LegacyTablePrefix+`package_items i SET metadata=metadata||jsonb_build_object('ismidpackexist','3','_middleImageCopy',$4::jsonb)
 FROM queued WHERE i.id=queued.item`, item, source, target, document(middleImageCopy{Binding: binding}))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func loadMiddleImageCopy(ctx context.Context, tx *sql.Tx, job packageJob) (*middleImageCopy, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT metadata->'_middleImageCopy' FROM "+store.LegacyTablePrefix+"package_items WHERE id=$1", job.item).Scan(&raw)
	if err != nil || raw == nil {
		return nil, err
	}
	var work middleImageCopy
	if err := json.Unmarshal(raw, &work); err != nil || job.stores.binding == "" || work.Binding != job.stores.binding {
		return &work, errors.New("已排队的镜像中间制品存储绑定已变更")
	}
	return &work, nil
}

func (j packageJob) executeMiddleImageCopy(ctx context.Context, db *sql.DB) error {
	if !validTemplatePath(j.src) || !validTemplatePath(j.dst) {
		return errors.New("镜像中间制品的源或目标路径无效")
	}
	expected := *j.middle
	if expected.Digest != "" {
		var digest [sha256.Size]byte
		if n, err := hex.Decode(digest[:], []byte(expected.Digest)); err != nil || n != len(digest) ||
			expected.Size < 0 || expected.Size > maxVerifiedArtifactBytes {
			return errors.New("镜像中间制品历史校验数据无效")
		}
		actual, err := j.readArtifactTarget(ctx, j.dst)
		if err != nil {
			return errArtifactReceiptUnconfirmed
		}
		if actual.matches(expected.Size, digest) {
			return nil
		}
		if expected.Prior == nil || *expected.Prior != middleTargetSnapshot(actual) {
			return errors.New("镜像中间制品目标已变更，请重新发起搬运")
		}
	}
	return j.copyVerifiedArtifact(ctx, func(size int64, digest [sha256.Size]byte, prior artifactTargetVersion) error {
		snapshot := hex.EncodeToString(digest[:])
		target := middleTargetSnapshot(prior)
		if expected.Digest != "" {
			if expected.Size != size || expected.Digest != snapshot {
				return errors.New("镜像中间制品源已变更，请重新发起搬运")
			}
			if *expected.Prior != target && !prior.matches(size, digest) {
				return errors.New("镜像中间制品目标已变更，请重新发起搬运")
			}
		} else {
			expected.Digest, expected.Size, expected.Prior = snapshot, size, &target
		}
		result, err := db.ExecContext(ctx, `WITH leased AS (
  SELECT item FROM `+store.LegacyTablePrefix+`package_work WHERE item=$1 AND field=$2
  AND claim=$3 AND expires>clock_timestamp() FOR UPDATE)
 UPDATE `+store.LegacyTablePrefix+`package_items i SET metadata=jsonb_set(i.metadata,'{_middleImageCopy}',$4::jsonb)
 FROM leased WHERE i.id=leased.item AND i.metadata->'_middleImageCopy'->>'binding'=$5`,
			j.item, j.field, j.token, document(expected), expected.Binding)
		if err != nil {
			return errors.New("镜像中间制品校验数据未能保存")
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errors.New("镜像中间制品搬运租约已失效")
		}
		return nil
	})
}
