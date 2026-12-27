package masterdata

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// DeleteDeps wires the environment/control DB handles and audit callback for
// DELETE /api/v1/environments/{project}/master-data/{id}.
type DeleteDeps struct {
	ControlDB   *sql.DB
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB   func(context.Context, string) (*sql.DB, string, error)
	RecordAudit func(ctx context.Context, envID string, actor httpx.Actor, action, resourceID string, detail map[string]any)
}

// ReferenceCounts summarizes full-table references blocking deletion of a
// master-data node.
type ReferenceCounts struct {
	Children int
	Hosts    int
	Rules    int
}

func (c ReferenceCounts) TotalRefs() int {
	return c.Hosts + c.Rules
}

func (c ReferenceCounts) Blocked() bool {
	return c.Children > 0 || c.Hosts > 0 || c.Rules > 0
}

type nodeLookupKey struct {
	Idx       int      `json:"idx"`
	ID        string   `json:"id"`
	IDKeys    []string `json:"id_keys"`
	MatchVals []string `json:"match_vals"`
}

func trimmedStringField(doc map[string]any, key string) string {
	if doc == nil {
		return ""
	}
	s, ok := doc[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func extractNodeKeys(id string, doc map[string]any) (idKeys, matchVals []string) {
	addUnique := func(dst *[]string, seen map[string]bool, raw string) {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		*dst = append(*dst, v)
	}
	seenID := map[string]bool{}
	seenVal := map[string]bool{}

	sourceID := trimmedStringField(doc, "sourceId")
	code := trimmedStringField(doc, "code")
	var objCode string
	if obj, ok := doc["sourceObj"].(map[string]any); ok {
		objCode = trimmedStringField(obj, "data")
	}

	addUnique(&idKeys, seenID, id)
	addUnique(&idKeys, seenID, sourceID)

	addUnique(&matchVals, seenVal, id)
	addUnique(&matchVals, seenVal, sourceID)
	addUnique(&matchVals, seenVal, code)
	addUnique(&matchVals, seenVal, objCode)
	return idKeys, matchVals
}

func isSystemMasterDataDoc(doc map[string]any) bool {
	return trimmedStringField(doc, "appId") == "cmdb_system" || trimmedStringField(doc, "appid") == "cmdb_system"
}

type sqlQueryRower interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func regclassExists(ctx context.Context, q sqlQueryRower, name string) bool {
	if q == nil {
		return false
	}
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func batchCountReferences(
	ctx context.Context,
	envQ sqlQueryRower,
	controlDB *sql.DB,
	envID, appID string,
	targets []nodeLookupKey,
) ([]ReferenceCounts, error) {
	counts := make([]ReferenceCounts, len(targets))
	if len(targets) == 0 || envQ == nil {
		return counts, nil
	}
	payloadRaw, err := json.Marshal(targets)
	if err != nil {
		return nil, err
	}
	payload := string(payloadRaw)

	// 1. Direct visible children across full config_master_data (not limited to page 1).
	childSQL := `WITH targets AS (
		SELECT idx, id, ARRAY(SELECT jsonb_array_elements_text(id_keys)) AS id_keys
		FROM jsonb_to_recordset($3::jsonb) AS t(idx int, id text, id_keys jsonb)
	)
	SELECT t.idx, COUNT(c.id)::int
	FROM targets t
	LEFT JOIN config_master_data c
	  ON ` + visibleScopeSQL("c") + `
	 AND c.id <> t.id
	 AND (
	   (jsonb_typeof(c.payload->'sourceParentId')='string' AND btrim(c.payload->>'sourceParentId') = ANY(t.id_keys))
	   OR (jsonb_typeof(c.payload->'parentId')='string' AND btrim(c.payload->>'parentId') = ANY(t.id_keys))
	 )
	GROUP BY t.idx`
	rows, err := envQ.QueryContext(ctx, childSQL, appID, envID, payload)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var idx, n int
		if err := rows.Scan(&idx, &n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if idx >= 0 && idx < len(counts) {
			counts[idx].Children = n
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. CMDB hosts referencing any target node across the full environment table.
	if regclassExists(ctx, envQ, "cmdb_instances") {
		hostSQL := `WITH targets AS (
			SELECT
				idx,
				ARRAY(SELECT jsonb_array_elements_text(id_keys)) AS id_keys,
				ARRAY(SELECT jsonb_array_elements_text(match_vals)) AS match_vals
			FROM jsonb_to_recordset($3::jsonb) AS t(idx int, id_keys jsonb, match_vals jsonb)
		)
		SELECT t.idx, COUNT(h.id)::int
		FROM targets t
		LEFT JOIN cmdb_instances h
		  ON h.kind = 'cmdb_host_t'
		 AND ` + visibleScopeSQL("h") + `
		 AND (
		   (jsonb_typeof(h.payload->'group_id')='string' AND btrim(h.payload->>'group_id') = ANY(t.id_keys))
		   OR (jsonb_typeof(h.payload->'enterprise_id')='string' AND btrim(h.payload->>'enterprise_id') = ANY(t.id_keys))
		   OR (jsonb_typeof(h.payload->'region_id')='string' AND btrim(h.payload->>'region_id') = ANY(t.id_keys))
		   OR (jsonb_typeof(h.payload->'security_area_id')='string' AND btrim(h.payload->>'security_area_id') = ANY(t.id_keys))
		   OR (jsonb_typeof(h.payload->'security_area')='string' AND btrim(h.payload->>'security_area') = ANY(t.id_keys))
		   OR (
		     COALESCE(CASE WHEN jsonb_typeof(h.payload->'region_id')='string' THEN btrim(h.payload->>'region_id') ELSE '' END, '') = ''
		     AND jsonb_typeof(h.payload->'region_code')='string'
		     AND btrim(h.payload->>'region_code') = ANY(t.match_vals)
		   )
		   OR (
		     COALESCE(CASE WHEN jsonb_typeof(h.payload->'security_area_id')='string' THEN btrim(h.payload->>'security_area_id') ELSE '' END, '') = ''
		     AND (
		       (jsonb_typeof(h.payload->'security_area_code')='string' AND btrim(h.payload->>'security_area_code') = ANY(t.match_vals))
		       OR (jsonb_typeof(h.payload->'security_area')='string' AND btrim(h.payload->>'security_area') = ANY(t.match_vals))
		     )
		   )
		 )
		GROUP BY t.idx`
		hrows, err := envQ.QueryContext(ctx, hostSQL, appID, envID, payload)
		if err != nil {
			return nil, err
		}
		for hrows.Next() {
			var idx, n int
			if err := hrows.Scan(&idx, &n); err != nil {
				_ = hrows.Close()
				return nil, err
			}
			if idx >= 0 && idx < len(counts) {
				counts[idx].Hosts = n
			}
		}
		if err := hrows.Close(); err != nil {
			return nil, err
		}
		if err := hrows.Err(); err != nil {
			return nil, err
		}
	}

	// 3. Region rules referencing any target node by ID, sourceId, or code.
	var ruleQ sqlQueryRower
	if regclassExists(ctx, envQ, "cmdb_region_rules") {
		ruleQ = envQ
	} else if controlDB != nil && regclassExists(ctx, controlDB, "cmdb_region_rules") {
		ruleQ = controlDB
	}
	if ruleQ != nil {
		ruleSQL := `WITH targets AS (
			SELECT idx, ARRAY(SELECT jsonb_array_elements_text(match_vals)) AS match_vals
			FROM jsonb_to_recordset($2::jsonb) AS t(idx int, match_vals jsonb)
		)
		SELECT t.idx, COUNT(r.id)::int
		FROM targets t
		LEFT JOIN cmdb_region_rules r
		  ON r.project_id = $1
		 AND (
		   btrim(r.target_region) = ANY(t.match_vals)
		   OR btrim(r.target_security_zone) = ANY(t.match_vals)
		 )
		GROUP BY t.idx`
		rrows, err := ruleQ.QueryContext(ctx, ruleSQL, envID, payload)
		if err != nil {
			return nil, err
		}
		for rrows.Next() {
			var idx, n int
			if err := rrows.Scan(&idx, &n); err != nil {
				_ = rrows.Close()
				return nil, err
			}
			if idx >= 0 && idx < len(counts) {
				counts[idx].Rules = n
			}
		}
		if err := rrows.Close(); err != nil {
			return nil, err
		}
		if err := rrows.Err(); err != nil {
			return nil, err
		}
	}

	return counts, nil
}

func verifyDeleteCredential(r *http.Request, tx *sql.Tx, actorID string) error {
	ctx := r.Context()
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		var n int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user'
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), actorID).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "会话已失效，请重新登录"}
		}
		return err
	}
	if c, e := r.Cookie(httpx.SessionCookieName); e == nil && strings.TrimSpace(c.Value) != "" {
		var n int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM iam_sessions WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
 AND last_seen_at>clock_timestamp()-(COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, store.TokenDigest(c.Value), actorID).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "会话已失效，请重新登录"}
		}
		return err
	}
	return nil
}

