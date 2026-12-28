package host

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// HostReqView represents a resource request attached to a host asset.
type HostReqView struct {
	ID            string    `json:"id" label:"使用登记编号" desc:"主机使用登记记录唯一标识"`
	AssetID       string    `json:"assetId" label:"主机编号" desc:"关联的主机资产编号"`
	AssetName     string    `json:"assetName" label:"主机名" desc:"关联的主机名称"`
	Requester     string    `json:"requester" label:"登记人编号" desc:"发起登记的用户账号编号"`
	RequesterName string    `json:"requesterName" label:"登记人姓名" desc:"发起登记的用户显示名称"`
	Purpose       string    `json:"purpose" label:"使用用途" desc:"主机使用用途说明"`
	State         string    `json:"state" label:"登记状态" desc:"使用登记状态（assigned、returned 及历史兼容状态）"`
	Revision      int       `json:"revision" label:"修订版本" desc:"使用登记记录版本号"`
	Reason        string    `json:"reason" label:"说明与审计依据" desc:"使用人、用途、到期时间或归还说明"`
	CreatedAt     time.Time `json:"createdAt" label:"创建时间" desc:"登记记录创建时间"`
	UpdatedAt     time.Time `json:"updatedAt" label:"更新时间" desc:"登记记录最近更新时间"`
}

const (
	usageQuery = `SELECT r.id,r.asset_id,coalesce(nullif(r.asset_name,''),r.asset_id),r.requester,coalesce(u.name,r.requester),
 r.purpose,r.state,r.revision,r.reason,r.created_at,r.updated_at
 FROM approval_resource_requests r LEFT JOIN iam_users u ON u.id=r.requester WHERE r.environment_id=$1 AND `
	usageReturning = ` RETURNING id,asset_id,asset_name,requester,requester,purpose,state,revision,reason,created_at,updated_at`
)

func scanUsage(row interface{ Scan(...any) error }) (HostReqView, error) {
	var v HostReqView
	err := row.Scan(&v.ID, &v.AssetID, &v.AssetName, &v.Requester, &v.RequesterName, &v.Purpose, &v.State, &v.Revision, &v.Reason, &v.CreatedAt, &v.UpdatedAt)
	return v, err
}

