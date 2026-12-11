package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// AuditTableVerifySummary summarizes cryptographic signature verification across one audit table.
type AuditTableVerifySummary struct {
	Table        string
	Total        int64
	Verified     int64
	Unsigned     int64
	Invalid      int64
	InvalidIDs   []int64
	FirstFailure string
}

// AuditVerifyReport aggregates verification results for both unified audit tables (P4-18).
type AuditVerifyReport struct {
	Platform AuditTableVerifySummary
	Env      AuditTableVerifySummary
}

func (r AuditVerifyReport) HasInvalid() bool {
	return r.Platform.Invalid > 0 || r.Env.Invalid > 0
}

// VerifyAllAuditTables streams every row in audit_platform_logs and audit_env_events
// and validates its HMAC signature against signer (including retained historical keys).
func VerifyAllAuditTables(ctx context.Context, db *sql.DB, signer *AuditSigner) (AuditVerifyReport, error) {
	if err := RefreshPartitionState(ctx, db); err != nil {
		return AuditVerifyReport{}, err
	}
	plat, err := verifyOneAuditTable(ctx, db, "platform", "audit_platform_logs", signer)
	if err != nil {
		return AuditVerifyReport{}, err
	}
	env, err := verifyOneAuditTable(ctx, db, "environment", "audit_env_events", signer)
	if err != nil {
		return AuditVerifyReport{}, err
	}
	return AuditVerifyReport{Platform: plat, Env: env}, nil
}

func verifyOneAuditTable(ctx context.Context, db *sql.DB, scope, table string, signer *AuditSigner) (AuditTableVerifySummary, error) {
	out := AuditTableVerifySummary{Table: table}
	if !auditTableExists(ctx, db, table) {
		return out, nil
	}
	keyIDExpr := "''::text"
	if auditSignKeyIDColumnPresent.Load() {
		keyIDExpr = "coalesce(sign_key_id,'')"
	}
	projExpr := "''::text"
	if scope == "environment" {
		projExpr = "project_id"
	}
	query := fmt.Sprintf(`SELECT id, %s, occurred_at, actor_type, actor_id, actor_name,
 action, resource_type, resource_id, outcome, source_ip, request_id,
 detail, signature, sign_algorithm, %s
FROM %s ORDER BY id ASC`, projExpr, keyIDExpr, table)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	seenSigned := false
	signerEnabled := signer != nil && len(signer.KeyIDs()) > 0
	for rows.Next() {
		var e UnifiedAuditEntry
		var detailRaw []byte
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.OccurredAt, &e.ActorType, &e.ActorID, &e.ActorName,
			&e.Action, &e.ResourceType, &e.ResourceID, &e.Outcome, &e.SourceIP, &e.RequestID,
			&detailRaw, &e.Signature, &e.SignAlgorithm, &e.SignKeyID); err != nil {
			return out, err
		}
		if len(detailRaw) > 0 {
			_ = json.Unmarshal(detailRaw, &e.Detail)
		}
		if e.Detail == nil {
			e.Detail = map[string]any{}
		}
		out.Total++
		switch VerifyEntryStatusWithSigner(scope, e, signer) {
		case VerifyStatusVerified:
			seenSigned = true
			out.Verified++
		case VerifyStatusUnsigned:
			if signerEnabled && seenSigned {
				// Unsigned row appearing after audit signing was already active indicates tampering or trigger bypass.
				out.Invalid++
				if len(out.InvalidIDs) < 10 {
					out.InvalidIDs = append(out.InvalidIDs, e.ID)
				}
				if out.FirstFailure == "" {
					out.FirstFailure = fmt.Sprintf("%s id=%d action=%s 启用审计签名后出现未签名记录（alg=%s）", table, e.ID, e.Action, e.SignAlgorithm)
				}
			} else {
				out.Unsigned++
			}
		default:
			if e.SignAlgorithm != "" && e.SignAlgorithm != "SHA256" {
				seenSigned = true
			}
			out.Invalid++
			if len(out.InvalidIDs) < 10 {
				out.InvalidIDs = append(out.InvalidIDs, e.ID)
			}
			if out.FirstFailure == "" {
				out.FirstFailure = fmt.Sprintf("%s id=%d action=%s alg=%s keyId=%s", table, e.ID, e.Action, e.SignAlgorithm, e.SignKeyID)
			}
		}
	}
	return out, rows.Err()
}
