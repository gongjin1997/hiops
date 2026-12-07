package legacycmdb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	groupBuiltins       = []string{"t_host", "t_biz", "t_org", "t_net", "t_mid", "t_default"}
	modelBuiltins       = []string{"m_module", "m_set", "m_biz", "m_process", "m_tenant", "m_region", "m_security_area", "m_host"}
	associationBuiltins = []string{"belong", "group", "bk_mainline", "run", "connect", "default"}
	columnID            = regexp.MustCompile("^[0-9a-z_]*$")
	associationID       = regexp.MustCompile("^[a-z_]*$")
)

func (s service) list(kind string, d doc, r *http.Request) (result, error) {
	p := where(kind)
	sort := "seq"
	limit, offset := 9999, 0
	var page *pageInfo
	if hasText(d.str("id")) {
		p.add("id=?", d.str("id"))
	}
	switch kind {
	case groups:
		p.optional("uniqueId", d.str("uniqueId"))
		// The original group controller maps groupName to the model_name index field.
		if hasText(d.str("groupName")) {
			p.match("modelName", d.str("groupName"))
		}
		if app := d.str("appid"); hasText(app) {
			p.add("payload->>'appid' IN ('cmdb_system',?)", app)
		}
	case models:
		p.optional("uniqueId", d.str("uniqueId"))
		p.optional("modelName", d.str("modelName"))
		p.add("(payload->>'appid' IN ('cmdb_system',?) OR payload->>'scope'='0')", d.str("appid"))
	case columns:
		for _, key := range []string{"uniqueId", "propertyId", "propertyName"} {
			p.optional(key, d.str(key))
		}
		if source := d.str("source"); hasText(source) {
			p.add("payload->>'source' LIKE ? ESCAPE '\\'", wildcard(source))
		}
		sort = "COALESCE((payload->>'order')::integer,0), seq"
	case types:
		p.optional("asstName", d.str("asstName"))
		if app := d.str("appId"); hasText(app) {
			p.add("payload->>'appId' IN ('cmdb_system',?)", app)
		}
		page = &pageInfo{PageSize: 10, PageNumber: 1}
		for key, target := range map[string]*int{"pageSize": &page.PageSize, "pageNumber": &page.PageNumber} {
			if value := r.URL.Query().Get(key); value != "" {
				n, err := strconv.ParseInt(value, 10, 32)
				if err != nil {
					return result{}, rejected{201, err.Error()}
				}
				if n > 0 {
					*target = int(n)
				}
			}
		}
		page.Start = int(int32(page.PageNumber-1) * int32(page.PageSize))
		limit, offset = page.PageSize, (page.PageNumber-1)*page.PageSize
	case associations:
		app := d.str("appId")
		if !hasText(app) {
			return result{}, invalid("check id/appid error")
		}
		if caller := requestApp(r); !hasText(caller) || caller != app {
			return result{}, invalid("check appid error")
		}
		if src := d.str("srcModel"); hasText(src) {
			p.add("(payload->>'srcModel'=? OR payload->>'destModel'=?)", src)
		}
		p.match("appId", app)
	}
	ctx := r.Context()
	q := reader(s.db)
	if page != nil {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return result{}, err
		}
		defer tx.Rollback()
		q = tx
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM legacy_cmdb_documents WHERE "+p.sql(), p.args...).Scan(&page.TotalSize); err != nil {
			return result{}, err
		}
	}
	rows, err := many(ctx, q, p, sort, limit, offset)
	if err != nil {
		return result{}, err
	}
	if kind == associations && len(rows) == 0 {
		p.args[len(p.args)-1] = systemApp
		rows, err = many(ctx, q, p, sort, limit, offset)
		if err != nil {
			return result{}, err
		}
	}
	for i, row := range rows {
		rows[i] = wire(kind, row)
	}
	out := success(rows)
	out.PageInfo = page
	return out, nil
}

func wildcard(input string) string {
	var out strings.Builder
	out.WriteByte('%')
	for _, c := range input {
		switch c {
		case '*':
			out.WriteByte('%')
		case '?':
			out.WriteByte('_')
		case '%', '_', '\\':
			out.WriteByte('\\')
			out.WriteRune(c)
		default:
			out.WriteRune(c)
		}
	}
	out.WriteByte('%')
	return out.String()
}