func usageRows(ctx context.Context, q catalog.Reader, where string, args ...any) ([]HostReqView, error) {
	rows, err := q.QueryContext(ctx, usageQuery+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []HostReqView{}
	for rows.Next() {
		v, err := scanUsage(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

// loadOpenUsage 按主机编号给出没归还的使用登记；一台主机有几条时取已生效的那条。
func loadOpenUsage(ctx context.Context, q catalog.Reader, env string) (map[string]*HostReqView, error) {
	items, err := usageRows(ctx, q, `r.state IN ('requested','assigned') ORDER BY (r.state='assigned') DESC,r.updated_at DESC,r.id`, env)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*HostReqView, len(items))
	for i := range items {
		if out[items[i].AssetID] == nil {
			out[items[i].AssetID] = &items[i]
		}
	}
	return out, nil
}

// assetIDs 是使用登记里可能写着的主机编号。旧台账迁过来的主机还带着原来的编号。
func assetIDs(host catalog.Doc) []string {
	ids := []string{host.Str("id")}
	if native := host.Str("native_asset_id"); native != "" && native != ids[0] {
		ids = append(ids, native)
	}
	return ids
}

func (a API) listUsage(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	host, err := HostRecord(r.Context(), scope.DB, scope.App, r.PathValue("hostId"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if host == nil {
		httpx.Fail(w, http.StatusNotFound, missingHost)
		return
	}
	items, err := usageRows(r.Context(), scope.DB, `r.asset_id=ANY($2::text[]) ORDER BY r.updated_at DESC,r.id`, scope.Env, pq.Array(assetIDs(host)))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, HostUsageList{Items: items})
}

// HostUsageList 是一台主机的使用登记，最近的在前。
type HostUsageList struct {
	Items []HostReqView `json:"items" label:"使用登记" desc:"含已归还的记录"`
}

// usageChange 是一次登记或者归还。request 为空时是登记。
type usageChange struct {
	envapi.Scope
	host, request string
	in            CreateHostUsageRequest
	reason        string // 归还原因
}

func readUsageText(body *httpx.JSONObject, field, label string, limit int) string {
	text, _ := body.Text(field, label+"必须为字符串")
	if len(text) > limit || strings.ContainsAny(text, "\r\n\x00") {
		body.Reject(field, fmt.Sprintf("%s格式无效或长度超过 %d 字符", label, limit))
	}
	return strings.TrimSpace(text)
}

func readUsageReason(body *httpx.JSONObject, field, label string) string {
	text, _ := body.Text(field, label+"必须为字符串")
	if !httpx.ChangeReason(text) {
		body.Reject(field, "主机"+label+"不能超过 2400 字节，也不能含空字符")
	}
	return strings.TrimSpace(text)
}

func (c *usageChange) readStart(w http.ResponseWriter, r *http.Request) bool {
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, false)
	if !ok {
		return false
	}
	purpose, reason := readUsageReason(body, "purpose", "使用用途"), ""
	// 页面把用途和依据填成一样的，内容不对时只说一次。
	first, _ := body.Value("purpose")
	if second, _ := body.Value("reason"); !body.Bad("purpose") || !bytes.Equal(first, second) {
		reason = readUsageReason(body, "reason", "使用依据")
	}
	if purpose == "" && reason == "" && !body.Bad("purpose") && !body.Bad("reason") {
		body.Reject("purpose", "请填写主机使用用途或依据")
	}
	c.in = CreateHostUsageRequest{
		User:      readUsageText(body, "user", "使用人", maxReference),
		ExpiresAt: readUsageText(body, "expiresAt", "预计到期时间", maxExpiry),
		Purpose:   purpose, Reason: reason,
	}
	if purpose == "" {
		c.in.Purpose = reason
	}
	body.Only("user", "purpose", "expiresAt", "reason")
	return body.OK(w)
}

func (c *usageChange) readEnd(w http.ResponseWriter, r *http.Request) bool {
	body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, true)
	if !ok {
		return false
	}
	text, _ := body.Text("reason", "归还原因必须为字符串")
	if !httpx.ChangeReason(text) {
		body.Reject("reason", "归还原因长度不能超过 2400 字节且不能包含非法控制字符")
	}
	if c.reason = strings.TrimSpace(text); c.reason == "" {
		c.reason = "归还主机使用登记"
	}
	body.Only("reason")
	return body.OK(w)
}

func (a API) startUsage(w http.ResponseWriter, r *http.Request) {
	a.changeUsage(w, r, http.StatusCreated, (*usageChange).readStart)
}

func (a API) endUsage(w http.ResponseWriter, r *http.Request) {
	a.changeUsage(w, r, http.StatusOK, (*usageChange).readEnd)
}

// changeUsage 登记或归还。带了幂等键时，响应、登记和审计写在同一个事务里，
// 重试拿到的就是第一次的结果；不带键的旧调用照旧。
func (a API) changeUsage(w http.ResponseWriter, r *http.Request, status int, read func(*usageChange, http.ResponseWriter, *http.Request) bool) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	run := func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, commit func() error) {
		change := usageChange{Scope: scope, host: strings.TrimSpace(r.PathValue("hostId")), request: strings.TrimSpace(r.PathValue("requestId"))}
		if !read(&change, w, r) {
			return
		}
		// 能不能登记要在锁里判断：退役和删除拿的是同一把锁。
		err := admit(r, tx, scope)
		var record HostReqView
		if err == nil {
			record, err = change.save(r.Context(), tx)
		}
		if err == nil {
			err = commit()
		}
		if err != nil {
			httpx.StoreError(w, err)
			return
		}
		httpx.WriteJSON(w, status, record)
	}
	keys := r.Header.Values(httpx.IdempotencyKeyHeader)
	if len(keys) > 1 {
		httpx.Fail(w, http.StatusBadRequest, "请只提供一个幂等键")
		return
	}
	if len(keys) == 1 {
		httpx.AtomicIdempotency(scope.DB, func(*http.Request) string { return scope.Actor.ID }, func(w http.ResponseWriter, r *http.Request, tx *sql.Tx) {
			run(w, r, tx, func() error { return nil })
		})(w, r)
		return
	}
	tx, err := scope.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	run(w, r, tx, tx.Commit)
}

