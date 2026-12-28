package host

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/envapi"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// 主机使用登记只有使用中和已归还两种状态，每台主机最多一条生效记录。
type HostUsage struct {
	ID        string    `json:"id" label:"使用登记编号" desc:"登记记录的唯一编号"`
	HostID    string    `json:"hostId" label:"主机编号" desc:"当前环境中占用的主机"`
	HostName  string    `json:"hostName" label:"登记时的主机名" desc:"登记时保存的主机名称"`
	UserID    string    `json:"userId" label:"使用人编号" desc:"发起登记的登录账号编号"`
	UserName  string    `json:"userName" label:"使用人姓名" desc:"登记账号的显示名称，代归还时保持不变"`
	Purpose   string    `json:"purpose" label:"使用用途" desc:"登记时填写的主机用途"`
	State     string    `json:"state" label:"登记状态" enum:"assigned,returned" desc:"assigned 表示使用中，returned 表示已归还"`
	Revision  int       `json:"revision" label:"修订版本" desc:"登记时为 1，归还后为 2"`
	Reason    string    `json:"reason" label:"归还说明" desc:"归还时填写的说明，使用中为空"`
	CreatedAt time.Time `json:"createdAt" label:"登记时间" desc:"首次登记使用的时间"`
	UpdatedAt time.Time `json:"updatedAt" label:"更新时间" desc:"最近一次登记或归还时间"`
}

const (
	usageQuery = `SELECT r.id,r.host_id,r.host_name,r.user_id,u.name,r.purpose,r.state,r.revision,r.reason,r.created_at,r.updated_at
 FROM cmdb_host_usages r JOIN iam_users u ON u.id=r.user_id WHERE r.environment_id=$1 AND `
	usageReturning = ` RETURNING id,host_id,host_name,user_id,(SELECT name FROM iam_users WHERE id=cmdb_host_usages.user_id),
 purpose,state,revision,reason,created_at,updated_at`
)

func scanUsage(row interface{ Scan(...any) error }) (HostUsage, error) {
	var v HostUsage
	err := row.Scan(&v.ID, &v.HostID, &v.HostName, &v.UserID, &v.UserName, &v.Purpose, &v.State, &v.Revision, &v.Reason, &v.CreatedAt, &v.UpdatedAt)
	return v, err
}

func usageRows(ctx context.Context, q catalog.Reader, where string, args ...any) ([]HostUsage, error) {
	rows, err := q.QueryContext(ctx, usageQuery+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []HostUsage{}
	for rows.Next() {
		v, err := scanUsage(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func loadOpenUsage(ctx context.Context, q catalog.Reader, env string, ids []string) (map[string]*HostUsage, error) {
	items, err := usageRows(ctx, q, `r.state='assigned' AND ($2::text[] IS NULL OR r.host_id=ANY($2))`, env, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	out := make(map[string]*HostUsage, len(items))
	for i := range items {
		out[items[i].HostID] = &items[i]
	}
	return out, nil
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
	items, err := usageRows(r.Context(), scope.DB, `r.host_id=$2 ORDER BY r.updated_at DESC,r.id`, scope.Env, host.Str("id"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, HostUsageList{Items: items})
}

// HostUsageList 是一台主机的使用登记，最近的在前。
type HostUsageList struct {
	Items []HostUsage `json:"items" label:"使用登记" desc:"含已归还的记录"`
}

// 登记、归还和审计随幂等结果一起提交，重试不会重复写入。
func (a API) changeUsage(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	if len(r.Header.Values(httpx.IdempotencyKeyHeader)) > 1 {
		httpx.Fail(w, http.StatusBadRequest, "请只提供一个幂等键")
		return
	}
	httpx.AtomicIdempotency(scope.DB, func(*http.Request) string { return scope.Actor.ID }, func(w http.ResponseWriter, r *http.Request, tx *sql.Tx) {
		id := r.PathValue("usageId")
		body, ok := httpx.ReadJSONObject(w, r, maxBodyBytes, id != "")
		if !ok {
			return
		}
		field, label, status := "purpose", "使用用途", http.StatusCreated
		if id != "" {
			field, label, status = "reason", "归还原因", http.StatusOK
		}
		raw, _ := body.Text(field, label+"必须为字符串")
		if !httpx.ChangeReason(raw) {
			body.Reject(field, label+"不能超过 2400 字节，也不能含空字符")
		}
		text := strings.TrimSpace(raw)
		if text == "" && !body.Bad(field) {
			if id == "" {
				body.Reject(field, "请填写主机使用用途")
			} else {
				text = "归还主机使用登记"
			}
		}
		body.Only(field)
		if !body.OK(w) {
			return
		}
		if err := admit(r, tx, scope); err != nil {
			httpx.StoreError(w, err)
			return
		}
		record, err := saveUsage(r.Context(), tx, scope, r.PathValue("hostId"), id, text)
		if err != nil {
			httpx.StoreError(w, err)
			return
		}
		httpx.WriteJSON(w, status, record)
	})(w, r)
}

func saveUsage(ctx context.Context, tx *sql.Tx, scope envapi.Scope, hostID, id, text string) (HostUsage, error) {
	var record HostUsage
	host, err := HostRecord(ctx, tx, scope.App, hostID)
	if err != nil {
		return record, err
	}
	gone := httpx.ReleaseConflict("主机使用记录不存在或已归还")
	if host == nil || host.Str("id") != hostID {
		if id != "" {
			return record, gone
		}
		return record, &httpx.ReleaseError{Status: http.StatusNotFound, Message: missingHost}
	}
	action, field := "cmdb.host.usage.register", "purpose"
	if id == "" {
		if catalog.IsHostDocRetired(host) {
			return record, httpx.ReleaseConflict("已退役主机不能登记使用")
		}
		record, err = scanUsage(tx.QueryRowContext(ctx, `INSERT INTO cmdb_host_usages(environment_id,id,host_id,host_name,user_id,purpose,state,actor)
 VALUES($1,$2,$3,$4,$5,$6,'assigned',$5)
 ON CONFLICT (environment_id,host_id) WHERE state='assigned' DO NOTHING`+usageReturning,
			scope.Env, store.UID(), hostID, host.Str("host_name"), scope.Actor.ID, text))
		if errors.Is(err, sql.ErrNoRows) {
			return record, httpx.ReleaseConflict("主机仍有未归还的使用登记")
		}
	} else {
		action, field = "cmdb.host.usage.return", "reason"
		record, err = scanUsage(tx.QueryRowContext(ctx, `UPDATE cmdb_host_usages SET state='returned',actor=$3,reason=$4,revision=revision+1,updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND host_id=$5 AND state='assigned'`+usageReturning, scope.Env, id, scope.Actor.ID, text, hostID))
		if errors.Is(err, sql.ErrNoRows) {
			return record, gone
		}
	}
	if err != nil {
		return record, err
	}
	return record, audit.RecordEnv(ctx, tx, audit.Event{ProjectID: scope.Env, ActorID: scope.Actor.ID, ActorName: scope.Actor.Name, Action: action,
		ResourceType: "host", ResourceID: record.ID, Outcome: "success", Detail: map[string]any{"hostId": hostID, field: text, "revision": record.Revision}})
}
