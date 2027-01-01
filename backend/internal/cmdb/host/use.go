package host

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

// HostUse 是一次使用登记：谁在用、拿来做什么。
type HostUse struct {
	ID         string     `json:"id" label:"登记编号"`
	UserID     string     `json:"userId" label:"使用人编号"`
	UserName   string     `json:"userName" label:"使用人"`
	Purpose    string     `json:"purpose" label:"用途"`
	StartedAt  time.Time  `json:"startedAt" label:"开始时间"`
	ReturnedAt *time.Time `json:"returnedAt,omitempty" label:"归还时间" desc:"还在用时没有"`
	ReturnNote string     `json:"returnNote,omitempty" label:"归还说明"`
}

type HostUseList struct {
	Items []HostUse `json:"items" label:"使用登记" required:"true" desc:"最近的在前，含已归还的"`
}

type StartHostUseRequest struct {
	Purpose string `json:"purpose" label:"用途" required:"true" minLength:"1" maxLength:"500"`
}

type ReturnHostUseRequest struct {
	Note string `json:"note" label:"归还说明" maxLength:"500"`
}

const selectUse = `SELECT u.id,u.user_id,coalesce(nullif(i.name,''),i.username,u.user_id),u.purpose,u.started_at,u.returned_at,u.return_note FROM `
const joinUser = ` u LEFT JOIN iam_users i ON i.id=u.user_id`

func (u *HostUse) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&u.ID, &u.UserID, &u.UserName, &u.Purpose, &u.StartedAt, &u.ReturnedAt, &u.ReturnNote)
}

func (e *editor) writeUse(use *HostUse, stmt string, args ...any) error {
	err := use.scan(e.tx.QueryRowContext(e.ctx, `WITH changed AS (`+stmt+` RETURNING *) `+selectUse+`changed`+joinUser, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("使用登记未写入")
	}
	return err
}

func (a API) listUses(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	var found int
	if err := scope.DB.QueryRowContext(ctx, `SELECT 1 FROM cmdb_hosts WHERE environment_id=$1 AND id=$2 AND deleted_at IS NULL`, scope.Env, id).Scan(&found); err != nil {
		httpx.ReadOneError(w, r, err, missing)
		return
	}
	uses, err := store.Rows(ctx, scope.DB, func(row *sql.Rows, u *HostUse) error { return u.scan(row) },
		selectUse+`cmdb_host_uses`+joinUser+` WHERE u.environment_id=$1 AND u.host_id=$2 ORDER BY u.started_at DESC,u.id`, scope.Env, id)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, HostUseList{Items: uses})
}

func (a API) startUse(w http.ResponseWriter, r *http.Request) {
	var in StartHostUseRequest
	var use HostUse
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) { in.Purpose = fields.Name("purpose", "用途", in.Purpose, 500) }, func(e *editor) error {
		hosts, err := e.hosts(r.PathValue("id"))
		if err != nil {
			return err
		}
		host := hosts[0]
		if host.LifecycleStatus == Retired {
			return httpx.ReleaseConflict("已退役主机不能登记使用")
		}
		if host.ActiveUse != nil {
			return httpx.ReleaseConflict(host.ActiveUse.UserName + "正在使用这台主机，归还后才能再登记")
		}
		if err := e.writeUse(&use, `INSERT INTO cmdb_host_uses(environment_id,id,host_id,user_id,purpose) VALUES($1,$2,$3,$4,$5)`, e.scope.Env, store.UID(), host.ID, e.scope.Actor.ID, in.Purpose); err != nil {
			return err
		}
		return e.audit("cmdb.host.usage.register", host, map[string]any{"name": host.HostName, "reason": in.Purpose})
	}) {
		httpx.WriteJSON(w, http.StatusCreated, use)
	}
}

func (a API) returnUse(w http.ResponseWriter, r *http.Request) {
	var in ReturnHostUseRequest
	var use HostUse
	if a.edit(w, r, &in, func(fields *httpx.FieldErrors) { in.Note = fields.Line("note", "归还说明", in.Note, 500) }, func(e *editor) error {
		hosts, err := e.hosts(r.PathValue("id"))
		if err != nil {
			return err
		}
		host := hosts[0]
		if host.ActiveUse == nil || host.ActiveUse.ID != r.PathValue("use") {
			return httpx.ReleaseConflict("这条使用登记不存在或已归还")
		}
		if err := e.writeUse(&use, `UPDATE cmdb_host_uses SET returned_at=now(),return_note=$4 WHERE environment_id=$1 AND id=$2 AND host_id=$3 AND returned_at IS NULL`, e.scope.Env,
			host.ActiveUse.ID, host.ID, in.Note); err != nil {
			return err
		}
		return e.audit("cmdb.host.usage.return", host, map[string]any{"name": host.HostName, "reason": in.Note})
	}) {
		httpx.WriteJSON(w, http.StatusOK, use)
	}
}
