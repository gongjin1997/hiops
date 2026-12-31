package site

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// OutdatedService 是现网还在用旧参数的服务：最近一次部署定下参数以后，参数或规格又改过。
type OutdatedService struct {
	Service string `json:"service" label:"服务名称"`
	// 几个实例的版本不一样时为空
	VersionID string   `json:"versionId,omitempty" label:"现网版本编号"`
	Changed   []string `json:"changed" label:"改过的参数" required:"true"`
}

// 参数摘要可能被没有部署过的批次复用。由现网实例追溯执行和计划项，
// 用该项实际冻结的时间逐批比较，再按服务汇总。查询不读取快照密文。
func outdatedServicesTx(ctx context.Context, tx *sql.Tx, view *SitePlanView) ([]OutdatedService, error) {
	var names, kinds pq.StringArray
	for _, s := range view.Services {
		names = append(names, s.Name)
		kinds = append(kinds, s.TargetKind)
	}
	return store.Rows(ctx, tx, func(rows *sql.Rows, s *OutdatedService) error {
		return rows.Scan(&s.Service, &s.VersionID, (*pq.StringArray)(&s.Changed))
	}, `WITH live AS (
 SELECT l.*, CASE WHEN min(version_id) OVER w=max(version_id) OVER w THEN version_id ELSE '' END AS common_version
 FROM delivery_live_inventory l WHERE l.environment_id=$1 AND l.product=$2
 WINDOW w AS (PARTITION BY service_name)
), deployed AS (
 SELECT DISTINCT l.service_name,l.target_kind,l.version_id,l.common_version,s.created_at AS at
 FROM live l
 JOIN exec_runs x ON x.environment_id=l.environment_id AND x.id=l.last_execution_id AND x.kind='delivery_plan'
 JOIN delivery_v2_projects p ON p.environment_id=l.environment_id AND p.id=x.source_ref AND p.product=l.product
 JOIN delivery_v2_plan_items i ON i.environment_id=l.environment_id AND i.project_id=p.id AND i.execution_id=x.id
  AND i.service_name=l.service_name AND i.target_kind=l.target_kind AND i.target_key=l.target_key AND i.to_version_id=l.version_id
 JOIN delivery_v2_param_snapshots s ON s.project_id=p.id AND s.id=i.param_snapshot_id AND s.digest=l.param_snapshot_digest
 WHERE l.param_snapshot_digest<>'' AND ($3='' OR (l.common_version=$3 AND (l.service_name,l.target_kind)
  IN (SELECT * FROM unnest($4::text[],$5::text[]))))
), changed AS (
 SELECT d.service_name,d.common_version,h.param_key
 FROM deployed d
 JOIN delivery_param_history h ON h.environment_id=$1 AND h.created_at>d.at AND CASE h.category
  WHEN 'spec' THEN h.scope=$2 AND h.service_name=d.service_name
  ELSE h.description=$2 AND (h.scope='environment' OR h.service_name=d.service_name) END
 LEFT JOIN delivery_version_params v ON h.category='site_plan' AND v.version_id=d.version_id
  AND v.scope=h.scope AND v.service_name=h.service_name AND v.param_key=h.param_key
 -- 服务自有的值和版本默认值都覆盖同名环境值，目标专用参数只在对应的部署方式生效。
 LEFT JOIN delivery_site_param_values own ON h.scope='environment' AND own.environment_id=$1 AND own.product=$2
  AND own.scope='service' AND own.service_name=d.service_name AND own.param_key=h.param_key
 LEFT JOIN delivery_version_params def ON h.scope='environment' AND def.version_id=d.version_id
  AND def.scope='service' AND def.service_name=d.service_name AND def.param_key=h.param_key
 WHERE coalesce(v.target_kind,'') IN ('',d.target_kind)
  AND (coalesce(def.target_kind,'') NOT IN ('',d.target_kind) OR (own.id IS NULL AND coalesce(def.default_value,'')=''))
 GROUP BY d.service_name,d.common_version,d.at,h.category,h.scope,h.param_key,v.default_value
 HAVING bool_or(h.sensitive) OR
  coalesce(nullif((array_agg(h.old_value ORDER BY h.created_at,h.id))[1],''),v.default_value,'') <>
  coalesce(nullif((array_agg(h.new_value ORDER BY h.created_at DESC,h.id DESC))[1],''),v.default_value,'')
)
SELECT service_name,common_version,array_agg(DISTINCT param_key ORDER BY param_key) FROM changed
GROUP BY service_name,common_version ORDER BY service_name`, view.EnvID, view.Product, view.VersionID, names, kinds)
}
