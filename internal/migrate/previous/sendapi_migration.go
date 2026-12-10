package previous

import (
	"context"
	"database/sql"
	"encoding/json"

	"hiops/internal/deploy/apicall"
	"hiops/internal/store"
)

// MigrateLegacySendAPIStepsTx scans deployment template documents and marks any
// sendAPI step that previously enabled legacy gateway signing (apigSign=true)
// with authMigrationStatus="需重新配置认证", removing the retired fields.
func MigrateLegacySendAPIStepsTx(ctx context.Context, tx *sql.Tx) (migratedTemplates int, migratedSteps int, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, payload FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_t'`)
	if err != nil {
		return 0, 0, err
	}
	type item struct {
		id  string
		raw []byte
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.raw); err != nil {
			rows.Close()
			return 0, 0, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	for _, it := range items {
		var doc map[string]any
		if err := json.Unmarshal(it.raw, &doc); err != nil {
			continue
		}
		changed, count := migrateLegacySendAPIInSteps(doc["steps"])
		if !changed {
			continue
		}
		updated, err := json.Marshal(doc)
		if err != nil {
			return migratedTemplates, migratedSteps, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=$2::jsonb WHERE family='dp_appmodel_t' AND id=$1`, it.id, string(updated)); err != nil {
			return migratedTemplates, migratedSteps, err
		}
		migratedTemplates++
		migratedSteps += count
	}
	return migratedTemplates, migratedSteps, nil
}

func MigrateLegacySendAPIInSteps(raw any) (changed bool, flagged int) {
	return migrateLegacySendAPIInSteps(raw)
}

func migrateLegacySendAPIInSteps(raw any) (changed bool, flagged int) {
	steps, ok := raw.([]any)
	if !ok {
		return false, 0
	}
	for _, entry := range steps {
		step, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if stepType, _ := step["stepType"].(string); stepType == "sendAPI" {
			enabled, hasFlag := step["apigSign"].(bool)
			_, hasKey := step["apigSignKey"]
			if hasFlag || hasKey {
				delete(step, "apigSign")
				delete(step, "apigSignKey")
				if enabled {
					step["authMigrationStatus"] = apicall.SendAPIAuthMigrationRequired
					flagged++
				}
				changed = true
			}
		}
		if subChanged, subFlagged := migrateLegacySendAPIInSteps(step["steps"]); subChanged {
			changed = true
			flagged += subFlagged
		}
	}
	return changed, flagged
}
