package masterdata

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"

	"github.com/lib/pq"
)

// countReferences 只按节点编号统计，在一次查询中核对整棵树、当前应用的主机和当前环境的规则。
// 列表和删除都走这里，分页和搜索不会漏掉其他页里的引用。
func countReferences(ctx context.Context, tx *sql.Tx, env, app string, items []MasterDataItem) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, len(items))
	byID := make(map[string]*MasterDataItem, len(items))
	for i := range items {
		ids[i] = items[i].ID
		byID[ids[i]] = &items[i]
	}
	rows, err := tx.QueryContext(ctx, `WITH refs(id,kind) AS (
 SELECT parent_id,'child' FROM config_master_data
 WHERE app_id IN ($1,'cmdb_system') AND parent_id=ANY($3)
 UNION ALL
 SELECT dest.id,'host' FROM cmdb_instances h
 LEFT JOIN config_master_data region ON region.id=h.payload->>'region_id' AND region.app_id IN ($1,'cmdb_system')
 CROSS JOIN LATERAL (VALUES(region.parent_id),(h.payload->>'region_id'),(h.payload->>'security_zone_id')) dest(id)
 WHERE h.kind='cmdb_host_t' AND h.payload->>'appid'=$1 AND dest.id=ANY($3)
 UNION ALL
 SELECT dest.id,'rule' FROM cmdb_region_rules r
 CROSS JOIN LATERAL (VALUES(r.target_region),(r.target_security_zone)) dest(id)
 WHERE r.environment_id=$2 AND dest.id=ANY($3)
 )
 SELECT id,count(*) FILTER(WHERE kind='child'),count(*) FILTER(WHERE kind='host'),count(*) FILTER(WHERE kind='rule')
 FROM refs GROUP BY id`, app, env, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var children, hosts, rules int
		if err := rows.Scan(&id, &children, &hosts, &rules); err != nil {
			return err
		}
		n := byID[id]
		n.ChildCount, n.HostCount, n.RuleCount, n.ReferenceCount = children, hosts, rules, hosts+rules
	}
	return rows.Err()
}

func (n MasterDataItem) blocked() error {
	if n.ChildCount+n.ReferenceCount == 0 {
		return nil
	}
	parts := make([]string, 0, 3)
	if n.ChildCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 个子节点", n.ChildCount))
	}
	if n.HostCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 台主机", n.HostCount))
	}
	if n.RuleCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 条区域规则", n.RuleCount))
	}
	return &httpx.ReleaseError{Status: http.StatusConflict, Code: httpx.ErrCodeConflict,
		Message: "基础数据节点仍被引用（" + strings.Join(parts, "、") + "），无法删除",
		Details: map[string]any{"childCount": n.ChildCount, "hostCount": n.HostCount, "ruleCount": n.RuleCount, "referenceCount": n.ReferenceCount}}
}

// Change 与主机和区域规则共用目录锁。等锁之后再校验权限、上级和引用，审计和业务数据一起提交。
func Change(r *http.Request, tx *sql.Tx, scope catalog.Scope, n *MasterDataWriteResponse) error {
	ctx := r.Context()
	var err error
	if err := scope.LockCatalog(r, tx, perm.PermConfigMasterdataWrite); err != nil {
		return err
	}
	action := "config.master_data.save"
	if r.Method != http.MethodPost {
		var owner, level, name, parent string
		if err := tx.QueryRowContext(ctx, `SELECT app_id,source_type,source_name,COALESCE(parent_id,'') FROM config_master_data
 WHERE id=$1 AND app_id IN ($2,'cmdb_system') FOR UPDATE`, n.ID, scope.App).Scan(&owner, &level, &name, &parent); err != nil {
			return err
		}
		if owner == catalog.SystemApp {
			return &httpx.ReleaseError{Status: http.StatusConflict, Code: httpx.ErrCodeConflict, Message: "内置基础数据节点不可更改", Details: map[string]any{"reason": "builtin"}}
		}
		if r.Method == http.MethodDelete {
			n.SourceType, n.SourceName = level, name
			action = "config.master_data.delete"
		} else if level != n.SourceType {
			var fields httpx.FieldErrors
			fields.Add("sourceType", "节点类型不可更改")
			return &fields
		} else if level == catalog.LevelZone && parent != n.ParentID && n.ParentID != "" {
			var conflict bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$1 AND payload->>'security_zone_id'=$2 AND payload->>'region_id' IS DISTINCT FROM $3
 UNION ALL
 SELECT 1 FROM cmdb_region_rules WHERE environment_id=$4 AND target_security_zone=$2 AND target_region<>'' AND target_region<>$3
 )`, scope.App, n.ID, n.ParentID, scope.Env).Scan(&conflict); err != nil {
				return err
			}
			if conflict {
				return httpx.ReleaseConflict("安全域已被其他区域的主机或规则引用，请先调整归属")
			}
		}
	}
	if r.Method == http.MethodDelete {
		targets := []MasterDataItem{{MasterDataWriteResponse: *n}}
		if err := countReferences(ctx, tx, scope.Env, scope.App, targets); err != nil {
			return err
		}
		if err := targets[0].blocked(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM config_master_data WHERE id=$1 AND app_id=$2`, n.ID, scope.App)
	} else {
		err = n.save(ctx, tx, r.Method == http.MethodPost)
	}
	if err != nil {
		return err
	}
	event := scope.AuditEvent(action, n.ID, map[string]any{"sourceType": n.SourceType, "sourceName": n.SourceName})
	event.ResourceType = "config"
	return audit.RecordEnv(ctx, tx, event)
}

func (n *MasterDataWriteResponse) save(ctx context.Context, tx *sql.Tx, create bool) error {
	if n.ParentID != "" {
		parentType := map[string]string{catalog.LevelRegion: catalog.LevelEnterprise, catalog.LevelZone: catalog.LevelRegion}[n.SourceType]
		var found bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM config_master_data WHERE id=$1 AND app_id IN ($2,'cmdb_system') AND source_type=$3)`, n.ParentID, n.AppID, parentType).Scan(&found); err != nil {
			return err
		}
		if !found {
			var fields httpx.FieldErrors
			fields.Add("parentId", "上级节点不存在或层级不匹配")
			return &fields
		}
	}
	query := `UPDATE config_master_data SET source_name=$3,parent_id=NULLIF($4,''),code=$5,description=$6,updated_by=$7
 WHERE id=$1 AND app_id=$2 AND source_type=$8 RETURNING created_at`
	if create {
		query = `INSERT INTO config_master_data(id,app_id,source_name,parent_id,code,description,updated_by,source_type)
 VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8) RETURNING created_at`
	}
	return tx.QueryRowContext(ctx, query, n.ID, n.AppID, n.SourceName, n.ParentID, n.Code, n.Description, n.UpdatedBy, n.SourceType).Scan(&n.CreateDate)
}
