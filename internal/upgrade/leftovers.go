package upgrade

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "system_upgrade_leftovers",
		Operations: map[string]openapi.OperationOverride{
			"POST /system/upgrade-leftovers/{id}/resolve": {
				RequestBodyOptional: true,
			},
		},
	})
}

// UpgradeLeftoverResolveRequest is the optional request payload for POST /api/v1/system/upgrade-leftovers/{id}/resolve.
type UpgradeLeftoverResolveRequest struct {
	Note string `json:"note,omitempty" label:"处理说明" maxLength:"1000"`
}

// UpgradeLeftoversSchema extends upgrade_leftovers (created in v143) with category,
// environment_id, and resolution tracking columns and creates upgrade_migration_checkpoints
// for resumable previous-version upgrades (方案 10.1, P4-14, Migration v144).
const UpgradeLeftoversSchema = `
CREATE TABLE IF NOT EXISTS upgrade_leftovers (
  id bigserial PRIMARY KEY,
  migration int NOT NULL DEFAULT 0,
  source text NOT NULL,
  item_key text NOT NULL,
  reason text NOT NULL,
  payload jsonb NOT NULL DEFAULT '{}'::jsonb,
  recorded_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE upgrade_leftovers ADD COLUMN IF NOT EXISTS category text NOT NULL DEFAULT '';
ALTER TABLE upgrade_leftovers ADD COLUMN IF NOT EXISTS environment_id text NOT NULL DEFAULT '';
ALTER TABLE upgrade_leftovers ADD COLUMN IF NOT EXISTS resolved_at timestamptz;
ALTER TABLE upgrade_leftovers ADD COLUMN IF NOT EXISTS resolved_by text NOT NULL DEFAULT '';
ALTER TABLE upgrade_leftovers ADD COLUMN IF NOT EXISTS resolution_note text NOT NULL DEFAULT '';

UPDATE upgrade_leftovers
SET category = 'iam_membership_conflict'
WHERE category = '' AND migration = 143 AND source = 'iam_memberships';

CREATE INDEX IF NOT EXISTS upgrade_leftovers_unresolved_idx
  ON upgrade_leftovers(recorded_at DESC, id DESC) WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS upgrade_leftovers_category_idx
  ON upgrade_leftovers(category, source, item_key);

CREATE TABLE IF NOT EXISTS upgrade_migration_checkpoints (
  run_id text NOT NULL,
  step text NOT NULL,
  status text NOT NULL CHECK (status IN ('running','completed','failed')),
  summary jsonb NOT NULL DEFAULT '{}'::jsonb,
  duration_ms bigint NOT NULL DEFAULT 0,
  error_message text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (run_id, step)
);
`

// LeftoverInput describes one upgrade leftover record to upsert idempotently.
type LeftoverInput struct {
	Migration     int
	Category      string
	EnvironmentID string
	Source        string
	ItemKey       string
	Reason        string
	Payload       any
}

// LeftoverItem represents one row in upgrade_leftovers.
type LeftoverItem struct {
	ID             int64           `json:"id"`
	Migration      int             `json:"migration"`
	Category       string          `json:"category"`
	EnvironmentID  string          `json:"environmentId,omitempty"`
	Source         string          `json:"source"`
	ItemKey        string          `json:"itemKey"`
	Reason         string          `json:"reason"`
	Payload        json.RawMessage `json:"payload"`
	RecordedAt     time.Time       `json:"recordedAt"`
	ResolvedAt     *time.Time      `json:"resolvedAt,omitempty"`
	ResolvedBy     string          `json:"resolvedBy,omitempty"`
	ResolutionNote string          `json:"resolutionNote,omitempty"`
}

// LeftoverFilter controls filtering and cursor pagination for ListLeftovers.
type LeftoverFilter struct {
	Category        string
	EnvironmentID   string
	IncludeResolved bool
	Before          int64
	Limit           int
}

// LeftoverListResponse is returned by GET /api/v1/system/upgrade-leftovers.
type LeftoverListResponse struct {
	Items           []LeftoverItem `json:"items"`
	NextCursor      int64          `json:"nextCursor,omitempty"`
	HasMore         bool           `json:"hasMore"`
	UnresolvedCount int64          `json:"unresolvedCount"`
	CategoryCounts  map[string]int `json:"categoryCounts"`
}

