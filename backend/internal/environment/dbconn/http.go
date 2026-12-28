package dbconn

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"strings"
	"time"

	"hiops/internal/audit"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/iam"

	"hiops/internal/outbound"
	"hiops/internal/store"
)

type API struct {
	DB  *sql.DB
	IAM *iam.Service
	Key string
}

type DatabaseConnectionInput struct {
	Name   string `json:"name" label:"连接名称" required:"true" maxLength:"128"`
	DBName string `json:"dbname" label:"库名" required:"true"`
	Config
	Revision int64  `json:"revision,omitempty" label:"编辑时的当前修订"`
	Password string `json:"password,omitempty" writeOnly:"true" label:"密码" desc:"新建必填，编辑时留空沿用原密码"`
}
type DatabaseConnectionTestInput struct {
	Revision int64 `json:"revision" label:"已保存的修订" required:"true"`
}
type DatabaseConnectionSummary struct {
	ID          string                  `json:"id" required:"true"`
	Name        string                  `json:"name" required:"true"`
	DBName      string                  `json:"dbname" required:"true"`
	Revision    int64                   `json:"revision" required:"true"`
	HasPassword bool                    `json:"hasPassword" required:"true"`
	LastTest    *DatabaseConnectionTest `json:"lastTest"`
}
type DatabaseConnectionDetail struct {
	DatabaseConnectionSummary
	Config
}
type DatabaseConnectionList struct {
	Items      []DatabaseConnectionSummary `json:"items" required:"true"`
	NextCursor string                      `json:"nextCursor" required:"true"`
}

func viewConnection(c Connection) DatabaseConnectionDetail {
	if c.Config.Settings == nil {
		c.Config.Settings = []Setting{}
	}
	return DatabaseConnectionDetail{DatabaseConnectionSummary: DatabaseConnectionSummary{ID: c.ID, Name: c.Name, DBName: c.DBName, HasPassword: true, Revision: c.Revision}, Config: c.Config}
}

func (s API) Detail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.IAM.Project(w, r, perm.LevelManage); !ok {
		return
	}
	c, err := Lookup(r.Context(), s.DB, s.Key, r.PathValue("environment"), r.PathValue("id"), "")
	if err != nil {
		RespondError(w, err)
		return
	}
	out := viewConnection(c)
	out.LastTest = c.LastTest
	httpx.WriteJSON(w, 200, out)
}

func RespondError(w http.ResponseWriter, err error) {
	var pg *pq.Error
	var release *httpx.ReleaseError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "本环境不存在该数据库连接")
	case errors.Is(err, errDatabaseConflict):
		httpx.Fail(w, 409, "连接已变更或正在测试，请刷新后再试")
	case errors.As(err, &pg) && pg.Code == "23505" && pg.Constraint == "env_database_connections_name_idx":
		httpx.FailField(w, "name", "本环境已登记同名数据库连接")
	case errors.As(err, &release):
		httpx.ChangeHTTP(w, release)
	default:
		httpx.InternalError(w, err)
	}
}

var errDatabaseConflict = errors.New("连接修订冲突")

func databaseAuth(ctx context.Context, tx *sql.Tx, env, user string) error {
	return store.AuthorizeChange(ctx, tx, env, user, perm.LevelManage, &httpx.ReleaseError{Status: 403, Message: "需要本环境管理权限"})
}

