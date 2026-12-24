package cmdb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
)

// AuditActorView is the resolved operator identity attached to CMDB audit and
// asset history reads (P5-24 E07, DESIGN.md「数据格式」). Original operator IDs are
// preserved verbatim alongside these fields; stored audit records are never modified.
type AuditActorView struct {
	ActorID          string `json:"actorId"`
	ActorName        string `json:"actorName"`
	ActorUsername    string `json:"actorUsername"`
	ActorDisplayName string `json:"actorDisplayName"`
}

const systemAuditActorLabel = "系统"

type auditActorRecord struct {
	Name     string
	Username string
}

type auditActorHint struct {
	RawID        string
	RowActorID   string
	RowActorType string
	RowActorName string
}

func scanAuditDetailBytes(payload []byte) (catalog.Doc, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return catalog.Doc{}, nil
	}
	var d catalog.Doc
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if err := decoder.Decode(&d); err != nil {
		return nil, err
	}
	if d == nil {
		d = catalog.Doc{}
	}
	return d, nil
}

func auditScalarString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case json.Number:
		return strings.TrimSpace(t.String())
	case float64:
		return strings.TrimSpace(strconv.FormatFloat(t, 'f', -1, 64))
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	default:
		return ""
	}
}

// extractCMDBActorID resolves the effective operator identifier from raw CMDB
// audit detail fields in canonical fallback order (w3Account -> w3_account ->
// createdBy -> created_by -> row actor_id), trimming whitespace on each field
// individually so empty or whitespace-only camelCase keys never shadow legacy keys.
func extractCMDBActorID(raw catalog.Doc, rowActorID string) string {
	for _, key := range []string{"w3Account", "w3_account", "createdBy", "created_by"} {
		if v := auditScalarString(raw[key]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(rowActorID)
}

func extractLogActorHint(raw catalog.Doc, rowActorType, rowActorID, rowActorName string) auditActorHint {
	return auditActorHint{
		RawID:        extractCMDBActorID(raw, rowActorID),
		RowActorID:   strings.TrimSpace(rowActorID),
		RowActorType: strings.ToLower(strings.TrimSpace(rowActorType)),
		RowActorName: strings.TrimSpace(rowActorName),
	}
}

func isSystemAuditActor(actorType, rawID string) bool {
	if actorType == "system" {
		return true
	}
	switch strings.ToLower(rawID) {
	case "system", "scheduler", "system-migration", "installation":
		return true
	default:
		return false
	}
}

func resolveAuditActor(hint auditActorHint, users map[string]auditActorRecord) AuditActorView {
	rawID := strings.TrimSpace(hint.RawID)
	rowActorID := strings.TrimSpace(hint.RowActorID)
	rowActorType := strings.ToLower(strings.TrimSpace(hint.RowActorType))
	rowActorName := strings.TrimSpace(hint.RowActorName)

	if rawID != "" {
		if u, ok := users[rawID]; ok {
			name := strings.TrimSpace(u.Name)
			username := strings.TrimSpace(u.Username)
			display := name
			if display == "" {
				display = username
			}
			if display == "" {
				display = rawID
			}
			return AuditActorView{
				ActorID:          rawID,
				ActorName:        name,
				ActorUsername:    username,
				ActorDisplayName: display,
			}
		}
	}

	histName := ""
	if rawID != "" && rowActorID == rawID && rowActorName != "" && !strings.EqualFold(rowActorName, rawID) {
		histName = rowActorName
	}

	effectiveType := rowActorType
	if rawID != "" && rowActorID != "" && rowActorID != rawID {
		effectiveType = ""
	}
	if isSystemAuditActor(effectiveType, rawID) {
		display := histName
		if display == "" {
			display = systemAuditActorLabel
		}
		return AuditActorView{
			ActorID:          rawID,
			ActorName:        histName,
			ActorUsername:    "",
			ActorDisplayName: display,
		}
	}

	display := histName
	if display == "" {
		display = rawID
	}
	return AuditActorView{
		ActorID:          rawID,
		ActorName:        histName,
		ActorUsername:    "",
		ActorDisplayName: display,
	}
}

func lookupAuditActorsBatchTx(ctx context.Context, tx *sql.Tx, rawIDs []string) (map[string]auditActorRecord, error) {
	seen := make(map[string]struct{}, len(rawIDs))
	unique := make([]string, 0, len(rawIDs))
	for _, id := range rawIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		unique = append(unique, trimmed)
	}
	if len(unique) == 0 {
		return map[string]auditActorRecord{}, nil
	}

	var hasIAMUsers, hasUsers bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('iam_users') IS NOT NULL, to_regclass('users') IS NOT NULL`).Scan(&hasIAMUsers, &hasUsers); err != nil {
		return nil, err
	}
	table := ""
	switch {
	case hasIAMUsers:
		table = "iam_users"
	case hasUsers:
		table = "users"
	default:
		return map[string]auditActorRecord{}, nil
	}

	// Strictly select minimal identity columns (id, username, name) in one single
	// batch query so no extra user attributes (email, department, status, credentials)
	// are ever read or exposed, and no per-row N+1 queries occur.
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(username,''), COALESCE(name,'') FROM `+table+` WHERE id = ANY($1)`, pq.Array(unique))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]auditActorRecord, len(unique))
	for rows.Next() {
		var id, username, name string
		if err := rows.Scan(&id, &username, &name); err != nil {
			return nil, err
		}
		out[id] = auditActorRecord{
			Name:     strings.TrimSpace(name),
			Username: strings.TrimSpace(username),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func applyAuditActor(doc catalog.Doc, actor AuditActorView) {
	doc["actorId"] = actor.ActorID
	doc["actorName"] = actor.ActorName
	doc["actorUsername"] = actor.ActorUsername
	doc["actorDisplayName"] = actor.ActorDisplayName
}

func enrichAuditDocsTx(ctx context.Context, tx *sql.Tx, docs []catalog.Doc, hints []auditActorHint) error {
	if len(docs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(hints))
	for _, h := range hints {
		if h.RawID != "" {
			ids = append(ids, h.RawID)
		}
	}
	users, err := lookupAuditActorsBatchTx(ctx, tx, ids)
	if err != nil {
		return err
	}
	for i := range docs {
		applyAuditActor(docs[i], resolveAuditActor(hints[i], users))
	}
	return nil
}
