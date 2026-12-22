package parameter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const CertPrefix = httpx.LegacyPrefix + "/model/api/deploy/cert/parameter"
const CertificateSchema = `CREATE TABLE deploy_cert_parameter(id text PRIMARY KEY,cert_name varchar(64) NOT NULL UNIQUE,cert_value bytea NOT NULL,
 begin_time timestamp,end_time timestamp,description varchar(255),created_by text,created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text,last_updated_time timestamp NOT NULL DEFAULT now());
CREATE INDEX deploy_cert_expiry ON deploy_cert_parameter(end_time,id);
CREATE INDEX deploy_cert_updated ON deploy_cert_parameter(last_updated_time DESC,id);`

var certificateColumns = []wire.Column{
	{Key: "certName", Title: "证书名", Width: 30},
	{Key: "certValue", Title: "证书内容", Width: 45},
	{Key: "description", Title: "证书说明", Width: 32},
	{Key: "beginTime", Title: "创建时间", Width: 24},
	{Key: "endTime", Title: "有效期至", Width: 24},
}

type certificates struct {
	service
	wire.Options
}

func RegisterCertificates(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	c := certificates{s, opts}
	wire.Mount(mux, wrap, CertPrefix, []wire.Route{
		{Method: "GET", Suffix: "", Body: false, Invoke: c.list},
		{Method: "GET", Suffix: "/expire", Body: false, Invoke: c.expiry},
		{Method: "POST", Suffix: "", Body: true, Invoke: c.save},
		{Method: "PUT", Suffix: "", Body: true, Invoke: c.save},
		{Method: "DELETE", Suffix: "", Body: false, Invoke: c.remove},
	}, base, opts.Storage)
	wire.MountExact(mux, wrap, "GET", CertPrefix+"/export/all", c.export)
	preparation.RegisterImports(mux, base, wrap, opts, CertPrefix+"/import", certificateColumns, c.importRows)
	for _, op := range []string{"check", "push"} {
		path := CertPrefix + "/push/to/iac"
		if op == "check" {
			path += "/check"
		}
		wire.MountExact(mux, wrap, "POST", path, func(w http.ResponseWriter, r *http.Request) {
			var ids []string
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&ids) != nil {
				wire.Write(w, r, wire.Bad("需要证书编号列表"))
				return
			}
			preparation.WriteTx(base, w, r, func(tx *sql.Tx) (wire.Result, error) { return c.sync(tx, r, ids, op == "check") })
		})
	}
}