func recheckDeleteAuthority(r *http.Request, envTx *sql.Tx, controlDB *sql.DB, envID string, actor httpx.Actor) error {
	if actor.ID == "" {
		return nil
	}
	ctx := r.Context()
	denied := &httpx.ReleaseError{Status: http.StatusForbidden, Message: "无权删除基础数据节点"}
	if regclassExists(ctx, envTx, "projects") && regclassExists(ctx, envTx, "iam_users") {
		if err := store.AuthorizeChange(ctx, envTx, envID, actor.ID, "operator", denied); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return denied
			}
			return err
		}
		return verifyDeleteCredential(r, envTx, actor.ID)
	}
	if controlDB != nil && regclassExists(ctx, controlDB, "projects") && regclassExists(ctx, controlDB, "iam_users") {
		ctxTx, err := controlDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer ctxTx.Rollback()
		if err := store.AuthorizeChange(ctx, ctxTx, envID, actor.ID, "operator", denied); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return denied
			}
			return err
		}
		return verifyDeleteCredential(r, ctxTx, actor.ID)
	}
	return nil
}

// ServeDelete enforces ownership, built-in protection, live authorization,
// full-table child checks, CMDB host references, and region-rule references
// before deleting a master-data node.
func ServeDelete(w http.ResponseWriter, r *http.Request, deps DeleteDeps) {
	actor, ok := deps.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.PathValue("project"))
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || !isValidPGText(id) {
		httpx.Fail(w, http.StatusNotFound, "基础数据节点不存在")
		return
	}
	ctx := r.Context()
	envDB, appID, err := deps.OpenEnvDB(ctx, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !tableExists(ctx, envDB) {
		httpx.Fail(w, http.StatusNotFound, "基础数据节点不存在")
		return
	}
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	if err := recheckDeleteAuthority(r, tx, deps.ControlDB, envID, actor); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema()||':master_data',0))`); err != nil {
		httpx.InternalError(w, err)
		return
	}

	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT m.payload FROM config_master_data m WHERE m.id=$3 AND `+visibleScopeSQL("m")+` FOR UPDATE`, appID, envID, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "基础数据节点不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	if isSystemMasterDataDoc(doc) {
		httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, "内置基础数据节点不允许删除", map[string]any{
			"reason": "builtin",
		})
		return
	}

	idKeys, matchVals := extractNodeKeys(id, doc)
	// Lock matching region-rule rows in share mode when visible on tx to guard against
	// concurrent writes referencing this node.
	if regclassExists(ctx, tx, "cmdb_region_rules") {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM cmdb_region_rules WHERE project_id=$1 AND (btrim(target_region)=ANY($2::text[]) OR btrim(target_security_zone)=ANY($2::text[])) FOR SHARE`, envID, pq.Array(matchVals)); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	allCounts, err := batchCountReferences(ctx, tx, deps.ControlDB, envID, appID, []nodeLookupKey{{
		Idx:       0,
		ID:        id,
		IDKeys:    idKeys,
		MatchVals: matchVals,
	}})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	c := allCounts[0]
	if c.Blocked() {
		parts := make([]string, 0, 3)
		if c.Children > 0 {
			parts = append(parts, fmt.Sprintf("%d 个子节点", c.Children))
		}
		if c.Hosts > 0 {
			parts = append(parts, fmt.Sprintf("%d 台主机", c.Hosts))
		}
		if c.Rules > 0 {
			parts = append(parts, fmt.Sprintf("%d 条区域规则", c.Rules))
		}
		httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict,
			"基础数据节点仍被引用（"+strings.Join(parts, "、")+"），无法删除",
			map[string]any{
				"childCount":     c.Children,
				"hostCount":      c.Hosts,
				"ruleCount":      c.Rules,
				"referenceCount": c.TotalRefs(),
			})
		return
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM config_master_data WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "基础数据节点不存在")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if deps.RecordAudit != nil {
		deps.RecordAudit(ctx, envID, actor, "config.master_data.delete", id, map[string]any{
			"sourceType": trimmedStringField(doc, "sourceType"),
			"sourceName": trimmedStringField(doc, "sourceName"),
		})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