func (c usageChange) save(ctx context.Context, tx *sql.Tx) (HostReqView, error) {
	gone := httpx.ReleaseConflict("主机使用记录不存在或已归还")
	host, err := HostRecord(ctx, tx, c.App, c.host)
	if err != nil {
		return HostReqView{}, err
	}
	if host == nil || host.Str("id") != c.host {
		if c.request != "" {
			return HostReqView{}, gone
		}
		return HostReqView{}, &httpx.ReleaseError{Status: http.StatusNotFound, Message: missingHost}
	}
	action, detail := "cmdb.host.usage.return", map[string]any{"hostId": c.host, "reason": c.reason}
	var record HostReqView
	if c.request == "" {
		action = "cmdb.host.usage.register"
		detail = map[string]any{"hostId": c.host, "user": c.in.User, "purpose": c.in.Purpose, "expiresAt": c.in.ExpiresAt}
		record, err = c.start(ctx, tx, host)
	} else {
		record, err = scanUsage(tx.QueryRowContext(ctx, `UPDATE approval_resource_requests SET state=CASE state WHEN 'requested' THEN 'withdrawn' ELSE 'returned' END,actor=$3,reason=$4,revision=revision+1,updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND asset_id=ANY($5::text[]) AND state IN ('requested','assigned')`+usageReturning, c.Env, c.request, c.Actor.ID, c.reason, pq.Array(assetIDs(host))))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return record, gone
	}
	if err != nil {
		return record, err
	}
	// 归还的可能是另一个人，姓名始终是当初登记的人。
	if err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT name FROM iam_users WHERE id=$1),$1)`, record.Requester).Scan(&record.RequesterName); err != nil {
		return record, err
	}
	detail["revision"] = record.Revision
	return record, audit.RecordEnv(ctx, tx, audit.Event{ProjectID: c.Env, ActorID: c.Actor.ID, ActorName: c.Actor.Name, Action: action,
		ResourceType: "host", ResourceID: record.ID, Outcome: "success", Detail: detail})
}

func (c usageChange) start(ctx context.Context, tx *sql.Tx, host catalog.Doc) (HostReqView, error) {
	if catalog.IsHostDocRetired(host) {
		return HostReqView{}, httpx.ReleaseConflict("已退役主机不能登记使用")
	}
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_resource_requests
 WHERE environment_id=$1 AND asset_id=ANY($2::text[]) AND state IN ('requested','assigned'))`, c.Env, pq.Array(assetIDs(host))).Scan(&used); err != nil {
		return HostReqView{}, err
	}
	if used {
		return HostReqView{}, httpx.ReleaseConflict("主机仍有未结的使用记录")
	}
	reason := c.in.Purpose
	if c.in.User != "" {
		reason = "使用人：" + c.in.User + "；用途：" + reason
	}
	if c.in.ExpiresAt != "" {
		reason += "；到期时间：" + c.in.ExpiresAt
	}
	return scanUsage(tx.QueryRowContext(ctx, `INSERT INTO approval_resource_requests(environment_id,id,asset_id,asset_name,requester,purpose,state,actor,reason)
 VALUES($1,$2,$3,$4,$5,$6,'assigned',$5,$7)`+usageReturning, c.Env, store.UID(), c.host, host.Str("host_name"), c.Actor.ID, c.in.Purpose, reason))
}
