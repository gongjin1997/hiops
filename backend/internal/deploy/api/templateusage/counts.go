// Package templateusage projects stack bindings for the current template page.
package templateusage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// 堆栈按应用隔离。单模板和运行组成员统一展开，同一堆栈在同一版本下只计一次。
const stackBindings = `WITH bindings AS (
 SELECT s.id AS stack_id,m->'templateId' AS template_id,m->'templateVersion' AS version
 FROM deploy_stacks s CROSS JOIN LATERAL
 jsonb_array_elements(coalesce(s.binding->'members',jsonb_build_array(s.binding))) m
 WHERE s.app_id=$2
)`
const stackCounts = stackBindings + `
SELECT p.key,count(DISTINCT b.stack_id)
FROM jsonb_each_text($1::jsonb) p LEFT JOIN bindings b
 ON b.template_id=to_jsonb(p.key) AND b.version=to_jsonb(p.value)
GROUP BY p.key`

// StackCounts returns one count per template ID at its requested version.
func StackCounts(ctx context.Context, tx *sql.Tx, app string, current map[string]string) (map[string]int64, error) {
	if len(current) == 0 {
		return map[string]int64{}, nil
	}
	pairs, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	counts, err := readCounts(ctx, tx, app, stackCounts, string(pairs))
	if err != nil {
		return nil, err
	}
	if len(counts) != len(current) {
		return nil, errors.New("模板引用信息不完整")
	}
	return counts, nil
}

// VersionCounts 汇总单个模板各版本的使用次数。没有对应部署时调用方取零值。
func VersionCounts(ctx context.Context, tx *sql.Tx, app, id string) (map[string]int64, error) {
	const query = stackBindings + `
 SELECT version#>>'{}',count(DISTINCT stack_id) FROM bindings
 WHERE template_id=to_jsonb($1::text) AND jsonb_typeof(version)='string' GROUP BY 1`
	return readCounts(ctx, tx, app, query, id)
}

func readCounts(ctx context.Context, tx *sql.Tx, app, query, selection string) (map[string]int64, error) {
	counts := map[string]int64{}
	rows, err := tx.QueryContext(ctx, query, selection, app)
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