func (s service) write(kind string, d doc, r *http.Request) (result, error) {
	ctx := r.Context()
	actor := r.Header.Get("userid")
	app := requestApp(r)
	if r.Method == http.MethodPost && kind == columns && d["fieldType"] == nil {
		return result{}, rejected{201, "fieldType不能为空"}
	}
	tx, err := s.beginMutation(ctx)
	if err != nil {
		return result{}, err
	}
	defer tx.Rollback()
	out := success(nil)
	switch r.Method {
	case http.MethodPost:
		err = create(ctx, tx, kind, d, app, actor)
		if err == nil {
			out = success(wire(kind, d))
		}
	case http.MethodPut:
		err = update(ctx, tx, kind, d, app, actor)
		if err == nil {
			out = success(wire(kind, d))
		}
	case http.MethodDelete:
		err = erase(ctx, tx, kind, d.str("id"), app)
	}
	if err != nil {
		return result{}, err
	}
	if err = tx.Commit(); err != nil {
		return result{}, err
	}
	return out, nil
}

// The legacy checks include predicates over multiple document families. Mutations
// are short and take one transaction lock so two creates cannot both pass a check.
func (s service) beginMutation(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", mutationLock); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func setHeader(d doc, key, value string) {
	if value == "" {
		d[key] = nil
	} else {
		d[key] = value
	}
}