func (c certificates) rows(ctx context.Context, tx *sql.Tx, show bool, tail string, args ...any) ([]wire.Object, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,cert_name,cert_value,to_char(begin_time,'YYYY-MM-DD HH24:MI:SS'),to_char(end_time,'YYYY-MM-DD HH24:MI:SS'),
 coalesce(description,''),coalesce(created_by,''),to_char(created_time,'YYYY-MM-DD HH24:MI:SS'),coalesce(last_updated_by,''),to_char(last_updated_time,'YYYY-MM-DD HH24:MI:SS')
 FROM delivery_cert_parameters `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []wire.Object{}
	for rows.Next() {
		var id, name, description, creator, updater, created, updated string
		var raw []byte
		var begin, end *string
		if err = rows.Scan(&id, &name, &raw, &begin, &end, &description, &creator, &created, &updater, &updated); err != nil {
			return nil, err
		}
		value := wire.MaskedStorageKey
		if show {
			value, err = keyring.OpenCredential(c.CredentialKey, "certificate/"+id, raw)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, wire.Object{"id": id, "certName": name, "certValue": value, "beginTime": begin, "endTime": end, "description": description, "createdBy": creator, "createdTime": created, "lastUpdatedBy": updater, "lastUpdatedTime": updated})
	}
	return out, rows.Err()
}

func (c certificates) list(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	q := r.URL.Query()
	page, size, err := certPaging(q.Get("pageNum"), q.Get("pageSize"))
	if err != nil {
		return wire.Bad("分页参数异常"), nil
	}
	const filter = ` WHERE ($1='' OR id=$1) AND ($2='' OR cert_name=$2) AND ($3='' OR cert_name ~ $3)`
	a := []any{q.Get("id"), q.Get("certName"), q.Get("keyword")}
	var total int64
	if e := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM delivery_cert_parameters"+filter, a...).Scan(&total); e != nil {
		return wire.Result{}, e
	}
	list, e := c.rows(r.Context(), tx, r.Header.Get("X-HiOPS-Role") == "admin", filter+" ORDER BY last_updated_time DESC,id LIMIT $4 OFFSET $5", append(a, size, (page-1)*size)...)
	return wire.Success(wire.Object{"list": list, "pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}), e
}

func (c certificates) expiry(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	list, e := c.rows(r.Context(), tx, r.Header.Get("X-HiOPS-Role") == "admin", " WHERE end_time<=localtimestamp+interval '6 months' ORDER BY end_time,id")
	return wire.Success(list), e
}

func certTime(v any) (any, error) {
	if v == nil || wire.Str(v) == "" {
		return nil, nil
	}
	if n, ok := v.(json.Number); ok {
		ms, err := n.Int64()
		return time.UnixMilli(ms), err
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02", time.RFC3339} {
		if t, e := time.Parse(layout, wire.Str(v)); e == nil {
			return t, nil
		}
	}
	return nil, errors.New("证书日期格式无效")
}

func (c certificates) put(tx *sql.Tx, r *http.Request, in wire.Object, id string, update bool) (wire.Result, error) {
	name, value := wire.Str(in["certName"]), wire.Str(in["certValue"])
	if !wire.RuleVariable.MatchString(name) || strings.TrimSpace(value) == "" || utf8.RuneCountInString(wire.Str(in["description"])) > 255 {
		return wire.Bad("证书名、内容或说明无效"), nil
	}
	begin, e := certTime(in["beginTime"])
	if e != nil {
		return wire.Bad(e.Error()), nil
	}
	end, e := certTime(in["endTime"])
	if e != nil {
		return wire.Bad(e.Error()), nil
	}
	ctx := r.Context()
	if !update {
		id, e = wire.NewID()
		if e != nil {
			return wire.Result{}, e
		}
	} else if id == "" {
		return wire.Bad("id不能为空"), nil
	}
	raw, e := keyring.SealCredential(c.CredentialKey, "certificate/"+id, value)
	if e != nil {
		return wire.Bad("保存证书需要本地凭据密钥"), nil
	}
	var sqlText string
	if update {
		sqlText = `UPDATE delivery_cert_parameters SET cert_name=$2,cert_value=$3,begin_time=$4,end_time=$5,description=$6,last_updated_by=$7,last_updated_time=now() WHERE id=$1`
	} else {
		sqlText = `INSERT INTO delivery_cert_parameters(id,cert_name,cert_value,begin_time,end_time,description,created_by,last_updated_by) VALUES($1,$2,$3,$4,$5,$6,$7,$7)`
	}
	res, e := tx.ExecContext(ctx, sqlText, id, name, raw, begin, end, in["description"], wire.Actor(r))
	var conflict *pq.Error
	if errors.As(e, &conflict) && conflict.Code == "23505" {
		return wire.Bad("证书名重复"), nil
	}
	if e != nil {
		return wire.Result{}, e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return wire.Result{}, e
	}
	if n == 0 {
		return wire.Bad("数据不存在"), nil
	}
	if !update {
		return wire.Success(id), nil
	}
	return wire.Success(nil), nil
}

func (c certificates) save(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	if err := preparation.Lock(r.Context(), tx, "certificates"); err != nil {
		return wire.Result{}, err
	}
	return c.put(tx, r, in, wire.Str(in["id"]), r.Method == "PUT")
}

func (c certificates) remove(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	target := r.URL.Query().Get("id")
	if target == "" {
		return wire.Bad("id不能为空"), nil
	}
	res, e := tx.ExecContext(r.Context(), "DELETE FROM delivery_cert_parameters WHERE id=$1", target)
	if e != nil {
		return wire.Result{}, e
	}
	n, e := res.RowsAffected()
	if n == 0 {
		return wire.Bad("数据不存在"), e
	}
	return wire.Success(nil), e
}

func (c certificates) export(w http.ResponseWriter, r *http.Request) {
	tx, e := c.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if e != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	defer tx.Rollback()
	records, e := c.rows(r.Context(), tx, true, " ORDER BY last_updated_time DESC,id")
	if e != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	if len(records) == 0 {
		wire.Write(w, r, wire.Bad("部署证书数据没有数据，不能导出"))
		return
	}
	for _, rec := range records {
		for _, key := range []string{"beginTime", "endTime"} {
			if v, ok := rec[key].(*string); ok {
				if v == nil {
					rec[key] = ""
				} else {
					rec[key] = *v
				}
			}
		}
	}
	preparation.SendBook(w, r, "deployCertParameter", "deployCertParameter", certificateColumns, records)
}

func (c certificates) importRows(tx *sql.Tx, r *http.Request, records []wire.Object) (wire.Result, error) {
	if len(records) == 0 {
		return wire.Bad("部署证书数据没有数据，不能导入"), nil
	}
	if err := preparation.Lock(r.Context(), tx, "certificates"); err != nil {
		return wire.Result{}, err
	}
	for _, item := range records {
		var id string
		e := tx.QueryRowContext(r.Context(), "SELECT id FROM delivery_cert_parameters WHERE cert_name=$1", wire.Str(item["certName"])).Scan(&id)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return wire.Result{}, e
		}
		out, e := c.put(tx, r, item, id, id != "")
		if e != nil || out.Code != "200" {
			return out, e
		}
	}
	return wire.Success(nil), nil
}

func (c certificates) sync(tx *sql.Tx, r *http.Request, ids []string, check bool) (wire.Result, error) {
	ctx := r.Context()
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return wire.Result{}, err
	}
	filter := " ORDER BY id"
	var args []any
	if len(ids) > 0 {
		filter = " WHERE id=ANY($1) ORDER BY id"
		args = []any{pq.Array(ids)}
	}
	records, e := c.rows(ctx, tx, true, filter, args...)
	if e != nil {
		return wire.Result{}, e
	}
	summary := map[string]int{"create": 0, "equal": 0, "update": 0}
	states := map[string]string{}
	for _, rec := range records {
		key, value := wire.Str(rec["certName"]), wire.Str(rec["certValue"])
		if !check {
			out, e := c.writeGlobalParameter(tx, r, wire.Object{"appid": "ALL", "key": key, "value": value, "description": rec["description"], "encrypt": true}, c.Options)
			if e != nil || out.Code != "200" {
				return out, e
			}
			continue
		}
		var prior string
		e = tx.QueryRowContext(ctx, `SELECT coalesce(key_value,'') FROM delivery_parameter_versions WHERE parameter_type='global' AND version_tag='last' AND key_name=$1 AND appid='ALL' ORDER BY last_updated_time DESC NULLS LAST,id LIMIT 1`, key).Scan(&prior)
		state := "create"
		if e == nil {
			if encoded, ok := recordformat.CutParameter(prior); ok {
				raw, err := base64.RawStdEncoding.DecodeString(encoded)
				if err != nil {
					return wire.Result{}, err
				}
				prior, err = keyring.OpenCredential(c.CredentialKey, "ALL/"+key, raw)
				if err != nil {
					return wire.Result{}, err
				}
			} else if recordformat.Protected(prior) {
				return wire.Bad("参数密文格式无效"), nil
			}
			state = "update"
			if prior == value {
				state = "equal"
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return wire.Result{}, e
		}
		states[key] = state
		summary[state]++
	}
	if check {
		return wire.Result{Code: "200", Data: states, Message: fmt.Sprintf("参数推送校验结果：新增参数有%d个，值更新参数有%d个，值相等参数有%d个", summary["create"], summary["update"], summary["equal"])}, nil
	}
	return wire.Success(fmt.Sprintf("成功推送%d个参数到iac全局变量", len(records))), nil
}

func certPaging(page, size string) (int64, int64, error) {
	p, err := strconv.ParseInt(page, 10, 32)
	if err != nil || p < 1 {
		return 0, 0, errors.New("分页参数异常")
	}
	n, err := strconv.ParseInt(size, 10, 32)
	if err != nil || n < 1 {
		return 0, 0, errors.New("分页参数异常")
	}
	return p, n, nil
}
