package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// AuditMigrationReport summarizes idempotent consolidation of historical audit tables
// into audit_platform_logs and audit_env_events (方案 6.3).
type AuditMigrationReport struct {
	PlatformOpLogsMigrated int `json:"platformOpLogsMigrated"`
	AccountEventsMigrated  int `json:"accountEventsMigrated"`
	EnvAuditEventsMigrated int `json:"envAuditEventsMigrated"`
	CMDBLogsMigrated       int `json:"cmdbLogsMigrated"`
	SoftwareRecsMigrated   int `json:"softwareRecsMigrated"`
}

// MigrateLegacyAuditsTx idempotently migrates historical sys_operationlog_t, account_events,
// audit_events, CMDB cmdb_log documents, and ops_softversion_release_operarecord_t rows
// into audit_platform_logs and audit_env_events with cryptographic signatures.
func MigrateLegacyAuditsTx(ctx context.Context, controlTx, envTx *sql.Tx, project string) (*AuditMigrationReport, error) {
	report := &AuditMigrationReport{}
	if controlTx != nil {
		if err := RefreshPartitionState(ctx, controlTx); err != nil {
			return nil, err
		}
	}

	// 1. sys_operationlog_t -> audit_platform_logs
	if controlTx != nil && auditTableExists(ctx, controlTx, "sys_operationlog_t") {
		rows, err := controlTx.QueryContext(ctx, `SELECT id, coalesce(username,''), coalesce(operation,''), coalesce(method,''), coalesce(params,''), coalesce(ip,''), coalesce(created_by,''), created_date
			FROM sys_operationlog_t ORDER BY id ASC`)
		if err != nil {
			return nil, err
		}
		type opRow struct {
			id                                                 int64
			username, operation, method, params, ip, createdBy string
			createdDate                                        time.Time
		}
		var list []opRow
		for rows.Next() {
			var r opRow
			if err = rows.Scan(&r.id, &r.username, &r.operation, &r.method, &r.params, &r.ip, &r.createdBy, &r.createdDate); err != nil {
				rows.Close()
				return nil, err
			}
			list = append(list, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, r := range list {
			ref := formatLegacyRef("sys_oplog", r.id)
			var exists bool
			if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_platform_logs WHERE legacy_ref=$1)`, ref).Scan(&exists); err != nil {
				return nil, err
			}
			if exists {
				continue
			}
			actor := r.username
			if actor == "" {
				actor = r.createdBy
			}
			action := strings.TrimSpace(r.operation)
			if action == "" {
				action = "oplog.legacy"
			}
			detail := map[string]any{}
			if r.method != "" {
				detail["method"] = r.method
			}
			if r.params != "" {
				detail["params"] = sanitizeOperationLogParams(r.params)
			}
			if err = RecordPlatform(ctx, controlTx, Event{
				OccurredAt:   r.createdDate,
				ActorID:      actor,
				ActorName:    actor,
				Action:       action,
				ResourceType: "oplog",
				ResourceID:   r.method,
				Outcome:      "success",
				SourceIP:     r.ip,
				Detail:       detail,
				LegacyRef:    ref,
			}); err != nil {
				return nil, err
			}
			report.PlatformOpLogsMigrated++
		}
	}

	usersTable := "iam_users"
	if controlTx != nil && !auditTableExists(ctx, controlTx, "iam_users") && auditTableExists(ctx, controlTx, "users") {
		usersTable = "users"
	}

	// 2. account_events -> audit_platform_logs
	if controlTx != nil && auditTableExists(ctx, controlTx, "account_events") {
		rows, err := controlTx.QueryContext(ctx, `SELECT e.id, e.actor, coalesce(u.name, e.actor), e.subject, e.action, e.at
			FROM account_events e LEFT JOIN `+usersTable+` u ON u.id=e.actor ORDER BY e.id ASC`)
		if err != nil {
			return nil, err
		}
		type acctRow struct {
			id                             int64
			actor, actorName, subject, act string
			at                             time.Time
		}
		var list []acctRow
		for rows.Next() {
			var r acctRow
			if err = rows.Scan(&r.id, &r.actor, &r.actorName, &r.subject, &r.act, &r.at); err != nil {
				rows.Close()
				return nil, err
			}
			list = append(list, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, r := range list {
			ref := formatLegacyRef("account_event", r.id)
			var exists bool
			if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_platform_logs WHERE legacy_ref=$1)`, ref).Scan(&exists); err != nil {
				return nil, err
			}
			if exists {
				continue
			}
			if err = RecordPlatform(ctx, controlTx, Event{
				OccurredAt:   r.at,
				ActorID:      r.actor,
				ActorName:    r.actorName,
				Action:       r.act,
				ResourceType: InferResourceType(r.act),
				ResourceID:   r.subject,
				Outcome:      "success",
				LegacyRef:    ref,
			}); err != nil {
				return nil, err
			}
			report.AccountEventsMigrated++
		}
	}

	// 3. audit_events -> audit_env_events (or audit_platform_logs for platform actions)
	if controlTx != nil && auditTableExists(ctx, controlTx, "audit_events") {
		q := `SELECT e.id, e.project_id, e.actor, coalesce(u.name, e.actor), e.action, e.target, e.created_at
			FROM audit_events e LEFT JOIN ` + usersTable + ` u ON u.id=e.actor`
		args := []any{}
		if project != "" {
			q += ` WHERE e.project_id=$1`
			args = append(args, project)
		}
		q += ` ORDER BY e.id ASC`
		rows, err := controlTx.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		type evRow struct {
			id                                     int64
			proj, actor, actorName, action, target string
			at                                     time.Time
		}
		var list []evRow
		for rows.Next() {
			var r evRow
			if err = rows.Scan(&r.id, &r.proj, &r.actor, &r.actorName, &r.action, &r.target, &r.at); err != nil {
				rows.Close()
				return nil, err
			}
			list = append(list, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, r := range list {
			ref := formatLegacyRef("audit_event", r.id)
			ev := Event{
				OccurredAt:   r.at,
				ProjectID:    r.proj,
				ActorID:      r.actor,
				ActorName:    r.actorName,
				Action:       r.action,
				ResourceType: InferResourceType(r.action),
				ResourceID:   r.target,
				Outcome:      "success",
				LegacyRef:    ref,
			}
			if r.proj == "" || IsPlatformAction(r.action) {
				var exists bool
				if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_platform_logs WHERE legacy_ref=$1)`, ref).Scan(&exists); err != nil {
					return nil, err
				}
				if exists {
					continue
				}
				if err = RecordPlatform(ctx, controlTx, ev); err != nil {
					return nil, err
				}
			} else {
				var exists bool
				if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_env_events WHERE project_id=$1 AND legacy_ref=$2)`, r.proj, ref).Scan(&exists); err != nil {
					return nil, err
				}
				if exists {
					continue
				}
				if err = RecordEnv(ctx, controlTx, ev); err != nil {
					return nil, err
				}
			}
			report.EnvAuditEventsMigrated++
		}
	}

	// 4. CMDB operation logs (legacy_cmdb_documents kind='cmdb_log') -> audit_env_events
	if envTx != nil && controlTx != nil && project != "" && auditTableExists(ctx, envTx, "legacy_cmdb_documents") {
		rows, err := envTx.QueryContext(ctx, `SELECT id, payload FROM legacy_cmdb_documents WHERE kind='cmdb_log' ORDER BY seq ASC`)
		if err != nil {
			return nil, err
		}
		type cmdbRow struct {
			id  string
			raw []byte
		}
		var list []cmdbRow
		for rows.Next() {
			var r cmdbRow
			if err = rows.Scan(&r.id, &r.raw); err != nil {
				rows.Close()
				return nil, err
			}
			list = append(list, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, r := range list {
			ref := formatLegacyRef("cmdb_log", r.id)
			var exists bool
			if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_env_events WHERE project_id=$1 AND legacy_ref=$2)`, project, ref).Scan(&exists); err != nil {
				return nil, err
			}
			if exists {
				continue
			}
			var doc map[string]any
			_ = json.Unmarshal(r.raw, &doc)
			strField := func(keys ...string) string {
				for _, k := range keys {
					if v, ok := doc[k].(string); ok && strings.TrimSpace(v) != "" {
						return strings.TrimSpace(v)
					}
				}
				return ""
			}
			actor := strField("w3Account", "w3_account", "createdBy")
			opType := strField("operationType", "operation_type")
			method := strField("methodName", "method_name")
			action := "cmdb." + strings.ToLower(opType)
			if method != "" {
				action = "cmdb." + method
			}
			resPath := strField("resourcePath", "operation")
			statusStr := strField("status")
			outcome := "success"
			if statusStr != "" && statusStr != "success" && statusStr != "200" {
				outcome = "failure"
			}
			at := time.Now().UTC()
			if rawDate := strField("createdDate", "created_date"); rawDate != "" {
				if parsed, err := time.Parse("2006-01-02 15:04:05", rawDate); err == nil {
					at = parsed.UTC()
				}
			}
			detail := map[string]any{}
			for k, v := range doc {
				if k == "data" || k == "ipAddress" || k == "ip_address" {
					continue
				}
				detail[k] = v
			}
			if _, ok := detail["operation"]; !ok {
				detail["operation"] = strField("operation")
			}
			if _, ok := detail["description"]; !ok {
				detail["description"] = strField("businessDesc", "business_desc")
			}
			if _, ok := detail["message"]; !ok {
				detail["message"] = strField("message")
			}
			if err = RecordEnv(ctx, controlTx, Event{
				OccurredAt:   at,
				ProjectID:    project,
				ActorID:      actor,
				ActorName:    actor,
				Action:       action,
				ResourceType: "cmdb",
				ResourceID:   resPath,
				Outcome:      outcome,
				Detail:       detail,
				LegacyRef:    ref,
			}); err != nil {
				return nil, err
			}
			report.CMDBLogsMigrated++
		}
	}

	// 5. Software release operation records (ops_softversion_release_operarecord_t) -> audit_env_events
	if envTx != nil && controlTx != nil && project != "" && auditTableExists(ctx, envTx, "ops_softversion_release_operarecord_t") {
		rows, err := envTx.QueryContext(ctx, `SELECT id, coalesce(appid,''), coalesce(micro_service,''), coalesce(version_no,''),
 coalesce(release_status,0), coalesce(implementor,''), coalesce(change_content,''), status_update_time
 FROM ops_softversion_release_operarecord_t ORDER BY id ASC`)
		if err != nil {
			return nil, err
		}
		type swRow struct {
			id, app, svc, ver, operator, desc string
			releaseStatus                     int
			at                                sql.NullTime
		}
		var list []swRow
		for rows.Next() {
			var r swRow
			if err = rows.Scan(&r.id, &r.app, &r.svc, &r.ver, &r.releaseStatus, &r.operator, &r.desc, &r.at); err != nil {
				rows.Close()
				return nil, err
			}
			list = append(list, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, r := range list {
			ref := formatLegacyRef("software_record", r.id)
			var exists bool
			if err = controlTx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audit_env_events WHERE project_id=$1 AND legacy_ref=$2)`, project, ref).Scan(&exists); err != nil {
				return nil, err
			}
			if exists {
				continue
			}
			at := time.Now().UTC()
			if r.at.Valid {
				at = r.at.Time.UTC()
			}
			outcome := "success"
			if r.releaseStatus < 0 {
				outcome = "failure"
			}
			target := r.id
			if r.svc != "" {
				target = r.svc
				if r.ver != "" {
					target += ":" + r.ver
				}
			}
			if err = RecordEnv(ctx, controlTx, Event{
				OccurredAt:   at,
				ProjectID:    project,
				ActorID:      r.operator,
				ActorName:    r.operator,
				Action:       "software.release.record",
				ResourceType: "software.release",
				ResourceID:   target,
				Outcome:      outcome,
				Detail: map[string]any{
					"recordId":      r.id,
					"appId":         r.app,
					"service":       r.svc,
					"version":       r.ver,
					"releaseStatus": r.releaseStatus,
					"changeContent": r.desc,
				},
				LegacyRef: ref,
			}); err != nil {
				return nil, err
			}
			report.SoftwareRecsMigrated++
		}
	}

	return report, nil
}