func create(ctx context.Context, tx *sql.Tx, kind string, d doc, app, actor string) error {
	setHeader(d, "createdBy", actor)
	setHeader(d, "lastUpdatedBy", actor)
	p := where(kind)
	unique := d.str("uniqueId")
	var duplicate string
	switch kind {
	case groups, models:
		if !hasText(unique) {
			return rejected{400, "required params uniqunId is blank."}
		}
		if !hasText(d.str("appid")) {
			return rejected{400, "required param appid is blank."}
		}
		builtins, name := groupBuiltins, "groupName"
		if kind == models {
			builtins, name = modelBuiltins, "modelName"
		}
		duplicate = fmt.Sprintf("model is exists.key:%s,value:%s", unique, d.shown(name))
		if slices.Contains(builtins, unique) {
			return rejected{400, duplicate}
		}
		p.match("appid", d.str("appid"))
		if kind == groups {
			if d["groupName"] == nil {
				return invalid("value cannot be null")
			}
			p.args = append(p.args, unique, d.str("groupName"))
			p.conditions = append(p.conditions, "(payload->>'uniqueId'=$3 OR payload->>'groupName'=$4)")
		} else {
			p.match("uniqueId", unique)
		}
	case columns:
		setHeader(d, "appid", app)
		if err := checkColumn(d, 400); err != nil {
			return err
		}
		if !hasText(app) {
			return rejected{400, "required param appid is blank."}
		}
		if strings.Contains(d.str("source"), "2") && !hasText(d.str("script")) {
			return rejected{400, "choose scan, required param script is not blank!"}
		}
		parent := where(models)
		parent.match("uniqueId", unique)
		row, err := first(ctx, tx, parent)
		if err != nil {
			return err
		}
		if row == nil && !slices.Contains(modelBuiltins, unique) {
			return rejected{400, "invalid params, uniqueId is not exists."}
		}
		p.match("propertyId", d.str("propertyId"))
		p.match("appid", app)
		p.match("uniqueId", unique)
		duplicate = fmt.Sprintf("ModelColumns is exists.key:%s,value:%s", d.str("propertyId"), d.shown("propertyName"))
		d["order"] = 999
	case types:
		setHeader(d, "appId", app)
		if !hasText(app) {
			return rejected{400, "required params appId is blank."}
		}
		if !hasText(d.str("direction")) {
			return rejected{400, "required params direction is blank."}
		}
		if err := checkAssociationType(d, 400); err != nil {
			return err
		}
		if slices.Contains(associationBuiltins, d.str("asstId")) {
			return rejected{400, "AssociationType is exists.system.key:" + d.str("asstId")}
		}
		p.match("appId", app)
		p.match("asstId", d.str("asstId"))
		duplicate = fmt.Sprintf("AssociationType is exists.key:%s,value:%s", d.str("asstId"), app)
	case associations:
		setHeader(d, "appId", app)
		d["uniqueId"] = d.shown("srcModel") + "_" + d.shown("asstType") + "_" + d.shown("destModel")
		if d.str("asstType") == "bk_mainline" {
			return invalid("bk_mainline this association cannot be added.")
		}
		if err := checkAssociation(ctx, tx, d, 400); err != nil {
			return err
		}
		if !slices.Contains([]string{"1:1", "1:N", "N:N"}, d.str("mapping")) {
			return rejected{400, "Mapping is not exists.value:" + d.shown("mapping")}
		}
		p.match("appId", app)
		p.match("uniqueId", d.str("uniqueId"))
		duplicate = fmt.Sprintf("ModelAssociation is exists.key:%s,value:%s", d.str("uniqueId"), app)
	}
	prior, err := first(ctx, tx, p)
	if err != nil {
		return err
	}
	if prior != nil {
		return rejected{400, duplicate}
	}
	if kind != columns || !hasText(d.str("id")) {
		d["id"] = newID(kind == types)
	}
	now := stamp()
	d["createdDate"], d["lastUpdatedDate"] = now, now
	if err = persist(ctx, tx, kind, d, true); err != nil {
		return err
	}
	if kind == associations {
		for _, key := range []string{"srcModel", "destModel"} {
			if err = addCoordinates(ctx, tx, app, d.str(key)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkColumn(d doc, status int) error {
	switch {
	case !hasText(d.str("uniqueId")) || javaLength(d.str("uniqueId")) > 32:
		return rejected{status, "required params uniqunId is blank or longer than 32."}
	case javaLength(d.str("propertyName")) > 15 && hasText(d.str("propertyName")):
		return rejected{status, "propertyName is blank or longer than 15."}
	case javaLength(d.str("propertyId")) > 20 && hasText(d.str("propertyId")):
		return rejected{status, "propertyId is blank or longer than 20."}
	case d["propertyId"] == nil:
		return invalid("")
	case !columnID.MatchString(d.str("propertyId")):
		return rejected{status, "propertyId is not valid. propertyId only can contains Lowercase letters, number or _"}
	}
	choices := []string{"0", "04"}
	if d.str("uniqueId") == "m_host" {
		choices = []string{"0", "01", "02", "03"}
	}
	if !slices.Contains(choices, d.str("source")) {
		return rejected{status, "source is not valid."}
	}
	return nil
}

func checkAssociationType(d doc, status int) error {
	for _, entry := range []struct{ key, message string }{
		{"asstName", "required params asstName is blank or longer than 32."},
		{"asstId", "required params asstId is blank or longer than 32."},
		{"srcDes", "required params srcDes is longer than 32."},
		{"destDes", "required params destDes is longer than 32."},
	} {
		value := d.str(entry.key)
		if !hasText(value) || javaLength(value) > 32 {
			return rejected{status, entry.message}
		}
		if entry.key == "asstId" && !associationID.MatchString(value) {
			return rejected{status, "required params asstId params can contain only lowercase letters and _ "}
		}
	}
	if !slices.Contains([]string{"none", "src_to_dest", "bidirectional"}, d.str("direction")) {
		return rejected{status, "Direction is not exists.value:" + d.shown("direction")}
	}
	return nil
}

func checkAssociation(ctx context.Context, tx *sql.Tx, d doc, status int) error {
	for _, key := range []string{"appId", "srcModel", "destModel", "asstType", "mapping"} {
		if !hasText(d.str(key)) {
			return rejected{status, "required params " + key + " is blank."}
		}
	}
	if javaLength(d.str("modelAssociationDesc")) > 32 && hasText(d.str("modelAssociationDesc")) {
		return rejected{status, "params modelAssociationDesc is longer than 32."}
	}
	p := where(types)
	p.add("payload->>'appId' IN ('cmdb_system',?)", d.str("appId"))
	p.match("asstId", d.str("asstType"))
	prior, err := first(ctx, tx, p)
	if err != nil {
		return err
	}
	if prior == nil && !slices.Contains(associationBuiltins, d.str("asstType")) {
		return rejected{status, "required asstType is not valid."}
	}
	return nil
}

func update(ctx context.Context, tx *sql.Tx, kind string, d doc, app, actor string) error {
	id := d.str("id")
	unique := d.str("uniqueId")
	missing := "invalid params, model is not exists."
	immutable := "bad request params, uniqueId can't update."
	identity := "uniqueId"
	switch kind {
	case groups:
		if !hasText(unique) {
			return invalid("required params uniqunId is blank.")
		}
	case models:
		setHeader(d, "lastUpdatedBy", actor)
		if !hasText(unique) || javaLength(unique) > 32 {
			return invalid("required params uniqunId is blank or longer than 32")
		}
		if hasText(d.str("modelName")) && javaLength(d.str("modelName")) > 32 {
			return invalid("params modelName is blank or longer than 32")
		}
	case columns:
		setHeader(d, "lastUpdatedBy", actor)
		if err := checkColumn(d, -1); err != nil {
			return err
		}
		missing = "invalid params, property is not exists."
	case types:
		setHeader(d, "lastUpdatedBy", actor)
		if !hasText(id) {
			return invalid("required params id is blank.")
		}
		missing = "invalid params, AssociationType is not exists."
		identity, immutable = "asstId", "bad request params, asstId can't update."
	case associations:
		setHeader(d, "lastUpdatedBy", actor)
		setHeader(d, "appId", app)
		missing = "check appid error/ModelAssociation is not exist"
		immutable = "bad request params, asstId can't update."
	}
	prior, err := byID(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if prior == nil || (kind == associations && prior.str("appId") != app) {
		return invalid(missing)
	}
	if kind == columns && hasText(d.str("appid")) && d.str("appid") != prior.str("appid") {
		return invalid("bad request params, appid can't update.")
	}
	if kind == associations {
		if err = checkAssociation(ctx, tx, d, -1); err != nil {
			return err
		}
	}
	if hasText(d.str(identity)) && d.str(identity) != prior.str(identity) {
		return invalid(immutable)
	}
	if kind == types {
		if err = checkAssociationType(d, -1); err != nil {
			return err
		}
	}
	if kind == models || kind == columns {
		d["type"] = prior["type"]
	}
	if kind == models {
		d["appid"] = prior["appid"]
	}
	d["lastUpdatedDate"] = stamp()
	if err = persist(ctx, tx, kind, d, kind == types); err != nil {
		return err
	}
	if kind == models {
		p := where(topology)
		p.match("appId", app)
		p.match("objId", unique)
		node, err := first(ctx, tx, p)
		if err != nil {
			return err
		}
		if node != nil {
			return persist(ctx, tx, topology, doc{"id": node["id"], "icon": d["icon"], "type": d["type"]}, false)
		}
	}
	return nil
}

func erase(ctx context.Context, tx *sql.Tx, kind, id, app string) error {
	if !hasText(id) {
		switch kind {
		case groups:
			return invalid("required params uniqunId is blank")
		case models, columns:
			return invalid("required params uniqunId is blank.")
		case types:
			return invalid("required params id is blank.")
		default:
			return invalid("required params id is blank")
		}
	}
	row, err := byID(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	if kind == associations && (row == nil || row.str("appId") != app) {
		return invalid("check appid error/ModelAssociation is not exist")
	}
	if row == nil {
		if kind == types {
			return invalid("invalid params, AssociationType is not exists.")
		}
		return invalid("invalid params, model is not exists.")
	}
	if (kind == groups && slices.Contains(groupBuiltins, row.str("uniqueId"))) ||
		(kind == models && slices.Contains(modelBuiltins, row.str("uniqueId"))) {
		return invalid("invalid params, can not to delete system model.")
	}
	if kind == models {
		if err = deleteTopologyNode(ctx, tx, row); err != nil {
			return err
		}
	}
	return remove(ctx, tx, kind, id)
}

func addCoordinates(ctx context.Context, tx *sql.Tx, app, model string) error {
	p := where(models)
	p.match("appid", app)
	p.match("uniqueId", model)
	row, err := first(ctx, tx, p)
	if err != nil || row == nil {
		return err
	}
	if row.str("positionX") != "" && row.str("positionY") != "" {
		return nil
	}
	return persist(ctx, tx, models, doc{"id": row["id"], "positionX": randomCoordinate(), "positionY": randomCoordinate()}, false)
}

func randomCoordinate() string {
	var bytes [4]byte
	rand.Read(bytes[:])
	return strconv.FormatInt(int64(int32(binary.BigEndian.Uint32(bytes[:]))), 10)
}

func (s service) reorder(w http.ResponseWriter, r *http.Request) {
	var items []doc
	if err := decodeJSON(w, r, &items); err != nil || items == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	normalized := make([]doc, 0, len(items))
	for _, item := range items {
		if item == nil {
			writeJSON(w, r, failure(invalid("")))
			return
		}
		row, err := bind(columns, item)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if row["id"] != nil {
			normalized = append(normalized, row)
		}
	}
	ctx := r.Context()
	tx, err := s.beginMutation(ctx)
	if err == nil {
		defer tx.Rollback()
		for _, row := range normalized {
			old, lookup := byID(ctx, tx, columns, row.str("id"))
			err = lookup
			if err == nil && old != nil {
				err = persist(ctx, tx, columns, row, false)
			}
			if err != nil {
				break
			}
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		writeJSON(w, r, failure(err))
		return
	}
	writeJSON(w, r, success(nil))
}
