package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/recordformat"
	"strings"

	"hiops/internal/httpx"

	"hiops/internal/deploy/contract"
)

const (
	componentTemplateFamily = "ops_component_template_t"

	componentRetiredReason = "原外部模板类型或格式已停用，仅支持查看或删除"
)

func normalizeComponentContentType(raw string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "JSON":
		return "JSON", true
	case "YAML":
		return "YAML", true
	default:
		return "", false
	}
}

func isComponentTemplateDisabled(doc contract.Document) bool {
	if doc == nil {
		return false
	}
	if b, ok := doc["disabled"].(bool); ok && b {
		return true
	}
	if strings.TrimSpace(doc.String("status")) == contract.ComponentStatusDisabled {
		return true
	}
	typ := strings.TrimSpace(doc.String("type"))
	ct := strings.ToUpper(strings.TrimSpace(doc.String("contentType")))
	if ct != "JSON" && ct != "YAML" {
		return true
	}
	if typ != contract.ComponentTypeGeneral && !strings.EqualFold(typ, "general") && typ != httpx.LegacyComponentType && typ != recordformat.V1().Template.Component {
		return true
	}
	return false
}

func normalizeComponentTemplateForRead(doc contract.Document) contract.Document {
	if doc == nil {
		return doc
	}
	out := make(contract.Document, len(doc)+3)
	for k, v := range doc {
		out[k] = v
	}
	if isComponentTemplateDisabled(doc) {
		out["status"] = contract.ComponentStatusDisabled
		out["disabled"] = true
		if strings.TrimSpace(out.String("retiredReason")) == "" {
			out["retiredReason"] = componentRetiredReason
		}
		return out
	}
	out["type"] = contract.ComponentTypeGeneral
	if ct, ok := normalizeComponentContentType(out.String("contentType")); ok {
		out["contentType"] = ct
	}
	out["status"] = contract.ComponentStatusActive
	out["disabled"] = false
	delete(out, "retiredReason")
	return out
}

// MigrateComponentTemplatesTx upgrades legacy native component templates to
// the converged "通用" type (JSON/YAML) and marks retired external types/TF
// templates as "已停用" (viewable and deletable, but not editable or usable).
func MigrateComponentTemplatesTx(ctx context.Context, tx *sql.Tx) (int, error) {
	const table = "deploy_templates"
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, payload FROM `+table+` WHERE family=$1 ORDER BY seq ASC`, componentTemplateFamily)
	if err != nil {
		return 0, err
	}
	type entry struct {
		id  string
		doc contract.Document
	}
	var list []entry
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		var d contract.Document
		if err := json.Unmarshal(raw, &d); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, entry{id: id, doc: d})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	migrated := 0
	for _, item := range list {
		cur := item.doc
		next := normalizeComponentTemplateForRead(cur)
		if cur.String("type") == next.String("type") &&
			cur.String("contentType") == next.String("contentType") &&
			cur.String("status") == next.String("status") &&
			cur["disabled"] == next["disabled"] &&
			cur.String("retiredReason") == next.String("retiredReason") {
			continue
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return migrated, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET payload=$3 WHERE family=$1 AND id=$2`, componentTemplateFamily, item.id, raw); err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}
