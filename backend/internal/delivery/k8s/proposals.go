package k8s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/delivery/version"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// 人工编辑、采用和规划提议对同一服务使用同一把锁。统一按锁键排序，
// 等待结束后用下一条语句读出新的修订和人工决定。
func lockServices(ctx context.Context, tx *sql.Tx, env, product string, names []string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(k) FROM (
 SELECT DISTINCT hashtext('k8s_manifest:' || $1 || ':' || $3 || ':' || name) AS k
 FROM unnest($2::text[]) AS t(name) ORDER BY k) locks`, env, pq.Array(names), product)
	return err
}

// ProposeBaselinesTx 随当前环境的工程范围、现场规划或计划提交，不改变已采用的修订。
func ProposeBaselinesTx(ctx context.Context, tx *sql.Tx, versions *version.Service, env, product, versionID string, services []string, actor string) (map[string]int, error) {
	files, err := versions.SitePlanManifests(ctx, tx, product, versionID, services)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	return AddProposalsTx(ctx, tx, env, product, files, actor, versions.CredentialKey)
}

// AddProposalsTx 对已有相同内容和同版本已处理的提议幂等。只查修订号和摘要，
// 不读取现场清单正文。每批每个服务只能有一个目标版本。
func AddProposalsTx(ctx context.Context, tx *sql.Tx, env, product string, files []version.ManifestBaseline, actor, key string) (map[string]int, error) {
	if strings.TrimSpace(env) == "" || strings.TrimSpace(product) == "" {
		return nil, errors.New("生成容器清单提议需要指定环境和产品")
	}
	names, digests, versions := make([]string, len(files)), make([]string, len(files)), make([]string, len(files))
	byName := make(map[string]int, len(files))
	for i, file := range files {
		if _, ok := byName[file.ServiceName]; ok || file.ServiceName == "" || file.VersionID == "" || file.FileID == "" || file.SHA256 == "" {
			return nil, errors.New("容器清单提议需要唯一的服务和明确的版本")
		}
		byName[file.ServiceName] = i
		names[i], digests[i], versions[i] = file.ServiceName, file.SHA256, file.VersionID
	}
	if err := lockServices(ctx, tx, env, product, names); err != nil {
		return nil, err
	}
	type next struct {
		name     string
		revision int
	}
	// 同一次读取同时决定新提议和计划行上的待确认数量。
	pending := make(map[string]int, len(files))
	var add []next
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var it next
		var count int
		var exists bool
		if err := row.Scan(&it.name, &it.revision, &count, &exists); err != nil {
			return err
		}
		if !exists {
			add = append(add, it)
			count++
		}
		pending[it.name] = count
		return nil
	}, `SELECT f.name,coalesce(max(r.revision),0)+1,count(*) FILTER (WHERE r.status='pending'),
 count(*) FILTER (WHERE a.sha256=f.sha AND (r.status IN ('active','pending') OR r.source_version_id=f.version_id))>0
 FROM unnest($2::text[],$3::text[],$4::text[]) AS f(name,sha,version_id)
 LEFT JOIN delivery_k8s_manifest_revisions r ON r.environment_id=$1 AND r.product=$5 AND r.service_name=f.name
 LEFT JOIN artifact_files a ON a.id=r.file_id
 GROUP BY f.name ORDER BY f.name`, env, pq.Array(names), pq.Array(digests), pq.Array(versions), product)
	if err != nil {
		return nil, err
	}
	// Validate only new proposals. Read before starting COPY so this also
	// works with a single database connection and can roll back the batch.
	for _, it := range add {
		file := files[byName[it.name]]
		raw, err := version.ManifestText(ctx, tx, key, "", file.FileID, file.SHA256)
		if err != nil {
			return nil, fmt.Errorf("服务 %s 的产品清单校验失败: %w", it.name, err)
		}
		if _, err := version.ParseContainerManifest(raw); err != nil {
			return nil, fmt.Errorf("服务 %s 的容器清单无效: %w", it.name, err)
		}
	}
	err = store.CopyRows(ctx, tx, "delivery_k8s_manifest_revisions", []string{
		"id", "environment_id", "product", "service_name", "revision", "status", "file_id",
		"source_kind", "source_version_id", "summary", "created_by",
	}, add, func(_ int, it next) ([]any, error) {
		idx := byName[it.name]
		file := files[idx]
		return []any{store.UID(), env, product, it.name, it.revision, RevisionStatusPending, file.FileID,
			"version_baseline", file.VersionID, fmt.Sprintf("产品版本 %s 基线容器清单提议（待环境确认）", file.Version), actor}, nil
	})
	return pending, err
}
