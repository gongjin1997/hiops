package legacydelivery

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"liveops/internal/legacymodel"
	"liveops/internal/legacyobject"
)

const CertPrefix = "/liveops/model/api/deploy/cert/parameter"
const CertificateSchema = `CREATE TABLE deploy_cert_parameter(id text PRIMARY KEY,cert_name varchar(64) NOT NULL UNIQUE,cert_value bytea NOT NULL,
 begin_time timestamp,end_time timestamp,description varchar(255),created_by text,created_time timestamp NOT NULL DEFAULT now(),
 last_updated_by text,last_updated_time timestamp NOT NULL DEFAULT now());
CREATE INDEX deploy_cert_expiry ON deploy_cert_parameter(end_time,id);
CREATE INDEX deploy_cert_updated ON deploy_cert_parameter(last_updated_time DESC,id);`

var certificateColumns = []column{{key: "certName", title: "证书名", width: 30}, {key: "certValue", title: "证书内容", width: 45}, {key: "description", title: "证书说明", width: 32}, {key: "beginTime", title: "创建时间", width: 24}, {key: "endTime", title: "有效期至", width: 24}}

type certificates struct {
	service
	Options
}

func (s service) registerCertificates(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	c := certificates{s, opts}
	mount(mux, wrap, CertPrefix, []route{{"GET", "", false, c.list}, {"GET", "/expire", false, c.expiry}, {"POST", "", true, c.save}, {"PUT", "", true, c.save}, {"DELETE", "", false, c.remove}}, s, opts.Storage)
	mountExact(mux, wrap, "GET", CertPrefix+"/export/all", c.export)
	s.registerPreparationImports(mux, wrap, opts, CertPrefix+"/import", certificateColumns, c.importRows)
	for _, op := range []string{"check", "push"} {
		path := CertPrefix + "/push/to/iac"
		if op == "check" {
			path += "/check"
		}
		mountExact(mux, wrap, "POST", path, func(w http.ResponseWriter, r *http.Request) {
			var ids []string
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&ids) != nil {
				legacymodel.Write(w, r, bad("需要证书编号列表"))
				return
			}
			writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) { return c.sync(tx, r, ids, op == "check") })
		})
	}
}

