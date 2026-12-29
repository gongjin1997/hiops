package scriptread

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

const referencesPath = "/environments/{environment}/ops/scripts/{scriptId}/template-references"

type ScriptTemplateReference struct {
	TemplateID      string   `json:"templateId" label:"模板编号" required:"true"`
	TemplateName    string   `json:"templateName" label:"模板名称" required:"true"`
	TemplateVersion string   `json:"templateVersion" label:"模板版本" required:"true"`
	Kinds           []string `json:"kinds" label:"直接引用类型" required:"true" desc:"step 脚本步骤、command 运维命令、check 脚本检查"`
}

type ScriptTemplateReferences struct {
	ScriptID   string                    `json:"scriptId" label:"脚本编号" required:"true"`
	Items      []ScriptTemplateReference `json:"items" label:"直接引用的普通模板版本" required:"true"`
	NextCursor string                    `json:"nextCursor,omitempty" label:"下一页游标"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "script_template_references", Operations: map[string]openapi.OperationOverride{
		"GET " + referencesPath: {Description: "逐页核验运维记录和部署模板读权。只列按脚本编号的直接引用。",
			QueryParameters: []map[string]any{
				{"name": "q", "in": "query", "description": "按模板编号或该版名称字面检索", "schema": map[string]any{"type": "string"}},
				{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
				{"name": "cursor", "in": "query", "description": "同一主体、环境、脚本和查询的续页游标", "schema": map[string]any{"type": "string"}},
			}},
	}})
}

// 停用的脚本仍可查引用，续页时核对该登记的修订和状态。
func (q scriptQuery) references(ctx context.Context, tx *sql.Tx) (ScriptTemplateReferences, error) {
	out := ScriptTemplateReferences{ScriptID: q.script, Items: []ScriptTemplateReference{}}
	var stamp string
	err := tx.QueryRowContext(ctx, `SELECT encode(sha256(convert_to(jsonb_build_array(registry_revision,script_status,sha256)::text,'UTF8')),'hex')
        FROM ops_scripts WHERE id=$1`, q.script).Scan(&stamp)
	if err != nil {
		return out, err
	}
	if q.after.ID != "" && q.after.Registration != stamp {
		return out, errChanged
	}
	rows, err := tx.QueryContext(ctx, referenceRows, q.script, strings.ToLower(q.search), q.after.ID, q.after.Version, q.limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Items) == q.limit {
			last := out.Items[q.limit-1]
			out.NextCursor = q.cursor(last.TemplateID, last.TemplateVersion, stamp)
			break
		}
		var row ScriptTemplateReference
		if err := rows.Scan(&row.TemplateID, &row.TemplateName, &row.TemplateVersion, pq.Array(&row.Kinds)); err != nil {
			return out, err
		}
		out.Items = append(out.Items, row)
	}
	return out, rows.Err()
}

// referenceRows lists the saved template versions that name the script in a
// step, a stack command or a stack check, ordered by template and version.
const referenceRows = `SELECT * FROM (
 SELECT v.template_id,v.name,v.version,array_remove(ARRAY[
  CASE WHEN v.steps @> jsonb_build_array(jsonb_build_object('type','script','config',jsonb_build_object('scriptId',$1::text))) THEN 'step' END,
  CASE WHEN EXISTS(SELECT 1 FROM deploy_template_stack_commands c WHERE c.template_id=v.template_id AND c.template_version=v.version AND c.script_id=$1) THEN 'command' END,
  CASE WHEN EXISTS(SELECT 1 FROM deploy_template_stack_checks k WHERE k.template_id=v.template_id AND k.template_version=v.version
   AND k.check_type='script' AND k.config->>'scriptId'=$1) THEN 'check' END],NULL) AS kinds
 FROM deploy_template_versions v
 WHERE v.live AND ($2='' OR strpos(lower(v.template_id),$2)>0 OR strpos(lower(v.name),$2)>0)
  AND (v.template_id COLLATE "C",v.version COLLATE "C")>($3,$4)
) refs WHERE kinds<>'{}' ORDER BY template_id COLLATE "C",version COLLATE "C" LIMIT $5`