func (s API) Save(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.IAM.Project(w, r, perm.LevelManage)
	if !ok {
		return
	}
	var in DatabaseConnectionInput
	if !httpx.DecodeLimit(w, r, &in, 24<<10) {
		return
	}
	create := r.Method == "POST"
	var fields httpx.FieldErrors
	if create && in.Revision != 0 || !create && in.Revision < 1 {
		fields.Add("revision", "新建不填版本，编辑时请带上已保存的修订号")
	}
	if create && strings.TrimSpace(in.Password) == "" || len(in.Password) > 4096 || strings.ContainsRune(in.Password, 0) {
		fields.Add("password", "首次登记需要密码，最长 4096 字节")
	}
	in.Host = strings.TrimSpace(in.Host)
	in.Username = strings.TrimSpace(in.Username)
	c := Connection{ID: r.PathValue("id"), Env: r.PathValue("environment"), Name: strings.TrimSpace(in.Name), DBName: strings.TrimSpace(in.DBName), Revision: in.Revision + 1, Config: in.Config}
	ctx := r.Context()
	c.Validate(ctx, &fields)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		RespondError(w, err)
		return
	}
	defer tx.Rollback()
	if err = databaseAuth(ctx, tx, c.Env, actor.ID); err != nil {
		RespondError(w, err)
		return
	}
	key := s.Key
	var previous *Connection
	status, action := 201, "create"
	if create {
		c.ID = store.UID()
	} else {
		status, action = 200, "update"
		old, err := Lookup(ctx, tx, key, c.Env, c.ID, "")
		if err != nil {
			RespondError(w, err)
			return
		}
		if old.Revision != in.Revision {
			RespondError(w, errDatabaseConflict)
			return
		}
		// A saved secret must not be forwarded to a different endpoint.
		if strings.TrimSpace(in.Password) == "" && (!strings.EqualFold(old.Config.Host, c.Config.Host) || old.Config.Port != c.Config.Port || old.tlsMode() != c.tlsMode()) {
			httpx.FailField(w, "password", "更换目标地址、端口或 SSL 模式后，请重新输入密码")
			return
		}
		previous = &old
	}
	sealed, err := c.Seal(key, in.Password, previous)
	if err != nil {
		RespondError(w, err)
		return
	}
	if create {
		_, err = tx.ExecContext(ctx, `INSERT INTO env_database_connections(id,environment_id,name,dbname,sealed,revision,updated_by)
 VALUES($1,$2,$3,$4,$5,1,$6)`, c.ID, c.Env, c.Name, c.DBName, sealed, actor.ID)
	} else {
		var res sql.Result
		res, err = tx.ExecContext(ctx, `UPDATE env_database_connections SET name=$3,dbname=$4,sealed=$5,revision=revision+1,
 last_test=NULL,updated_at=now(),updated_by=$6 WHERE id=$1 AND environment_id=$2 AND revision=$7`, c.ID, c.Env, c.Name, c.DBName, sealed, actor.ID, in.Revision)
		if err == nil {
			if n, _ := res.RowsAffected(); n != 1 {
				err = errDatabaseConflict
			}
		}
	}
	if err == nil {
		err = audit.Record(ctx, tx, c.Env, actor.ID, "environment.database_connection."+action, c.ID)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		RespondError(w, err)
		return
	}
	httpx.WriteJSON(w, status, viewConnection(c))
}

func (s API) Test(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.IAM.Project(w, r, perm.LevelManage)
	if !ok {
		return
	}
	var in DatabaseConnectionTestInput
	if !httpx.DecodeLimit(w, r, &in, 4096) {
		return
	}
	if in.Revision < 1 {
		httpx.FailField(w, "revision", "请指定已保存的修订号")
		return
	}
	ctx, env, id := r.Context(), r.PathValue("environment"), r.PathValue("id")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		RespondError(w, err)
		return
	}
	defer tx.Rollback()
	// Serialize tests, but allow edits during the bounded ping. A stale test
	// cannot update the replacement's status, revision or precheck fingerprint.
	var locked bool
	if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,0))`, "database-test:"+env+":"+id).Scan(&locked); err != nil {
		RespondError(w, err)
		return
	}
	if !locked {
		RespondError(w, errDatabaseConflict)
		return
	}
	c, err := Lookup(ctx, tx, s.Key, env, id, "")
	if err != nil {
		RespondError(w, err)
		return
	}
	if c.Revision != in.Revision {
		RespondError(w, errDatabaseConflict)
		return
	}
	result := DatabaseConnectionTest{Status: "success", Revision: c.Revision, RequestID: store.UID(), Message: "数据库连接测试成功"}
	if err = c.Ping(ctx); err != nil {
		result.Status = "failed"
		result.Message = "连接测试失败，请核对地址、账号、证书和网络"
		if errors.Is(err, outbound.ErrDenied) {
			result.Message = "出站策略拒绝该连接，请核对平台白名单"
		}
	}
	result.Time = time.Now().UTC()
	if err = databaseAuth(ctx, tx, env, actor.ID); err != nil {
		RespondError(w, err)
		return
	}
	raw, _ := json.Marshal(result)
	res, err := tx.ExecContext(ctx, `UPDATE env_database_connections SET last_test=$4 WHERE environment_id=$1 AND id=$2 AND revision=$3`, env, id, c.Revision, raw)
	if err == nil {
		if n, _ := res.RowsAffected(); n != 1 {
			err = errDatabaseConflict
		}
	}
	if err == nil {
		err = audit.Record(ctx, tx, env, actor.ID, "environment.database_connection.test."+result.Status, id)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		RespondError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, result)
}