// UpsertLeftoverTx idempotently inserts or updates a leftover keyed by (category, source, item_key).
func UpsertLeftoverTx(ctx context.Context, tx *sql.Tx, in LeftoverInput) error {
	category := strings.TrimSpace(in.Category)
	source := strings.TrimSpace(in.Source)
	itemKey := strings.TrimSpace(in.ItemKey)
	reason := strings.TrimSpace(in.Reason)
	if source == "" || itemKey == "" {
		return errors.New("升级遗留项需要提供来源与条目标识")
	}
	var payloadRaw []byte
	if in.Payload == nil {
		payloadRaw = []byte("{}")
	} else if raw, ok := in.Payload.(json.RawMessage); ok && len(raw) > 0 {
		payloadRaw = raw
	} else {
		var err error
		payloadRaw, err = json.Marshal(in.Payload)
		if err != nil {
			return err
		}
	}
	var existingID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM upgrade_leftovers
 WHERE category=$1 AND source=$2 AND item_key=$3
 ORDER BY id ASC LIMIT 1`, category, source, itemKey).Scan(&existingID)
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE upgrade_leftovers
 SET migration=$2, environment_id=$3, reason=$4, payload=$5::jsonb
 WHERE id=$1`, existingID, in.Migration, strings.TrimSpace(in.EnvironmentID), reason, string(payloadRaw))
		return err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO upgrade_leftovers(migration, category, environment_id, source, item_key, reason, payload)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb)`,
		in.Migration, category, strings.TrimSpace(in.EnvironmentID), source, itemKey, reason, string(payloadRaw))
	return err
}

// ListLeftovers queries upgrade_leftovers with cursor pagination and unresolved summary counts.
func ListLeftovers(ctx context.Context, db *sql.DB, f LeftoverFilter) (LeftoverListResponse, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	out := LeftoverListResponse{
		Items:          []LeftoverItem{},
		CategoryCounts: map[string]int{},
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	catRows, err := tx.QueryContext(ctx, `SELECT COALESCE(NULLIF(category,''), 'general'), count(*)
 FROM upgrade_leftovers
 WHERE resolved_at IS NULL
 GROUP BY 1`)
	if err != nil {
		return out, err
	}
	for catRows.Next() {
		var cat string
		var cnt int
		if err := catRows.Scan(&cat, &cnt); err != nil {
			catRows.Close()
			return out, err
		}
		out.CategoryCounts[cat] = cnt
		out.UnresolvedCount += int64(cnt)
	}
	if err := catRows.Err(); err != nil {
		catRows.Close()
		return out, err
	}
	catRows.Close()

	args := []any{}
	conds := []string{}
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if !f.IncludeResolved {
		conds = append(conds, "resolved_at IS NULL")
	}
	if cat := strings.TrimSpace(f.Category); cat != "" {
		conds = append(conds, "COALESCE(NULLIF(category,''), 'general') = "+addArg(cat))
	}
	if env := strings.TrimSpace(f.EnvironmentID); env != "" {
		conds = append(conds, "environment_id = "+addArg(env))
	}
	if f.Before > 0 {
		conds = append(conds, "id < "+addArg(f.Before))
	}
	whereClause := ""
	if len(conds) > 0 {
		whereClause = " WHERE " + strings.Join(conds, " AND ")
	}
	limitArg := addArg(limit + 1)
	query := `SELECT id, migration, category, environment_id, source, item_key, reason, payload, recorded_at, resolved_at, resolved_by, resolution_note
 FROM upgrade_leftovers` + whereClause + ` ORDER BY id DESC LIMIT ` + limitArg

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var it LeftoverItem
		var resolvedAt sql.NullTime
		var payload []byte
		if err := rows.Scan(&it.ID, &it.Migration, &it.Category, &it.EnvironmentID, &it.Source, &it.ItemKey, &it.Reason, &payload, &it.RecordedAt, &resolvedAt, &it.ResolvedBy, &it.ResolutionNote); err != nil {
			return out, err
		}
		if len(payload) == 0 {
			payload = []byte("{}")
		}
		it.Payload = json.RawMessage(payload)
		if resolvedAt.Valid {
			t := resolvedAt.Time
			it.ResolvedAt = &t
		}
		out.Items = append(out.Items, it)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) > limit {
		out.HasMore = true
		out.Items = out.Items[:limit]
		out.NextCursor = out.Items[len(out.Items)-1].ID
	}
	return out, nil
}

// ResolveLeftoverTx marks an upgrade leftover item as resolved and writes a signed platform audit entry inside tx.
func ResolveLeftoverTx(ctx context.Context, tx *sql.Tx, id int64, actor httpx.Actor, note string) (LeftoverItem, error) {
	var it LeftoverItem
	var resolvedAt sql.NullTime
	var payload []byte
	err := tx.QueryRowContext(ctx, `SELECT id, migration, category, environment_id, source, item_key, reason, payload, recorded_at, resolved_at, resolved_by, resolution_note
 FROM upgrade_leftovers WHERE id=$1 FOR UPDATE`, id).
		Scan(&it.ID, &it.Migration, &it.Category, &it.EnvironmentID, &it.Source, &it.ItemKey, &it.Reason, &payload, &it.RecordedAt, &resolvedAt, &it.ResolvedBy, &it.ResolutionNote)
	if errors.Is(err, sql.ErrNoRows) {
		return it, &httpx.ReleaseError{Status: http.StatusNotFound, Message: "升级遗留记录不存在"}
	}
	if err != nil {
		return it, err
	}
	if resolvedAt.Valid {
		return it, &httpx.ReleaseError{Status: http.StatusConflict, Message: "该升级遗留记录已标记为已处理"}
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 1000 {
		return it, &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: "处理说明不能超过 1000 字"}
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `UPDATE upgrade_leftovers SET resolved_at=$2, resolved_by=$3, resolution_note=$4 WHERE id=$1`,
		id, now, actor.ID, note); err != nil {
		return it, err
	}
	it.ResolvedAt = &now
	it.ResolvedBy = actor.ID
	it.ResolutionNote = note
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	it.Payload = json.RawMessage(payload)

	if err := audit.RecordPlatform(ctx, tx, audit.Event{
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       "system.upgrade.leftover.resolve",
		ResourceType: "upgrade_leftover",
		ResourceID:   strconv.FormatInt(id, 10),
		Outcome:      "success",
		Detail: map[string]any{
			"category":      it.Category,
			"environmentId": it.EnvironmentID,
			"source":        it.Source,
			"itemKey":       it.ItemKey,
			"note":          note,
		},
	}); err != nil {
		return it, err
	}
	return it, nil
}

// LeftoverAPI exposes /api/v1/system/upgrade-leftovers endpoints.
type LeftoverAPI struct {
	DB               *sql.DB
	Routes           *httpx.RouteRegistry
	Actor            func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	RegisterDeclared func(*http.ServeMux, httpx.RouteSpec, http.HandlerFunc)
}

func (a LeftoverAPI) RegisterRoutes(m *http.ServeMux) {
	a.RegisterDeclared(m, httpx.RouteSpec{
		Method:     "GET",
		Pattern:    "/system/upgrade-leftovers",
		Permission: perm.PermSystemUpgradeExecute,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "获取平台升级遗留事项列表",
	}, a.handleList)
	a.RegisterDeclared(m, httpx.RouteSpec{
		Method:     "POST",
		Pattern:    "/system/upgrade-leftovers/{id}/resolve",
		Permission: perm.PermSystemUpgradeExecute,
		Scope:      httpx.ScopePlatform,
		Tag:        "system",
		Summary:    "标记平台升级遗留事项为已处理",
		Request:    UpgradeLeftoverResolveRequest{},
	}, a.handleResolve)
}

func (a LeftoverAPI) handleList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if _, ok := a.Actor(w, r); !ok {
		return
	}
	q := r.URL.Query()
	var before int64
	if raw := strings.TrimSpace(q.Get("before")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			httpx.FailField(w, "before", "游标 before 参数无效")
			return
		}
		before = v
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200 {
			httpx.FailField(w, "limit", "limit 参数必须在 1 至 200 之间")
			return
		}
		limit = v
	}
	includeResolved := strings.EqualFold(strings.TrimSpace(q.Get("includeResolved")), "true") || strings.TrimSpace(q.Get("includeResolved")) == "1"
	resp, err := ListLeftovers(r.Context(), a.DB, LeftoverFilter{
		Category:        q.Get("category"),
		EnvironmentID:   q.Get("environmentId"),
		IncludeResolved: includeResolved,
		Before:          before,
		Limit:           limit,
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (a LeftoverAPI) handleResolve(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.Actor(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "无效的升级遗留记录编号")
		return
	}
	var req UpgradeLeftoverResolveRequest
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			httpx.Fail(w, http.StatusUnprocessableEntity, "请求体 JSON 无效")
			return
		}
	}
	if utf8.RuneCountInString(strings.TrimSpace(req.Note)) > 1000 {
		httpx.FailField(w, "note", "处理说明不能超过 1000 字")
		return
	}
	tx, err := a.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	item, err := ResolveLeftoverTx(r.Context(), tx, id, actor, req.Note)
	if err != nil {
		var relErr *httpx.ReleaseError
		if errors.As(err, &relErr) {
			httpx.Fail(w, relErr.Status, relErr.Message)
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}