func (c certificates) rows(ctx context.Context, tx *sql.Tx, show bool, tail string, args ...any) ([]object, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,cert_name,cert_value,to_char(begin_time,'YYYY-MM-DD HH24:MI:SS'),to_char(end_time,'YYYY-MM-DD HH24:MI:SS'),
 coalesce(description,''),coalesce(created_by,''),to_char(created_time,'YYYY-MM-DD HH24:MI:SS'),coalesce(last_updated_by,''),to_char(last_updated_time,'YYYY-MM-DD HH24:MI:SS')
 FROM deploy_cert_parameter `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []object{}
	for rows.Next() {
		var id, name, description, creator, updater, created, updated string
		var raw []byte
		var begin, end *string
		if err = rows.Scan(&id, &name, &raw, &begin, &end, &description, &creator, &created, &updater, &updated); err != nil {
			return nil, err
		}
		value := maskedStorageKey
		if show {
			value, err = legacyobject.OpenCredential(c.CredentialKey, "certificate/"+id, raw)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, object{"id": id, "certName": name, "certValue": value, "beginTime": begin, "endTime": end, "description": description, "createdBy": creator, "createdTime": created, "lastUpdatedBy": updater, "lastUpdatedTime": updated})
	}
	return out, rows.Err()
}
func (c certificates) list(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	q := r.URL.Query()
	page, size, err := certPaging(q.Get("pageNum"), q.Get("pageSize"))
	if err != nil {
		return bad("分页参数异常"), nil
	}
	const filter = ` WHERE ($1='' OR id=$1) AND ($2='' OR cert_name=$2) AND ($3='' OR cert_name ~ $3)`
	a := []any{q.Get("id"), q.Get("certName"), q.Get("keyword")}
	var total int64
	if e := tx.QueryRowContext(r.Context(), "SELECT count(*) FROM deploy_cert_parameter"+filter, a...).Scan(&total); e != nil {
		return result{}, e
	}
	list, e := c.rows(r.Context(), tx, r.Header.Get("LiveOps-Role") == "admin", filter+" ORDER BY last_updated_time DESC,id LIMIT $4 OFFSET $5", append(a, size, (page-1)*size)...)
	return success(object{"list": list, "pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}), e
}
func (c certificates) expiry(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	list, e := c.rows(r.Context(), tx, r.Header.Get("LiveOps-Role") == "admin", " WHERE end_time<=localtimestamp+interval '6 months' ORDER BY end_time,id")
	return success(list), e
}
func certTime(v any) (any, error) {
	if v == nil || str(v) == "" {
		return nil, nil
	}
	if n, ok := v.(json.Number); ok {
		ms, err := n.Int64()
		return time.UnixMilli(ms), err
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02", time.RFC3339} {
		if t, e := time.Parse(layout, str(v)); e == nil {
			return t, nil
		}
	}
	return nil, errors.New("证书日期格式无效")
}
func (c certificates) put(tx *sql.Tx, r *http.Request, in object, id string, update bool) (result, error) {
	name, value := str(in["certName"]), str(in["certValue"])
	if !ruleVariable.MatchString(name) || strings.TrimSpace(value) == "" || utf8.RuneCountInString(str(in["description"])) > 255 {
		return bad("证书名、内容或说明无效"), nil
	}
	begin, e := certTime(in["beginTime"])
	if e != nil {
		return bad(e.Error()), nil
	}
	end, e := certTime(in["endTime"])
	if e != nil {
		return bad(e.Error()), nil
	}
	ctx := r.Context()
	if !update {
		id, e = legacymodel.NewID()
		if e != nil {
			return result{}, e
		}
	} else if id == "" {
		return bad("id不能为空"), nil
	}
	raw, e := legacyobject.SealCredential(c.CredentialKey, "certificate/"+id, value)
	if e != nil {
		return bad("保存证书需要本地凭据密钥"), nil
	}
	var sqlText string
	if update {
		sqlText = `UPDATE deploy_cert_parameter SET cert_name=$2,cert_value=$3,begin_time=$4,end_time=$5,description=$6,last_updated_by=$7,last_updated_time=now() WHERE id=$1`
	} else {
		sqlText = `INSERT INTO deploy_cert_parameter(id,cert_name,cert_value,begin_time,end_time,description,created_by,last_updated_by) VALUES($1,$2,$3,$4,$5,$6,$7,$7)`
	}
	res, e := tx.ExecContext(ctx, sqlText, id, name, raw, begin, end, in["description"], actor(r))
	var conflict *pq.Error
	if errors.As(e, &conflict) && conflict.Code == "23505" {
		return bad("证书名重复"), nil
	}
	if e != nil {
		return result{}, e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return result{}, e
	}
	if n == 0 {
		return bad("数据不存在"), nil
	}
	if !update {
		return success(id), nil
	}
	return success(nil), nil
}
func (c certificates) save(tx *sql.Tx, r *http.Request, in object) (result, error) {
	if err := lockPreparation(r.Context(), tx, "certificates"); err != nil {
		return result{}, err
	}
	return c.put(tx, r, in, str(in["id"]), r.Method == "PUT")
}
func (c certificates) remove(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	target := r.URL.Query().Get("id")
	if target == "" {
		return bad("id不能为空"), nil
	}
	res, e := tx.ExecContext(r.Context(), "DELETE FROM deploy_cert_parameter WHERE id=$1", target)
	if e != nil {
		return result{}, e
	}
	n, e := res.RowsAffected()
	if n == 0 {
		return bad("数据不存在"), e
	}
	return success(nil), e
}
func (c certificates) export(w http.ResponseWriter, r *http.Request) {
	tx, e := c.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if e != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	defer tx.Rollback()
	records, e := c.rows(r.Context(), tx, true, " ORDER BY last_updated_time DESC,id")
	if e != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	if len(records) == 0 {
		legacymodel.Write(w, r, bad("部署证书数据没有数据，不能导出"))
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
	sendPreparationBook(w, r, "deployCertParameter", "deployCertParameter", certificateColumns, records)
}
func (c certificates) importRows(tx *sql.Tx, r *http.Request, records []object) (result, error) {
	if len(records) == 0 {
		return bad("部署证书数据没有数据，不能导入"), nil
	}
	if err := lockPreparation(r.Context(), tx, "certificates"); err != nil {
		return result{}, err
	}
	for _, item := range records {
		var id string
		e := tx.QueryRowContext(r.Context(), "SELECT id FROM deploy_cert_parameter WHERE cert_name=$1", str(item["certName"])).Scan(&id)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return result{}, e
		}
		out, e := c.put(tx, r, item, id, id != "")
		if e != nil || out.Code != "200" {
			return out, e
		}
	}
	return success(nil), nil
}
func (c certificates) sync(tx *sql.Tx, r *http.Request, ids []string, check bool) (result, error) {
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "parameters"); err != nil {
		return result{}, err
	}
	filter := " ORDER BY id"
	var args []any
	if len(ids) > 0 {
		filter = " WHERE id=ANY($1) ORDER BY id"
		args = []any{pq.Array(ids)}
	}
	records, e := c.rows(ctx, tx, true, filter, args...)
	if e != nil {
		return result{}, e
	}
	summary := map[string]int{"create": 0, "equal": 0, "update": 0}
	states := map[string]string{}
	for _, rec := range records {
		key, value := str(rec["certName"]), str(rec["certValue"])
		if !check {
			out, e := c.writeGlobalParameter(tx, r, object{"appid": "ALL", "key": key, "value": value, "description": rec["description"], "encrypt": true}, c.Options)
			if e != nil || out.Code != "200" {
				return out, e
			}
			continue
		}
		var prior string
		e = tx.QueryRowContext(ctx, `SELECT coalesce(key_value,'') FROM legacy_deploy_parameter_version WHERE parameter_type='global' AND version_tag='last' AND key_name=$1 AND appid='ALL' ORDER BY last_updated_time DESC NULLS LAST,id LIMIT 1`, key).Scan(&prior)
		state := "create"
		if e == nil {
			if strings.HasPrefix(prior, protectedGlobalPrefix) {
				raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(prior, protectedGlobalPrefix))
				if err != nil {
					return result{}, err
				}
				prior, err = legacyobject.OpenCredential(c.CredentialKey, "ALL/"+key, raw)
				if err != nil {
					return result{}, err
				}
			}
			state = "update"
			if prior == value {
				state = "equal"
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return result{}, e
		}
		states[key] = state
		summary[state]++
	}
	if check {
		return result{Code: "200", Data: states, Message: fmt.Sprintf("参数推送校验结果：新增参数有%d个，值更新参数有%d个，值相等参数有%d个", summary["create"], summary["update"], summary["equal"])}, nil
	}
	return success(fmt.Sprintf("成功推送%d个参数到iac全局变量", len(records))), nil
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
