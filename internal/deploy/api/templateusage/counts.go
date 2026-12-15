// Package templateusage projects stack bindings for the current template page.
package templateusage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// Match the version page's templateScope.owns and templateDoc.matches at
// both levels. Old documents may omit scope fields. Every supplied alias
// must agree, including when a member itself has no scope fields.
// JSONB comparisons distinguish a string ID/version from a JSON number.
// The left join emits an explicit zero only for a known page entry.
const stackCounts = `WITH bindings AS (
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
)
SELECT p.key,count(DISTINCT b.stack_id)
FROM jsonb_each_text($1::jsonb) p LEFT JOIN bindings b
 ON b.template_id=to_jsonb(p.key) AND b.version=to_jsonb(p.value)
GROUP BY p.key`

// StackCounts returns one count per template ID at its requested version.
// Repeated member and root references to the same stack count only once.
func StackCounts(ctx context.Context, tx *sql.Tx, env, app string, current map[string]string) (map[string]int64, error) {
	counts := make(map[string]int64, len(current))
	if len(current) == 0 {
		return counts, nil
	}
	if strings.TrimSpace(env) == "" || strings.TrimSpace(app) == "" {
		return nil, errors.New("missing template scope")
	}
	pairs, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, stackCounts, string(pairs), app, env)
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
		if _, ok := current[id]; !ok || count < 0 {
			return nil, errors.New("invalid template usage")
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(counts) != len(current) {
		return nil, errors.New("incomplete template usage")
	}
	return counts, nil
}
