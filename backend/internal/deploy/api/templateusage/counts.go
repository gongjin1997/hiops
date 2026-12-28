// Package templateusage projects stack bindings for the current template page.
package templateusage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// 模板列表和版本页共用堆栈绑定。直接部署和组成员同时命中时按堆栈去重。
const stackBindings = `WITH bindings AS (
 SELECT s.id AS stack_id, b.doc->'templateId' AS template_id, b.doc->'templateVersion' AS version
 FROM deploy_stacks s
 CROSS JOIN LATERAL (
   SELECT s.payload
   UNION ALL
   SELECT value FROM jsonb_array_elements(
     CASE WHEN jsonb_typeof(s.payload->'members')='array' THEN s.payload->'members' ELSE '[]'::jsonb END)
 ) b(doc)
 WHERE s.family='dp_stack_v1'
 AND coalesce(s.payload->'id','null'::jsonb) IN ('null','""',to_jsonb(s.id))
 AND NOT EXISTS (
   SELECT 1 FROM (VALUES ('appId',$2::text),('appid',$2),('envId',$3::text),
                        ('environmentId',$3),('projectId',$3)) owner(k,expected)
   WHERE coalesce(s.payload->k,'null'::jsonb) NOT IN ('null','""',to_jsonb(expected))
      OR coalesce(b.doc->k,'null'::jsonb) NOT IN ('null','""',to_jsonb(expected))
 )
)`

const stackCounts = stackBindings + `
SELECT p.key,count(DISTINCT b.stack_id)
FROM jsonb_each_text($1::jsonb) p LEFT JOIN bindings b
 ON b.template_id=to_jsonb(p.key) AND b.version=to_jsonb(p.value)
GROUP BY p.key`

// StackCounts returns one count per template ID at its requested version.
// Repeated member and root references to the same stack count only once.
func StackCounts(ctx context.Context, tx *sql.Tx, env, app string, current map[string]string) (map[string]int64, error) {
	if len(current) == 0 {
		return map[string]int64{}, nil
	}
	pairs, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	counts, err := readCounts(ctx, tx, env, app, stackCounts, string(pairs))
	if err != nil {
		return nil, err
	}
	if len(counts) != len(current) {
		return nil, errors.New("模板引用信息不完整")
	}
	return counts, nil
}

// VersionCounts 汇总单个模板各版本的使用次数。没有对应部署时调用方取零值。
func VersionCounts(ctx context.Context, tx *sql.Tx, env, app, id string) (map[string]int64, error) {
	const query = stackBindings + `
 SELECT version#>>'{}',count(DISTINCT stack_id) FROM bindings
 WHERE template_id=to_jsonb($1::text) AND jsonb_typeof(version)='string' GROUP BY 1`
	return readCounts(ctx, tx, env, app, query, id)
}

func readCounts(ctx context.Context, tx *sql.Tx, env, app, query, selection string) (map[string]int64, error) {
	if strings.TrimSpace(env) == "" || strings.TrimSpace(app) == "" {
		return nil, errors.New("缺少模板范围")
	}
	counts := map[string]int64{}
	rows, err := tx.QueryContext(ctx, query, selection, app, env)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var count int64
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}
