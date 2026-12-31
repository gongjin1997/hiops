// Package templateusage answers who uses and who edited a deployment template.
package templateusage

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// Version names one version of one template.
type Version struct{ TemplateID, Version string }

// StackCounts counts the stacks started from each version of the templates,
// directly or as a member of a run group. A stack counts once per version.
func StackCounts(ctx context.Context, tx *sql.Tx, env string, ids []string) (map[Version]int64, error) {
	counts := map[Version]int64{}
	if len(ids) == 0 {
		return counts, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT template_id,version,count(*) FROM (
  SELECT id,template_id,template_version AS version FROM deploy_stacks WHERE environment_id=$1 AND template_id=ANY($2::text[])
  UNION
  SELECT s.id,m->>'templateId',m->>'templateVersion' FROM deploy_stacks s CROSS JOIN LATERAL jsonb_array_elements(s.members) m
   WHERE s.environment_id=$1 AND m->>'templateId'=ANY($2::text[])
 ) used GROUP BY template_id,version`, env, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Version
		var n int64
		if err := rows.Scan(&v.TemplateID, &v.Version, &n); err != nil {
			return nil, err
		}
		counts[v] = n
	}
	return counts, rows.Err()
}
