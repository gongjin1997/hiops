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

// outdatedServicesTx 拿参数历史和现网台账比对。部署用的是哪份参数看快照：同一份参数部署过几次，按最近一次算。
// 改过又改回原值的不算；敏感参数看不出有没有改回，只要改过就算。环境参数会发给产品的每个服务。
func outdatedServicesTx(ctx context.Context, tx *sql.Tx, envID, product string) ([]OutdatedService, error) {
	return store.Rows(ctx, tx, func(rows *sql.Rows, s *OutdatedService) error {
		return rows.Scan(&s.Service, &s.VersionID, (*pq.StringArray)(&s.Changed))
	}, `WITH deployed AS (
 SELECT l.service_name,min(s.at) AS at,CASE WHEN count(DISTINCT l.version_id)=1 THEN min(l.version_id) ELSE '' END AS version_id
 FROM delivery_live_inventory l
 CROSS JOIN LATERAL (SELECT max(s.created_at) AS at FROM delivery_v2_param_snapshots s
  JOIN delivery_v2_projects p ON p.id=s.project_id
  WHERE p.environment_id=l.environment_id AND p.product=l.product AND s.digest=l.param_snapshot_digest) s
 WHERE l.environment_id=$1 AND l.product=$2 AND l.param_snapshot_digest<>''
 GROUP BY l.service_name
), changed AS (
 SELECT d.service_name,d.version_id,h.param_key FROM deployed d
 JOIN delivery_param_history h ON h.environment_id=$1 AND h.created_at>d.at AND CASE h.category
  WHEN 'spec' THEN h.scope=$2 AND h.service_name=d.service_name
  ELSE h.description=$2 AND (h.scope<>'service' OR h.service_name=d.service_name) END
 GROUP BY d.service_name,d.version_id,h.category,h.scope,h.param_key
 HAVING bool_or(h.sensitive) OR (array_agg(h.old_value ORDER BY h.created_at,h.id))[1]
  <>(array_agg(h.new_value ORDER BY h.created_at DESC,h.id DESC))[1]
)
SELECT service_name,version_id,array_agg(DISTINCT param_key ORDER BY param_key) FROM changed
GROUP BY service_name,version_id ORDER BY service_name`, envID, product)
}
